package store

import (
	"context"
	"testing"
	"time"

	"agenthub/internal/identity"
)

// The A2A conversation cache is small but it is still a table under forced row
// level security, so it is exercised against a real database: the round trip,
// the upsert that keeps one row per conversation, the owner isolation and the
// retention sweep that keeps the table from growing forever.

func TestPeerContextRepositoryRoundTripsOneConversation(t *testing.T) {
	db := openGovernanceDB(t)
	repo := NewPeerContextRepository(db)
	owner := uniqueName("peer-owner")
	resource := uniqueName("agent")
	ctx := taskOwnerCtx(owner)
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM a2a_peer_contexts WHERE resource_id = ?`, resource).Error })

	// Nothing remembered yet is a miss, not an error: every first turn of a
	// conversation starts here.
	if got, err := repo.Get(ctx, resource, "thread-1"); err != nil || got != "" {
		t.Fatalf("Get before any turn = %q, %v", got, err)
	}
	if err := repo.Upsert(ctx, resource, "thread-1", "ctx-1"); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if got, err := repo.Get(ctx, resource, "thread-1"); err != nil || got != "ctx-1" {
		t.Fatalf("Get = %q, %v", got, err)
	}
	// A second turn in the same conversation replaces the address instead of
	// stacking a row.
	if err := repo.Upsert(ctx, resource, "thread-1", "ctx-2"); err != nil {
		t.Fatalf("Upsert again: %v", err)
	}
	if got, err := repo.Get(ctx, resource, "thread-1"); err != nil || got != "ctx-2" {
		t.Fatalf("Get after a new address = %q, %v", got, err)
	}
	var rows int64
	if err := db.Table("a2a_peer_contexts").Where("resource_id = ?", resource).Count(&rows).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if rows != 1 {
		t.Fatalf("rows = %d, want one per conversation", rows)
	}
	// Another conversation with the same agent is a different context.
	if err := repo.Upsert(ctx, resource, "thread-2", "ctx-9"); err != nil {
		t.Fatalf("Upsert second conversation: %v", err)
	}
	if got, err := repo.Get(ctx, resource, "thread-2"); err != nil || got != "ctx-9" {
		t.Fatalf("Get thread-2 = %q, %v", got, err)
	}
	// Forgetting one conversation leaves the other alone.
	if err := repo.Delete(ctx, resource, "thread-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got, err := repo.Get(ctx, resource, "thread-1"); err != nil || got != "" {
		t.Fatalf("Get after Delete = %q, %v", got, err)
	}
	if got, err := repo.Get(ctx, resource, "thread-2"); err != nil || got != "ctx-9" {
		t.Fatalf("Get thread-2 after Delete = %q, %v", got, err)
	}
}

func TestPeerContextRepositoryIsOwnerScoped(t *testing.T) {
	db := openGovernanceDB(t)
	repo := NewPeerContextRepository(db)
	owner := uniqueName("peer-scope-owner")
	stranger := uniqueName("peer-stranger")
	resource := uniqueName("agent")
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM a2a_peer_contexts WHERE resource_id = ?`, resource).Error })

	if err := repo.Upsert(taskOwnerCtx(owner), resource, "thread-1", "ctx-secret"); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	// A remembered conversation is as private as the thread it belongs to:
	// reading it would hand one account the other's agent session.
	if got, err := repo.Get(taskOwnerCtx(stranger), resource, "thread-1"); err != nil || got != "" {
		t.Fatalf("Get as a stranger = %q, %v", got, err)
	}
	if err := repo.Delete(taskOwnerCtx(stranger), resource, "thread-1"); err != nil {
		t.Fatalf("Delete as a stranger: %v", err)
	}
	if got, err := repo.Get(taskOwnerCtx(owner), resource, "thread-1"); err != nil || got != "ctx-secret" {
		t.Fatalf("owner Get after a stranger's delete = %q, %v", got, err)
	}
}

func TestPeerContextRepositoryPrunesOnlyStaleConversations(t *testing.T) {
	db := openGovernanceDB(t)
	repo := NewPeerContextRepository(db)
	owner := uniqueName("peer-prune-owner")
	stale := uniqueName("agent-stale")
	fresh := uniqueName("agent-fresh")
	ctx := taskOwnerCtx(owner)
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM a2a_peer_contexts WHERE resource_id IN (?, ?)`, stale, fresh).Error
	})

	if err := repo.Upsert(ctx, stale, "thread-1", "ctx-stale"); err != nil {
		t.Fatalf("Upsert stale: %v", err)
	}
	if err := repo.Upsert(ctx, fresh, "thread-1", "ctx-fresh"); err != nil {
		t.Fatalf("Upsert fresh: %v", err)
	}
	// Backdate one row instead of pruning with a negative age: a sweep with a
	// future cutoff would delete every conversation in the database, including
	// rows other tests are using.
	if err := db.Exec(`UPDATE a2a_peer_contexts SET updated_at = now() - interval '100 days' WHERE resource_id = ?`, stale).Error; err != nil {
		t.Fatalf("backdate: %v", err)
	}
	rows, err := repo.Prune(dbCtxForPrune(), 90*24*time.Hour)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if rows < 1 {
		t.Fatalf("pruned %d rows, want the stale conversation", rows)
	}
	if got, err := repo.Get(ctx, stale, "thread-1"); err != nil || got != "" {
		t.Fatalf("stale conversation survived: %q, %v", got, err)
	}
	if got, err := repo.Get(ctx, fresh, "thread-1"); err != nil || got != "ctx-fresh" {
		t.Fatalf("fresh conversation = %q, %v", got, err)
	}
}

// dbCtxForPrune is the system identity the sweep runs with: it has to see every
// account's rows, which is exactly what a request identity must not do.
func dbCtxForPrune() context.Context {
	return identity.System()
}
