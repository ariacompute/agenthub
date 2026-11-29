package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"agenthub/internal/backup"
)

// The backup store is the checkpoint catalogue plus the single schedule row. Two
// shapes drive the cases: a finish must not resurrect a pruned row (it updates
// rather than saves), and an interrupted run must not look like work in progress
// after a restart.

func newTestCheckpoint(prefix, status string) *backup.Checkpoint {
	now := time.Now().UTC().Truncate(time.Second)
	return &backup.Checkpoint{
		ID:         uniqueID(prefix),
		Kind:       backup.KindManual,
		Engine:     backup.EngineNative,
		Status:     status,
		Label:      uniqueName(prefix),
		Path:       "/tmp/backup.dump",
		Checksum:   "sha256:abc",
		Schema:     "035_a2a_peer_contexts.sql",
		SizeBytes:  1024,
		RowCount:   10,
		TableCount: 3,
		DurationMS: 42,
		CreatedAt:  now,
	}
}

func TestBackupStoreRoundTrip(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewBackupStore(db)
	cp := newTestCheckpoint("bkp", backup.StatusRunning)
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM backup_checkpoints WHERE id = ?`, cp.ID).Error })

	if err := store.Create(ctx, cp); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := store.Get(ctx, cp.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ID != cp.ID || got.Status != backup.StatusRunning || got.RowCount != 10 || got.TableCount != 3 {
		t.Fatalf("Get = %+v", got)
	}
	if got.CreatedAt.IsZero() {
		t.Fatal("Get lost created_at")
	}

	if _, err := store.Get(ctx, uniqueID("bkp-missing")); !errors.Is(err, backup.ErrNotFound) {
		t.Fatalf("Get(missing) = %v, want ErrNotFound", err)
	}

	finished := time.Now().UTC().Truncate(time.Second)
	cp.Status = backup.StatusOK
	cp.FinishedAt = &finished
	cp.DurationMS = 99
	if err := store.Finish(ctx, cp); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	got, err = store.Get(ctx, cp.ID)
	if err != nil {
		t.Fatalf("Get after Finish: %v", err)
	}
	if got.Status != backup.StatusOK || got.DurationMS != 99 || got.FinishedAt == nil {
		t.Fatalf("Finish did not land: %+v", got)
	}

	// A late finish for a row that is gone is a no-op, not a resurrection.
	gone := newTestCheckpoint("bkp-gone", backup.StatusRunning)
	if err := store.Finish(ctx, gone); err != nil {
		t.Fatalf("Finish(missing): %v", err)
	}

	list, err := store.List(ctx, 0)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	found := false
	for _, c := range list {
		if c.ID == cp.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("List did not include %s", cp.ID)
	}
	if limited, err := store.List(ctx, 1); err != nil || len(limited) != 1 {
		t.Fatalf("List(limit=1) = %+v, %v", limited, err)
	}

	last, err := store.LastSuccess(ctx)
	if err != nil {
		t.Fatalf("LastSuccess: %v", err)
	}
	if last == nil || last.ID == "" {
		t.Fatal("LastSuccess returned nothing after a successful checkpoint")
	}

	if err := store.Delete(ctx, cp.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := store.Get(ctx, cp.ID); !errors.Is(err, backup.ErrNotFound) {
		t.Fatalf("Get(deleted) = %v, want ErrNotFound", err)
	}
}

func TestBackupStoreMarksInterruptedRuns(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewBackupStore(db)

	stale := newTestCheckpoint("bkp-stale", backup.StatusRunning)
	stale.CreatedAt = time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	fresh := newTestCheckpoint("bkp-fresh", backup.StatusRunning)
	fresh.CreatedAt = time.Now().UTC().Truncate(time.Second)
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM backup_checkpoints WHERE id IN (?, ?)`, stale.ID, fresh.ID).Error
	})
	if err := store.Create(ctx, stale); err != nil {
		t.Fatalf("Create stale: %v", err)
	}
	if err := store.Create(ctx, fresh); err != nil {
		t.Fatalf("Create fresh: %v", err)
	}

	n, err := store.MarkInterrupted(ctx, time.Now().UTC().Add(-time.Hour))
	if err != nil {
		t.Fatalf("MarkInterrupted: %v", err)
	}
	if n < 1 {
		t.Fatalf("MarkInterrupted = %d rows, want the stale run", n)
	}
	got, err := store.Get(ctx, stale.ID)
	if err != nil {
		t.Fatalf("Get stale: %v", err)
	}
	if got.Status != backup.StatusInterrupted || got.ErrorCode != "backup_interrupted" || got.FinishedAt == nil {
		t.Fatalf("stale run = %+v", got)
	}
	got, err = store.Get(ctx, fresh.ID)
	if err != nil {
		t.Fatalf("Get fresh: %v", err)
	}
	if got.Status != backup.StatusRunning {
		t.Fatalf("fresh run = %+v, want it left alone", got)
	}
}

func TestBackupStoreValidatesInput(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewBackupStore(db)
	if err := store.Create(ctx, nil); err == nil {
		t.Fatal("Create(nil) succeeded")
	}
	if err := store.Create(ctx, &backup.Checkpoint{Kind: backup.KindManual}); err == nil {
		t.Fatal("Create without an id succeeded")
	}
	if err := store.Finish(ctx, nil); err == nil {
		t.Fatal("Finish(nil) succeeded")
	}
	if err := store.Finish(ctx, &backup.Checkpoint{}); err == nil {
		t.Fatal("Finish without an id succeeded")
	}
}

// The schedule is one row seeded by the migration. A database that predates the
// seed answers "no schedule" rather than an error, and SaveSchedule recreates it.
func TestBackupStoreScheduleUpsert(t *testing.T) {
	db := freshSchemaDB(t)
	ctx := context.Background()
	store := NewBackupStore(db)

	sched, err := store.LoadSchedule(ctx)
	if err != nil {
		t.Fatalf("LoadSchedule: %v", err)
	}
	if sched == nil || sched.Mode != backup.ModeOff {
		t.Fatalf("seeded schedule = %+v", sched)
	}

	want := backup.Schedule{
		Mode:       backup.ModeInterval,
		Enabled:    true,
		Interval:   90 * time.Minute,
		DailyTime:  "04:30",
		Timezone:   "Asia/Shanghai",
		CronExpr:   "0 */3 * * *",
		KeepLast:   5,
		MaxAgeDays: 14,
	}
	if err := store.SaveSchedule(ctx, want, "tester"); err != nil {
		t.Fatalf("SaveSchedule: %v", err)
	}
	got, err := store.LoadSchedule(ctx)
	if err != nil {
		t.Fatalf("LoadSchedule after save: %v", err)
	}
	if got.Mode != want.Mode || !got.Enabled || got.Interval != want.Interval || got.KeepLast != 5 || got.Timezone != "Asia/Shanghai" {
		t.Fatalf("schedule = %+v", got)
	}
	var updatedBy string
	if err := db.Raw(`SELECT updated_by FROM backup_schedules WHERE id = 'default'`).Scan(&updatedBy).Error; err != nil {
		t.Fatalf("read updated_by: %v", err)
	}
	if updatedBy != "tester" {
		t.Fatalf("updated_by = %q", updatedBy)
	}

	// A database without the seed row is not an error: the console shows the
	// defaults and the first save creates the row.
	if err := db.Exec(`DELETE FROM backup_schedules`).Error; err != nil {
		t.Fatalf("delete schedule: %v", err)
	}
	if got, err := store.LoadSchedule(ctx); err != nil || got != nil {
		t.Fatalf("LoadSchedule(no row) = %+v, %v", got, err)
	}
	if err := store.SaveSchedule(ctx, want, "tester"); err != nil {
		t.Fatalf("SaveSchedule(create): %v", err)
	}
	if got, err := store.LoadSchedule(ctx); err != nil || got == nil || got.Mode != want.Mode {
		t.Fatalf("LoadSchedule(recreated) = %+v, %v", got, err)
	}
}

// A pristine schema has no checkpoint at all: LastSuccess must say "never" and
// List must answer an empty slice, not nil.
func TestBackupStoreOnEmptyCatalogue(t *testing.T) {
	db := freshSchemaDB(t)
	ctx := context.Background()
	store := NewBackupStore(db)

	last, err := store.LastSuccess(ctx)
	if err != nil || last != nil {
		t.Fatalf("LastSuccess(empty) = %+v, %v", last, err)
	}
	list, err := store.List(ctx, 10)
	if err != nil {
		t.Fatalf("List(empty): %v", err)
	}
	if list == nil || len(list) != 0 {
		t.Fatalf("List(empty) = %#v", list)
	}
	n, err := store.MarkInterrupted(ctx, time.Now().UTC())
	if err != nil || n != 0 {
		t.Fatalf("MarkInterrupted(empty) = %d, %v", n, err)
	}
}

func TestBackupStoreReportsDeadPool(t *testing.T) {
	broken := NewBackupStore(closedDB(t))
	ctx := context.Background()
	cp := newTestCheckpoint("bkp-dead", backup.StatusOK)

	if err := broken.Create(ctx, cp); err == nil {
		t.Fatal("Create on a closed pool succeeded")
	}
	if err := broken.Finish(ctx, cp); err == nil {
		t.Fatal("Finish on a closed pool succeeded")
	}
	if _, err := broken.Get(ctx, "x"); err == nil {
		t.Fatal("Get on a closed pool succeeded")
	}
	if _, err := broken.List(ctx, 1); err == nil {
		t.Fatal("List on a closed pool succeeded")
	}
	if err := broken.Delete(ctx, "x"); err == nil {
		t.Fatal("Delete on a closed pool succeeded")
	}
	// LastSuccess swallows a real failure as "nothing to report"; the contract
	// is that a damaged catalogue must not take the console down with it.
	if got, err := broken.LastSuccess(ctx); err != nil || got != nil {
		t.Fatalf("LastSuccess on a closed pool = %+v, %v", got, err)
	}
	if _, err := broken.MarkInterrupted(ctx, time.Now()); err == nil {
		t.Fatal("MarkInterrupted on a closed pool succeeded")
	}
	if _, err := broken.LoadSchedule(ctx); err == nil {
		t.Fatal("LoadSchedule on a closed pool succeeded")
	}
	if err := broken.SaveSchedule(ctx, backup.DefaultSchedule(), "x"); err == nil {
		t.Fatal("SaveSchedule on a closed pool succeeded")
	}
}
