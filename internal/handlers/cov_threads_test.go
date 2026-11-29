package handlers

// The thread handlers whose failure arms need a store that works for the read
// before it and then refuses, plus the stream arms a live broker is needed to
// reach. memThreads (threads_api_test.go) is the working store; only the calls
// under test are replaced.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agenthub/internal/a2a"
	"agenthub/internal/authz"
	"agenthub/internal/hub"
	"agenthub/internal/registry"
	"agenthub/internal/threads"
)

// listFailThreads is a working thread store whose message calls can fail. It
// keeps GetThread working, which is the state the handler is in when the failure
// happens: the thread was read, the conversation could not be.
type listFailThreads struct {
	*memThreads
	listErr error
	addErr  error
}

func (f *listFailThreads) ListMessages(ctx context.Context, threadID string, since int64) ([]*threads.Message, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.memThreads.ListMessages(ctx, threadID, since)
}

func (f *listFailThreads) AddMessage(ctx context.Context, m *threads.Message) (*threads.Message, error) {
	if f.addErr != nil {
		return nil, f.addErr
	}
	return f.memThreads.AddMessage(ctx, m)
}

func threadStreamRequest(t *testing.T, threadID string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/threads/"+threadID+"/events", nil)
	req.SetPathValue("id", threadID)
	return withPrincipal(req, authz.DevPrincipal())
}

// waitUntil blocks until cond holds, and fails the test instead of hanging when
// it never does.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestThreadReadsAndWritesReportStoreFailures(t *testing.T) {
	ft := &listFailThreads{memThreads: newMemThreads()}
	d := testDeps(t, openConfig(""))
	d.Threads = ft
	th, err := ft.CreateThread(context.Background(), &threads.Thread{OwnerID: "dev", Title: "t"})
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	h := Register(d)

	ft.listErr = errStoreDown
	if w := do(t, h, http.MethodGet, "/api/threads/"+th.ID, "", nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("get thread: %d (%s)", w.Code, w.Body.String())
	}
	// The stream has already committed its 200 before the read, so the error is
	// what the body says, not what the status line says.
	if w := do(t, h, http.MethodGet, "/api/threads/"+th.ID+"/events", "", nil); !strings.Contains(w.Body.String(), `"code"`) {
		t.Fatalf("stream read failure body = %q", w.Body.String())
	}
	ft.listErr = nil

	ft.addErr = errStoreDown
	if w := do(t, h, http.MethodPost, "/api/threads/"+th.ID+"/messages", `{"body":"hi"}`, nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("add message: %d (%s)", w.Code, w.Body.String())
	}
}

func TestThreadEndpointsWithoutAStore(t *testing.T) {
	d := testDeps(t, openConfig(""))
	d.Threads = nil
	h := Register(d)

	if w := do(t, h, http.MethodDelete, "/api/threads/th-1", "", nil); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("delete: %d (%s)", w.Code, w.Body.String())
	}
	if w := do(t, h, http.MethodDelete, "/api/threads/th-1/messages", "", nil); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("clear: %d (%s)", w.Code, w.Body.String())
	}
}

func TestThreadMessageForbiddenMentionIsExplained(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindAgent, Name: "private", Visibility: registry.VisibilityRestricted}
	d, _ := authTestDeps(t, "", entry)
	mt := newMemThreads()
	th, err := mt.CreateThread(context.Background(), &threads.Thread{OwnerID: "u1", Title: "t"})
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	d.Threads = mt

	// No @handle in the body: the ids the console sent are the only address, so
	// they go through the per-resource invoke check instead of the handle one.
	req := httptest.NewRequest(http.MethodPost, "/api/threads/"+th.ID+"/messages",
		strings.NewReader(`{"body":"hi","mentions":["`+entry.ID+`"]}`))
	req.SetPathValue("id", th.ID)
	req = withPrincipal(req, &authz.Principal{
		UserID:      "u1",
		Permissions: map[string]bool{authz.PermTasksWrite: true, authz.PermTasksRead: true},
	})
	rec := httptest.NewRecorder()
	d.handlePostThreadMessage(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"reason":"forbidden"`) {
		t.Fatalf("body = %s, want reason forbidden", rec.Body.String())
	}
}

func TestThreadMessageRouterInjectFailure(t *testing.T) {
	store := newFailingRouterStore()
	d := routerDepsWithStore(t, store)
	mt := newMemThreads()
	th, err := mt.CreateThread(context.Background(), &threads.Thread{OwnerID: "dev", Title: "t"})
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	d.Threads = mt
	h := Register(d)

	store.appendErr = errStoreDown
	if w := do(t, h, http.MethodPost, "/api/threads/"+th.ID+"/messages", `{"body":"hi"}`, nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("inject: %d (%s)", w.Code, w.Body.String())
	}
}

// TestThreadStreamWriteArms covers the four writes the stream can fail on: the
// history replay, a replayed hub event, the keep-alive comment and a live frame.
func TestThreadStreamWriteArms(t *testing.T) {
	d := testDeps(t, openConfig(""))
	mt := newMemThreads()
	th, err := mt.CreateThread(context.Background(), &threads.Thread{OwnerID: "dev", Title: "t"})
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	if _, err := mt.AddMessage(context.Background(), &threads.Message{
		ThreadID: th.ID, AuthorType: "agent", AuthorID: "agent-x", ResourceID: "agent-x",
		TaskID: "task-x", Body: "",
	}); err != nil {
		t.Fatalf("add message: %v", err)
	}
	d.Threads = mt
	// No flusher at all: the handler answers 500 before touching the store.
	plain := newPlainWriter()
	d.handleThreadEventStream(plain, threadStreamRequest(t, th.ID))
	if plain.code != http.StatusInternalServerError {
		t.Fatalf("no flush: %d, want 500", plain.code)
	}

	// The first history frame cannot be written.
	if writes, done := runThreadStream(t, d, th.ID, &failAfterWriter{hdr: http.Header{}}); !done || writes != 0 {
		t.Fatalf("history write: writes = %d, done = %v", writes, done)
	}

	// A paused keep-alive writer: the history frame lands, the comment does not.
	oldKeepAlive := sseKeepAlive
	sseKeepAlive = 2 * time.Millisecond
	t.Cleanup(func() { sseKeepAlive = oldKeepAlive })
	if writes, done := runThreadStream(t, d, th.ID, &failAfterWriter{n: 1, hdr: http.Header{}}); !done || writes != 1 {
		t.Fatalf("keep-alive write: writes = %d, done = %v", writes, done)
	}
	sseKeepAlive = oldKeepAlive
}

// TestThreadStreamReplayedEventWriteFailure replays one persisted hub event for
// the task the thread already knows, and fails that frame's write.
func TestThreadStreamReplayedEventWriteFailure(t *testing.T) {
	msg := a2a.NewMessage(a2a.RoleAgent, a2a.NewTextPart("earlier reply"))
	events := &fakeEventRepo{rows: []hub.Event{{
		TaskID: "task-x", Seq: 1, Kind: hub.EventKindMessage, Message: &msg,
	}}}
	d := depsWithRepo(t, openConfig(""), nil, events)
	mt := newMemThreads()
	th, err := mt.CreateThread(context.Background(), &threads.Thread{OwnerID: "dev", Title: "t"})
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	if _, err := mt.AddMessage(context.Background(), &threads.Message{
		ThreadID: th.ID, AuthorType: "agent", AuthorID: "agent-x", ResourceID: "agent-x",
		TaskID: "task-x", Body: "",
	}); err != nil {
		t.Fatalf("add message: %v", err)
	}
	d.Threads = mt

	// One frame for the history, then the replayed event frame fails.
	w := &failAfterWriter{n: 1, hdr: http.Header{}}
	d.handleThreadEventStream(w, threadStreamRequest(t, th.ID))
	if w.count() != 1 {
		t.Fatalf("writes = %d, want 1 (history only)", w.count())
	}
	if !strings.Contains(w.hdr.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("content type = %q", w.hdr.Get("Content-Type"))
	}
}

func TestThreadStreamLiveFrameWriteFailure(t *testing.T) {
	d := testDeps(t, openConfig(""))
	mt := newMemThreads()
	th, err := mt.CreateThread(context.Background(), &threads.Thread{OwnerID: "dev", Title: "t"})
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	if _, err := mt.AddMessage(context.Background(), &threads.Message{
		ThreadID: th.ID, AuthorType: "agent", AuthorID: "agent-x", ResourceID: "agent-x",
		TaskID: "task-live", Body: "",
	}); err != nil {
		t.Fatalf("add message: %v", err)
	}
	d.Threads = mt

	w := &failAfterWriter{n: 1, hdr: http.Header{}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.handleThreadEventStream(w, threadStreamRequest(t, th.ID))
	}()
	// The subscription only exists after the history replay, so waiting for it is
	// what makes the published frame reach the live select.
	waitUntil(t, "the stream to subscribe", func() bool {
		return d.Hub.Broker().SubscriberCount("task-live") > 0
	})
	live := a2a.NewMessage(a2a.RoleAgent, a2a.NewTextPart("late reply"))
	d.Hub.Broker().Publish(hub.Event{TaskID: "task-live", Kind: hub.EventKindMessage, Message: &live})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a failing live write must end the stream")
	}
	if w.count() != 1 {
		t.Fatalf("writes = %d, want 1", w.count())
	}
}

// runThreadStream drives the thread stream in a goroutine and reports how many
// frames were written before it returned.
func runThreadStream(t *testing.T, d Deps, threadID string, w *failAfterWriter) (writes int, done bool) {
	t.Helper()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		d.handleThreadEventStream(w, threadStreamRequest(t, threadID))
	}()
	select {
	case <-finished:
		return w.count(), true
	case <-time.After(2 * time.Second):
		return w.count(), false
	}
}

// TestThreadHelpers covers the small pure pieces: an event without a message,
// the nil-entry and display-name arms of the mention matcher, the token set, and
// the pending-reply guard.
func TestThreadHelpers(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindAgent, Name: "a1", DisplayName: "Agent One"}
	d := testDeps(t, openConfig(""), entry)

	if got := d.applyTaskEvent(context.Background(), "th", hub.Event{Kind: hub.EventKindMessage}, nil); got != nil {
		t.Fatalf("nil message event = %+v", got)
	}

	if got := matchEntry([]*registry.Entry{nil, entry}, "agent one"); got != entry {
		t.Fatalf("matchEntry display name = %+v", got)
	}
	if got := matchEntry([]*registry.Entry{nil}, "a1"); got != nil {
		t.Fatalf("matchEntry nil list = %+v", got)
	}

	tokens := d.mentionTokens([]string{"", entry.ID})
	if _, ok := tokens["agent one"]; !ok {
		t.Fatalf("tokens = %v, want the display name", tokens)
	}
	if _, ok := tokens["a1"]; !ok {
		t.Fatalf("tokens = %v, want the registry name", tokens)
	}
	bare := Deps{}
	if tokens := bare.mentionTokens([]string{"x"}); len(tokens) != 1 {
		t.Fatalf("tokens without a registry = %v", tokens)
	}

	if got := stripMentionTokens("hello @a1", nil); got != "hello @a1" {
		t.Fatalf("strip without tokens = %q", got)
	}

	mt := newMemThreads()
	th, err := mt.CreateThread(context.Background(), &threads.Thread{OwnerID: "dev", Title: "t"})
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	// No hub: the read path has nothing to consult and must leave the list alone.
	noHub := Deps{Threads: mt}
	msgs := []*threads.Message{{ThreadID: th.ID, AuthorType: "agent", TaskID: "task-x"}}
	noHub.fillPendingReplies(context.Background(), th.ID, msgs)

	// A task the hub does not know has no reply to persist.
	d.Threads = mt
	d.fillPendingReplies(context.Background(), th.ID, msgs)
	if msgs[0].Body != "" {
		t.Fatalf("body = %q, want untouched", msgs[0].Body)
	}
}
