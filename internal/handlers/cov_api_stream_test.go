package handlers

// The task event stream has five places a frame is written and five ways that
// write can fail, plus the keep-alive comment. Each is reached with a real
// stream and a writer that stops accepting bytes at a chosen frame.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agenthub/internal/a2a"
	"agenthub/internal/hub"
	"agenthub/internal/registry"
)

func newTaskForStream(t *testing.T, d Deps, entryID string) *a2a.Task {
	t.Helper()
	return d.Hub.Store().Create(context.Background(), entryID, a2a.NewMessage(a2a.RoleUser, a2a.NewTextPart("hi")))
}

func taskStreamRequest(taskID, since string) *http.Request {
	target := "/api/tasks/" + taskID + "/events"
	if since != "" {
		target += "?since=" + since
	}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	// The route table fills this in; a direct handler call has to say it.
	req.SetPathValue("id", taskID)
	return req
}

func TestTaskStreamWithoutAFlusher(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindSkill, Name: "s1"}
	d := testDeps(t, openConfig(""), entry)
	task := newTaskForStream(t, d, entry.ID)

	rec := newPlainWriter()
	d.streamTaskEvents(rec, taskStreamRequest(task.ID, ""))
	if rec.code != http.StatusInternalServerError {
		t.Fatalf("no flush: %d, want 500", rec.code)
	}
}

// TestTaskStreamSnapshotWriteFailures walks the three frames of the rebuilt
// snapshot: a span, an artifact and the status line. Each case stops the writer
// on the frame under test by giving the task only that frame's source.
func TestTaskStreamSnapshotWriteFailures(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindSkill, Name: "s1"}

	d := testDeps(t, openConfig(""), entry)
	spanTask := newTaskForStream(t, d, entry.ID)
	sp := d.Hub.Store().StartSpan(spanTask.ID, entry.ID, "step", "run")
	d.Hub.Store().FinishSpan(sp, hub.SpanStatusOK, "")
	if writes, done := runTaskStream(t, d, spanTask.ID, "", &failAfterWriter{hdr: http.Header{}}); !done {
		t.Fatalf("span write: stream did not end (writes = %d)", writes)
	}

	d = testDeps(t, openConfig(""), entry)
	task := newTaskForStream(t, d, entry.ID)
	if _, err := d.Hub.Store().AddArtifact(task.ID, a2a.Artifact{Parts: []a2a.Part{a2a.NewTextPart("doc")}}); err != nil {
		t.Fatalf("add artifact: %v", err)
	}
	if writes, done := runTaskStream(t, d, task.ID, "", &failAfterWriter{hdr: http.Header{}}); !done {
		t.Fatalf("artifact write: stream did not end (writes = %d)", writes)
	}

	// No spans and no artifacts: the status frame is the first write.
	d = testDeps(t, openConfig(""), entry)
	task = newTaskForStream(t, d, entry.ID)
	if writes, done := runTaskStream(t, d, task.ID, "", &failAfterWriter{hdr: http.Header{}}); !done || writes != 0 {
		t.Fatalf("status write: writes = %d, done = %v", writes, done)
	}
}

// TestTaskStreamReplayWriteFailures covers the persisted replay: a frame that
// cannot be written, and a replayed terminal frame that ends the stream on its
// own.
func TestTaskStreamReplayWriteFailures(t *testing.T) {
	msg := a2a.NewMessage(a2a.RoleAgent, a2a.NewTextPart("progress"))
	events := &fakeEventRepo{}
	d := depsWithRepo(t, openConfig(""), nil, events)
	task := d.Hub.Store().Create(context.Background(), "agent-1", a2a.NewMessage(a2a.RoleUser, a2a.NewTextPart("hi")))
	events.rows = []hub.Event{{TaskID: task.ID, Seq: 1, Kind: hub.EventKindMessage, Message: &msg}}

	// The first replayed frame cannot be written.
	if _, done := runTaskStream(t, d, task.ID, "", &failAfterWriter{hdr: http.Header{}}); !done {
		t.Fatal("a failing replay write must end the stream")
	}

	// A replayed terminal status is the end of the stream: exactly one frame.
	events2 := &fakeEventRepo{}
	done := depsWithRepo(t, openConfig(""), nil, events2)
	task2 := done.Hub.Store().Create(context.Background(), "agent-1", a2a.NewMessage(a2a.RoleUser, a2a.NewTextPart("hi")))
	events2.rows = []hub.Event{{
		TaskID: task2.ID, Seq: 1, Kind: hub.EventKindStatus,
		Status: &a2a.TaskStatusUpdateEvent{Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
	}}
	w := &failAfterWriter{n: 10, hdr: http.Header{}}
	if writes, finished := runTaskStream(t, done, task2.ID, "", w); !finished || writes != 1 {
		t.Fatalf("terminal replay: writes = %d, done = %v", writes, finished)
	}
}

// TestTaskStreamLiveArms covers the two frames after the snapshot: the
// keep-alive comment and a live broker frame.
func TestTaskStreamLiveArms(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindSkill, Name: "s1"}

	// Keep-alive: the snapshot status frame lands, the comment does not.
	d := testDeps(t, openConfig(""), entry)
	task := newTaskForStream(t, d, entry.ID)
	oldKeepAlive := sseKeepAlive
	sseKeepAlive = 2 * time.Millisecond
	t.Cleanup(func() { sseKeepAlive = oldKeepAlive })
	if writes, done := runTaskStream(t, d, task.ID, "", &failAfterWriter{n: 1, hdr: http.Header{}}); !done || writes != 1 {
		t.Fatalf("keep-alive: writes = %d, done = %v", writes, done)
	}
	sseKeepAlive = oldKeepAlive

	// Live frame: the snapshot lands, the published frame does not.
	d = testDeps(t, openConfig(""), entry)
	task = newTaskForStream(t, d, entry.ID)
	w := &failAfterWriter{n: 1, hdr: http.Header{}}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		d.streamTaskEvents(w, taskStreamRequest(task.ID, ""))
	}()
	waitUntil(t, "the stream to subscribe", func() bool {
		return d.Hub.Broker().SubscriberCount(task.ID) > 0
	})
	live := a2a.NewMessage(a2a.RoleAgent, a2a.NewTextPart("late"))
	d.Hub.Broker().Publish(hub.Event{TaskID: task.ID, Kind: hub.EventKindMessage, Message: &live})
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("a failing live write must end the stream")
	}
	if w.count() != 1 {
		t.Fatalf("writes = %d, want 1", w.count())
	}
}

// TestTaskStreamReplayCarriesTheFrames is the happy half of the persisted
// replay, kept next to the failure cases so the reader sees both shapes.
func TestTaskStreamReplayCarriesTheFrames(t *testing.T) {
	msg := a2a.NewMessage(a2a.RoleAgent, a2a.NewTextPart("progress"))
	events := &fakeEventRepo{}
	d := depsWithRepo(t, openConfig(""), nil, events)
	task := d.Hub.Store().Create(context.Background(), "agent-1", a2a.NewMessage(a2a.RoleUser, a2a.NewTextPart("hi")))
	events.rows = []hub.Event{{TaskID: task.ID, Seq: 1, Kind: hub.EventKindMessage, Message: &msg}}

	w := &failAfterWriter{n: 10, hdr: http.Header{}}
	// The task is still running, so after the replay the handler subscribes and
	// waits: cancel the request to let it return.
	req := taskStreamRequest(task.ID, "")
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	req = req.WithContext(ctx)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		d.streamTaskEvents(w, req)
	}()
	waitUntil(t, "the replay frame", func() bool { return w.count() > 0 })
	cancel()
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("the cancelled stream must return")
	}
}

func runTaskStream(t *testing.T, d Deps, taskID, since string, w *failAfterWriter) (writes int, done bool) {
	t.Helper()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		d.streamTaskEvents(w, taskStreamRequest(taskID, since))
	}()
	select {
	case <-finished:
		return w.count(), true
	case <-time.After(2 * time.Second):
		return w.count(), false
	}
}

// TestTaskStreamReplayWithoutPersistenceIsNotAnError pins the shape the console
// saw before events were persisted: no repository means a snapshot, not a 500.
func TestTaskStreamReplayWithoutPersistenceIsNotAnError(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindSkill, Name: "s1"}
	d := testDeps(t, openConfig(""), entry)
	task := newTaskForStream(t, d, entry.ID)

	w := &failAfterWriter{n: 10, hdr: http.Header{}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		d.streamTaskEvents(w, taskStreamRequest(task.ID, "").WithContext(ctx))
	}()
	waitUntil(t, "the status frame", func() bool { return w.count() > 0 })
	cancel()
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("the cancelled stream must return")
	}
	if !strings.Contains(w.hdr.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("content type = %q", w.hdr.Get("Content-Type"))
	}
}
