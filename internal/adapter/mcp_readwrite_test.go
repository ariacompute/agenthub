package adapter

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"agenthub/internal/a2a"
	"agenthub/internal/registry"
	"agenthub/internal/sandbox"
)

func TestMCPPostHeadersSendBearerAndJSONAccept(t *testing.T) {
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
	if gotAccept != "application/json" {
		t.Fatalf("Accept must be JSON only (an SSE answer is not parsed), got %q", gotAccept)
	}
	if gotAuth != "Bearer secret-token" {
		t.Fatalf("Authorization missing, got %q", gotAuth)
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
