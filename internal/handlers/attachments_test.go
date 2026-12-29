package handlers

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"agenthub/internal/a2a"
	"agenthub/internal/files"
	"agenthub/internal/registry"
)

type modelCapture struct {
	mu       sync.Mutex
	messages []json.RawMessage
}

func (c *modelCapture) set(messages []json.RawMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.messages = messages
}

func (c *modelCapture) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.messages)
}

func (c *modelCapture) content(t *testing.T) []map[string]any {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.messages) == 0 {
		t.Fatal("model was not called")
	}
	var message struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(c.messages[0], &message); err != nil {
		t.Fatalf("decode message: %v", err)
	}
	var items []map[string]any
	if err := json.Unmarshal(message.Content, &items); err != nil {
		t.Fatalf("content is not a content part array: %s (%v)", message.Content, err)
	}
	return items
}

func modelEntryFor(endpoint string) *registry.Entry {
	return &registry.Entry{
		Kind: registry.KindModel,
		Name: "summary-model",
		KindConfig: &registry.KindConfig{Model: &registry.ModelConfig{
			ProviderMode: registry.ProviderModeOpenAICompatible,
			Endpoint:     endpoint,
			ModelID:      "summary-model",
			TimeoutMS:    5000,
		}},
	}
}

func attachModelStub(t *testing.T, capture *modelCapture) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []json.RawMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		capture.set(body.Messages)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"captured"}}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func modelTestDeps(t *testing.T, entry *registry.Entry) (Deps, *memFileStore) {
	t.Helper()
	d := testDeps(t, openConfig(""), entry)
	store := newMemFileStore()
	backend, err := files.NewLocalBackend(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocalBackend: %v", err)
	}
	svc, err := files.NewService(files.Options{Store: store, Backend: backend, MaxBytes: 1 << 20})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	d.Files = svc
	return d, store
}

func TestA2AInlineFilePartsReachTheModel(t *testing.T) {
	capture := &modelCapture{}
	srv := attachModelStub(t, capture)
	entry := modelEntryFor(srv.URL)
	d := testDeps(t, openConfig(""), entry)
	text := base64.StdEncoding.EncodeToString([]byte("alpha beta gamma"))
	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nfake"))
	params := `{"message":{"role":"user","parts":[` +
		`{"type":"text","text":"summarize"},` +
		`{"type":"file","file":{"name":"notes.txt","mimeType":"text/plain","bytes":"` + text + `"}},` +
		`{"type":"file","file":{"name":"pic.png","mimeType":"image/png","bytes":"` + png + `"}}` +
		`]},"metadata":{"resourceId":"` + entry.ID + `"}}`

	resp := rpcCall(t, Register(d), a2a.MethodMessageSend, params)
	if resp.Error != nil {
		t.Fatalf("message/send: %+v", resp.Error)
	}
	if task := resultTask(t, resp); task.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("state = %q, want completed", task.Status.State)
	}
	items := capture.content(t)
	var sawText, sawCaption, sawImage bool
	for _, item := range items {
		switch item["type"] {
		case "text":
			text, _ := item["text"].(string)
			if strings.Contains(text, "alpha beta gamma") {
				sawText = true
			}
			if strings.Contains(text, "notes.txt") {
				sawCaption = true
			}
		case "image_url":
			url, _ := item["image_url"].(map[string]any)
			if strings.HasPrefix(url["url"].(string), "data:image/png;base64,") {
				sawImage = true
			}
		}
	}
	if !sawText || !sawCaption || !sawImage {
		t.Fatalf("content = %+v, want text, caption and image data url", items)
	}
}

func TestA2AFileUriPartResolvesOwnedSharedFile(t *testing.T) {
	capture := &modelCapture{}
	srv := attachModelStub(t, capture)
	entry := modelEntryFor(srv.URL)
	d, _ := modelTestDeps(t, entry)
	h := Register(d)

	w := postUpload(t, h, "notes.txt", "from shared storage")
	if w.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", w.Code, w.Body.String())
	}
	var meta files.File
	decodeJSON(t, w, &meta)
	params := fmt.Sprintf(
		`{"message":{"role":"user","parts":[{"type":"text","text":"summarize"},{"type":"file","file":{"uri":"/api/files/%s/content"}}]},"metadata":{"resourceId":"%s"}}`,
		meta.ID, entry.ID,
	)
	resp := rpcCall(t, h, a2a.MethodMessageSend, params)
	if resp.Error != nil {
		t.Fatalf("message/send: %+v", resp.Error)
	}
	items := capture.content(t)
	var sawText, sawName bool
	for _, item := range items {
		if item["type"] != "text" {
			continue
		}
		text, _ := item["text"].(string)
		if strings.Contains(text, "from shared storage") {
			sawText = true
		}
		if strings.Contains(text, "notes.txt") {
			sawName = true
		}
	}
	if !sawText || !sawName {
		t.Fatalf("content = %+v, want the shared file content and name", items)
	}
}

func TestA2AFileUriPartRefusesAnotherOwnersFile(t *testing.T) {
	capture := &modelCapture{}
	srv := attachModelStub(t, capture)
	entry := modelEntryFor(srv.URL)
	d, store := modelTestDeps(t, entry)
	h := Register(d)

	w := postUpload(t, h, "secret.txt", "top secret")
	if w.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", w.Code, w.Body.String())
	}
	var meta files.File
	decodeJSON(t, w, &meta)
	store.rows[meta.ID].OwnerID = "someone-else"

	params := fmt.Sprintf(
		`{"message":{"role":"user","parts":[{"type":"text","text":"summarize"},{"type":"file","file":{"uri":"/api/files/%s/content"}}]},"metadata":{"resourceId":"%s"}}`,
		meta.ID, entry.ID,
	)
	resp := rpcCall(t, h, a2a.MethodMessageSend, params)
	if resp.Error == nil {
		t.Fatal("cross-owner attachment must be refused")
	}
	if resp.Error.Code != a2a.CodeInvalidParams || resp.Error.Message != "file_not_found" {
		t.Fatalf("error = %+v, want file_not_found", resp.Error)
	}
	if capture.count() != 0 {
		t.Fatal("the model must not be called when the attachment is refused")
	}
}

func TestA2AFilePartRejectsMalformedBase64(t *testing.T) {
	capture := &modelCapture{}
	srv := attachModelStub(t, capture)
	entry := modelEntryFor(srv.URL)
	d := testDeps(t, openConfig(""), entry)
	params := `{"message":{"role":"user","parts":[{"type":"text","text":"summarize"},{"type":"file","file":{"name":"bad.txt","mimeType":"text/plain","bytes":"%%%"}}]},"metadata":{"resourceId":"` + entry.ID + `"}}`
	resp := rpcCall(t, Register(d), a2a.MethodMessageSend, params)
	if resp.Error == nil || resp.Error.Code != a2a.CodeInvalidParams || resp.Error.Message != "file_unsupported" {
		t.Fatalf("error = %+v, want file_unsupported", resp.Error)
	}
	if capture.count() != 0 {
		t.Fatal("the model must not be called for malformed attachment bytes")
	}
}
