package store

import (
	"context"
	"testing"
	"time"

	"gorm.io/gorm"

	"agenthub/internal/audit"
)

// auditFaultEvent is a well-formed event for the cases that only need Append to
// get past validation.
func auditFaultEvent(t *testing.T) audit.Event {
	t.Helper()
	return auditTestEvent(t, uniqueName("evt"), uniqueName("audit-fault"), "tasks.get", time.Now().UTC(), 200, true)
}

func TestAuditStoreAppendStatementFailures(t *testing.T) {
	ctx := context.Background()

	t.Run("chain lock", func(t *testing.T) {
		db := openGovernanceDB(t)
		ev := auditFaultEvent(t)
		expectStatementFault(t, db, "raw", 1, func() error {
			_, err := NewAuditStore(db).Append(ctx, []audit.Event{ev})
			return err
		})
	})

	t.Run("tail read", func(t *testing.T) {
		db := openGovernanceDB(t)
		ev := auditFaultEvent(t)
		expectStatementFault(t, db, "query", 1, func() error {
			_, err := NewAuditStore(db).Append(ctx, []audit.Event{ev})
			return err
		})
	})

	t.Run("duplicate scan", func(t *testing.T) {
		db := openGovernanceDB(t)
		ev := auditFaultEvent(t)
		// The tail read is the first query; the "already stored" scan is the
		// second one.
		expectStatementFault(t, db, "query", 2, func() error {
			_, err := NewAuditStore(db).Append(ctx, []audit.Event{ev})
			return err
		})
	})

	t.Run("insert", func(t *testing.T) {
		db := openGovernanceDB(t)
		ev := auditFaultEvent(t)
		expectStatementFault(t, db, "create", 1, func() error {
			_, err := NewAuditStore(db).Append(ctx, []audit.Event{ev})
			return err
		})
	})
}

func TestAuditStoreEmptyTrail(t *testing.T) {
	// A schema nothing has written to is the only honest way to see the
	// "trail has no tail" branch: on the shared database another package may
	// have logged at any moment.
	db := freshSchemaDB(t)
	ctx := context.Background()
	store := NewAuditStore(db)

	hash, seq, err := store.LastHash(ctx)
	if err != nil || hash != "" || seq != 0 {
		t.Fatalf("LastHash(empty) = %q, %d, %v", hash, seq, err)
	}
	anchor, err := store.Anchor(ctx)
	if err != nil || anchor.Hash != "" || anchor.EventID != "" {
		t.Fatalf("Anchor(empty) = %+v, %v", anchor, err)
	}

	// The first append on an empty trail starts from "" and writes the row.
	ev := auditFaultEvent(t)
	tail, err := store.Append(ctx, []audit.Event{ev})
	if err != nil {
		t.Fatalf("Append(first): %v", err)
	}
	if tail == "" {
		t.Fatal("Append(first) returned an empty tail")
	}
	stored, err := store.Get(ctx, ev.EventID)
	if err != nil || stored == nil {
		t.Fatalf("Get(first) = %+v, %v", stored, err)
	}
	if stored.Hash != tail {
		t.Fatalf("stored hash = %q, tail = %q", stored.Hash, tail)
	}
}

func TestAuditStoreReadStatementFailures(t *testing.T) {
	ctx := context.Background()

	t.Run("last hash", func(t *testing.T) {
		db := openGovernanceDB(t)
		expectStatementFault(t, db, "query", 1, func() error {
			_, _, err := NewAuditStore(db).LastHash(ctx)
			return err
		})
	})

	t.Run("anchor", func(t *testing.T) {
		db := openGovernanceDB(t)
		expectStatementFault(t, db, "query", 1, func() error {
			_, err := NewAuditStore(db).Anchor(ctx)
			return err
		})
	})

	t.Run("list", func(t *testing.T) {
		db := openGovernanceDB(t)
		expectStatementFault(t, db, "query", 1, func() error {
			_, err := NewAuditStore(db).List(ctx, audit.Query{})
			return err
		})
	})

	t.Run("get", func(t *testing.T) {
		db := openGovernanceDB(t)
		expectStatementFault(t, db, "query", 1, func() error {
			_, err := NewAuditStore(db).Get(ctx, uniqueName("evt"))
			return err
		})
	})

	t.Run("segment", func(t *testing.T) {
		db := openGovernanceDB(t)
		expectStatementFault(t, db, "query", 1, func() error {
			_, err := NewAuditStore(db).Segment(ctx, time.Time{}, 0, 10)
			return err
		})
	})
}

func TestAuditStoreRefusesUndecodableMetadata(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewAuditStore(db)
	actor := uniqueName("audit-poison")
	eventID := uniqueName("evt")
	// A jsonb array where the column promises an object: the row is readable,
	// the event it claims to describe is not. Writing it through Append would
	// re-encode it, so it goes in directly, the way a bad migration or an
	// external writer would leave it.
	execSQL(t, db, `INSERT INTO audit_log (event_id, ts, actor_id, action, metadata) VALUES (?, now(), ?, 'tasks.get', '[]'::jsonb)`,
		eventID, actor)
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM audit_log WHERE event_id = ?`, eventID).Error })

	if _, err := store.Get(ctx, eventID); err == nil {
		t.Fatal("Get decoded an array into the event object")
	}
	if _, err := store.List(ctx, audit.Query{ActorID: actor}); err == nil {
		t.Fatal("List decoded an array into the event object")
	}
	if _, err := store.Segment(ctx, time.Now().UTC().Add(-time.Minute), 0, 100); err == nil {
		t.Fatal("Segment decoded an array into the event object")
	}
}

func TestAuditStoreStatsStatementFailures(t *testing.T) {
	// Stats runs four counts over the same filter; each one has its own error
	// return, so each has to be failed on its own.
	for i := 1; i <= 4; i++ {
		i := i
		t.Run(uniqueName("count"), func(t *testing.T) {
			db := openGovernanceDB(t)
			expectStatementFault(t, db, "query", i, func() error {
				_, err := NewAuditStore(db).Stats(context.Background(), audit.Query{})
				return err
			})
		})
	}
}

func TestAuditStorePruneStatementFailures(t *testing.T) {
	// The ledger only lets the retention identity delete, and Prune moves the
	// single-row anchor. Both are the existing auditStoreTest fixtures' rules, so
	// the rows live in the same 2001 window: a cutoff inside it can never reach a
	// row a real request wrote.
	cutoff := auditOldTime.Add(time.Hour)

	seed := func(t *testing.T, db *gorm.DB) {
		t.Helper()
		ev := auditTestEvent(t, uniqueName("evt"), uniqueName("prune"), "tasks.get", auditOldTime, 200, true)
		if _, err := NewAuditStore(db).Append(auditWriterCtx(), []audit.Event{ev}); err != nil {
			t.Fatalf("append prune fixture: %v", err)
		}
		t.Cleanup(func() {
			// A case whose prune failed leaves the row behind; retention is the
			// only delete the ledger accepts.
			_, _ = NewAuditStore(db).Prune(auditRetentionCtx(), cutoff)
		})
	}

	// raw 1 is the identity publish, raw 2 the advisory lock.
	cases := []struct {
		name   string
		family string
		n      int
	}{
		{"chain lock", "raw", 2},
		{"tail", "query", 1},
		{"delete", "delete", 1},
		{"anchor write", "create", 1},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			db := requireAuditLedger(t)
			seed(t, db)
			expectStatementFault(t, db, tc.family, tc.n, func() error {
				_, err := NewAuditStore(db).Prune(auditRetentionCtx(), cutoff)
				return err
			})
		})
	}

	t.Run("empty window", func(t *testing.T) {
		db := requireAuditLedger(t)
		// Nothing is older than a cutoff before the window, so Prune is a no-op.
		n, err := NewAuditStore(db).Prune(auditRetentionCtx(), auditOldTime.Add(-time.Hour))
		if err != nil || n != 0 {
			t.Fatalf("Prune(empty) = %d, %v", n, err)
		}
	})
}

func TestAuditStorePruneToleratesARowRemovedByAnotherPass(t *testing.T) {
	// Prune reads the newest row it is about to remove and then deletes; a
	// second retention pass (another replica, the same schedule) can remove the
	// prefix in between. The delete then matches nothing, and the pass must
	// report "0 pruned" rather than inventing an anchor for a row it did not
	// delete.
	db, dsn := requireAuditLedgerDSN(t)
	cutoff := auditOldTime.Add(time.Hour)
	ev := auditTestEvent(t, uniqueName("evt"), uniqueName("prune"), "tasks.get", auditOldTime, 200, true)
	if _, err := NewAuditStore(db).Append(auditWriterCtx(), []audit.Event{ev}); err != nil {
		t.Fatalf("append prune fixture: %v", err)
	}
	t.Cleanup(func() { _, _ = NewAuditStore(db).Prune(auditRetentionCtx(), cutoff) })

	other := secondAuditHandle(t, dsn)
	removed := false
	var raceErr error
	name := "store:test:prune-race"
	if err := db.Callback().Delete().Before("gorm:delete").Register(name, func(*gorm.DB) {
		if removed {
			return
		}
		removed = true
		// The other pass is a real transaction on its own connection: it takes
		// the retention identity the policy asks for, deletes, and commits, so
		// the store's DELETE runs against a row that is already gone.
		raceErr = other.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec(`SELECT set_config('app.retention', 'on', true)`).Error; err != nil {
				return err
			}
			return tx.Exec(`DELETE FROM audit_log WHERE ts < ?`, cutoff).Error
		})
	}); err != nil {
		t.Fatalf("register prune race: %v", err)
	}

	n, err := NewAuditStore(db).Prune(auditRetentionCtx(), cutoff)
	if raceErr != nil {
		t.Fatalf("concurrent prune: %v", raceErr)
	}
	if err != nil || n != 0 {
		t.Fatalf("Prune = %d, %v; want 0 pruned and no error", n, err)
	}
}
