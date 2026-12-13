package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"agenthub/internal/a2a"
	"agenthub/internal/registry"
	"agenthub/internal/sandbox"
)

// The package travels on the context because message metadata is decoded from
// the caller's JSON. These cases pin the two halves of that contract: what gets
// attached, and what deliberately does not.
func TestDistributionTravelsOnTheContext(t *testing.T) {
	ctx := context.Background()
	if got := distributionFrom(ctx); got != nil {
		t.Fatalf("a bare context carries no package, got %+v", got)
	}
	if got := distributionFrom(WithDistribution(ctx, nil)); got != nil {
		t.Fatalf("nil must be a no-op, got %+v", got)
	}
	// An agent with nothing bound sends the same message it sent before the
	// feature existed, so an empty package must not become a value at all.
	if got := distributionFrom(WithDistribution(ctx, &registry.Distribution{})); got != nil {
		t.Fatalf("an empty package must be a no-op, got %+v", got)
	}

	dist := &registry.Distribution{
		AgentID: "agent-1",
		MCP:     []registry.MCPBinding{{ID: "mcp-1"}},
	}
	if got := distributionFrom(WithDistribution(ctx, dist)); got != dist {
		t.Fatalf("package = %+v", got)
	}

	// A package with nothing delivered but a stale reference is still worth
	// sending: the agent has to learn that its ability disappeared.
	stale := &registry.Distribution{AgentID: "agent-1", Unresolved: []string{"gone"}}
	if got := distributionFrom(WithDistribution(ctx, stale)); got != stale {
		t.Fatalf("stale package = %+v", got)
	}
}

// The explicit MCP call travels on the same context because the tool name comes
// from the caller's JSON. These cases pin the legacy half: an absent or blank
// name attaches nothing, so a caller that never named a tool keeps the old
// "first allowlisted tool" behaviour.
func TestMCPCallTravelsOnTheContext(t *testing.T) {
	ctx := context.Background()
	if got := mcpCallFrom(ctx); got != nil {
		t.Fatalf("a bare context carries no call, got %+v", got)
	}
	if got := mcpCallFrom(WithMCPCall(ctx, "   ", map[string]any{"k": "v"})); got != nil {
		t.Fatalf("a blank tool must be a no-op, got %+v", got)
	}

	call := mcpCallFrom(WithMCPCall(ctx, "put_knowledge", map[string]any{"concept_id": "e2e/one"}))
	if call == nil || call.Tool != "put_knowledge" || call.Args["concept_id"] != "e2e/one" {
		t.Fatalf("call = %+v", call)
	}

	// A tool with no arguments is still a call: the connector has to send an
	// empty object, not fall back to the prompt-shaped invocation.
	if call := mcpCallFrom(WithMCPCall(ctx, "graph_stats", nil)); call == nil || call.Args != nil {
		t.Fatalf("call without arguments = %+v", call)
	}
}

// TestTheInvokerHandsTheNamedToolToTheConnector is the wiring case evaluation
// v11 §7-N6 found missing here: the lines that copy the attached call onto
// InvokeRequest.Tool / ToolArgs had never run in this package's own suite (a
// handler-level case drives them, but cross-package execution does not count
// towards hub's profile). The wire is the proof, because the connector neither
// invents a tool name nor rewrites its arguments.
func TestTheInvokerHandsTheNamedToolToTheConnector(t *testing.T) {
	var gotTool string
	var gotArgs map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var frame struct {
			Method string `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&frame); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if frame.Method == "tools/list" {
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"graph_stats"},{"name":"put_knowledge"}]}}`))
			return
		}
		gotTool, gotArgs = frame.Params.Name, frame.Params.Arguments
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"ok"}]}}`))
	}))
	defer server.Close()

	entry := &registry.Entry{Kind: registry.KindMCP, Name: "agentmem-knowledge", KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
		Transport:       string(registry.TransportStreamableHTTP),
		URL:             server.URL,
		ToolAllowlist:   []string{"graph_stats", "put_knowledge"},
		EgressAllowlist: []string{"127.0.0.1"},
	}}}
	h, _, _ := newTestHub(t, entry)
	// Without a control plane the connector answers its deterministic mock and
	// never speaks HTTP; this case is about the wire, so the hub gets one.
	h.opts.Sandbox = sandbox.NewService(sandbox.ServiceOptions{})

	ctx := WithMCPCall(context.Background(), "put_knowledge", map[string]any{"concept_id": "hub/one"})
	task, err := h.Send(ctx, sendParams("store this", map[string]any{"resourceId": entry.ID}))
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if task.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("state = %q, want completed", task.Status.State)
	}
	if gotTool != "put_knowledge" {
		t.Fatalf("the server was asked for %q, want the named tool", gotTool)
	}
	if gotArgs["concept_id"] != "hub/one" {
		t.Fatalf("arguments = %v, want the caller's map verbatim", gotArgs)
	}
}
