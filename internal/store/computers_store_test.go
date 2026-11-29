package store

import (
	"context"
	"testing"
	"time"

	"agenthub/internal/computers"
)

// The computers store is the console's view of the browser sessions a run
// leased. It is owner scoped, and the kind/status defaults are what keep a
// half-filled create from producing a row the console cannot render.

func TestComputersStoreRoundTrip(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewComputersStore(db)
	owner := uniqueName("comp-owner")
	expires := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	c := &computers.Computer{
		OwnerID:    owner,
		AgentID:    "demo-agent",
		Kind:       computers.KindBrowser,
		SessionRef: "session-1",
		Provider:   "local",
		LeaseID:    "lease-1",
		NodeID:     "node-1",
		ExpiresAt:  expires.Format(time.RFC3339),
		Status:     "running",
		LastAction: "opened https://example.test",
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM computers WHERE owner_id = ?`, owner).Error })

	created, err := store.Create(ctx, c)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.ID == "" || created.Kind != computers.KindBrowser || created.Status != "running" {
		t.Fatalf("Create = %+v", created)
	}
	if created.ExpiresAt != c.ExpiresAt {
		t.Fatalf("expiresAt = %q, want %q", created.ExpiresAt, c.ExpiresAt)
	}
	if created.CreatedAt == "" {
		t.Fatal("Create lost createdAt")
	}

	got, err := store.Get(ctx, created.ID, owner)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got == nil || got.ID != created.ID || got.SessionRef != "session-1" || got.ExpiresAt != c.ExpiresAt {
		t.Fatalf("Get = %+v", got)
	}
	if got, err := store.Get(ctx, created.ID, uniqueName("stranger")); err != nil || got != nil {
		t.Fatalf("Get as a stranger = %+v, %v", got, err)
	}
	if got, err := store.Get(ctx, uniqueID("comp-missing"), owner); err != nil || got != nil {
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

	// A half-filled create gets the console's defaults.
	bare, err := store.Create(ctx, &computers.Computer{OwnerID: owner})
	if err != nil {
		t.Fatalf("Create(bare): %v", err)
	}
	if bare.Kind != computers.KindBrowser || bare.Status != "idle" {
		t.Fatalf("defaults = %+v", bare)
	}
	if bare.ExpiresAt != "" {
		t.Fatalf("bare expiresAt = %q, want empty", bare.ExpiresAt)
	}

	// An update that clears the expiry writes NULL, not the year 1.
	update := &computers.Computer{
		ID:         created.ID,
		SessionRef: "session-2",
		Provider:   "local",
		LeaseID:    "lease-2",
		NodeID:     "node-2",
		Status:     "idle",
		LastAction: "closed",
	}
	updated, err := store.Update(ctx, update, owner)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated == nil || updated.SessionRef != "session-2" || updated.ExpiresAt != "" || updated.Status != "idle" {
		t.Fatalf("Update = %+v", updated)
	}
	// Updating somebody else's row answers nothing, and touches nothing.
	if got, err := store.Update(ctx, update, uniqueName("stranger")); err != nil || got != nil {
		t.Fatalf("Update as a stranger = %+v, %v", got, err)
	}

	if err := store.Delete(ctx, created.ID, owner); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got, err := store.Get(ctx, created.ID, owner); err != nil || got != nil {
		t.Fatalf("Get(deleted) = %+v, %v", got, err)
	}
	// Deleting somebody else's row is a silent no-op, not an error.
	if err := store.Delete(ctx, bare.ID, uniqueName("stranger")); err != nil {
		t.Fatalf("Delete as a stranger: %v", err)
	}
}

func TestParseTimePtr(t *testing.T) {
	if got := parseTimePtr(""); got != nil {
		t.Fatalf("parseTimePtr(\"\") = %v", got)
	}
	if got := parseTimePtr("not-a-time"); got != nil {
		t.Fatalf("parseTimePtr(invalid) = %v", got)
	}
	at := time.Now().UTC().Truncate(time.Second)
	got := parseTimePtr(at.Format(time.RFC3339))
	if got == nil || !got.Equal(at) {
		t.Fatalf("parseTimePtr(valid) = %v, want %v", got, at)
	}
}

func TestComputersStoreReportsDeadPool(t *testing.T) {
	broken := NewComputersStore(closedDB(t))
	ctx := context.Background()
	if _, err := broken.List(ctx, "o"); err == nil {
		t.Fatal("List on a closed pool succeeded")
	}
	if _, err := broken.Get(ctx, "c", "o"); err == nil {
		t.Fatal("Get on a closed pool succeeded")
	}
	if _, err := broken.Create(ctx, &computers.Computer{OwnerID: "o"}); err == nil {
		t.Fatal("Create on a closed pool succeeded")
	}
	if _, err := broken.Update(ctx, &computers.Computer{ID: "c"}, "o"); err == nil {
		t.Fatal("Update on a closed pool succeeded")
	}
	if err := broken.Delete(ctx, "c", "o"); err == nil {
		t.Fatal("Delete on a closed pool succeeded")
	}
}
