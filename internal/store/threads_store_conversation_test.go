package store

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"agenthub/internal/threads"
)

// The threads store keeps a conversation and its turns. thread_messages carries a
// copy of the parent's owner, read inside the same transaction, so a message can
// never claim an owner its thread does not have.

func TestThreadsStoreConversationLifecycle(t *testing.T) {
	db := openGovernanceDB(t)
	store := NewThreadsStore(db)
	owner := uniqueName("thread-owner")
	threadCtx := taskOwnerCtx(owner)
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM threads WHERE owner_id = ?`, owner).Error
		_ = db.Exec(`DELETE FROM thread_messages WHERE owner_id = ?`, owner).Error
	})

	if _, err := store.CreateThread(threadCtx, &threads.Thread{Title: "no owner"}); err == nil {
		t.Fatal("CreateThread without an owner succeeded")
	}

	created, err := store.CreateThread(threadCtx, &threads.Thread{
		Title:        "release checklist",
		OwnerID:      owner,
		Participants: []string{"demo-agent"},
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if created.ID == "" || created.Title != "release checklist" || len(created.Participants) != 1 {
		t.Fatalf("CreateThread = %+v", created)
	}
	if created.CreatedAt == "" || created.UpdatedAt == "" {
		t.Fatalf("CreateThread timestamps = %+v", created)
	}
	// A thread without a title still gets one the console can render.
	untitled, err := store.CreateThread(threadCtx, &threads.Thread{OwnerID: owner})
	if err != nil {
		t.Fatalf("CreateThread(untitled): %v", err)
	}
	if untitled.Title != "New thread" {
		t.Fatalf("default title = %q", untitled.Title)
	}

	got, err := store.GetThread(threadCtx, created.ID, owner)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	if got == nil || got.ID != created.ID || got.OwnerID != owner {
		t.Fatalf("GetThread = %+v", got)
	}
	if _, err := store.GetThread(threadCtx, created.ID, uniqueName("stranger")); !errors.Is(err, threads.ErrNotFound) {
		t.Fatalf("GetThread as a stranger = %v, want ErrNotFound", err)
	}
	if _, err := store.GetThread(threadCtx, uniqueID("thread-missing"), owner); !errors.Is(err, threads.ErrNotFound) {
		t.Fatalf("GetThread(missing) = %v, want ErrNotFound", err)
	}

	// The webhook path reads without an ownership predicate.
	unscoped, err := store.GetThreadUnscoped(threadCtx, created.ID)
	if err != nil {
		t.Fatalf("GetThreadUnscoped: %v", err)
	}
	if unscoped == nil || unscoped.ID != created.ID {
		t.Fatalf("GetThreadUnscoped = %+v", unscoped)
	}
	if _, err := store.GetThreadUnscoped(threadCtx, uniqueID("thread-missing")); !errors.Is(err, threads.ErrNotFound) {
		t.Fatalf("GetThreadUnscoped(missing) = %v, want ErrNotFound", err)
	}

	list, err := store.ListThreads(threadCtx, owner)
	if err != nil {
		t.Fatalf("ListThreads: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("ListThreads = %d rows, want 2", len(list))
	}

	// Messages carry the thread's owner and page from a sequence.
	first, err := store.AddMessage(threadCtx, &threads.Message{
		ThreadID:   created.ID,
		AuthorType: "user",
		AuthorID:   "u-1",
		AuthorName: "Ada",
		Body:       "first turn",
		Origin:     "web",
	})
	if err != nil {
		t.Fatalf("AddMessage: %v", err)
	}
	if first.ID == "" || first.ThreadID != created.ID || first.Body != "first turn" || first.CreatedAt == "" {
		t.Fatalf("AddMessage = %+v", first)
	}
	if _, err := store.AddMessage(threadCtx, &threads.Message{
		ThreadID: created.ID, AuthorType: "user", Body: "second turn", TaskID: "task-1", ResourceID: "demo-agent",
	}); err != nil {
		t.Fatalf("AddMessage second: %v", err)
	}
	if _, err := store.AddMessage(threadCtx, &threads.Message{ThreadID: uniqueID("thread-missing"), Body: "orphan"}); !errors.Is(err, threads.ErrNotFound) {
		t.Fatalf("AddMessage(orphan thread) = %v, want ErrNotFound", err)
	}

	messages, err := store.ListMessages(threadCtx, created.ID, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages) != 2 || messages[0].Body != "first turn" {
		t.Fatalf("ListMessages = %+v", messages)
	}
	firstSeq, err := strconv.ParseInt(first.ID, 10, 64)
	if err != nil {
		t.Fatalf("message id %q is not numeric: %v", first.ID, err)
	}
	since, err := store.ListMessages(threadCtx, created.ID, firstSeq)
	if err != nil {
		t.Fatalf("ListMessages(since): %v", err)
	}
	if len(since) != 1 || since[0].Body != "second turn" {
		t.Fatalf("ListMessages(since) = %+v", since)
	}

	// Participants are replaced wholesale.
	if err := store.SetParticipants(threadCtx, created.ID, []string{"demo-agent", "demo-model"}); err != nil {
		t.Fatalf("SetParticipants: %v", err)
	}
	got, err = store.GetThread(threadCtx, created.ID, owner)
	if err != nil {
		t.Fatalf("GetThread after participants: %v", err)
	}
	if len(got.Participants) != 2 {
		t.Fatalf("participants = %v", got.Participants)
	}
	if err := store.SetParticipants(threadCtx, uniqueID("thread-missing"), nil); !errors.Is(err, threads.ErrNotFound) {
		t.Fatalf("SetParticipants(missing) = %v, want ErrNotFound", err)
	}

	// Clearing the history keeps the thread and its participants.
	if err := store.ClearMessages(threadCtx, created.ID, owner); err != nil {
		t.Fatalf("ClearMessages: %v", err)
	}
	if left, err := store.ListMessages(threadCtx, created.ID, 0); err != nil || len(left) != 0 {
		t.Fatalf("messages after clear = %d, %v", len(left), err)
	}
	if got, err := store.GetThread(threadCtx, created.ID, owner); err != nil || got == nil || len(got.Participants) != 2 {
		t.Fatalf("thread after clear = %+v, %v", got, err)
	}
	if err := store.ClearMessages(threadCtx, created.ID, uniqueName("stranger")); !errors.Is(err, threads.ErrNotFound) {
		t.Fatalf("ClearMessages as a stranger = %v, want ErrNotFound", err)
	}

	if err := store.DeleteThread(threadCtx, created.ID, uniqueName("stranger")); !errors.Is(err, threads.ErrNotFound) {
		t.Fatalf("DeleteThread as a stranger = %v, want ErrNotFound", err)
	}
	if err := store.DeleteThread(threadCtx, created.ID, owner); err != nil {
		t.Fatalf("DeleteThread: %v", err)
	}
	if err := store.DeleteThread(threadCtx, created.ID, owner); !errors.Is(err, threads.ErrNotFound) {
		t.Fatalf("DeleteThread(again) = %v, want ErrNotFound", err)
	}
}

func TestThreadsStoreUpsertsTheAgentReply(t *testing.T) {
	db := openGovernanceDB(t)
	store := NewThreadsStore(db)
	owner := uniqueName("thread-agent")
	threadCtx := taskOwnerCtx(owner)
	thread, err := store.CreateThread(threadCtx, &threads.Thread{Title: "delegated", OwnerID: owner})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	taskID := uniqueID("task")
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM thread_messages WHERE thread_id = ?`, thread.ID).Error
		_ = db.Exec(`DELETE FROM threads WHERE id = ?`, thread.ID).Error
	})

	if _, err := store.UpsertAgentMessage(threadCtx, thread.ID, "", "demo-agent", "body"); err == nil {
		t.Fatal("UpsertAgentMessage without a task id succeeded")
	}

	first, err := store.UpsertAgentMessage(threadCtx, thread.ID, taskID, "demo-agent", "")
	if err != nil {
		t.Fatalf("UpsertAgentMessage: %v", err)
	}
	if first.ThreadID != thread.ID || first.AuthorType != "agent" || first.TaskID != taskID || first.Origin != "agent" {
		t.Fatalf("agent message = %+v", first)
	}
	if first.Body != "" {
		t.Fatalf("agent message body = %q, want empty", first.Body)
	}

	// A second report for the same task updates the body in place instead of
	// stacking a second reply.
	updated, err := store.UpsertAgentMessage(threadCtx, thread.ID, taskID, "demo-agent", "finished")
	if err != nil {
		t.Fatalf("UpsertAgentMessage(update): %v", err)
	}
	if updated.ID != first.ID || updated.Body != "finished" {
		t.Fatalf("updated agent message = %+v", updated)
	}
	messages, err := store.ListMessages(threadCtx, thread.ID, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages) != 1 {
		t.Fatalf("messages = %d, want one reply per task", len(messages))
	}

	// An empty body on the second call leaves the previous text alone.
	if _, err := store.UpsertAgentMessage(threadCtx, thread.ID, taskID, "demo-agent", ""); err != nil {
		t.Fatalf("UpsertAgentMessage(empty): %v", err)
	}
	messages, err = store.ListMessages(threadCtx, thread.ID, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if messages[0].Body != "finished" {
		t.Fatalf("body = %q, want the previous text", messages[0].Body)
	}

	// A task with no message yet on a thread that is gone is ErrNotFound.
	if _, err := store.UpsertAgentMessage(threadCtx, uniqueID("thread-missing"), uniqueID("task"), "demo-agent", "x"); !errors.Is(err, threads.ErrNotFound) {
		t.Fatalf("UpsertAgentMessage(orphan) = %v, want ErrNotFound", err)
	}
}

func TestThreadsStoreReportsDeadPool(t *testing.T) {
	broken := NewThreadsStore(closedDB(t))
	ctx := context.Background()
	if _, err := broken.CreateThread(ctx, &threads.Thread{OwnerID: "o"}); err == nil {
		t.Fatal("CreateThread on a closed pool succeeded")
	}
	if _, err := broken.GetThread(ctx, "t", "o"); err == nil {
		t.Fatal("GetThread on a closed pool succeeded")
	}
	if _, err := broken.GetThreadUnscoped(ctx, "t"); err == nil {
		t.Fatal("GetThreadUnscoped on a closed pool succeeded")
	}
	if _, err := broken.ListThreads(ctx, "o"); err == nil {
		t.Fatal("ListThreads on a closed pool succeeded")
	}
	if err := broken.DeleteThread(ctx, "t", "o"); err == nil {
		t.Fatal("DeleteThread on a closed pool succeeded")
	}
	if err := broken.ClearMessages(ctx, "t", "o"); err == nil {
		t.Fatal("ClearMessages on a closed pool succeeded")
	}
	if err := broken.SetParticipants(ctx, "t", nil); err == nil {
		t.Fatal("SetParticipants on a closed pool succeeded")
	}
	if _, err := broken.AddMessage(ctx, &threads.Message{ThreadID: "t"}); err == nil {
		t.Fatal("AddMessage on a closed pool succeeded")
	}
	if _, err := broken.ListMessages(ctx, "t", 0); err == nil {
		t.Fatal("ListMessages on a closed pool succeeded")
	}
	if _, err := broken.UpsertAgentMessage(ctx, "t", "task", "r", "b"); err == nil {
		t.Fatal("UpsertAgentMessage on a closed pool succeeded")
	}
}
