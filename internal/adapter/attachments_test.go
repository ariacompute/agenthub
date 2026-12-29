package adapter

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agenthub/internal/a2a"
	"agenthub/internal/registry"
)

func TestPromptWithAttachmentsRendersTextAndBinary(t *testing.T) {
	if got := promptWithAttachments("hello", nil); got != "hello" {
		t.Fatalf("no attachments must keep the prompt: %q", got)
	}
	textPart := a2a.NewFilePart("notes.txt", "text/plain", []byte("alpha beta"))
	got := promptWithAttachments("summarize", []a2a.Part{textPart})
	if !strings.Contains(got, "summarize") || !strings.Contains(got, "notes.txt") || !strings.Contains(got, "alpha beta") {
		t.Fatalf("text attachment prompt = %q", got)
	}

	binary := []byte{0x00, 0x01, 0x02}
	binaryPart := a2a.NewFilePart("blob.bin", "application/octet-stream", binary)
	got = promptWithAttachments("summarize", []a2a.Part{binaryPart})
	if !strings.Contains(got, "blob.bin") || !strings.Contains(got, base64.StdEncoding.EncodeToString(binary)) {
		t.Fatalf("binary attachment prompt = %q", got)
	}
}

func TestModelContentKeepsStringWithoutAttachments(t *testing.T) {
	if got := modelContent("hello", nil); got != "hello" {
		t.Fatalf("modelContent = %#v, want the plain string", got)
	}
	parts := []a2a.Part{
		a2a.NewFilePart("notes.txt", "text/plain", []byte("alpha beta")),
		a2a.NewFilePart("pic.png", "image/png", []byte{0x89, 0x50, 0x4e, 0x47}),
	}
	content, ok := modelContent("summarize", parts).([]map[string]any)
	if !ok {
		t.Fatalf("modelContent = %#v, want a content part array", modelContent("summarize", parts))
	}
	var sawText, sawImage bool
	for _, item := range content {
		switch item["type"] {
		case "text":
			text, _ := item["text"].(string)
			if strings.Contains(text, "alpha beta") {
				sawText = true
			}
		case "image_url":
			url, _ := item["image_url"].(map[string]any)
			if strings.HasPrefix(url["url"].(string), "data:image/png;base64,") {
				sawImage = true
			}
		}
	}
	if !sawText || !sawImage {
		t.Fatalf("content = %#v, want decoded text and image data url", content)
	}
}

func TestOpenAIProviderSendsAttachmentContentParts(t *testing.T) {
	var content json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 {
			content = body.Messages[0].Content
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()

	p := newOpenAIProvider("test", srv.URL, "m1", "", time.Second, 0)
	parts := []a2a.Part{a2a.NewFilePart("notes.txt", "text/plain", []byte("alpha beta"))}
	out, err := p.GenerateParts(context.Background(), "summarize", parts)
	if err != nil || out != "ok" {
		t.Fatalf("GenerateParts = %q, %v", out, err)
	}
	var items []map[string]any
	if err := json.Unmarshal(content, &items); err != nil {
		t.Fatalf("content is not a content part array: %s (%v)", content, err)
	}
	var found bool
	for _, item := range items {
		if text, _ := item["text"].(string); strings.Contains(text, "alpha beta") {
			found = true
		}
	}
	if !found {
		t.Fatalf("content = %s, want the attachment text", content)
	}
}

func TestAgentForwardsFilePartsToPeer(t *testing.T) {
	srv, bodies := packagePeer(t)
	e := agentEntry(&registry.AgentConfig{CardURL: srv.URL + "/.well-known/agent-card.json"})
	conn, err := For(&e, options())
	if err != nil {
		t.Fatal(err)
	}
	call := InvokeRequest{
		ResourceID: e.ID,
		Entry:      e,
		Prompt:     "read the attachment",
		Parts:      []a2a.Part{a2a.NewFilePart("notes.txt", "text/plain", []byte("hello"))},
	}
	if _, err := conn.Invoke(context.Background(), call); err != nil {
		t.Fatalf("message/send: %v", err)
	}
	streaming := call
	streaming.Stream = func(a2a.Artifact) error { return nil }
	if _, err := conn.Invoke(context.Background(), streaming); err != nil {
		t.Fatalf("message/stream: %v", err)
	}
	seen := bodies()
	if len(seen) != 2 {
		t.Fatalf("bodies = %+v", seen)
	}
	for i, body := range seen {
		parts, _ := messageOf(t, body)["parts"].([]any)
		if len(parts) != 2 {
			t.Fatalf("body %d parts = %+v", i, parts)
		}
		filePart, _ := parts[1].(map[string]any)
		if filePart["type"] != a2a.PartTypeFile {
			t.Fatalf("body %d file part = %+v", i, filePart)
		}
		file, _ := filePart["file"].(map[string]any)
		if file["name"] != "notes.txt" || file["mimeType"] != "text/plain" ||
			file["bytes"] != base64.StdEncoding.EncodeToString([]byte("hello")) {
			t.Fatalf("body %d file = %+v", i, file)
		}
	}
}

func TestCustomConnectorReceivesAttachmentContent(t *testing.T) {
	var input string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		input, _ = body["input"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	e := customEntry(srv.URL, `{"type":"object","x-agenthub-dispatch":{"method":"POST","path":"run"}}`)
	conn := &customConnector{client: srv.Client()}
	_, err := conn.Invoke(context.Background(), InvokeRequest{
		ResourceID: e.ID,
		Entry:      e,
		Prompt:     "summarize",
		Parts:      []a2a.Part{a2a.NewFilePart("notes.txt", "text/plain", []byte("alpha beta"))},
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if !strings.Contains(input, "notes.txt") || !strings.Contains(input, "alpha beta") {
		t.Fatalf("input = %q, want the attachment rendered into the prompt", input)
	}
}
