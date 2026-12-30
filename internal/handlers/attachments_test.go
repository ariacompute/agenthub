package handlers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"agenthub/internal/a2a"
	"agenthub/internal/files"
	"agenthub/internal/hub"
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
			Stream   bool              `json:"stream"`
			Messages []json.RawMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		capture.set(body.Messages)
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"streamed\"}}]}\n\ndata: [DONE]\n\n"))
			return
		}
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

func fileURI(id string) string { return "/api/files/" + id + "/content" }

func TestAttachmentContextWithoutFilePartsLeavesTheContextAlone(t *testing.T) {
	d := testDeps(t, openConfig(""))
	r := httptest.NewRequest(http.MethodPost, "/a2a", nil)
	ctx := context.Background()
	got, err := d.attachmentContext(ctx, r, []a2a.Part{a2a.NewTextPart("hello")})
	if err != nil {
		t.Fatalf("attachmentContext: %v", err)
	}
	if got != ctx {
		t.Fatal("a message without file parts must keep the same context")
	}
	if len(hub.AttachmentsFrom(got)) != 0 {
		t.Fatalf("attachments = %+v, want none", hub.AttachmentsFrom(got))
	}
}

func TestA2AInlineFilePartDefaultsNameAndSniffedMIME(t *testing.T) {
	capture := &modelCapture{}
	srv := attachModelStub(t, capture)
	entry := modelEntryFor(srv.URL)
	d := testDeps(t, openConfig(""), entry)
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	params := `{"message":{"role":"user","parts":[{"type":"text","text":"describe"},{"type":"file","file":{"bytes":"` +
		base64.StdEncoding.EncodeToString(png) + `"}}]},"metadata":{"resourceId":"` + entry.ID + `"}}`

	resp := rpcCall(t, Register(d), a2a.MethodMessageSend, params)
	if resp.Error != nil {
		t.Fatalf("message/send: %+v", resp.Error)
	}
	var caption string
	var sawImage bool
	for _, item := range capture.content(t) {
		switch item["type"] {
		case "text":
			if text, _ := item["text"].(string); strings.HasPrefix(text, "[Attachment:") {
				caption = text
			}
		case "image_url":
			url, _ := item["image_url"].(map[string]any)
			if strings.HasPrefix(url["url"].(string), "data:image/png;base64,") {
				sawImage = true
			}
		}
	}
	if !strings.HasPrefix(caption, "[Attachment: attachment.bin (image/png, ") {
		t.Fatalf("caption = %q, want default name and sniffed mime", caption)
	}
	if !sawImage {
		t.Fatal("sniffed png must travel as a data url")
	}
}

func TestA2AInlineFilePartAcceptsUnpaddedBase64(t *testing.T) {
	capture := &modelCapture{}
	srv := attachModelStub(t, capture)
	entry := modelEntryFor(srv.URL)
	d := testDeps(t, openConfig(""), entry)
	encoded := base64.RawStdEncoding.EncodeToString([]byte("alpha betaa"))
	if strings.Contains(encoded, "=") {
		t.Fatalf("test fixture must be unpadded: %q", encoded)
	}
	params := `{"message":{"role":"user","parts":[{"type":"text","text":"read"},{"type":"file","file":{"name":"raw.txt","mimeType":"text/plain","bytes":"` +
		encoded + `"}}]},"metadata":{"resourceId":"` + entry.ID + `"}}`
	resp := rpcCall(t, Register(d), a2a.MethodMessageSend, params)
	if resp.Error != nil {
		t.Fatalf("message/send: %+v", resp.Error)
	}
	var found bool
	for _, item := range capture.content(t) {
		if text, _ := item["text"].(string); strings.Contains(text, "alpha betaa") {
			found = true
		}
	}
	if !found {
		t.Fatal("unpadded base64 attachment content did not reach the model")
	}
}

func TestA2AFilePartRejectsEmptyOrMalformedFiles(t *testing.T) {
	cases := map[string]string{
		"missing file object": `{"type":"file"}`,
		"empty file object":   `{"type":"file","file":{}}`,
		"blank bytes":         `{"type":"file","file":{"bytes":"   "}}`,
		"malformed base64":    `{"type":"file","file":{"bytes":"===="}}`,
	}
	for name, part := range cases {
		t.Run(name, func(t *testing.T) {
			capture := &modelCapture{}
			srv := attachModelStub(t, capture)
			entry := modelEntryFor(srv.URL)
			d := testDeps(t, openConfig(""), entry)
			params := `{"message":{"role":"user","parts":[{"type":"text","text":"read"},` + part + `]},"metadata":{"resourceId":"` + entry.ID + `"}}`
			resp := rpcCall(t, Register(d), a2a.MethodMessageSend, params)
			if resp.Error == nil || resp.Error.Code != a2a.CodeInvalidParams || resp.Error.Message != "file_unsupported" {
				t.Fatalf("error = %+v, want invalid params + file_unsupported", resp.Error)
			}
			if capture.count() != 0 {
				t.Fatal("the model must not run for an unusable attachment")
			}
		})
	}
}

func TestA2AInlineAttachmentOverLimitIsRejected(t *testing.T) {
	d := testDeps(t, openConfig(""))
	encoded := base64.StdEncoding.EncodeToString(make([]byte, inlineAttachmentLimit+1))
	r := httptest.NewRequest(http.MethodPost, "/a2a", nil)
	_, err := d.resolveFilePart(context.Background(), r, &a2a.FileContent{Bytes: &encoded})
	if !errors.Is(err, files.ErrTooLarge) {
		t.Fatalf("err = %v, want files.ErrTooLarge", err)
	}
}

// v31-N2: a body above the 1 MiB /a2a wire cap is a size error (413
// file_too_large), not a JSON syntax error (400 parse_error), and a decoded
// inline file above inlineAttachmentLimit still reaches the reachable guard.
func TestA2AInlineTooLargeReturnsFileTooLarge(t *testing.T) {
	capture := &modelCapture{}
	entry := modelEntryFor(attachModelStub(t, capture).URL)
	d := testDeps(t, openConfig(""), entry)
	h := Register(d)
	// 720 KiB raw -> ~960 KiB base64, inside the 1 MiB wire cap but above
	// inlineAttachmentLimit, so the decoded guard itself must fire.
	encoded := base64.StdEncoding.EncodeToString(make([]byte, 720<<10))
	params := `{"message":{"role":"user","parts":[{"type":"file","file":{"name":"big.bin","bytes":"` + encoded + `"}}]},"metadata":{"resourceId":"` + entry.ID + `"}}`
	resp := rpcCall(t, h, a2a.MethodMessageSend, params)
	if resp.Error == nil || resp.Error.Message != "file_too_large" {
		t.Fatalf("inline guard error = %+v, want file_too_large", resp.Error)
	}
	if code, _ := resp.Error.Data.(map[string]any)["code"]; code != "file_too_large" {
		// Data may be map[string]string or map[string]any depending on decoding.
		if data, ok := resp.Error.Data.(map[string]string); !ok || data["code"] != "file_too_large" {
			t.Fatalf("inline guard data = %#v, want code=file_too_large", resp.Error.Data)
		}
	}

	// 900 KiB raw -> ~1.2 MiB base64, above the wire cap: 413 + file_too_large.
	huge := base64.StdEncoding.EncodeToString(make([]byte, 900<<10))
	body := `{"jsonrpc":"2.0","id":1,"method":"message/send","params":{"message":{"role":"user","parts":[{"type":"file","file":{"name":"huge.bin","bytes":"` + huge + `"}}]}}}`
	w := do(t, h, http.MethodPost, "/a2a", body, nil)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("wire cap status = %d, want 413", w.Code)
	}
	var wireResp a2a.Response
	decodeJSON(t, w, &wireResp)
	if wireResp.Error == nil || wireResp.Error.Message != "file_too_large" {
		t.Fatalf("wire cap error = %+v, want file_too_large", wireResp.Error)
	}
	if data, ok := wireResp.Error.Data.(map[string]any); !ok || data["code"] != "file_too_large" {
		t.Fatalf("wire cap data = %#v, want code=file_too_large", wireResp.Error.Data)
	}
}

func TestFileIDFromURIAcceptsOnlyLocalFileReferences(t *testing.T) {
	cases := []struct {
		uri  string
		want string
		ok   bool
	}{
		{"file_abc", "file_abc", true},
		{"/api/files/file_abc", "file_abc", true},
		{"/api/files/file_abc/content", "file_abc", true},
		{"/api/files/file_abc/content/", "file_abc", true},
		{"api/files/file_abc/content", "file_abc", true},
		{"https://evil.test/api/files/file_abc/content", "", false},
		{"//evil.test/api/files/file_abc/content", "", false},
		{"/api/files/file_abc?download=1", "", false},
		{"/api/files/file_abc#top", "", false},
		{"/api/files/", "", false},
		{"/api/files/a/b", "", false},
		{"file_abc/extra", "", false},
		{"file_abc?x=1", "", false},
		{"/other/file_abc", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		id, ok := fileIDFromURI(tc.uri)
		if id != tc.want || ok != tc.ok {
			t.Errorf("fileIDFromURI(%q) = (%q, %v), want (%q, %v)", tc.uri, id, ok, tc.want, tc.ok)
		}
	}
}

func TestA2AFileUriFormsResolveTheOwnedFile(t *testing.T) {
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

	forms := []string{
		"/api/files/" + meta.ID + "/content",
		"/api/files/" + meta.ID,
		"/api/files/" + meta.ID + "/content/",
		meta.ID,
		"api/files/" + meta.ID + "/content",
	}
	for i, uri := range forms {
		params := fmt.Sprintf(
			`{"message":{"role":"user","parts":[{"type":"text","text":"read"},{"type":"file","file":{"uri":%q}}]},"metadata":{"resourceId":%q}}`,
			uri, entry.ID,
		)
		resp := rpcCall(t, h, a2a.MethodMessageSend, params)
		if resp.Error != nil {
			t.Fatalf("form %d (%q): %+v", i, uri, resp.Error)
		}
		var found bool
		for _, item := range capture.content(t) {
			if text, _ := item["text"].(string); strings.Contains(text, "from shared storage") {
				found = true
			}
		}
		if !found {
			t.Fatalf("form %d (%q): shared file content did not reach the model", i, uri)
		}
	}
}

func TestA2AFileUriPartRequiresEnabledFileStore(t *testing.T) {
	t.Run("nil service", func(t *testing.T) {
		capture := &modelCapture{}
		srv := attachModelStub(t, capture)
		entry := modelEntryFor(srv.URL)
		d := testDeps(t, openConfig(""), entry)
		params := `{"message":{"role":"user","parts":[{"type":"text","text":"read"},{"type":"file","file":{"uri":"/api/files/file_x/content"}}]},"metadata":{"resourceId":"` + entry.ID + `"}}`
		resp := rpcCall(t, Register(d), a2a.MethodMessageSend, params)
		if resp.Error == nil || resp.Error.Code != a2a.CodeInvalidParams || resp.Error.Message != "files_disabled" {
			t.Fatalf("error = %+v, want files_disabled", resp.Error)
		}
		if capture.count() != 0 {
			t.Fatal("model must not run when the file store is disabled")
		}
	})
	t.Run("service without backend", func(t *testing.T) {
		capture := &modelCapture{}
		srv := attachModelStub(t, capture)
		entry := modelEntryFor(srv.URL)
		d := testDeps(t, openConfig(""), entry)
		svc, err := files.NewService(files.Options{Store: newMemFileStore()})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}
		d.Files = svc
		params := `{"message":{"role":"user","parts":[{"type":"text","text":"read"},{"type":"file","file":{"uri":"/api/files/file_x/content"}}]},"metadata":{"resourceId":"` + entry.ID + `"}}`
		resp := rpcCall(t, Register(d), a2a.MethodMessageSend, params)
		if resp.Error == nil || resp.Error.Message != "files_disabled" {
			t.Fatalf("error = %+v, want files_disabled", resp.Error)
		}
		if capture.count() != 0 {
			t.Fatal("model must not run when the file backend is missing")
		}
	})
}

func TestA2AFileUriPartMissingReturnsFileNotFound(t *testing.T) {
	capture := &modelCapture{}
	srv := attachModelStub(t, capture)
	entry := modelEntryFor(srv.URL)
	d, _ := modelTestDeps(t, entry)
	params := `{"message":{"role":"user","parts":[{"type":"text","text":"read"},{"type":"file","file":{"uri":"/api/files/file_missing/content"}}]},"metadata":{"resourceId":"` + entry.ID + `"}}`
	resp := rpcCall(t, Register(d), a2a.MethodMessageSend, params)
	if resp.Error == nil || resp.Error.Code != a2a.CodeInvalidParams || resp.Error.Message != "file_not_found" {
		t.Fatalf("error = %+v, want file_not_found", resp.Error)
	}
	if capture.count() != 0 {
		t.Fatal("model must not run for a missing file")
	}
}

func TestA2AFileUriPartOverStoreLimitIsRejected(t *testing.T) {
	capture := &modelCapture{}
	srv := attachModelStub(t, capture)
	entry := modelEntryFor(srv.URL)
	d := testDeps(t, openConfig(""), entry)
	store := newMemFileStore()
	backend, err := files.NewLocalBackend(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocalBackend: %v", err)
	}
	big, err := files.NewService(files.Options{Store: store, Backend: backend, MaxBytes: 1 << 20})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	d.Files = big
	h := Register(d)
	w := postUpload(t, h, "ten.txt", "1234567890")
	if w.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", w.Code, w.Body.String())
	}
	var meta files.File
	decodeJSON(t, w, &meta)

	small, err := files.NewService(files.Options{Store: store, Backend: backend, MaxBytes: 4})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	d.Files = small
	params := fmt.Sprintf(
		`{"message":{"role":"user","parts":[{"type":"text","text":"read"},{"type":"file","file":{"uri":%q}}]},"metadata":{"resourceId":%q}}`,
		fileURI(meta.ID), entry.ID,
	)
	resp := rpcCall(t, Register(d), a2a.MethodMessageSend, params)
	if resp.Error == nil || resp.Error.Code != a2a.CodeInvalidParams || resp.Error.Message != "file_too_large" {
		t.Fatalf("error = %+v, want file_too_large", resp.Error)
	}
	if capture.count() != 0 {
		t.Fatal("model must not run for an oversized file")
	}
}

func TestA2AFileUriPartRefusesAnonymousCaller(t *testing.T) {
	capture := &modelCapture{}
	srv := attachModelStub(t, capture)
	entry := modelEntryFor(srv.URL)
	d, _ := modelTestDeps(t, entry)
	r := httptest.NewRequest(http.MethodPost, "/a2a", nil)
	uri := "/api/files/file_x/content"
	_, err := d.attachmentContext(context.Background(), r, []a2a.Part{{
		Type: a2a.PartTypeFile,
		File: &a2a.FileContent{URI: &uri},
	}})
	if !errors.Is(err, files.ErrForbidden) {
		t.Fatalf("err = %v, want files.ErrForbidden", err)
	}
	rpcErr := attachmentRPCError(err)
	if rpcErr.Code != a2a.CodeInvalidParams || rpcErr.Message != "forbidden" {
		t.Fatalf("rpc error = %+v, want forbidden", rpcErr)
	}
}

func TestA2AMessageStreamCarriesAttachmentToModel(t *testing.T) {
	capture := &modelCapture{}
	srv := attachModelStub(t, capture)
	entry := modelEntryFor(srv.URL)
	d := testDeps(t, openConfig(""), entry)
	body := `{"jsonrpc":"2.0","id":1,"method":"message/stream","params":{"message":{"role":"user","parts":[{"type":"text","text":"summarize"},{"type":"file","file":{"name":"notes.txt","mimeType":"text/plain","bytes":"` +
		base64.StdEncoding.EncodeToString([]byte("streamed attachment body")) + `"}}]},"metadata":{"resourceId":"` + entry.ID + `"}}}`
	w := do(t, Register(d), http.MethodPost, "/a2a", body, nil)
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("content type = %q", ct)
	}
	out := w.Body.String()
	for _, want := range []string{"event: task_status_update", `"state":"completed"`, "streamed"} {
		if !strings.Contains(out, want) {
			t.Fatalf("stream output missing %q:\n%s", want, out)
		}
	}
	var found bool
	for _, item := range capture.content(t) {
		if text, _ := item["text"].(string); strings.Contains(text, "streamed attachment body") {
			found = true
		}
	}
	if !found {
		t.Fatal("streamed attachment content did not reach the model")
	}
}

func TestA2AMessageStreamReportsAttachmentErrors(t *testing.T) {
	capture := &modelCapture{}
	srv := attachModelStub(t, capture)
	entry := modelEntryFor(srv.URL)
	d := testDeps(t, openConfig(""), entry)
	body := `{"jsonrpc":"2.0","id":1,"method":"message/stream","params":{"message":{"role":"user","parts":[{"type":"text","text":"summarize"},{"type":"file","file":{"name":"bad.txt","mimeType":"text/plain","bytes":"%%%"}}]},"metadata":{"resourceId":"` + entry.ID + `"}}}`
	w := do(t, Register(d), http.MethodPost, "/a2a", body, nil)
	out := w.Body.String()
	if !strings.Contains(out, "event: error") || !strings.Contains(out, "file_unsupported") {
		t.Fatalf("stream output = %s, want an error frame with file_unsupported", out)
	}
	if capture.count() != 0 {
		t.Fatal("the model must not run for a malformed attachment")
	}
}

func TestA2AResumeWithFileOnlyAnswerKeepsTheFilePart(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindAgent, Name: "approver"}
	d := testDeps(t, openConfig(""), entry)
	h := Register(d)
	resp := rpcCall(t, h, a2a.MethodMessageSend, `{"message":{"role":"user","parts":[{"type":"text","text":"please approve the change"}]},"metadata":{"resourceId":"`+entry.ID+`"}}`)
	if resp.Error != nil {
		t.Fatalf("message/send: %+v", resp.Error)
	}
	parked := resultTask(t, resp)
	if parked.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("state = %s, want input-required", parked.Status.State)
	}
	fileB64 := base64.StdEncoding.EncodeToString([]byte("approval note"))
	resumeParams := `{"id":"` + parked.ID + `","message":{"role":"user","parts":[{"type":"file","file":{"name":"approval.txt","mimeType":"text/plain","bytes":"` + fileB64 + `"}}]}}`
	resp = rpcCall(t, h, a2a.MethodTasksResume, resumeParams)
	if resp.Error != nil {
		t.Fatalf("tasks/resume: %+v", resp.Error)
	}
	resumed := resultTask(t, resp)
	if resumed.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("state = %s, want completed", resumed.Status.State)
	}
	var foundFile, sawApproved bool
	for _, msg := range resumed.History {
		for _, part := range msg.Parts {
			if part.Type == a2a.PartTypeFile && part.File != nil && part.File.Name != nil && *part.File.Name == "approval.txt" {
				foundFile = true
			}
			if part.Type == a2a.PartTypeText && part.Text == "approved" {
				sawApproved = true
			}
		}
	}
	if !foundFile {
		t.Fatalf("history = %+v, want the file-only answer kept", resumed.History)
	}
	if sawApproved {
		t.Fatalf("history = %+v, a file-only answer must not become approved", resumed.History)
	}
}

func TestResumeTaskAcceptsFileOnlyAnswerAndReportsAttachmentErrors(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindAgent, Name: "approver"}
	d := testDeps(t, openConfig(""), entry)
	h := Register(d)
	params := a2a.MessageSendParams{Message: a2a.NewMessage(a2a.RoleUser, a2a.NewTextPart("please approve the change"))}
	params.Metadata = map[string]any{"resourceId": entry.ID}
	parked, err := d.Hub.Send(context.Background(), params)
	if err != nil {
		t.Fatalf("park: %v", err)
	}
	if parked.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("state = %s, want input-required", parked.Status.State)
	}

	bad := `{"message":{"role":"user","parts":[{"type":"file","file":{"name":"bad.txt","mimeType":"text/plain","bytes":"%%%"}}]}}`
	w := do(t, h, http.MethodPost, "/api/tasks/"+parked.ID+"/resume", bad, nil)
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("status = %d, want 415 (%s)", w.Code, w.Body.String())
	}
	if code := errCode(t, w); code != "file_unsupported" {
		t.Fatalf("code = %q, want file_unsupported", code)
	}

	fileB64 := base64.StdEncoding.EncodeToString([]byte("approval note"))
	body := `{"message":{"role":"user","parts":[{"type":"file","file":{"name":"approval.txt","mimeType":"text/plain","bytes":"` + fileB64 + `"}}]}}`
	w = do(t, h, http.MethodPost, "/api/tasks/"+parked.ID+"/resume", body, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("resume: status = %d, body = %s", w.Code, w.Body.String())
	}
	var resumed a2a.Task
	decodeJSON(t, w, &resumed)
	if resumed.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("state = %s, want completed", resumed.Status.State)
	}
	var foundFile, sawApproved bool
	for _, msg := range resumed.History {
		for _, part := range msg.Parts {
			if part.Type == a2a.PartTypeFile && part.File != nil && part.File.Name != nil && *part.File.Name == "approval.txt" {
				foundFile = true
			}
			if part.Type == a2a.PartTypeText && part.Text == "approved" {
				sawApproved = true
			}
		}
	}
	if !foundFile || sawApproved {
		t.Fatalf("history = %+v, want the file-only answer kept", resumed.History)
	}
}
