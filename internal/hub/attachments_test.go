package hub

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

func TestAttachmentsTravelOnTheContext(t *testing.T) {
	ctx := context.Background()
	if got := AttachmentsFrom(ctx); got != nil {
		t.Fatalf("a bare context carries no attachments, got %+v", got)
	}
	if got := AttachmentsFrom(WithAttachments(ctx, nil)); got != nil {
		t.Fatalf("nil must be a no-op, got %+v", got)
	}
	attachments := []Attachment{{Name: "notes.txt", MimeType: "text/plain", Data: []byte("hello")}}
	if got := AttachmentsFrom(WithAttachments(ctx, attachments)); len(got) != 1 || string(got[0].Data) != "hello" {
		t.Fatalf("attachments = %+v", got)
	}
}

// TestTheInvokerHandsAttachmentsToTheConnector drives the whole handler-to-
// connector chain for attachments: the context value must become
// InvokeRequest.Parts and reach the connector's wire call.
func TestTheInvokerHandsAttachmentsToTheConnector(t *testing.T) {
	var gotQuery string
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
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"graph_stats"}]}}`))
			return
		}
		gotQuery, _ = frame.Params.Arguments["query"].(string)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"ok"}]}}`))
	}))
	defer server.Close()

	entry := &registry.Entry{Kind: registry.KindMCP, Name: "agentmem-knowledge", KindConfig: &registry.KindConfig{MCP: &registry.MCPConfig{
		Transport:       string(registry.TransportStreamableHTTP),
		URL:             server.URL,
		ToolAllowlist:   []string{"graph_stats"},
		EgressAllowlist: []string{"127.0.0.1"},
	}}}
	h, _, _ := newTestHub(t, entry)
	h.opts.Sandbox = sandbox.NewService(sandbox.ServiceOptions{})

	ctx := WithAttachments(context.Background(), []Attachment{
		{Name: "notes.txt", MimeType: "text/plain", Data: []byte("attachment body")},
	})
	task, err := h.Send(ctx, sendParams("summarize", map[string]any{"resourceId": entry.ID}))
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if task.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("state = %q, want completed", task.Status.State)
	}
	if !strings.Contains(gotQuery, "notes.txt") || !strings.Contains(gotQuery, "attachment body") {
		t.Fatalf("query = %q, want the attachment rendered into the prompt", gotQuery)
	}
}
