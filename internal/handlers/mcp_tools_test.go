package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"agenthub/internal/a2a"
	"agenthub/internal/adapter"
	"agenthub/internal/httputil"
	"agenthub/internal/hub"
	"agenthub/internal/registry"
	"agenthub/internal/sandbox"
)

// TestMCPToolsEndpointListsAdvertisedTools covers the read side an agent
// runtime uses to register real tool schemas: the endpoint must answer with the
// server's own tools and forward the credential the record names.
func TestMCPToolsEndpointListsAdvertisedTools(t *testing.T) {
	t.Setenv("AGENTHUB_TEST_MCP_TOKEN", "secret-token")
	var gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[
			{"name":"graph_stats","description":"stats","inputSchema":{"type":"object"}},
			{"name":"put_knowledge","description":"write"}
		]}}`))
	}))
	defer server.Close()

	entry := &registry.Entry{
		Kind: registry.KindMCP,
		Name: "agentmem-knowledge",
		KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
			Transport:       string(registry.TransportStreamableHTTP),
			URL:             server.URL,
			AuthScheme:      "bearer",
			CredentialEnv:   "AGENTHUB_TEST_MCP_TOKEN",
			EgressAllowlist: []string{"127.0.0.1"},
		}},
	}
	d := testDeps(t, openConfig(""), entry)

	w := do(t, Register(d), http.MethodGet, "/api/resources/"+entry.ID+"/mcp/tools", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", w.Code, w.Body.String())
	}
	var body struct {
		ID    string           `json:"id"`
		Tools []map[string]any `json:"tools"`
	}
	decodeJSON(t, w, &body)
	if body.ID != entry.ID {
		t.Fatalf("id = %q, want %q", body.ID, entry.ID)
	}
	if len(body.Tools) != 2 || body.Tools[0]["name"] != "graph_stats" || body.Tools[1]["name"] != "put_knowledge" {
		t.Fatalf("tools = %v", body.Tools)
	}
	if gotAuth != "Bearer secret-token" {
		t.Fatalf("the endpoint must forward the configured credential, got %q", gotAuth)
	}
}

// TestMCPToolsEndpointRefusals covers the three ways "list this server's tools"
// is refused before any answer: the record is absent or invisible, it is not an
// MCP record, or the server itself cannot be reached. Each keeps its own code
// so the console can say which one happened.
func TestMCPToolsEndpointRefusals(t *testing.T) {
	mcpEntry := func(mut func(*registry.MCPConfig)) *registry.Entry {
		cfg := &registry.MCPConfig{
			Transport: string(registry.TransportStreamableHTTP),
			URL:       "https://mcp.test/rpc",
		}
		if mut != nil {
			mut(cfg)
		}
		return &registry.Entry{Kind: registry.KindMCP, Name: "agentmem-knowledge", KindConfig: &registry.KindConfig{MCP: cfg}}
	}

	t.Run("unknown record", func(t *testing.T) {
		d := testDeps(t, openConfig(""), mcpEntry(nil))
		w := do(t, Register(d), http.MethodGet, "/api/resources/nope/mcp/tools", "", nil)
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "not_found") {
			t.Fatalf("status = %d (%s)", w.Code, w.Body.String())
		}
	})

	t.Run("not an mcp record", func(t *testing.T) {
		skill := &registry.Entry{Kind: registry.KindSkill, Name: "onboarding"}
		d := testDeps(t, openConfig(""), skill)
		w := do(t, Register(d), http.MethodGet, "/api/resources/"+skill.ID+"/mcp/tools", "", nil)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_kind") {
			t.Fatalf("status = %d (%s)", w.Code, w.Body.String())
		}
	})

	t.Run("unreachable server", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer server.Close()
		entry := mcpEntry(func(cfg *registry.MCPConfig) {
			cfg.URL = server.URL
			cfg.EgressAllowlist = []string{"127.0.0.1"}
		})
		d := testDeps(t, openConfig(""), entry)
		w := do(t, Register(d), http.MethodGet, "/api/resources/"+entry.ID+"/mcp/tools", "", nil)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "resource_unreachable") {
			t.Fatalf("status = %d (%s)", w.Code, w.Body.String())
		}
	})

	t.Run("restricted without a grant", func(t *testing.T) {
		entry := &registry.Entry{Kind: registry.KindMCP, Name: "payroll", Visibility: registry.VisibilityRestricted}
		d, _ := accessDeps(t, newMemAuthz(), entry)
		// The identity middleware resolves a request to the dev principal when no
		// auth service is wired in, so this calls the handler directly with the
		// principal a real session would have produced.
		req := withPrincipal(httptest.NewRequest(http.MethodGet, "/", nil), reader("u-1"))
		req.SetPathValue("id", entry.ID)
		w := httptest.NewRecorder()
		d.handleResourceMCPTools(w, req)
		if w.Code != http.StatusNotFound {
			t.Fatalf("status = %d (%s), want the record hidden", w.Code, w.Body.String())
		}
	})
}

func mcpToolsEntry(url string) *registry.Entry {
	return &registry.Entry{
		Kind: registry.KindMCP,
		Name: "agentmem-knowledge",
		KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
			Transport:       string(registry.TransportStreamableHTTP),
			URL:             url,
			EgressAllowlist: []string{"127.0.0.1"},
		}},
	}
}

// A tools/list reply that crosses the MCP frame budget must fail the same way
// whichever media type the server chose: a JSON body over 2 MiB used to come
// back as HTTP 200 with "tools": null because the read was silently truncated
// (evaluation v14-N1).
func TestMCPToolsEndpointFailsClosedWhenTheReplyExceedsTheFrameBudget(t *testing.T) {
	t.Run("json body", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"` + strings.Repeat("x", 2<<20) + `"}]}}`))
		}))
		defer server.Close()
		entry := mcpToolsEntry(server.URL)
		d := testDeps(t, openConfig(""), entry)
		w := do(t, Register(d), http.MethodGet, "/api/resources/"+entry.ID+"/mcp/tools", "", nil)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "resource_unreachable") {
			t.Fatalf("status = %d (%s), want 500 resource_unreachable", w.Code, w.Body.String())
		}
	})

	t.Run("event stream", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			// Notifications before the answer are skipped; together they cross
			// the 2 MiB budget before a response frame is ever reached.
			notification := `{"jsonrpc":"2.0","method":"notifications/progress","params":{"pad":"` + strings.Repeat("y", 30<<10) + `"}}`
			for i := 0; i < 75; i++ {
				fmt.Fprintf(w, "data: %s\n\n", notification)
			}
			_, _ = w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"tools\":[]}}\n\n"))
		}))
		defer server.Close()
		entry := mcpToolsEntry(server.URL)
		d := testDeps(t, openConfig(""), entry)
		w := do(t, Register(d), http.MethodGet, "/api/resources/"+entry.ID+"/mcp/tools", "", nil)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "resource_unreachable") {
			t.Fatalf("status = %d (%s), want 500 resource_unreachable", w.Code, w.Body.String())
		}
	})
}

// A single large data: line (100 KiB) is within the MCP frame budget and must
// not fail: the event-stream arm's line cap is aligned with the shared budget
// (evaluation v14-N1).
func TestMCPToolsEndpointAcceptsALargeSSELine(t *testing.T) {
	desc := strings.Repeat("d", 100<<10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"tools\":[{\"name\":\"big_tool\",\"description\":\"%s\"}]}}\n\n", desc)
	}))
	defer server.Close()

	entry := mcpToolsEntry(server.URL)
	d := testDeps(t, openConfig(""), entry)
	w := do(t, Register(d), http.MethodGet, "/api/resources/"+entry.ID+"/mcp/tools", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", w.Code, w.Body.String())
	}
	var body struct {
		Tools []map[string]any `json:"tools"`
	}
	decodeJSON(t, w, &body)
	if len(body.Tools) != 1 || body.Tools[0]["name"] != "big_tool" {
		t.Fatalf("tools = %v", body.Tools)
	}
}

// mcpCallCapture records what the server actually received, so a case can
// assert the selection that reached the wire instead of only the reply shape.
type mcpCallCapture struct {
	tool string
	args map[string]any
}

func newMCPCallServer(t *testing.T, captured *mcpCallCapture) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		captured.tool, captured.args = frame.Params.Name, frame.Params.Arguments
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"ok"}]}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestMCPToolsEndpointCoversTheDefensiveArms pins the two branches behind the
// connector lookup. Neither can happen for a well-formed MCP record, so they
// are belt-and-braces, and the seam exists so they cannot rot unread: until now
// no case had ever executed either arm (evaluation v11 §7-N6).
func TestMCPToolsEndpointCoversTheDefensiveArms(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindMCP, Name: "agentmem-knowledge"}
	d := testDeps(t, openConfig(""), entry)

	old := resourceConnector
	t.Cleanup(func() { resourceConnector = old })

	t.Run("connector cannot be built", func(t *testing.T) {
		resourceConnector = func(*registry.Entry, adapter.Options) (adapter.Connector, error) {
			return nil, &httputil.Error{Code: adapter.CodeUnknownKind}
		}
		w := do(t, Register(d), http.MethodGet, "/api/resources/"+entry.ID+"/mcp/tools", "", nil)
		if !strings.Contains(w.Body.String(), string(adapter.CodeUnknownKind)) {
			t.Fatalf("the build failure must be reported, got %d (%s)", w.Code, w.Body.String())
		}
	})

	t.Run("connector does not list tools", func(t *testing.T) {
		resourceConnector = func(*registry.Entry, adapter.Options) (adapter.Connector, error) {
			return notAToolLister{}, nil
		}
		w := do(t, Register(d), http.MethodGet, "/api/resources/"+entry.ID+"/mcp/tools", "", nil)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), string(registry.CodeInvalidKind)) {
			t.Fatalf("status = %d (%s), want invalid_kind", w.Code, w.Body.String())
		}
	})
}

// notAToolLister is any connector: the only thing this case needs is one that
// does not implement the optional ToolLister half.
type notAToolLister struct{}

func (notAToolLister) Kind() registry.Kind { return registry.KindMCP }

func (notAToolLister) Invoke(context.Context, adapter.InvokeRequest) (adapter.InvokeResult, error) {
	return adapter.InvokeResult{}, nil
}

func (notAToolLister) Health(context.Context, *registry.Entry) (registry.Health, error) {
	return registry.HealthUnknown, nil
}

// TestMCPCallMetadataReachesTheConnector drives the whole handler path — the
// request metadata, the context the handler builds, the hub's invoker and the
// connector — because the tool name is the one piece the caller supplies and a
// break anywhere in that chain silently calls the wrong tool.
func TestMCPCallMetadataReachesTheConnector(t *testing.T) {
	for _, tc := range []struct {
		name     string
		metadata string
		tool     string
		args     map[string]any
	}{
		{
			name:     "explicit tool and arguments",
			metadata: `"mcpTool":"put_knowledge","mcpArgs":{"concept_id":"e2e/one"}`,
			tool:     "put_knowledge",
			args:     map[string]any{"concept_id": "e2e/one"},
		},
		{
			name:     "a malformed tool keeps the legacy first tool",
			metadata: `"mcpTool":42,"mcpArgs":{"concept_id":"e2e/one"}`,
			tool:     "graph_stats",
			args:     map[string]any{"query": "store this"},
		},
		{
			name:     "malformed arguments keep the named tool",
			metadata: `"mcpTool":"put_knowledge","mcpArgs":"nope"`,
			tool:     "put_knowledge",
			args:     map[string]any{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var captured mcpCallCapture
			server := newMCPCallServer(t, &captured)
			entry := &registry.Entry{
				Kind: registry.KindMCP,
				Name: "agentmem-knowledge",
				KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
					Transport:       string(registry.TransportStreamableHTTP),
					URL:             server.URL,
					ToolAllowlist:   []string{"graph_stats", "put_knowledge"},
					EgressAllowlist: []string{"127.0.0.1"},
				}},
			}
			d := testDeps(t, openConfig(""), entry)
			// A connector without a sandbox answers the deterministic mock, which
			// never speaks HTTP. The transport is what this test is about, so the
			// hub is rebuilt with a real (mock-backed) control plane: the MCP
			// connector only needs it to be non-nil for the HTTP path.
			d.Hub = hub.New(d.Cfg, d.Reg, adapter.Options{
				CLITimeout:     time.Second,
				CLIAllowlist:   []string{"echo"},
				MaxOutputBytes: 1024,
				Sandbox:        sandboxServiceWithStore(t, sandbox.NewMemoryStore(), nil),
			}, &hub.MockNotifier{}, hub.Persistence{})
			params := `{"message":{"role":"user","parts":[{"type":"text","text":"store this"}]},"metadata":{"resourceId":"` + entry.ID + `",` + tc.metadata + `}}`
			resp := rpcCall(t, Register(d), a2a.MethodMessageSend, params)
			if resp.Error != nil {
				t.Fatalf("message/send: %+v", resp.Error)
			}
			if captured.tool != tc.tool {
				t.Fatalf("called tool = %q, want %q", captured.tool, tc.tool)
			}
			if !reflect.DeepEqual(captured.args, tc.args) {
				t.Fatalf("arguments = %v, want %v", captured.args, tc.args)
			}
		})
	}
}
