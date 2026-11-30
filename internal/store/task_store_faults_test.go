package store

import (
	"context"
	"errors"
	"testing"

	"gorm.io/gorm"

	"agenthub/internal/a2a"
	"agenthub/internal/hub"
	"agenthub/internal/identity"
)

// The task repository is the widest surface in the package: a create writes a
// row, a read joins the artifact table, and the state machine re-reads after a
// conditional update. The cases below fail one statement at a time so every
// "the database refused this step" branch is reached on its own.

func TestTaskStoreCreateRefusesUnencodableValues(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := taskOwnerCtx(uniqueName("task-create"))
	repo := NewTaskRepository(db)

	cases := []struct {
		name string
		task *a2a.Task
	}{
		{"history", &a2a.Task{ID: uniqueID("task"), History: []a2a.Message{{Role: "user", Metadata: metaWithNaN()}}}},
		{"metadata", &a2a.Task{ID: uniqueID("task"), Metadata: metaWithNaN()}},
		{"status message", &a2a.Task{ID: uniqueID("task"), Status: a2a.TaskStatus{Message: &a2a.Message{Role: "agent", Metadata: metaWithNaN()}}}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if err := repo.Create(ctx, tc.task); err == nil {
				t.Fatalf("Create encoded a %s that json cannot represent", tc.name)
			}
		})
	}
}

func TestTaskStoreReadStatementFailures(t *testing.T) {
	ctx := taskOwnerCtx(uniqueName("task-read"))

	t.Run("get task", func(t *testing.T) {
		db := openGovernanceDB(t)
		expectStatementFault(t, db, "query", 1, func() error {
			_, err := NewTaskRepository(db).Get(ctx, uniqueID("task"))
			return err
		})
	})

	t.Run("get artifacts", func(t *testing.T) {
		db := openGovernanceDB(t)
		id := newTaskRow(t, db, identity.Owner(ctx))
		expectStatementFault(t, db, "query", 2, func() error {
			_, err := NewTaskRepository(db).Get(ctx, id)
			return err
		})
	})

	t.Run("list tasks", func(t *testing.T) {
		db := openGovernanceDB(t)
		expectStatementFault(t, db, "query", 1, func() error {
			_, err := NewTaskRepository(db).List(ctx)
			return err
		})
	})

	t.Run("list artifacts", func(t *testing.T) {
		db := openGovernanceDB(t)
		newTaskRow(t, db, identity.Owner(ctx))
		expectStatementFault(t, db, "query", 2, func() error {
			_, err := NewTaskRepository(db).List(ctx)
			return err
		})
	})

	t.Run("list state", func(t *testing.T) {
		db := openGovernanceDB(t)
		repo := NewTaskRepository(db).(*taskRepository)
		expectStatementFault(t, db, "query", 1, func() error {
			_, err := repo.ListState(ctx, a2a.TaskStateSubmitted)
			return err
		})
	})

	t.Run("spans", func(t *testing.T) {
		db := openGovernanceDB(t)
		expectStatementFault(t, db, "query", 1, func() error {
			_, err := NewTaskRepository(db).Spans(ctx, uniqueID("task"))
			return err
		})
	})
}

func TestTaskStoreRefusesUndecodableRows(t *testing.T) {
	// Every jsonb column the mapper decodes gets one row that holds valid JSON
	// of the wrong shape: the list must report it rather than render a task with
	// silently empty history or artifacts.
	//
	// The rows live in a schema of this test's own. TaskStore.List with an
	// empty owner reads every task and artifact, so poisoning a row on the
	// deployed table makes a concurrent tests/integration_test.go listing fail
	// with an error that names neither this case nor the column (measured:
	// "cannot unmarshal array into Go value of type a2a.Message" and the same
	// message for map[string]interface{}). A private schema ends it at the
	// source.
	db := freshSchemaDB(t)
	cases := []struct {
		name  string
		setup func(t *testing.T, db *gorm.DB, taskID, owner string)
		read  func(repo hub.TaskRepository, ctx context.Context, taskID string) error
	}{
		{
			name: "artifact parts",
			setup: func(t *testing.T, db *gorm.DB, taskID, owner string) {
				execSQL(t, db, `INSERT INTO task_artifacts (task_id, artifact_id, parts, metadata) VALUES (?, 'a', '{}'::jsonb, '[]'::jsonb)`, taskID)
			},
			read: func(repo hub.TaskRepository, ctx context.Context, taskID string) error {
				// Get walks artifacts through the per-task read, List through the
				// page read; both mappers must refuse the row.
				if _, err := repo.Get(ctx, taskID); err == nil {
					return nil
				}
				_, err := repo.List(ctx)
				return err
			},
		},
		{
			name: "artifact metadata",
			setup: func(t *testing.T, db *gorm.DB, taskID, owner string) {
				execSQL(t, db, `INSERT INTO task_artifacts (task_id, artifact_id, parts, metadata) VALUES (?, 'a', '[]'::jsonb, '[]'::jsonb)`, taskID)
			},
			read: func(repo hub.TaskRepository, ctx context.Context, taskID string) error {
				if _, err := repo.Get(ctx, taskID); err == nil {
					return nil
				}
				_, err := repo.List(ctx)
				return err
			},
		},
		{
			name: "task status message",
			setup: func(t *testing.T, db *gorm.DB, taskID, owner string) {
				execSQL(t, db, `UPDATE tasks SET status_message = '[]'::jsonb WHERE id = ?`, taskID)
			},
			read: func(repo hub.TaskRepository, ctx context.Context, taskID string) error {
				_, err := repo.List(ctx)
				return err
			},
		},
		{
			name: "task history",
			setup: func(t *testing.T, db *gorm.DB, taskID, owner string) {
				execSQL(t, db, `UPDATE tasks SET history = '"not a list"'::jsonb WHERE id = ?`, taskID)
			},
			read: func(repo hub.TaskRepository, ctx context.Context, taskID string) error {
				_, err := repo.List(ctx)
				return err
			},
		},
		{
			name: "task metadata",
			setup: func(t *testing.T, db *gorm.DB, taskID, owner string) {
				execSQL(t, db, `UPDATE tasks SET metadata = '[]'::jsonb WHERE id = ?`, taskID)
			},
			read: func(repo hub.TaskRepository, ctx context.Context, taskID string) error {
				_, err := repo.List(ctx)
				return err
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			owner := uniqueName("task-poison")
			ctx := taskOwnerCtx(owner)
			taskID := newTaskRow(t, db, owner)
			tc.setup(t, db, taskID, owner)

			if err := tc.read(NewTaskRepository(db), ctx, taskID); err == nil {
				t.Fatalf("%s decoded without an error", tc.name)
			}
		})
	}
}

func TestTaskStoreSetStateRefusesAnUnencodableMessage(t *testing.T) {
	db := openGovernanceDB(t)
	owner := uniqueName("task-state-msg")
	ctx := taskOwnerCtx(owner)
	taskID := newTaskRow(t, db, owner)
	_, err := NewTaskRepository(db).SetState(ctx, taskID, a2a.TaskStateSubmitted, a2a.TaskStateWorking,
		&a2a.Message{Role: "agent", Metadata: metaWithNaN()})
	if err == nil {
		t.Fatal("SetState encoded a status message json cannot represent")
	}
}

func TestTaskStoreArtifactAndHistoryDecodeFailures(t *testing.T) {
	// "append to undecodable history" leaves a wrong-shape jsonb document on
	// the row. Keep it in a private schema so a system-scoped List in another
	// package cannot trip over it.
	db := freshSchemaDB(t)
	owner := uniqueName("task-append")
	ctx := taskOwnerCtx(owner)
	repo := NewTaskRepository(db).(*taskRepository)
	taskID := newTaskRow(t, db, owner)

	t.Run("add artifact parts", func(t *testing.T) {
		_, err := repo.AddArtifact(ctx, taskID, a2a.Artifact{
			ArtifactID: "a1",
			Parts:      []a2a.Part{{Type: "data", Data: metaWithNaN()}},
		})
		if err == nil {
			t.Fatal("AddArtifact encoded a part json cannot represent")
		}
	})

	t.Run("add artifact metadata", func(t *testing.T) {
		_, err := repo.AddArtifact(ctx, taskID, a2a.Artifact{ArtifactID: "a2", Metadata: metaWithNaN()})
		if err == nil {
			t.Fatal("AddArtifact encoded metadata json cannot represent")
		}
	})

	t.Run("add history", func(t *testing.T) {
		// The stored history is fine; the message being appended is not.
		execSQL(t, db, `UPDATE tasks SET history = '[]'::jsonb WHERE id = ?`, taskID)
		err := repo.AppendHistory(ctx, taskID, a2a.Message{Role: "user", Metadata: metaWithNaN()})
		if err == nil {
			t.Fatal("AppendHistory encoded a message json cannot represent")
		}
	})

	t.Run("append to undecodable history", func(t *testing.T) {
		execSQL(t, db, `UPDATE tasks SET history = '"not a list"'::jsonb WHERE id = ?`, taskID)
		err := repo.AppendHistory(ctx, taskID, a2a.Message{Role: "user"})
		if err == nil {
			t.Fatal("AppendHistory decoded a string into a message list")
		}
	})
}

func TestTaskStoreStatementFailures(t *testing.T) {
	// Each case owns a pool and a task: the owner context scopes the reads, and
	// the rows are removed by the same cleanup the helper installs.
	owner := uniqueName("task-fault")
	ctx := taskOwnerCtx(owner)

	cases := []struct {
		name   string
		family string
		n      int
		setup  func(t *testing.T, db *gorm.DB, repo *taskRepository, taskID string)
		run    func(repo *taskRepository, ctx context.Context, taskID string) error
	}{
		{
			name:   "set state update",
			family: "update", n: 1,
			run: func(repo *taskRepository, ctx context.Context, taskID string) error {
				_, err := repo.SetState(ctx, taskID, a2a.TaskStateSubmitted, a2a.TaskStateWorking, nil)
				return err
			},
		},
		{
			name:   "set state existence check",
			family: "query", n: 1,
			run: func(repo *taskRepository, ctx context.Context, taskID string) error {
				// A wrong "from" state matches no row, so the conditional update
				// falls through to the existence check.
				_, err := repo.SetState(ctx, taskID, a2a.TaskStateCanceled, a2a.TaskStateWorking, nil)
				return err
			},
		},
		{
			name:   "add artifact existence check",
			family: "query", n: 1,
			run: func(repo *taskRepository, ctx context.Context, taskID string) error {
				_, err := repo.AddArtifact(ctx, taskID, a2a.Artifact{ArtifactID: "x"})
				return err
			},
		},
		{
			name:   "add artifact insert",
			family: "create", n: 1,
			run: func(repo *taskRepository, ctx context.Context, taskID string) error {
				_, err := repo.AddArtifact(ctx, taskID, a2a.Artifact{ArtifactID: "x"})
				return err
			},
		},
		{
			name:   "append history read",
			family: "query", n: 1,
			run: func(repo *taskRepository, ctx context.Context, taskID string) error {
				return repo.AppendHistory(ctx, taskID, a2a.Message{Role: "user"})
			},
		},
		{
			name:   "pending read",
			family: "query", n: 1,
			run: func(repo *taskRepository, ctx context.Context, taskID string) error {
				_, err := repo.Pending(ctx, taskID)
				return err
			},
		},
		{
			name:   "push read",
			family: "query", n: 1,
			run: func(repo *taskRepository, ctx context.Context, taskID string) error {
				_, err := repo.Push(ctx, taskID)
				return err
			},
		},
		{
			name:   "clear terminal delete",
			family: "delete", n: 1,
			run: func(repo *taskRepository, ctx context.Context, taskID string) error {
				_, _, err := repo.ClearTerminal(ctx)
				return err
			},
		},
		{
			name:   "clear terminal count",
			family: "query", n: 1,
			run: func(repo *taskRepository, ctx context.Context, taskID string) error {
				_, _, err := repo.ClearTerminal(ctx)
				return err
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			db := openGovernanceDB(t)
			repo := NewTaskRepository(db).(*taskRepository)
			taskID := newTaskRow(t, db, owner)
			if tc.setup != nil {
				tc.setup(t, db, repo, taskID)
			}
			expectStatementFault(t, db, tc.family, tc.n, func() error {
				return tc.run(repo, ctx, taskID)
			})
		})
	}
}

func TestTaskStorePendingToleratesAnUndecodablePeer(t *testing.T) {
	db := openGovernanceDB(t)
	owner := uniqueName("task-peer")
	ctx := taskOwnerCtx(owner)
	taskID := newTaskRow(t, db, owner)
	// A peer column written by a build that stored something else: the read
	// must fall back to "asked locally" and keep the prompt.
	execSQL(t, db, `INSERT INTO task_pending (task_id, prompt, asked_at, peer) VALUES (?, 'go on?', 'now', '[]'::jsonb)`, taskID)
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM task_pending WHERE task_id = ?`, taskID).Error })

	pending, err := NewTaskRepository(db).Pending(ctx, taskID)
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	if pending == nil || pending.Prompt != "go on?" {
		t.Fatalf("Pending = %+v", pending)
	}
	// The peer may be a zero value (json allocated it before failing) but it
	// must not claim an address the resume path would call.
	if pending.Peer != nil && (pending.Peer.TaskID != "" || pending.Peer.Endpoint != "") {
		t.Fatalf("Pending.Peer = %+v, want no usable address", pending.Peer)
	}
}

func TestTaskStorePushRefusesAnUndecodableConfig(t *testing.T) {
	db := openGovernanceDB(t)
	owner := uniqueName("task-push")
	ctx := taskOwnerCtx(owner)
	taskID := newTaskRow(t, db, owner)
	execSQL(t, db, `INSERT INTO task_push (task_id, config) VALUES (?, '[]'::jsonb)`, taskID)
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM task_push WHERE task_id = ?`, taskID).Error })

	if _, err := NewTaskRepository(db).Push(ctx, taskID); err == nil {
		t.Fatal("Push decoded an array into the callback config")
	}
}

func TestTaskStoreExistsReportsAReadFailure(t *testing.T) {
	db := openGovernanceDB(t)
	repo := NewTaskRepository(db).(*taskRepository)
	ctx := taskOwnerCtx(uniqueName("task-exists"))
	expectStatementFault(t, db, "query", 1, func() error {
		_, err := repo.exists(db, ctx, uniqueID("task"))
		return err
	})
}

func TestTaskStoreStateConflicts(t *testing.T) {
	// The conditional update matching zero rows has two outcomes, and both are
	// errors the caller distinguishes: gone, or advanced by another writer.
	db := openGovernanceDB(t)
	owner := uniqueName("task-conflict")
	ctx := taskOwnerCtx(owner)
	repo := NewTaskRepository(db)
	taskID := newTaskRow(t, db, owner)
	// The row is submitted; asking to move it from "working" is the conflict.
	if _, err := repo.SetState(ctx, taskID, a2a.TaskStateWorking, a2a.TaskStateCompleted, nil); !errors.Is(err, hub.ErrStateConflict) {
		t.Fatalf("SetState(conflict) = %v, want ErrStateConflict", err)
	}
	if _, err := repo.SetState(ctx, uniqueID("task"), a2a.TaskStateWorking, a2a.TaskStateCompleted, nil); !errors.Is(err, hub.ErrTaskNotFound) {
		t.Fatalf("SetState(missing) = %v, want ErrTaskNotFound", err)
	}
}
