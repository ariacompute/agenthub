package store

import (
	"context"
	"testing"
	"time"

	"agenthub/internal/auth"
	"agenthub/internal/authz"
	"agenthub/internal/computers"
	"agenthub/internal/identity"
	"agenthub/internal/model"
	"agenthub/internal/registry"
	"agenthub/internal/router"
	"agenthub/internal/schedules"

	"gorm.io/gorm"
)

// The remaining repositories each have one or two statements whose failure the
// caller has to see; they are grouped here because the fixtures are one line
// apiece.

func TestAPIKeyStoreStatementFailures(t *testing.T) {
	ctx := context.Background()

	t.Run("create", func(t *testing.T) {
		db := openGovernanceDB(t)
		user := newTestUser(t, db)
		key := &auth.APIKey{ID: uniqueID("key"), UserID: user.ID, Name: uniqueName("key")}
		expectStatementFault(t, db, "create", 1, func() error {
			return NewAPIKeyStore(db).Create(ctx, key, uniqueName("hash"))
		})
	})

	t.Run("set scopes", func(t *testing.T) {
		db := openGovernanceDB(t)
		user := newTestUser(t, db)
		key := &auth.APIKey{ID: uniqueID("key"), UserID: user.ID, Name: uniqueName("key"), Scopes: []string{authz.PermTasksRead}}
		store := NewAPIKeyStore(db)
		if err := store.Create(ctx, key, uniqueName("hash")); err != nil {
			t.Fatalf("seed key: %v", err)
		}
		t.Cleanup(func() { _ = db.Exec(`DELETE FROM api_keys WHERE id = ?`, key.ID).Error })
		expectStatementFault(t, db, "delete", 1, func() error {
			return store.SetScopes(ctx, key.ID, []string{authz.PermTasksRead})
		})
	})
}

func TestComputersStoreUpdateReportsAReadFailure(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := taskOwnerCtx(uniqueName("computer"))
	c := &computers.Computer{ID: uniqueID("computer"), SessionRef: uniqueName("session")}
	// The update matches nothing, so the failure has to come from the read that
	// reports what the row looks like now.
	expectStatementFault(t, db, "query", 1, func() error {
		_, err := NewComputersStore(db).Update(ctx, c, identity.Owner(ctx))
		return err
	})
}

func TestEventStoreMaxSeqIgnoresANegativeTail(t *testing.T) {
	// seq is a serial in every real deployment, but the column accepts an
	// explicit value and a restored archive can carry one. A negative maximum is
	// "no frame yet", not a sequence number the broker should hand out.
	db := freshSchemaDB(t)
	// The events table's owner trigger reads the parent task, so the fixture
	// needs one; nothing writes a frame, which keeps MAX(seq) at the seed.
	taskID := newTaskRow(t, db, uniqueName("task"))
	execSQL(t, db, `INSERT INTO events (seq, task_id, kind, at) VALUES (-1, ?, 'status', now())`, taskID)
	seq, err := NewEventRepository(db).MaxSeq(context.Background())
	if err != nil || seq != 0 {
		t.Fatalf("MaxSeq = %d, %v", seq, err)
	}
}

func TestPeerContextStoreReportsAReadFailure(t *testing.T) {
	db := openGovernanceDB(t)
	expectStatementFault(t, db, "query", 1, func() error {
		_, err := NewPeerContextRepository(db).Get(context.Background(), uniqueID("res"), "thread")
		return err
	})
}

func TestSchedulesStoreUpdateReportsAReadFailure(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := taskOwnerCtx(uniqueName("schedule"))
	in := &schedules.Schedule{ID: uniqueID("sched"), Goal: "check"}
	// As with computers: the update matches nothing, and the re-read is what
	// reports the failure.
	expectStatementFault(t, db, "query", 1, func() error {
		_, err := NewSchedulesStore(db).Update(ctx, in, identity.Owner(ctx))
		return err
	})
}

func TestRouterStoreClaimStatementFailures(t *testing.T) {
	now := time.Now().UTC()

	seed := func(t *testing.T, db *gorm.DB) {
		t.Helper()
		tr := &router.Trigger{
			ID:          uniqueID("trigger"),
			Source:      "webhook",
			Disposition: string(router.DispositionPending),
			DueAt:       now.Add(-time.Minute),
		}
		if err := NewRouterStore(db).SaveTrigger(context.Background(), tr); err != nil {
			t.Fatalf("seed trigger: %v", err)
		}
		t.Cleanup(func() { _ = db.Exec(`DELETE FROM router_triggers WHERE id = ?`, tr.ID).Error })
	}

	t.Run("claim scan", func(t *testing.T) {
		db := openGovernanceDB(t)
		seed(t, db)
		expectStatementFault(t, db, "query", 1, func() error {
			_, err := NewRouterStore(db).ClaimDueTriggers(context.Background(), now, 10)
			return err
		})
	})

	t.Run("claim move", func(t *testing.T) {
		db := openGovernanceDB(t)
		seed(t, db)
		expectStatementFault(t, db, "update", 1, func() error {
			_, err := NewRouterStore(db).ClaimDueTriggers(context.Background(), now, 10)
			return err
		})
	})
}

func TestScopedReportsAnIdentityFailure(t *testing.T) {
	// applyIdentity is the first statement of every scoped transaction; if the
	// session cannot be told who the caller is, the work must not run.
	db := openGovernanceDB(t)
	ctx := identity.System()

	expectStatementFault(t, db, "raw", 1, func() error {
		_, err := scoped(ctx, db, func(*gorm.DB) (int, error) { return 1, nil })
		return err
	})
	expectStatementFault(t, db, "raw", 1, func() error {
		_, err := scopedTx(ctx, db, func(*gorm.DB) (int, error) { return 1, nil })
		return err
	})
}

func TestSourceStoreDefaultsAnEmptyNamespace(t *testing.T) {
	// sourceRowFromSource keeps the explicit default: a source saved before
	// namespaces existed must land in the default catalogue, not in "".
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewSourceStore(db)
	src := &registry.RegistrySource{
		ID:   uniqueID("src"),
		Kind: string(registry.KindMCP),
		Name: uniqueName("source"),
		URL:  "https://example.test/index.json",
	}
	if _, err := store.UpsertSource(ctx, src); err != nil {
		t.Fatalf("Upsert source: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM registry_sources WHERE id = ?`, src.ID).Error })

	var row model.RegistrySource
	if err := db.Where("id = ?", src.ID).Take(&row).Error; err != nil {
		t.Fatalf("read source: %v", err)
	}
	if row.Namespace != registry.DefaultNamespace {
		t.Fatalf("namespace = %q, want %q", row.Namespace, registry.DefaultNamespace)
	}
}

func TestAuthzStoreMembershipSkipsEmptyIDs(t *testing.T) {
	// An empty id in the list is a blank row the admin form submitted; it must
	// be skipped, not turned into an insert that fails on the foreign key.
	db := openGovernanceDB(t)
	ctx := context.Background()
	user := newTestUser(t, db)
	store := NewAuthzStore(db)
	if err := store.SetUserRoles(ctx, user.ID, []string{""}); err != nil {
		t.Fatalf("SetUserRoles(empty id) = %v", err)
	}
	if err := store.SetUserGroups(ctx, user.ID, []string{""}); err != nil {
		t.Fatalf("SetUserGroups(empty id) = %v", err)
	}
}
