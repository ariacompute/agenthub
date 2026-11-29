package store

import (
	"context"
	"testing"

	"agenthub/internal/a2a"
	"agenthub/internal/hub"
)

// The push repository is the audit trail of every terminal callback: append is
// deduplicated by nothing (a task may be called back twice), list is oldest
// first so it matches the in-memory notifier it replaced, and prune keeps a
// bounded window per task.

func TestPushRepositoryAppendsListsAndPrunes(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	repo := NewPushRepository(db)
	taskID := newTaskRow(t, db, uniqueName("push-owner"))
	otherID := newTaskRow(t, db, uniqueName("push-other"))
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM push_records WHERE task_id IN (?, ?)`, taskID, otherID).Error
	})

	for i := 0; i < 3; i++ {
		if err := repo.Append(ctx, hub.PushRecord{
			TaskID: taskID,
			URL:    "https://callbacks.example/hook",
			State:  a2a.TaskStateCompleted,
			Config: a2a.PushNotificationConfig{URL: "https://callbacks.example/hook", Token: "t"},
		}); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}
	if err := repo.Append(ctx, hub.PushRecord{
		TaskID: otherID,
		URL:    "https://callbacks.example/other",
		State:  a2a.TaskStateFailed,
		Config: a2a.PushNotificationConfig{URL: "https://callbacks.example/other"},
	}); err != nil {
		t.Fatalf("Append other: %v", err)
	}

	got, err := repo.List(ctx, taskID, 0)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("List = %d rows, want 3", len(got))
	}
	if got[0].State != a2a.TaskStateCompleted || got[0].Config.Token != "t" {
		t.Fatalf("List row = %+v", got[0])
	}
	if limited, err := repo.List(ctx, taskID, 1); err != nil || len(limited) != 1 {
		t.Fatalf("List(limit=1) = %+v, %v", limited, err)
	}
	// An empty task id means every task.
	all, err := repo.List(ctx, "", 0)
	if err != nil {
		t.Fatalf("List all: %v", err)
	}
	if len(all) < 4 {
		t.Fatalf("List all = %d rows, want at least 4", len(all))
	}

	if err := repo.Prune(ctx, 1); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	left, err := repo.List(ctx, taskID, 0)
	if err != nil {
		t.Fatalf("List after Prune: %v", err)
	}
	if len(left) != 1 {
		t.Fatalf("Prune left %d rows for the task, want 1", len(left))
	}
	if other, err := repo.List(ctx, otherID, 0); err != nil || len(other) != 1 {
		t.Fatalf("Prune touched another task: %+v, %v", other, err)
	}
}

func TestPushRepositoryValidatesInput(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	repo := NewPushRepository(db)

	if err := repo.Append(ctx, hub.PushRecord{URL: "https://x"}); err == nil {
		t.Fatal("Append without a task id succeeded")
	}
	if err := repo.Prune(ctx, 0); err == nil {
		t.Fatal("Prune(0) succeeded")
	}
	if err := repo.Prune(ctx, -5); err == nil {
		t.Fatal("Prune(negative) succeeded")
	}
}

// A receipt whose config no longer decodes must fail the read instead of
// returning a zero config that looks like "no callback".
func TestPushRepositoryReportsUndecodableConfig(t *testing.T) {
	db := openGovernanceDB(t)
	repo := NewPushRepository(db)
	taskID := newTaskRow(t, db, uniqueName("push-broken"))
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM push_records WHERE task_id = ?`, taskID).Error })

	if err := db.Exec(
		`INSERT INTO push_records (task_id, url, state, config) VALUES (?, 'https://x', 'failed', '{"url":42}'::jsonb)`,
		taskID).Error; err != nil {
		t.Fatalf("insert broken record: %v", err)
	}
	if _, err := repo.List(context.Background(), taskID, 0); err == nil {
		t.Fatal("List accepted an undecodable config")
	}
}

func TestPushRepositoryReportsDeadPool(t *testing.T) {
	broken := NewPushRepository(closedDB(t))
	ctx := context.Background()
	if err := broken.Append(ctx, hub.PushRecord{TaskID: "t", URL: "https://x"}); err == nil {
		t.Fatal("Append on a closed pool succeeded")
	}
	if _, err := broken.List(ctx, "", 0); err == nil {
		t.Fatal("List on a closed pool succeeded")
	}
	if err := broken.Prune(ctx, 1); err == nil {
		t.Fatal("Prune on a closed pool succeeded")
	}
}
