package store

import (
	"context"
	"testing"
	"time"

	"agenthub/internal/schedules"
)

// The schedules store is a cron row the router scans. Two things are derived at
// save time rather than at fire time: next_run from the expression, and the
// manual trigger default, so the scan never has to guess.

func TestSchedulesStoreRoundTrip(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewSchedulesStore(db)
	owner := uniqueName("sched-owner")
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM schedules WHERE owner_id = ?`, owner).Error })

	created, err := store.Create(ctx, &schedules.Schedule{
		Goal:     "summarise yesterday's incidents",
		CronExpr: "0 9 * * *",
		Enabled:  true,
		OwnerID:  owner,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.ID == "" || created.Trigger != "manual" {
		t.Fatalf("Create = %+v", created)
	}
	if created.NextRun == "" {
		t.Fatal("Create did not derive next_run from the expression")
	}
	if created.CreatedAt == "" {
		t.Fatal("Create lost createdAt")
	}

	got, err := store.Get(ctx, created.ID, owner)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got == nil || got.Goal != created.Goal || got.CronExpr != "0 9 * * *" || !got.Enabled {
		t.Fatalf("Get = %+v", got)
	}
	if got.NextRun == "" {
		t.Fatal("Get lost next_run")
	}
	if got, err := store.Get(ctx, created.ID, uniqueName("stranger")); err != nil || got != nil {
		t.Fatalf("Get as a stranger = %+v, %v", got, err)
	}
	if got, err := store.Get(ctx, uniqueID("sched-missing"), owner); err != nil || got != nil {
		t.Fatalf("Get(missing) = %+v, %v", got, err)
	}

	list, err := store.List(ctx, owner)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("List = %+v", list)
	}
	if all, err := store.List(ctx, ""); err != nil || len(all) == 0 {
		t.Fatalf("List(every owner) = %d, %v", len(all), err)
	}

	// An expression the parser rejects still saves: the router marks it invalid
	// on the next scan, which is more useful than a rejected save.
	broken, err := store.Create(ctx, &schedules.Schedule{Goal: "x", CronExpr: "not a cron", OwnerID: owner})
	if err != nil {
		t.Fatalf("Create(invalid cron): %v", err)
	}
	if broken.NextRun != "" {
		t.Fatalf("invalid cron next_run = %q, want empty", broken.NextRun)
	}

	// An update parses the explicit timestamps and keeps them.
	lastRun := time.Now().UTC().Add(-time.Hour).Truncate(time.Second).Format(time.RFC3339)
	nextRun := time.Now().UTC().Add(time.Hour).Truncate(time.Second).Format(time.RFC3339)
	update := &schedules.Schedule{
		ID:         created.ID,
		Goal:       "updated goal",
		Trigger:    "cron",
		CronExpr:   "*/15 * * * *",
		Enabled:    false,
		LastStatus: "ok",
		LastRunAt:  lastRun,
		NextRun:    nextRun,
	}
	updated, err := store.Update(ctx, update, owner)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated == nil || updated.Goal != "updated goal" || updated.LastStatus != "ok" {
		t.Fatalf("Update = %+v", updated)
	}
	if updated.LastRunAt != lastRun || updated.NextRun != nextRun {
		t.Fatalf("timestamps = %q / %q, want %q / %q", updated.LastRunAt, updated.NextRun, lastRun, nextRun)
	}

	// Without an explicit next_run the store recomputes it from the expression,
	// and clears it when the expression is gone.
	recomputed, err := store.Update(ctx, &schedules.Schedule{
		ID: created.ID, Goal: "recomputed", Trigger: "cron", CronExpr: "0 * * * *", Enabled: true, LastStatus: "ok",
	}, owner)
	if err != nil {
		t.Fatalf("Update(recompute): %v", err)
	}
	if recomputed.NextRun == "" {
		t.Fatal("Update did not recompute next_run")
	}
	cleared, err := store.Update(ctx, &schedules.Schedule{
		ID: created.ID, Goal: "no cron", Trigger: "manual", Enabled: false,
	}, owner)
	if err != nil {
		t.Fatalf("Update(clear): %v", err)
	}
	if cleared.NextRun != "" {
		t.Fatalf("next_run after clearing = %q", cleared.NextRun)
	}
	// A malformed explicit timestamp is ignored, so the column keeps its
	// previous value instead of being overwritten with a zero time.
	ignored, err := store.Update(ctx, &schedules.Schedule{
		ID: created.ID, Goal: "bad timestamps", Trigger: "cron", CronExpr: "0 * * * *", LastRunAt: "yesterday",
	}, owner)
	if err != nil {
		t.Fatalf("Update(bad timestamps): %v", err)
	}
	if ignored.LastRunAt != lastRun {
		t.Fatalf("malformed last_run_at replaced the stored one: %q, want %q", ignored.LastRunAt, lastRun)
	}

	// Updating a row the caller does not hold is a miss, not an error.
	if got, err := store.Update(ctx, update, uniqueName("stranger")); err != nil || got != nil {
		t.Fatalf("Update as a stranger = %+v, %v", got, err)
	}

	removed, err := store.Delete(ctx, created.ID, owner)
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if !removed {
		t.Fatal("Delete reported no row")
	}
	if removed, err := store.Delete(ctx, created.ID, owner); err != nil || removed {
		t.Fatalf("Delete(again) = %v, %v", removed, err)
	}
	if removed, err := store.Delete(ctx, broken.ID, uniqueName("stranger")); err != nil || removed {
		t.Fatalf("Delete as a stranger = %v, %v", removed, err)
	}
}

func TestSchedulesStoreReportsDeadPool(t *testing.T) {
	broken := NewSchedulesStore(closedDB(t))
	ctx := context.Background()
	if _, err := broken.List(ctx, "o"); err == nil {
		t.Fatal("List on a closed pool succeeded")
	}
	if _, err := broken.Get(ctx, "s", "o"); err == nil {
		t.Fatal("Get on a closed pool succeeded")
	}
	if _, err := broken.Create(ctx, &schedules.Schedule{Goal: "x", OwnerID: "o"}); err == nil {
		t.Fatal("Create on a closed pool succeeded")
	}
	if _, err := broken.Update(ctx, &schedules.Schedule{ID: "s"}, "o"); err == nil {
		t.Fatal("Update on a closed pool succeeded")
	}
	if _, err := broken.Delete(ctx, "s", "o"); err == nil {
		t.Fatal("Delete on a closed pool succeeded")
	}
}
