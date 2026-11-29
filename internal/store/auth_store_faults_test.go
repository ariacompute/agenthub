package store

import (
	"context"
	"testing"
	"time"

	"agenthub/internal/auth"
	"agenthub/internal/authz"
)

// The user store decorates every row with its roles and groups, so a read is
// two extra queries after the row itself; the failures below fail one of those
// steps to make each "the decoration could not be read" branch reachable.

func TestUserStoreDecorateFailures(t *testing.T) {
	ctx := context.Background()

	t.Run("roles on get", func(t *testing.T) {
		db := openGovernanceDB(t)
		u := newTestUser(t, db)
		// Take is the first query, the role lookup the second.
		expectStatementFault(t, db, "query", 2, func() error {
			_, err := NewUserStore(db).Get(ctx, u.ID)
			return err
		})
	})

	t.Run("groups on get", func(t *testing.T) {
		db := openGovernanceDB(t)
		u := newTestUser(t, db)
		expectStatementFault(t, db, "query", 3, func() error {
			_, err := NewUserStore(db).Get(ctx, u.ID)
			return err
		})
	})

	t.Run("decoration on list", func(t *testing.T) {
		db := openGovernanceDB(t)
		newTestUser(t, db)
		// The user page is the first query; every row then costs a role lookup.
		expectStatementFault(t, db, "query", 2, func() error {
			_, err := NewUserStore(db).List(ctx, "")
			return err
		})
	})
}

func TestUserStoreDecoratesGroups(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewUserStore(db)
	u := newTestUser(t, db)
	group := &authz.Group{ID: uniqueID("group"), Name: uniqueName("decorated")}
	if err := NewAuthzStore(db).CreateGroup(ctx, group); err != nil {
		t.Fatalf("create group: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM groups WHERE id = ?`, group.ID).Error })

	execSQL(t, db, `INSERT INTO user_groups (user_id, group_id) VALUES (?, ?)`, u.ID, group.ID)

	got, err := store.Get(ctx, u.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(got.Groups) != 1 || got.Groups[0] != group.ID {
		t.Fatalf("Groups = %v, want [%s]", got.Groups, group.ID)
	}
}

func TestSessionStoreReadsAByTokenHash(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	user := newTestUser(t, db)
	store := NewSessionStore(db)
	hash := uniqueName("hash")
	sess := &auth.Session{ID: uniqueID("sess"), UserID: user.ID, ExpiresAt: time.Now().UTC().Add(time.Hour)}
	if err := store.Create(ctx, sess, hash); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM sessions WHERE id = ?`, sess.ID).Error })

	got, err := store.ByTokenHash(ctx, hash)
	if err != nil {
		t.Fatalf("ByTokenHash: %v", err)
	}
	if got == nil || got.ID != sess.ID || got.UserID != user.ID {
		t.Fatalf("ByTokenHash = %+v", got)
	}
}
