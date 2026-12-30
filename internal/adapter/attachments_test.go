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

func attachmentStr(s string) *string { return &s }

func partWithFile(name, mime string, data []byte, uri string) a2a.Part {
	file := &a2a.FileContent{}
	if name != "" {
		file.Name = attachmentStr(name)
	}
	if mime != "" {
		file.MimeType = attachmentStr(mime)
	}
	if data != nil {
		file.Bytes = attachmentStr(base64.StdEncoding.EncodeToString(data))
	}
	if uri != "" {
		file.URI = attachmentStr(uri)
	}
	return a2a.Part{Type: a2a.PartTypeFile, File: file}
}

func TestFileAttachmentsSkipsUnusableParts(t *testing.T) {
	if hasFileParts(nil) {
		t.Fatal("nil parts carry no files")
	}
	blank := "   "
	raw := base64.RawStdEncoding.EncodeToString([]byte("ab"))
	uri := "  /api/files/file_1/content  "
	parts := []a2a.Part{
		a2a.NewTextPart("hello"),
		{Type: a2a.PartTypeFile},
		{Type: a2a.PartTypeFile, File: &a2a.FileContent{Bytes: attachmentStr("%%%")}},
		{Type: a2a.PartTypeFile, File: &a2a.FileContent{Bytes: attachmentStr("   ")}},
		{Type: a2a.PartTypeFile, File: &a2a.FileContent{Bytes: &raw}},
		partWithFile(blank, blank, nil, uri),
	}
	atts := fileAttachments(parts)
	if len(atts) != 2 {
		t.Fatalf("attachments = %+v, want 2", atts)
	}
	if atts[0].Name != "attachment" || atts[0].MimeType != "application/octet-stream" || string(atts[0].Data) != "ab" {
		t.Fatalf("raw attachment = %+v, want defaults and decoded bytes", atts[0])
	}
	if atts[1].Name != "attachment" || atts[1].MimeType != "application/octet-stream" || atts[1].URI != "/api/files/file_1/content" {
		t.Fatalf("uri attachment = %+v, want trimmed uri and defaults", atts[1])
	}
	if !hasFileParts(parts) {
		t.Fatal("hasFileParts must report the usable attachments")
	}
}

func TestIsTextMIMEAndData(t *testing.T) {
	texts := []string{
		"text/plain", "text/csv", "TEXT/MARKDOWN",
		"application/json", "application/xml", "application/javascript",
		"application/x-javascript", "application/yaml", "application/x-yaml",
		"application/x-ndjson", "application/csv", "application/x-sh",
		"application/vnd.api+json", "application/atom+xml",
	}
	for _, m := range texts {
		if !isTextMIME(m) {
			t.Errorf("isTextMIME(%q) = false, want true", m)
		}
	}
	for _, m := range []string{"image/png", "application/pdf", "application/octet-stream", ""} {
		if isTextMIME(m) {
			t.Errorf("isTextMIME(%q) = true, want false", m)
		}
	}
	if !isTextData([]byte("plain text")) {
		t.Fatal("plain utf-8 must be text")
	}
	if isTextData([]byte{0xff, 0xfe}) {
		t.Fatal("invalid utf-8 must not be treated as text")
	}
	if isTextData([]byte("has\x00nul")) {
		t.Fatal("data with a NUL byte must not be treated as text")
	}
}

func TestPromptWithAttachmentsUriTruncationAndOmission(t *testing.T) {
	uriPart := partWithFile("doc.pdf", "application/pdf", nil, "/api/files/file_1/content")
	got := promptWithAttachments("summarize", []a2a.Part{uriPart})
	if !strings.Contains(got, "[Attachment: doc.pdf (application/pdf)]") ||
		!strings.Contains(got, "URI: /api/files/file_1/content") {
		t.Fatalf("uri-only prompt = %q", got)
	}

	longText := []byte(strings.Repeat("a", maxAttachmentTextBytes+10))
	got = promptWithAttachments("summarize", []a2a.Part{partWithFile("big.txt", "text/plain", longText, "")})
	wantMarker := "[truncated: 262144 of 262154 bytes shown]"
	if !strings.Contains(got, wantMarker) {
		t.Fatalf("text truncation prompt missing %q", wantMarker)
	}
	if len(got) >= maxAttachmentPromptBytes {
		t.Fatalf("prompt length = %d, want under %d", len(got), maxAttachmentPromptBytes)
	}

	longBinary := make([]byte, maxAttachmentBinaryBytes+5)
	longBinary[0] = 0x00
	got = promptWithAttachments("summarize", []a2a.Part{partWithFile("blob.bin", "application/octet-stream", longBinary, "")})
	if !strings.Contains(got, "[truncated: 262144 of 262149 bytes shown]") {
		t.Fatal("binary truncation marker missing")
	}

	bulk := make([]byte, 270*1024)
	bulk[0] = 0x00
	parts := make([]a2a.Part, 0, 4)
	for i := 0; i < 4; i++ {
		parts = append(parts, partWithFile("blob.bin", "application/octet-stream", bulk, ""))
	}
	got = promptWithAttachments("summarize", parts)
	if !strings.Contains(got, "[Further attachments omitted]") {
		t.Fatalf("prompt = %d bytes, want the omission marker", len(got))
	}
	if len(got) > maxAttachmentPromptBytes+64 {
		t.Fatalf("prompt length = %d, want bounded by the budget", len(got))
	}
}

func TestModelContentBinaryFallbackUriAndTruncation(t *testing.T) {
	uriPart := partWithFile("doc.pdf", "application/pdf", nil, "/api/files/file_1/content")
	invalidText := partWithFile("legacy.txt", "text/plain", []byte{0xff, 0xfe, 0x00}, "")
	payload := []byte{0x00, 0x01, 0x02}
	binaryPart := partWithFile("blob.bin", "application/octet-stream", payload, "")
	content, ok := modelContent("summarize", []a2a.Part{uriPart, invalidText, binaryPart}).([]map[string]any)
	if !ok {
		t.Fatal("modelContent must return content parts when files are present")
	}
	var sawUri, sawInvalidBase64, sawBinaryBase64 bool
	for _, item := range content {
		text, _ := item["text"].(string)
		if text == "URI: /api/files/file_1/content" {
			sawUri = true
		}
		if strings.HasPrefix(text, "base64:\n") && strings.Contains(text, base64.StdEncoding.EncodeToString([]byte{0xff, 0xfe, 0x00})) {
			sawInvalidBase64 = true
		}
		if strings.HasPrefix(text, "base64:\n") && strings.Contains(text, base64.StdEncoding.EncodeToString(payload)) {
			sawBinaryBase64 = true
		}
	}
	if !sawUri || !sawInvalidBase64 || !sawBinaryBase64 {
		t.Fatalf("content = %+v, want uri and both base64 fallbacks", content)
	}

	longBinary := make([]byte, maxAttachmentBinaryBytes+5)
	content, _ = modelContent("summarize", []a2a.Part{partWithFile("blob.bin", "application/octet-stream", longBinary, "")}).([]map[string]any)
	var sawMarker bool
	for _, item := range content {
		if text, _ := item["text"].(string); strings.Contains(text, "[truncated: 262144 of 262149 bytes shown]") {
			sawMarker = true
		}
	}
	if !sawMarker {
		t.Fatal("model content binary truncation marker missing")
	}

	bulk := make([]byte, 270*1024)
	parts := make([]a2a.Part, 0, 4)
	for i := 0; i < 4; i++ {
		parts = append(parts, partWithFile("blob.bin", "application/octet-stream", bulk, ""))
	}
	content, _ = modelContent("summarize", parts).([]map[string]any)
	var omitted bool
	for _, item := range content {
		if text, _ := item["text"].(string); text == "[Further attachments omitted]" {
			omitted = true
		}
	}
	if !omitted {
		t.Fatal("model content must mark omitted attachments")
	}
}

// v31-N1: the 1 MiB budget must be exact across many attachments and must
// include image data URLs, so neither text nor images can inflate the outbound
// model request past the budget.
func TestModelContentRespectsBudgetAcrossManyAttachments(t *testing.T) {
	bulk := []byte(strings.Repeat("a", 256000))
	parts := make([]a2a.Part, 0, 6)
	for i := 0; i < 6; i++ {
		parts = append(parts, partWithFile("text.txt", "text/plain", bulk, ""))
	}
	content, ok := modelContent("summarize", parts).([]map[string]any)
	if !ok {
		t.Fatal("modelContent must return content parts")
	}
	used := 0
	var omitted bool
	for _, item := range content {
		text, _ := item["text"].(string)
		if text == "[Further attachments omitted]" {
			omitted = true
			continue
		}
		if strings.HasPrefix(text, "[Attachment: ") {
			continue
		}
		used += len(text)
	}
	if !omitted {
		t.Fatal("expected the omission marker when the budget runs out")
	}
	if used > maxAttachmentPromptBytes {
		t.Fatalf("attachment bodies = %d bytes, want <= %d", used, maxAttachmentPromptBytes)
	}
}

func TestModelContentLargeImageDoesNotBypassBudget(t *testing.T) {
	big := make([]byte, 2<<20)
	content, ok := modelContent("summarize", []a2a.Part{
		partWithFile("big.png", "image/png", big, ""),
	}).([]map[string]any)
	if !ok {
		t.Fatal("modelContent must return content parts")
	}
	for _, item := range content {
		if item["type"] == "image_url" {
			t.Fatalf("oversized image escaped as an image_url: %v", item)
		}
		if text, _ := item["text"].(string); strings.Contains(text, "data:image/") {
			t.Fatal("oversized image escaped as a data URL")
		}
	}
	var omitted bool
	for _, item := range content {
		if text, _ := item["text"].(string); text == "[Further attachments omitted]" {
			omitted = true
		}
	}
	if !omitted {
		t.Fatal("oversized image must be marked as omitted")
	}

	// Small images still work, but they count against the same budget as text.
	small := make([]byte, 600<<10)
	parts := []a2a.Part{
		partWithFile("a.png", "image/png", small, ""),
		partWithFile("b.png", "image/png", small, ""),
	}
	content, _ = modelContent("summarize", parts).([]map[string]any)
	imageCount := 0
	for _, item := range content {
		if item["type"] == "image_url" {
			imageCount++
		}
	}
	if imageCount != 1 {
		t.Fatalf("images sent = %d, want 1 within the 1 MiB budget", imageCount)
	}
}

// plainRecorder implements only ModelProvider, so the router has to render
// attachments into its prompt instead of handing it structured parts.
type plainRecorder struct {
	name    string
	out     string
	err     error
	prompts []string
}

func (p *plainRecorder) Name() string { return p.name }

func (p *plainRecorder) Generate(_ context.Context, prompt string) (string, error) {
	p.prompts = append(p.prompts, prompt)
	if p.err != nil {
		return "", p.err
	}
	return p.out, nil
}

// multimodalModel adds the optional MultimodalModelProvider half.
type multimodalModel struct {
	plainRecorder
	partCalls [][]a2a.Part
}

func (p *multimodalModel) GenerateParts(_ context.Context, prompt string, parts []a2a.Part) (string, error) {
	p.prompts = append(p.prompts, prompt)
	p.partCalls = append(p.partCalls, parts)
	if p.err != nil {
		return "", p.err
	}
	return p.out, nil
}

// streamingPartsModel implements StreamingMultimodalModelProvider.
type streamingPartsModel struct {
	plainRecorder
	partCalls [][]a2a.Part
	chunk     string
	emitted   bool
}

func (p *streamingPartsModel) GeneratePartsStream(_ context.Context, prompt string, parts []a2a.Part, sink StreamSink) (string, error) {
	p.prompts = append(p.prompts, prompt)
	p.partCalls = append(p.partCalls, parts)
	if p.emitted && sink != nil {
		if err := sink(streamChunk("model.stream", 0, a2a.NewTextPart(p.chunk))); err != nil {
			return "", err
		}
	}
	if p.err != nil {
		return "", p.err
	}
	return p.out, nil
}

// plainStreamModel implements only StreamingModelProvider.
type plainStreamModel struct {
	plainRecorder
	chunk string
}

func (p *plainStreamModel) GenerateStream(_ context.Context, prompt string, sink StreamSink) (string, error) {
	p.prompts = append(p.prompts, prompt)
	if p.chunk != "" && sink != nil {
		if err := sink(streamChunk("model.stream", 0, a2a.NewTextPart(p.chunk))); err != nil {
			return "", err
		}
	}
	if p.err != nil {
		return "", p.err
	}
	return p.out, nil
}

func TestModelRouterCarriesAttachmentsThroughFallbacks(t *testing.T) {
	parts := []a2a.Part{a2a.NewFilePart("notes.txt", "text/plain", []byte("alpha beta"))}

	plain := &plainRecorder{name: "plain", out: "plain-out"}
	router := &ModelRouter{providers: []ModelProvider{plain}}
	out, name, err := router.GenerateWithParts(context.Background(), "summarize", parts)
	if err != nil || out != "plain-out" || name != "plain" {
		t.Fatalf("out = %q, name = %q, err = %v", out, name, err)
	}
	if !strings.Contains(plain.prompts[0], "alpha beta") || !strings.Contains(plain.prompts[0], "notes.txt") {
		t.Fatalf("prompt = %q, want the attachment rendered", plain.prompts[0])
	}

	withoutFiles := &plainRecorder{name: "plain", out: "plain-out"}
	router = &ModelRouter{providers: []ModelProvider{withoutFiles}}
	if _, _, err := router.GenerateWithParts(context.Background(), "hello", nil); err != nil {
		t.Fatalf("GenerateWithParts without files: %v", err)
	}
	if withoutFiles.prompts[0] != "hello" {
		t.Fatalf("prompt = %q, want unchanged", withoutFiles.prompts[0])
	}

	failing := &multimodalModel{plainRecorder: plainRecorder{name: "failing", err: errBoom}}
	multimodal := &multimodalModel{plainRecorder: plainRecorder{name: "multi", out: "multi-out"}}
	router = &ModelRouter{providers: []ModelProvider{failing, multimodal}}
	out, name, err = router.GenerateWithParts(context.Background(), "summarize", parts)
	if err != nil || out != "multi-out" || name != "multi" {
		t.Fatalf("out = %q, name = %q, err = %v", out, name, err)
	}
	if len(failing.partCalls) != 1 || len(failing.partCalls[0]) != 1 {
		t.Fatalf("failing provider part calls = %+v", failing.partCalls)
	}
	if len(multimodal.partCalls) != 1 || len(multimodal.partCalls[0]) != 1 {
		t.Fatalf("multimodal provider part calls = %+v", multimodal.partCalls)
	}
	if !hasFilePartNamed(multimodal.partCalls[0], "notes.txt") {
		t.Fatalf("multimodal parts = %+v, want the file part", multimodal.partCalls[0])
	}

	// A multimodal provider without files still takes the plain path.
	noFiles := &multimodalModel{plainRecorder: plainRecorder{name: "multi", out: "multi-out"}}
	router = &ModelRouter{providers: []ModelProvider{noFiles}}
	if _, _, err := router.GenerateWithParts(context.Background(), "hello", nil); err != nil {
		t.Fatalf("GenerateWithParts: %v", err)
	}
	if len(noFiles.partCalls) != 0 || noFiles.prompts[0] != "hello" {
		t.Fatalf("without files the plain path must be used: prompts=%q parts=%+v", noFiles.prompts, noFiles.partCalls)
	}

	allFail := &ModelRouter{providers: []ModelProvider{failing}}
	if _, _, err := allFail.GenerateWithParts(context.Background(), "summarize", parts); err != errBoom {
		t.Fatalf("err = %v, want errBoom", err)
	}
}

func hasFilePartNamed(parts []a2a.Part, name string) bool {
	for _, part := range parts {
		if part.Type == a2a.PartTypeFile && part.File != nil && part.File.Name != nil && *part.File.Name == name {
			return true
		}
	}
	return false
}

func TestModelRouterStreamsAttachments(t *testing.T) {
	parts := []a2a.Part{a2a.NewFilePart("notes.txt", "text/plain", []byte("alpha beta"))}

	t.Run("streaming multimodal", func(t *testing.T) {
		sm := &streamingPartsModel{plainRecorder: plainRecorder{name: "sm", out: "sm-out"}, chunk: "tok", emitted: true}
		router := &ModelRouter{providers: []ModelProvider{sm}}
		var chunks []string
		out, name, err := router.GenerateStreamWithParts(context.Background(), "go", parts, func(a a2a.Artifact) error {
			chunks = append(chunks, a.Parts[0].Text)
			return nil
		})
		if err != nil || out != "sm-out" || name != "sm" {
			t.Fatalf("out = %q, name = %q, err = %v", out, name, err)
		}
		if len(chunks) != 1 || chunks[0] != "tok" {
			t.Fatalf("chunks = %+v, want the streamed token", chunks)
		}
		if len(sm.partCalls) != 1 || !hasFilePartNamed(sm.partCalls[0], "notes.txt") {
			t.Fatalf("part calls = %+v", sm.partCalls)
		}
	})

	t.Run("multimodal provider without streaming", func(t *testing.T) {
		mm := &multimodalModel{plainRecorder: plainRecorder{name: "mm", out: "mm-out"}}
		router := &ModelRouter{providers: []ModelProvider{mm}}
		out, name, err := router.GenerateStreamWithParts(context.Background(), "go", parts, nil)
		if err != nil || out != "mm-out" || name != "mm" {
			t.Fatalf("out = %q, name = %q, err = %v", out, name, err)
		}
		if len(mm.partCalls) != 1 || !hasFilePartNamed(mm.partCalls[0], "notes.txt") {
			t.Fatalf("part calls = %+v", mm.partCalls)
		}
	})

	t.Run("streaming text provider gets rendered prompt", func(t *testing.T) {
		ps := &plainStreamModel{plainRecorder: plainRecorder{name: "ps", out: "ps-out"}, chunk: "hi"}
		router := &ModelRouter{providers: []ModelProvider{ps}}
		out, name, err := router.GenerateStreamWithParts(context.Background(), "go", parts, func(a2a.Artifact) error { return nil })
		if err != nil || out != "ps-out" || name != "ps" {
			t.Fatalf("out = %q, name = %q, err = %v", out, name, err)
		}
		if !strings.Contains(ps.prompts[0], "alpha beta") || !strings.Contains(ps.prompts[0], "notes.txt") {
			t.Fatalf("prompt = %q, want the attachment rendered", ps.prompts[0])
		}
	})

	t.Run("plain provider gets rendered prompt", func(t *testing.T) {
		pl := &plainRecorder{name: "pl", out: "pl-out"}
		router := &ModelRouter{providers: []ModelProvider{pl}}
		out, name, err := router.GenerateStreamWithParts(context.Background(), "go", parts, nil)
		if err != nil || out != "pl-out" || name != "pl" {
			t.Fatalf("out = %q, name = %q, err = %v", out, name, err)
		}
		if !strings.Contains(pl.prompts[0], "alpha beta") {
			t.Fatalf("prompt = %q, want the attachment rendered", pl.prompts[0])
		}
	})

	t.Run("stream without files keeps the plain streaming path", func(t *testing.T) {
		ps := &plainStreamModel{plainRecorder: plainRecorder{name: "ps", out: "ps-out"}}
		router := &ModelRouter{providers: []ModelProvider{ps}}
		if _, _, err := router.GenerateStreamWithParts(context.Background(), "hello", nil, nil); err != nil {
			t.Fatalf("GenerateStreamWithParts: %v", err)
		}
		if ps.prompts[0] != "hello" {
			t.Fatalf("prompt = %q, want unchanged", ps.prompts[0])
		}
	})

	t.Run("emitted chunks stop fallback", func(t *testing.T) {
		sm := &streamingPartsModel{plainRecorder: plainRecorder{name: "sm", err: errBoom}, chunk: "tok", emitted: true}
		next := &multimodalModel{plainRecorder: plainRecorder{name: "next", out: "next-out"}}
		router := &ModelRouter{providers: []ModelProvider{sm, next}}
		if _, _, err := router.GenerateStreamWithParts(context.Background(), "go", parts, func(a2a.Artifact) error { return nil }); err != errBoom {
			t.Fatalf("err = %v, want errBoom", err)
		}
		if len(next.partCalls) != 0 || len(next.prompts) != 0 {
			t.Fatalf("next provider must not run after chunks were emitted: %+v", next)
		}
	})
}

func TestMockModelProviderGenerateParts(t *testing.T) {
	parts := []a2a.Part{a2a.NewFilePart("notes.txt", "text/plain", []byte("alpha beta"))}
	out, err := mockModelProvider{}.GenerateParts(context.Background(), "summarize", parts)
	if err != nil {
		t.Fatalf("GenerateParts: %v", err)
	}
	want, _ := mockModelProvider{}.Generate(context.Background(), promptWithAttachments("summarize", parts))
	if out != want {
		t.Fatalf("out = %q, want %q", out, want)
	}
	plain, _ := mockModelProvider{}.Generate(context.Background(), "summarize")
	if out == plain {
		t.Fatal("attachments must change the mock digest")
	}
}

func TestOpenAIProviderStreamsAttachmentParts(t *testing.T) {
	var content json.RawMessage
	var sawStream bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream   bool `json:"stream"`
			Messages []struct {
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		sawStream = body.Stream
		if len(body.Messages) > 0 {
			content = body.Messages[0].Content
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"lo\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	p := newOpenAIProvider("test", srv.URL, "m1", "", time.Second, 0)
	parts := []a2a.Part{a2a.NewFilePart("notes.txt", "text/plain", []byte("alpha beta"))}
	var chunks []string
	out, err := p.GeneratePartsStream(context.Background(), "summarize", parts, func(a a2a.Artifact) error {
		for _, part := range a.Parts {
			chunks = append(chunks, part.Text)
		}
		return nil
	})
	if err != nil || out != "Hello" {
		t.Fatalf("GeneratePartsStream = %q, %v", out, err)
	}
	if !sawStream {
		t.Fatal("streaming attachment call must set stream=true")
	}
	if len(chunks) == 0 || strings.Join(chunks, "") != "Hello" {
		t.Fatalf("chunks = %+v", chunks)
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

func TestOpenAIProviderKeepsStringContentWithoutAttachments(t *testing.T) {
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
	if _, err := p.Generate(context.Background(), "hello"); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	var text string
	if err := json.Unmarshal(content, &text); err != nil || text != "hello" {
		t.Fatalf("content = %s (%v), want the plain string hello", content, err)
	}
}

func TestMCPConnectorReceivesAttachmentContent(t *testing.T) {
	e := entryFor(registry.KindMCP)
	conn, err := For(&e, options())
	if err != nil {
		t.Fatal(err)
	}
	res, err := conn.Invoke(context.Background(), InvokeRequest{
		ResourceID: e.ID,
		Entry:      e,
		Prompt:     "summarize",
		Parts:      []a2a.Part{a2a.NewFilePart("notes.txt", "text/plain", []byte("alpha beta"))},
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	call := res.Artifacts[1].Parts[0].Data
	args, ok := call["arguments"].(map[string]any)
	if !ok {
		t.Fatalf("call data = %+v", call)
	}
	query, _ := args["query"].(string)
	if !strings.Contains(query, "notes.txt") || !strings.Contains(query, "alpha beta") {
		t.Fatalf("query = %q, want the attachment rendered into the prompt", query)
	}
}

func TestCLIReceivesAttachmentContentAsStdin(t *testing.T) {
	provider := newStubProvider()
	service := sandboxFor(t, provider)
	connector, err := For(&registry.Entry{Kind: registry.KindCLI}, Options{
		CLIAllowlist: []string{"git"}, CLITimeout: 3 * time.Second, Sandbox: service,
	})
	if err != nil {
		t.Fatalf("connector: %v", err)
	}
	e := cliEntryFor(t, "git", "")
	_, err = connector.Invoke(context.Background(), InvokeRequest{
		Entry:      e,
		Prompt:     "summarize",
		Parts:      []a2a.Part{a2a.NewFilePart("notes.txt", "text/plain", []byte("alpha beta"))},
		OwnerID:    "u1",
		ResourceID: e.ID,
		Scope:      "ticket-1",
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	stdin := provider.lastExec().Stdin
	if !strings.Contains(stdin, "summarize") || !strings.Contains(stdin, "notes.txt") || !strings.Contains(stdin, "alpha beta") {
		t.Fatalf("stdin = %q, want the attachment rendered into the prompt", stdin)
	}
}

func TestSkillConnectorReceivesAttachmentContent(t *testing.T) {
	e := skillEntry("")
	conn, err := For(e, options())
	if err != nil {
		t.Fatal(err)
	}
	res, err := conn.Invoke(context.Background(), InvokeRequest{
		ResourceID: e.ID,
		Entry:      *e,
		Prompt:     "summarize",
		Parts:      []a2a.Part{a2a.NewFilePart("notes.txt", "text/plain", []byte("alpha beta"))},
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	trigger, _ := skillData(t, res)["trigger"].(string)
	if !strings.Contains(trigger, "notes.txt") || !strings.Contains(trigger, "alpha beta") {
		t.Fatalf("trigger = %q, want the attachment rendered into the prompt", trigger)
	}
}

func TestPartsForSkipsFilePartsWithoutContent(t *testing.T) {
	name := "empty.txt"
	parts := partsFor(InvokeRequest{
		Prompt: "read",
		Parts: []a2a.Part{
			a2a.NewTextPart("ignored"),
			{Type: a2a.PartTypeFile},
			{Type: a2a.PartTypeFile, File: &a2a.FileContent{Name: &name}},
			a2a.NewFilePart("notes.txt", "text/plain", []byte("hi")),
			partWithFile("", "", nil, "/api/files/file_1/content"),
		},
	})
	if len(parts) != 3 {
		t.Fatalf("parts = %+v, want text + bytes + uri", parts)
	}
	if parts[0].Type != a2a.PartTypeText || parts[0].Text != "read" {
		t.Fatalf("first part = %+v, want the prompt text", parts[0])
	}
	if parts[1].File == nil || parts[1].File.Name != "notes.txt" || parts[1].File.Bytes != base64.StdEncoding.EncodeToString([]byte("hi")) {
		t.Fatalf("bytes part = %+v", parts[1])
	}
	if parts[2].File == nil || parts[2].File.URI != "/api/files/file_1/content" {
		t.Fatalf("uri part = %+v", parts[2])
	}
}

func TestModelConnectorReportsAttachmentCount(t *testing.T) {
	e := modelEntry(&registry.ModelConfig{ProviderMode: registry.ProviderModeMock})
	conn, err := For(&e, options())
	if err != nil {
		t.Fatal(err)
	}
	res, err := conn.Invoke(context.Background(), InvokeRequest{
		ResourceID: e.ID,
		Entry:      e,
		Prompt:     "summarize",
		Parts:      []a2a.Part{a2a.NewFilePart("notes.txt", "text/plain", []byte("alpha beta"))},
	})
	if err != nil {
		t.Fatalf("Invoke with attachment: %v", err)
	}
	if got, ok := res.Artifacts[0].Parts[0].Data["attachments"].(int); !ok || got != 1 {
		t.Fatalf("attachments field = %#v, want 1", res.Artifacts[0].Parts[0].Data["attachments"])
	}

	plain, err := conn.Invoke(context.Background(), InvokeRequest{ResourceID: e.ID, Entry: e, Prompt: "hello"})
	if err != nil {
		t.Fatalf("Invoke without attachment: %v", err)
	}
	if _, ok := plain.Artifacts[0].Parts[0].Data["attachments"]; ok {
		t.Fatal("without attachments the artifact must not carry the field")
	}
}
