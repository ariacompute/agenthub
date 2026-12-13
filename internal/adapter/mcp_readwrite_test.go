package adapter

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agenthub/internal/a2a"
	"agenthub/internal/httputil"
	"agenthub/internal/registry"
	"agenthub/internal/sandbox"
)

func TestMCPPostHeadersSendBearerAndBothMediaTypes(t *testing.T) {
	t.Setenv("AGENTHUB_TEST_MCP_TOKEN", "secret-token")
	var gotAccept, gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAccept = r.Header.Get("Accept")
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	defer server.Close()

	entry := &registry.Entry{KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
		AuthScheme:    "bearer",
		CredentialEnv: "AGENTHUB_TEST_MCP_TOKEN",
	}}}
	if _, err := mcpPostHeaders(context.Background(), server.Client(), server.URL, "{}", mcpHeaders(entry)); err != nil {
		t.Fatalf("mcpPostHeaders: %v", err)
	}
	// The Streamable HTTP specification requires both media types to be
	// advertised and understood: a server is free to answer with either.
	if gotAccept != mcpMediaTypes {
		t.Fatalf("Accept must advertise JSON and the event stream, got %q", gotAccept)
	}
	if gotAuth != "Bearer secret-token" {
		t.Fatalf("Authorization missing, got %q", gotAuth)
	}
}

// TestMCPEventStreamTooLargeIsATransportFailure pins the reader's bound: an
// endpoint that keeps talking without ever sending a frame is a resource limit,
// not a tool list, and must surface as a transport failure.
func TestMCPEventStreamTooLargeIsATransportFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		line := ": " + strings.Repeat("x", 512) + "\n"
		for i := 0; i < 4096; i++ {
			_, _ = io.WriteString(w, line)
		}
	}))
	defer server.Close()
	entry := &registry.Entry{Kind: registry.KindMCP, KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
		Transport:       string(registry.TransportStreamableHTTP),
		URL:             server.URL,
		EgressAllowlist: []string{"127.0.0.1"},
	}}}
	if _, err := (&mcpConnector{}).ListTools(context.Background(), entry); httputil.AsError(err).Code != CodeResourceUnreachable {
		t.Fatalf("code = %q, want %q", httputil.AsError(err).Code, CodeResourceUnreachable)
	}
}

// TestMCPResponseFrameReadsOnlyARealAnswer pins what may be taken as the reply
// to our request: a JSON-RPC response and nothing else. A notification, a
// sentinel, a non-object, a truncated object and an object carrying neither a
// result nor an error all have to be skipped, or the connector parses garbage
// and reports a healthy server as an unusable one.
func TestMCPResponseFrameReadsOnlyARealAnswer(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
		ok   bool
	}{
		{"result", `{"jsonrpc":"2.0","id":2,"result":{"tools":[]}}`, true},
		{"error", `{"jsonrpc":"2.0","id":3,"error":{"code":-32602,"message":"bad"}}`, true},
		{"notification", `{"jsonrpc":"2.0","method":"notifications/message","params":{}}`, false},
		{"sentinel", `[DONE]`, false},
		{"not an object", `"a string"`, false},
		{"truncated", `{"jsonrpc":"2.0","id":`, false},
		{"no outcome", `{"jsonrpc":"2.0","id":9}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame, ok := mcpResponseFrame(tc.data)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if ok && string(frame) != tc.data {
				t.Fatalf("frame = %q, want the payload verbatim", frame)
			}
		})
	}
}

// TestMCPReadsAnEventStreamAnswer covers the half of the transport the old
// JSON-only client could not speak: a compliant server answers `tools/list` and
// `tools/call` as `data:` frames, and the connector must read the frame out
// instead of reporting the resource as unreachable.
func TestMCPReadsAnEventStreamAnswer(t *testing.T) {
	entry := &registry.Entry{
		Kind: registry.KindMCP,
		KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
			Transport:       string(registry.TransportStreamableHTTP),
			ToolAllowlist:   []string{"graph_stats"},
			EgressAllowlist: []string{"127.0.0.1"},
		}},
	}
	var gotAccept string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAccept = r.Header.Get("Accept")
		var frame struct {
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&frame)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		// A comment heartbeat, a notification the stream may legitimately carry
		// before the answer, then the answer as an event, exactly as a Streamable
		// HTTP server writes them. The notification must be skipped, not read as
		// the reply.
		_, _ = io.WriteString(w, ": keep-alive\n\n")
		_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\",\"params\":{}}\n\n")
		if frame.Method == "tools/list" {
			_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"tools\":[{\"name\":\"graph_stats\"}]}}\n\n")
			return
		}
		_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":3,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"ok\"}]}}\n\n")
	}))
	defer server.Close()
	entry.KindConfig.MCP.URL = server.URL

	tools, err := (&mcpConnector{}).ListTools(context.Background(), entry)
	if err != nil {
		t.Fatalf("ListTools over an event stream: %v", err)
	}
	if len(tools) != 1 || tools[0]["name"] != "graph_stats" {
		t.Fatalf("unexpected tools: %v", tools)
	}
	if gotAccept != mcpMediaTypes {
		t.Fatalf("the listing must advertise both media types, got %q", gotAccept)
	}

	res, err := (&mcpConnector{}).invokeHTTP(context.Background(), InvokeRequest{
		Entry: *entry, Prompt: "stats", Tool: "graph_stats",
	}, entry.KindConfig.MCP, string(registry.TransportStreamableHTTP), server.URL)
	if err != nil {
		t.Fatalf("invokeHTTP over an event stream: %v", err)
	}
	if !strings.Contains(res.Text, "tool=graph_stats") {
		t.Fatalf("result = %q, want the tool that ran", res.Text)
	}
}

// TestMCPStopsAtTheFirstFrameOfAnOpenStream pins the reason a whole-body read
// is wrong here: the specification lets a server hold the stream open for
// notifications after it has answered, so the connector must take the frame and
// let go instead of waiting for an EOF that never comes.
func TestMCPStopsAtTheFirstFrameOfAnOpenStream(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"tools\":[{\"name\":\"graph_stats\"}]}}\n\n")
		w.(http.Flusher).Flush()
		// A compliant server may keep talking; this one says nothing until the
		// test ends, which is indistinguishable from silence on the wire.
		<-release
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })

	entry := &registry.Entry{Kind: registry.KindMCP, KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
		Transport:       string(registry.TransportStreamableHTTP),
		URL:             server.URL,
		EgressAllowlist: []string{"127.0.0.1"},
	}}}
	done := make(chan struct{})
	var tools []map[string]any
	var err error
	go func() {
		defer close(done)
		tools, err = (&mcpConnector{}).ListTools(context.Background(), entry)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the listing waited for the stream to close instead of taking the first frame")
	}
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(tools) != 1 || tools[0]["name"] != "graph_stats" {
		t.Fatalf("unexpected tools: %v", tools)
	}
}

// TestMCPEventStreamWithoutAFrameIsATransportFailure keeps "answered with
// something that is not a JSON-RPC frame" from becoming an empty tool list: the
// listing must still say the server could not be read.
func TestMCPEventStreamWithoutAFrameIsATransportFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, ": keep-alive\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	entry := &registry.Entry{Kind: registry.KindMCP, KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
		Transport:       string(registry.TransportStreamableHTTP),
		URL:             server.URL,
		EgressAllowlist: []string{"127.0.0.1"},
	}}}
	if _, err := (&mcpConnector{}).ListTools(context.Background(), entry); httputil.AsError(err).Code != CodeResourceUnreachable {
		t.Fatalf("code = %q, want %q", httputil.AsError(err).Code, CodeResourceUnreachable)
	}
}

func TestMCPInvokeUsesExplicitToolAndArguments(t *testing.T) {
	entry := &registry.Entry{
		ID:       "agentmem",
		Name:     "agentmem-knowledge",
		Kind:     registry.KindMCP,
		Endpoint: "",
		KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
			Transport:       string(registry.TransportStreamableHTTP),
			URL:             "",
			ToolAllowlist:   []string{"graph_stats", "put_knowledge"},
			EgressAllowlist: []string{"127.0.0.1"},
		}},
	}
	var calledTool string
	var calledArgs map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var frame map[string]any
		dec := json.NewDecoder(r.Body)
		if err := dec.Decode(&frame); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		method, _ := frame["method"].(string)
		if method == "tools/list" {
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[
				{"name":"graph_stats","description":"stats","inputSchema":{"type":"object"}},
				{"name":"put_knowledge","description":"write","inputSchema":{"type":"object"}}
			]}}`))
			return
		}
		params, _ := frame["params"].(map[string]any)
		calledTool, _ = params["name"].(string)
		calledArgs, _ = params["arguments"].(map[string]any)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"ok"}]}}`))
	}))
	defer server.Close()
	entry.KindConfig.MCP.URL = server.URL

	req := InvokeRequest{
		Entry:    *entry,
		Prompt:   "store this",
		Tool:     "put_knowledge",
		ToolArgs: map[string]any{"concept_id": "e2e/one"},
	}
	cfg := entry.KindConfig.MCP
	res, err := (&mcpConnector{}).invokeHTTP(context.Background(), req, cfg, string(registry.TransportStreamableHTTP), server.URL)
	if err != nil {
		t.Fatalf("invokeHTTP: %v", err)
	}
	if calledTool != "put_knowledge" {
		t.Fatalf("expected the explicit tool, got %q", calledTool)
	}
	if calledArgs["concept_id"] != "e2e/one" {
		t.Fatalf("expected the caller's arguments, got %v", calledArgs)
	}
	found := false
	for _, part := range res.Parts {
		if part.Type == a2a.PartTypeData {
			if call, ok := part.Data["call"].(map[string]any); ok && call["tool"] == "put_knowledge" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("the result must carry the tool actually called: %+v", res.Parts)
	}
}

func TestMCPInvokeRefusesToolOutsideAllowlist(t *testing.T) {
	entry := &registry.Entry{KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
		ToolAllowlist: []string{"graph_stats"},
	}}}
	_, err := (&mcpConnector{}).invokeHTTP(context.Background(), InvokeRequest{
		Entry: *entry,
		Tool:  "rebuild_graph_index",
	}, entry.KindConfig.MCP, string(registry.TransportStreamableHTTP), "http://127.0.0.1:1/mcp")
	if err == nil || !strings.Contains(err.Error(), string(sandbox.CodePolicyDenied)) {
		t.Fatalf("an unlisted tool must be denied, got %v", err)
	}
}

func TestMCPListToolsUsesSameTransport(t *testing.T) {
	t.Setenv("AGENTHUB_TEST_MCP_TOKEN", "secret-token")
	entry := &registry.Entry{
		Kind: registry.KindMCP,
		KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
			Transport:       string(registry.TransportStreamableHTTP),
			AuthScheme:      "bearer",
			CredentialEnv:   "AGENTHUB_TEST_MCP_TOKEN",
			EgressAllowlist: []string{"127.0.0.1"},
		}},
	}
	var gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"graph_stats"}]}}`))
	}))
	defer server.Close()
	entry.KindConfig.MCP.URL = server.URL

	tools, err := (&mcpConnector{}).ListTools(context.Background(), entry)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(tools) != 1 || tools[0]["name"] != "graph_stats" {
		t.Fatalf("unexpected tools: %v", tools)
	}
	if gotAuth != "Bearer secret-token" {
		t.Fatalf("ListTools must use the configured credential, got %q", gotAuth)
	}
}

func mcpAuthEntry(scheme, env string) *registry.Entry {
	return &registry.Entry{KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
		AuthScheme:    scheme,
		CredentialEnv: env,
	}}}
}

// TestMCPHeadersOnlySendCompleteBearerCredentials pins every way a credential
// can be incomplete: no MCP record at all, a scheme that is not bearer, a
// missing variable name, and a name the process has never set or set blank.
// Only the fully resolved pair may become a header — anything else sends
// nothing rather than an empty bearer, which some servers treat as a value.
func TestMCPHeadersOnlySendCompleteBearerCredentials(t *testing.T) {
	t.Setenv("AGENTHUB_TEST_MCP_TOKEN", "secret-token")
	t.Setenv("AGENTHUB_TEST_MCP_BLANK", "   ")

	for _, tc := range []struct {
		name  string
		entry *registry.Entry
		want  string
	}{
		{"no entry", nil, ""},
		{"no kind config", &registry.Entry{}, ""},
		{"no mcp config", &registry.Entry{KindConfig: &registry.KindConfig{}}, ""},
		{"another scheme", mcpAuthEntry("apikey", "AGENTHUB_TEST_MCP_TOKEN"), ""},
		{"no variable name", mcpAuthEntry("bearer", ""), ""},
		{"variable unset", mcpAuthEntry("bearer", "AGENTHUB_TEST_MCP_UNSET"), ""},
		{"variable blank", mcpAuthEntry("bearer", "AGENTHUB_TEST_MCP_BLANK"), ""},
		{"bearer token", mcpAuthEntry("Bearer", "AGENTHUB_TEST_MCP_TOKEN"), "Bearer secret-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := mcpHeaders(tc.entry)
			if tc.want == "" {
				if len(headers) != 0 {
					t.Fatalf("headers = %v, want none", headers)
				}
				return
			}
			if headers["Authorization"] != tc.want {
				t.Fatalf("Authorization = %q, want %q", headers["Authorization"], tc.want)
			}
		})
	}
}

// TestMCPListToolsRejectsRecordsItCannotEnumerate pins the refusals that are
// the caller's fault and must happen before any network call: no record, the
// wrong kind, a transport that is not Streamable HTTP, and no endpoint to
// resolve. A name that cannot be listed is reported, never mocked.
func TestMCPListToolsRejectsRecordsItCannotEnumerate(t *testing.T) {
	for _, tc := range []struct {
		name  string
		entry *registry.Entry
		code  httputil.Code
	}{
		{"no entry", nil, registry.CodeInvalidKind},
		{"not an mcp record", &registry.Entry{Kind: registry.KindSkill}, registry.CodeInvalidKind},
		{"stdio transport", &registry.Entry{Kind: registry.KindMCP, KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
			Transport: string(registry.TransportStdio),
		}}}, registry.CodeInvalidTransport},
		{"legacy sse transport", &registry.Entry{Kind: registry.KindMCP, KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
			Transport: string(registry.TransportSSELegacy),
		}}}, registry.CodeInvalidTransport},
		{"no endpoint", &registry.Entry{Kind: registry.KindMCP, KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
			Transport: string(registry.TransportStreamableHTTP),
		}}}, registry.CodeInvalidEntry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := (&mcpConnector{}).ListTools(context.Background(), tc.entry)
			if got := httputil.AsError(err).Code; got != tc.code {
				t.Fatalf("code = %q, want %q", got, tc.code)
			}
		})
	}
}

// TestMCPListToolsReportsATransportFailure keeps a failing server a transport
// error, not an empty tool list: an agent runtime must not conclude that a
// server it could not reach advertises no tools.
func TestMCPListToolsReportsATransportFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer server.Close()
	entry := &registry.Entry{Kind: registry.KindMCP, KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
		Transport:       string(registry.TransportStreamableHTTP),
		URL:             server.URL,
		EgressAllowlist: []string{"127.0.0.1"},
	}}}
	if _, err := (&mcpConnector{}).ListTools(context.Background(), entry); httputil.AsError(err).Code != CodeResourceUnreachable {
		t.Fatalf("code = %q, want %q", httputil.AsError(err).Code, CodeResourceUnreachable)
	}
}

// TestMCPStdioExplicitToolStaysInsideTheAllowlist covers both halves of the
// explicit stdio selection: an allowlisted name is called as asked, and one
// outside the allowlist is refused instead of silently falling back to the
// first permitted tool.
func TestMCPStdioExplicitToolStaysInsideTheAllowlist(t *testing.T) {
	entry := stdioEntry()
	conn := stdioConnector(t, 0)

	res, err := conn.Invoke(context.Background(), InvokeRequest{
		ResourceID: entry.ID, Entry: entry, Prompt: "hi", Tool: "lookup",
	})
	if err != nil {
		t.Fatalf("an allowlisted tool must run: %v", err)
	}
	if !strings.Contains(res.Text, "tool=lookup") {
		t.Fatalf("result = %q, want the explicit tool", res.Text)
	}

	_, err = conn.Invoke(context.Background(), InvokeRequest{
		ResourceID: entry.ID, Entry: entry, Prompt: "hi", Tool: "rebuild_graph_index",
	})
	if err == nil || !strings.Contains(err.Error(), string(sandbox.CodePolicyDenied)) {
		t.Fatalf("an unlisted tool must be denied, got %v", err)
	}
}

func TestToolAllowedRequiresANameAndAnExactEntry(t *testing.T) {
	for _, tc := range []struct {
		name    string
		allow   []string
		tool    string
		allowed bool
	}{
		{"blank tool", []string{"lookup"}, "   ", false},
		{"empty allowlist", nil, "lookup", false},
		{"trimmed match", []string{" lookup "}, "lookup", true},
		{"different tool", []string{"lookup"}, "call_action", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := toolAllowed(tc.allow, tc.tool); got != tc.allowed {
				t.Fatalf("toolAllowed(%q) = %v", tc.tool, got)
			}
		})
	}
}

func TestCallArgumentsKeepTheLegacyShapeUntilAToolIsNamed(t *testing.T) {
	legacy := callArguments(InvokeRequest{Prompt: "hello"})
	if legacy["query"] != "hello" {
		t.Fatalf("legacy arguments = %v, want the prompt as query", legacy)
	}

	// A named tool with no arguments still sends a valid JSON-RPC argument
	// set: an empty object, never the prompt under a key the tool does not read.
	if args := callArguments(InvokeRequest{Tool: "lookup"}); len(args) != 0 {
		t.Fatalf("explicit arguments = %v, want an empty object", args)
	}

	explicit := callArguments(InvokeRequest{Tool: "put_knowledge", ToolArgs: map[string]any{"concept_id": "e2e/one"}})
	if explicit["concept_id"] != "e2e/one" {
		t.Fatalf("explicit arguments = %v, want the caller's map verbatim", explicit)
	}
}

// TestMCPHealthProbeCarriesTheConfiguredCredential keeps the probe on the same
// credential path as a real call: an operator who saw "healthy" must not have
// measured an unauthenticated server while the calls themselves are refused.
func TestMCPHealthProbeCarriesTheConfiguredCredential(t *testing.T) {
	t.Setenv("AGENTHUB_TEST_MCP_TOKEN", "secret-token")
	var gotAuth, gotAccept string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotAccept = r.Header.Get("Accept")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":"agenthub-probe","result":{}}`))
	}))
	defer server.Close()

	entry := &registry.Entry{Kind: registry.KindMCP, KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
		Transport:       string(registry.TransportStreamableHTTP),
		URL:             server.URL,
		AuthScheme:      "bearer",
		CredentialEnv:   "AGENTHUB_TEST_MCP_TOKEN",
		EgressAllowlist: []string{"127.0.0.1"},
	}}}
	health, err := (&mcpConnector{}).Health(context.Background(), entry)
	if err != nil || health != registry.HealthHealthy {
		t.Fatalf("health = %v, %v; want healthy", health, err)
	}
	if gotAuth != "Bearer secret-token" {
		t.Fatalf("probe must send the configured credential, got %q", gotAuth)
	}
	if gotAccept != mcpMediaTypes {
		t.Fatalf("probe must advertise the same media types as a call, got %q", gotAccept)
	}
}

// TestMCPListToolsDefaultsToStreamableHTTP covers the record that names no
// transport: the platform default must be applied here too, or a resource that
// lists fine at runtime would be rejected only on the tool-listing endpoint.
func TestMCPListToolsDefaultsToStreamableHTTP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, 512)
		n, _ := r.Body.Read(body)
		if !strings.Contains(string(body[:n]), "tools/list") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"graph_stats"}]}}`))
	}))
	defer server.Close()

	entry := &registry.Entry{Kind: registry.KindMCP, KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
		URL:             server.URL,
		EgressAllowlist: []string{"127.0.0.1"},
	}}}
	tools, err := (&mcpConnector{}).ListTools(context.Background(), entry)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(tools) != 1 || tools[0]["name"] != "graph_stats" {
		t.Fatalf("unexpected tools: %v", tools)
	}
}
