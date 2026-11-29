package store

import (
	"context"
	"testing"
	"time"

	"agenthub/internal/hub"
)

// The event repository is the replay log behind the SSE stream. Two properties
// matter: a redelivered frame with the same (task_id, seq) is ignored instead of
// failing the writer, and the columns win over the decoded payload so a row
// written before a field existed still replays coherently.

func TestEventRepositoryAppendsAndReplays(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	repo := NewEventRepository(db)
	taskID := newTaskRow(t, db, uniqueName("evt-owner"))
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM events WHERE task_id = ?`, taskID).Error })

	first := hub.Event{Seq: 1, TaskID: taskID, Kind: "status", At: time.Now().UTC().Format(time.RFC3339)}
	first.Status = nil
	if err := repo.Append(ctx, first); err != nil {
		t.Fatalf("Append: %v", err)
	}
	// A replayed frame carries the same seq: ignored, not fatal.
	if err := repo.Append(ctx, first); err != nil {
		t.Fatalf("Append (replay): %v", err)
	}
	second := hub.Event{
		Seq:    2,
		TaskID: taskID,
		Kind:   "artifact",
		At:     time.Now().UTC().Format(time.RFC3339),
	}
	if err := repo.Append(ctx, second); err != nil {
		t.Fatalf("Append second: %v", err)
	}

	got, err := repo.Since(ctx, taskID, 0, 0)
	if err != nil {
		t.Fatalf("Since: %v", err)
	}
	if len(got) != 2 || got[0].Seq != 1 || got[1].Seq != 2 {
		t.Fatalf("Since = %+v", got)
	}
	if got[0].Kind != "status" || got[1].Kind != "artifact" || got[1].TaskID != taskID {
		t.Fatalf("replayed frames = %+v", got)
	}

	after, err := repo.Since(ctx, taskID, 1, 10)
	if err != nil {
		t.Fatalf("Since(after=1): %v", err)
	}
	if len(after) != 1 || after[0].Seq != 2 {
		t.Fatalf("Since(after=1) = %+v", after)
	}
	if none, err := repo.Since(ctx, taskID, 2, 1); err != nil || len(none) != 0 {
		t.Fatalf("Since(after=2) = %+v, %v", none, err)
	}

	max, err := repo.MaxSeq(ctx)
	if err != nil {
		t.Fatalf("MaxSeq: %v", err)
	}
	if max < 2 {
		t.Fatalf("MaxSeq = %d, want at least 2", max)
	}
}

// A payload that no longer decodes must surface as an error rather than a frame
// with a zeroed identity.
func TestEventRepositoryReportsUndecodablePayload(t *testing.T) {
	db := openGovernanceDB(t)
	repo := NewEventRepository(db)
	taskID := newTaskRow(t, db, uniqueName("evt-broken"))
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM events WHERE task_id = ?`, taskID).Error })

	if err := db.Exec(
		`INSERT INTO events (seq, task_id, kind, at, payload) VALUES (?, ?, 'status', '', '{"seq":"not-a-number"}'::jsonb)`,
		int64(1), taskID).Error; err != nil {
		t.Fatalf("insert broken event: %v", err)
	}
	if _, err := repo.Since(context.Background(), taskID, 0, 10); err == nil {
		t.Fatal("Since accepted an undecodable payload")
	}
}

// NewJSONField refuses NaN, and a frame that carries one is rejected before the
// insert rather than half written.
func TestEventRepositoryRefusesUnencodableFrame(t *testing.T) {
	db := openGovernanceDB(t)
	repo := NewEventRepository(db)
	taskID := newTaskRow(t, db, uniqueName("evt-nan"))
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM events WHERE task_id = ?`, taskID).Error })

	ev := hub.Event{Seq: 1, TaskID: taskID, Kind: "status"}
	status := taskStatusWithNaN()
	ev.Status = &status
	if err := repo.Append(context.Background(), ev); err == nil {
		t.Fatal("Append accepted a frame that cannot be encoded")
	}
}

func TestEventRepositoryReportsDeadPool(t *testing.T) {
	broken := NewEventRepository(closedDB(t))
	ctx := context.Background()
	if err := broken.Append(ctx, hub.Event{Seq: 1, TaskID: "t"}); err == nil {
		t.Fatal("Append on a closed pool succeeded")
	}
	if _, err := broken.Since(ctx, "t", 0, 0); err == nil {
		t.Fatal("Since on a closed pool succeeded")
	}
	if _, err := broken.MaxSeq(ctx); err == nil {
		t.Fatal("MaxSeq on a closed pool succeeded")
	}
}
