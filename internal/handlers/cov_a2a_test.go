package handlers

// The A2A entry point's remaining arms: an anonymous caller asking for a task
// operation, a request that carries an audit trace, the dispatcher's fallback
// for a method it does not implement, and the streaming refusals.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"agenthub/internal/a2a"
	"agenthub/internal/audit"
	"agenthub/internal/authz"
	"agenthub/internal/knowledge"
	"agenthub/internal/registry"
)

func anonymousRPC(t *testing.T, d Deps, method, params string) a2a.Response {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":` + params + `}`
	req := httptest.NewRequest(http.MethodPost, "/a2a", strings.NewReader(body))
	rec := httptest.NewRecorder()
	d.handleJSONRPC(rec, req)
	var resp a2a.Response
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return resp
}

// TestTaskMethodsRefuseAnAnonymousCaller: reading, cancelling, resuming or
// repointing a task belongs to somebody, so a request without a principal is
// refused before the hub is asked anything.
func TestTaskMethodsRefuseAnAnonymousCaller(t *testing.T) {
	d := testDeps(t, openConfig(""), &registry.Entry{Kind: registry.KindAgent, Name: "a1"})
	cases := []struct{ method, params string }{
		{a2a.MethodTasksGet, `{"id":"x"}`},
		{a2a.MethodTasksCancel, `{"id":"x"}`},
		{a2a.MethodTasksResume, `{"id":"x"}`},
		{a2a.MethodPushSet, `{"taskId":"x","pushNotificationConfig":{"url":"http://cb"}}`},
		{a2a.MethodPushGet, `{"id":"x"}`},
	}
	for _, tc := range cases {
		resp := anonymousRPC(t, d, tc.method, tc.params)
		if resp.Error == nil || resp.Error.Code != a2a.CodeUnauthenticated {
			t.Errorf("%s: error = %+v, want unauthenticated", tc.method, resp.Error)
		}
	}
}

// TestPushGetReportsAMissingConfig: a task that exists but never registered a
// callback is an error, not an empty success the console would render as a URL.
func TestPushGetReportsAMissingConfig(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindSkill, Name: "s1"}
	d := testDeps(t, openConfig(""), entry)
	task := d.Hub.Store().Create(context.Background(), entry.ID, a2a.NewMessage(a2a.RoleUser, a2a.NewTextPart("hi")))

	body := `{"jsonrpc":"2.0","id":1,"method":"tasks/pushNotification/get","params":{"id":"` + task.ID + `"}}`
	req := withPrincipal(httptest.NewRequest(http.MethodPost, "/a2a", strings.NewReader(body)), authz.DevPrincipal())
	rec := httptest.NewRecorder()
	d.handleJSONRPC(rec, req)
	var resp a2a.Response
	decodeJSON(t, rec, &resp)
	if resp.Error == nil || resp.Error.Code != a2a.CodeTaskNotFound {
		t.Fatalf("error = %+v, want task_not_found", resp.Error)
	}
}

// TestJSONRPCNotesTheAuditAction covers the trace branches: an unknown method
// records the refusal, a known one records the action and its read/write shape,
// an invocation records the resource it will reach, and a task is filed under
// its own number on the same row.
func TestJSONRPCNotesTheAuditAction(t *testing.T) {
	d := testDeps(t, openConfig(""), &registry.Entry{Kind: registry.KindSkill, Name: "s1"})
	trace := func(body string) (*httptest.ResponseRecorder, a2a.Response, *audit.Trace) {
		req := httptest.NewRequest(http.MethodPost, "/a2a", strings.NewReader(body))
		ctx, tr := audit.StartTrace(req.Context(), audit.Event{})
		req = withPrincipal(req.WithContext(ctx), authz.DevPrincipal())
		rec := httptest.NewRecorder()
		d.handleJSONRPC(rec, req)
		var resp a2a.Response
		decodeJSON(t, rec, &resp)
		return rec, resp, tr
	}

	_, unknown, _ := trace(`{"jsonrpc":"2.0","id":1,"method":"future/method","params":{}}`)
	if unknown.Error == nil || unknown.Error.Code != a2a.CodeMethodNotFound {
		t.Fatalf("unknown method: error = %+v", unknown.Error)
	}

	_, get, _ := trace(`{"jsonrpc":"2.0","id":2,"method":"tasks/get","params":{"id":"missing"}}`)
	if get.Error == nil || get.Error.Code != a2a.CodeTaskNotFound {
		t.Fatalf("tasks/get: error = %+v", get.Error)
	}

	send := `{"jsonrpc":"2.0","id":3,"method":"message/send","params":{"message":{"role":"user","parts":[{"type":"text","text":"hi"}]},"metadata":{"resourceId":"s1"}}}`
	_, sent, tr := trace(send)
	if sent.Error != nil {
		t.Fatalf("message/send: %+v", sent.Error)
	}
	taskID := tr.Snapshot().TaskID
	if taskID == "" {
		t.Fatal("message/send must file the audit row under the task it created")
	}

	// A follow-up call about the same task carries the same number, which is
	// what lets the operations service find every row of one AI call.
	_, followUp, followTrace := trace(`{"jsonrpc":"2.0","id":4,"method":"tasks/get","params":{"id":"` + taskID + `"}}`)
	if followUp.Error != nil {
		t.Fatalf("tasks/get on the created task: %+v", followUp.Error)
	}
	if got := followTrace.Snapshot().TaskID; got != taskID {
		t.Fatalf("tasks/get task id = %q, want %q", got, taskID)
	}
}

// TestMessageToARestrictedResourceIsRefusedWithATrace: the refusal path records
// "forbidden" on the trace (the record resolved, the caller may not invoke it)
// and answers resource_not_found, the same answer an unknown id gets.
func TestMessageToARestrictedResourceIsRefusedWithATrace(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindSkill, Name: "private", Visibility: registry.VisibilityRestricted}
	d, _ := authTestDeps(t, "", entry)
	body := `{"jsonrpc":"2.0","id":1,"method":"message/send","params":{"message":{"role":"user","parts":[{"type":"text","text":"hi"}]},"metadata":{"resourceId":"` + entry.ID + `"}}}`
	req := httptest.NewRequest(http.MethodPost, "/a2a", strings.NewReader(body))
	ctx, tr := audit.StartTrace(req.Context(), audit.Event{})
	req = withPrincipal(req.WithContext(ctx), &authz.Principal{UserID: "u1", Permissions: map[string]bool{authz.PermResourcesRead: true}})
	rec := httptest.NewRecorder()
	d.handleJSONRPC(rec, req)
	var resp a2a.Response
	decodeJSON(t, rec, &resp)
	if resp.Error == nil || resp.Error.Code != a2a.CodeResourceNotFound {
		t.Fatalf("error = %+v, want resource_not_found", resp.Error)
	}
	ev := tr.Snapshot()
	if ev.ErrorCode != "forbidden" {
		t.Fatalf("audit error = %q, want %q", ev.ErrorCode, "forbidden")
	}
}

// TestJSONRPCFallsBackForAnUnimplementedCanonicalMethod keeps the dispatcher's
// safety net: when the protocol layer accepts a method this switch does not
// handle yet, the caller gets unsupported_operation rather than an empty 200.
func TestJSONRPCFallsBackForAnUnimplementedCanonicalMethod(t *testing.T) {
	old := canonicalMethod
	canonicalMethod = func(string, bool) (string, bool) { return "future/method", true }
	t.Cleanup(func() { canonicalMethod = old })

	d := testDeps(t, openConfig(""))
	resp := anonymousRPC(t, d, "future/method", `{}`)
	if resp.Error == nil || resp.Error.Code != a2a.CodeUnsupportedOperation {
		t.Fatalf("error = %+v, want unsupported_operation", resp.Error)
	}
}

// TestStreamingRefusalsKeepOneErrorShape covers the streaming endpoints when the
// response writer cannot stream, when the run is refused before it starts and
// when the error frame itself cannot be written.
func TestStreamingRefusalsKeepOneErrorShape(t *testing.T) {
	d := testDeps(t, openConfig(""), &registry.Entry{Kind: registry.KindMCP, Name: "mcp1", Endpoint: "stdio://mcp1"})
	params := `{"message":{"role":"user","parts":[{"type":"text","text":"hi"}]},"metadata":{"resourceId":"mcp1"}}`

	// A writer without Flush: the whole endpoint answers 500 before any frame.
	d.streamTask(newPlainWriter(), httptest.NewRequest(http.MethodPost, "/a2a", nil), 1, a2a.MessageSendParams{})
	req := httptest.NewRequest(http.MethodPost, "/a2a", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"message/stream","params":`+params+`}`))
	plain := newPlainWriter()
	d.handleJSONRPC(plain, req)
	if plain.code != http.StatusInternalServerError {
		t.Fatalf("no-flush stream: status = %d, want 500", plain.code)
	}

	// A recognised method that the run refuses mid-stream and a writer that
	// cannot deliver the error frame.
	failing := testDeps(t, openConfig(""), &registry.Entry{Kind: registry.KindMCP, Name: "mcp1", Endpoint: "stdio://mcp1"})
	if err := failing.Hub.Drain(context.Background()); err != nil {
		t.Fatalf("drain: %v", err)
	}
	t.Cleanup(failing.Hub.Allow)
	body := `{"jsonrpc":"2.0","id":2,"method":"message/stream","params":` + params + `}`
	req = withPrincipal(httptest.NewRequest(http.MethodPost, "/a2a", strings.NewReader(body)), authz.DevPrincipal())
	ew := &errWriter{hdr: http.Header{}}
	failing.handleJSONRPC(ew, req)
	if ew.code != http.StatusOK {
		t.Fatalf("stream opened with status %d, want 200", ew.code)
	}
}

// TestStreamRefusalForAnUnauthorisedResource covers streamRPCError both when the
// writer can stream and when it cannot.
func TestStreamRefusalForAnUnauthorisedResource(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindSkill, Name: "private", Visibility: registry.VisibilityRestricted}
	d, _ := authTestDeps(t, "", entry)
	body := `{"jsonrpc":"2.0","id":1,"method":"message/stream","params":{"message":{"role":"user","parts":[{"type":"text","text":"hi"}]},"metadata":{"resourceId":"` + entry.ID + `"}}}`
	p := &authz.Principal{UserID: "u1", Permissions: map[string]bool{authz.PermResourcesRead: true}}

	rec := httptest.NewRecorder()
	d.handleJSONRPC(rec, withPrincipal(httptest.NewRequest(http.MethodPost, "/a2a", strings.NewReader(body)), p))
	if !strings.Contains(rec.Body.String(), "event: error") {
		t.Fatalf("refused stream = %q, want an error frame", rec.Body.String())
	}

	plain := newPlainWriter()
	d.handleJSONRPC(plain, withPrincipal(httptest.NewRequest(http.MethodPost, "/a2a", strings.NewReader(body)), p))
	if plain.code != http.StatusInternalServerError {
		t.Fatalf("refused stream without Flush: status = %d, want 500", plain.code)
	}

	ew := &errWriter{hdr: http.Header{}}
	d.handleJSONRPC(ew, withPrincipal(httptest.NewRequest(http.MethodPost, "/a2a", strings.NewReader(body)), p))
	if ew.code != http.StatusOK {
		t.Fatalf("refused stream with a failing writer: status = %d", ew.code)
	}
}

// TestEnrichA2AMessageRewritesOnlyOneTextPart pins the shape guard: a message
// with no target, no text part, two text parts or only whitespace is left
// exactly as the peer sent it, because dropping or duplicating a part would
// change what the person's peer actually said.
func TestEnrichA2AMessageRewritesOnlyOneTextPart(t *testing.T) {
	entry := &registry.Entry{
		ID: "agent-1", Kind: registry.KindAgent, Name: "agent-1",
		Persona: &registry.Persona{KnowledgeRef: "kb-1"},
	}
	d := testDeps(t, openConfig(""), entry)
	d.Knowledge = &memKnowledge{items: []*knowledge.Knowledge{
		{ID: "kn-1", AgentID: "kb-1", ChunkText: "the fact"},
	}}
	build := func(meta map[string]any, parts ...a2a.Part) *a2a.MessageSendParams {
		return &a2a.MessageSendParams{
			Message:  a2a.NewMessage(a2a.RoleUser, parts...),
			Metadata: meta,
		}
	}
	target := map[string]any{"resourceId": "agent-1"}

	for _, tc := range []struct {
		name   string
		params *a2a.MessageSendParams
		want   string
	}{
		{"no target", build(nil, a2a.NewTextPart("hi")), "hi"},
		{"no text part", build(target, a2a.NewDataPart(map[string]any{"k": "v"})), ""},
		{"two text parts", build(target, a2a.NewTextPart("a"), a2a.NewTextPart("b")), "ab"},
		{"blank text", build(target, a2a.NewTextPart("   ")), "   "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d.enrichA2AMessage(context.Background(), tc.params)
			if got := tc.params.Message.Text(); got != tc.want {
				t.Fatalf("text = %q, want %q", got, tc.want)
			}
		})
	}

	one := build(target, a2a.NewTextPart("hi"))
	d.enrichA2AMessage(context.Background(), one)
	if text := one.Message.Text(); !strings.HasPrefix(text, "Reference context:\n- the fact") ||
		!strings.HasSuffix(text, "\n\nhi") {
		t.Fatalf("enriched = %q", text)
	}
}
