package store

import (
	"context"
	"testing"

	"gorm.io/gorm"

	"agenthub/internal/authz"
)

// The authorization store is a set of small transactions: role + permission
// edges, group + role edges, membership, grants. Each case fails one statement
// of one transaction, which is what the per-statement error returns are for.

func newTestRole(t *testing.T, db *gorm.DB) string {
	t.Helper()
	r := &authz.Role{ID: uniqueID("role"), Name: uniqueName("role")}
	if err := NewAuthzStore(db).CreateRole(context.Background(), r); err != nil {
		t.Fatalf("create role: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM roles WHERE id = ?`, r.ID).Error })
	return r.ID
}

func newTestGroup(t *testing.T, db *gorm.DB) string {
	t.Helper()
	g := &authz.Group{ID: uniqueID("group"), Name: uniqueName("group")}
	if err := NewAuthzStore(db).CreateGroup(context.Background(), g); err != nil {
		t.Fatalf("create group: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM groups WHERE id = ?`, g.ID).Error })
	return g.ID
}

func TestAuthzStoreResolutionFailures(t *testing.T) {
	ctx := context.Background()

	t.Run("groups of user", func(t *testing.T) {
		db := openGovernanceDB(t)
		expectStatementFault(t, db, "query", 1, func() error {
			_, err := NewAuthzStore(db).GroupsOfUser(ctx, uniqueID("user"))
			return err
		})
	})

	t.Run("direct roles", func(t *testing.T) {
		db := openGovernanceDB(t)
		// The group lookup is the first query; the direct role list is the
		// second.
		expectStatementFault(t, db, "query", 2, func() error {
			_, err := NewAuthzStore(db).RolesOfUser(ctx, uniqueID("user"))
			return err
		})
	})

	t.Run("inherited roles", func(t *testing.T) {
		db := openGovernanceDB(t)
		user := newTestUser(t, db)
		group := newTestGroup(t, db)
		execSQL(t, db, `INSERT INTO user_groups (user_id, group_id) VALUES (?, ?)`, user.ID, group)
		// With a group present the inheritance query is the third one.
		expectStatementFault(t, db, "query", 3, func() error {
			_, err := NewAuthzStore(db).RolesOfUser(ctx, user.ID)
			return err
		})
	})
}

func TestAuthzStoreCatalogueStatementFailures(t *testing.T) {
	ctx := context.Background()

	// prep builds the fixture the statement needs and returns the call under
	// test; the fixture itself must run before the fault is armed, otherwise it
	// fails instead of the statement the case is about.
	cases := []struct {
		name   string
		family string
		n      int
		prep   func(t *testing.T, db *gorm.DB) func() error
	}{
		{"list roles", "query", 2, func(t *testing.T, db *gorm.DB) func() error {
			return func() error { _, err := NewAuthzStore(db).ListRoles(ctx); return err }
		}},
		{"list groups", "query", 2, func(t *testing.T, db *gorm.DB) func() error {
			return func() error { _, err := NewAuthzStore(db).ListGroups(ctx); return err }
		}},
		{"create role", "create", 1, func(t *testing.T, db *gorm.DB) func() error {
			r := &authz.Role{ID: uniqueID("role"), Name: uniqueName("role")}
			return func() error { return NewAuthzStore(db).CreateRole(ctx, r) }
		}},
		{"update role", "update", 1, func(t *testing.T, db *gorm.DB) func() error {
			id := newTestRole(t, db)
			r := &authz.Role{ID: id, Name: uniqueName("renamed")}
			return func() error { return NewAuthzStore(db).UpdateRole(ctx, r) }
		}},
		{"delete role lookup", "query", 1, func(t *testing.T, db *gorm.DB) func() error {
			id := uniqueID("role")
			return func() error { return NewAuthzStore(db).DeleteRole(ctx, id) }
		}},
		{"delete role permissions", "delete", 1, func(t *testing.T, db *gorm.DB) func() error {
			id := newTestRole(t, db)
			return func() error { return NewAuthzStore(db).DeleteRole(ctx, id) }
		}},
		{"delete role memberships", "delete", 2, func(t *testing.T, db *gorm.DB) func() error {
			id := newTestRole(t, db)
			return func() error { return NewAuthzStore(db).DeleteRole(ctx, id) }
		}},
		{"delete role group edges", "delete", 3, func(t *testing.T, db *gorm.DB) func() error {
			id := newTestRole(t, db)
			return func() error { return NewAuthzStore(db).DeleteRole(ctx, id) }
		}},
		{"set role permissions lookup", "query", 1, func(t *testing.T, db *gorm.DB) func() error {
			id := uniqueID("role")
			return func() error { return NewAuthzStore(db).SetRolePermissions(ctx, id, nil) }
		}},
		{"set role permissions clear", "delete", 1, func(t *testing.T, db *gorm.DB) func() error {
			id := newTestRole(t, db)
			return func() error { return NewAuthzStore(db).SetRolePermissions(ctx, id, nil) }
		}},
		{"set role permissions insert", "create", 1, func(t *testing.T, db *gorm.DB) func() error {
			id := newTestRole(t, db)
			perms := []string{authz.PermTasksRead}
			return func() error { return NewAuthzStore(db).SetRolePermissions(ctx, id, perms) }
		}},
		{"create group", "create", 1, func(t *testing.T, db *gorm.DB) func() error {
			g := &authz.Group{ID: uniqueID("group"), Name: uniqueName("group")}
			return func() error { return NewAuthzStore(db).CreateGroup(ctx, g) }
		}},
		{"update group", "update", 1, func(t *testing.T, db *gorm.DB) func() error {
			id := newTestGroup(t, db)
			g := &authz.Group{ID: id, Name: uniqueName("renamed")}
			return func() error { return NewAuthzStore(db).UpdateGroup(ctx, g) }
		}},
		{"delete group", "delete", 1, func(t *testing.T, db *gorm.DB) func() error {
			id := uniqueID("group")
			return func() error { return NewAuthzStore(db).DeleteGroup(ctx, id) }
		}},
		{"delete group roles", "delete", 2, func(t *testing.T, db *gorm.DB) func() error {
			id := newTestGroup(t, db)
			return func() error { return NewAuthzStore(db).DeleteGroup(ctx, id) }
		}},
		{"delete group memberships", "delete", 3, func(t *testing.T, db *gorm.DB) func() error {
			id := newTestGroup(t, db)
			return func() error { return NewAuthzStore(db).DeleteGroup(ctx, id) }
		}},
		{"clear group roles", "delete", 1, func(t *testing.T, db *gorm.DB) func() error {
			g := &authz.Group{ID: uniqueID("group"), Name: uniqueName("group")}
			return func() error { return NewAuthzStore(db).CreateGroup(ctx, g) }
		}},
		{"set user roles validation", "query", 1, func(t *testing.T, db *gorm.DB) func() error {
			user := newTestUser(t, db)
			roles := []string{uniqueID("role")}
			return func() error { return NewAuthzStore(db).SetUserRoles(ctx, user.ID, roles) }
		}},
		{"set user roles clear", "delete", 1, func(t *testing.T, db *gorm.DB) func() error {
			user := newTestUser(t, db)
			return func() error { return NewAuthzStore(db).SetUserRoles(ctx, user.ID, []string{""}) }
		}},
		{"set user roles insert", "create", 1, func(t *testing.T, db *gorm.DB) func() error {
			user := newTestUser(t, db)
			roles := []string{newTestRole(t, db)}
			return func() error { return NewAuthzStore(db).SetUserRoles(ctx, user.ID, roles) }
		}},
		{"set user groups validation", "query", 1, func(t *testing.T, db *gorm.DB) func() error {
			user := newTestUser(t, db)
			groups := []string{uniqueID("group")}
			return func() error { return NewAuthzStore(db).SetUserGroups(ctx, user.ID, groups) }
		}},
		{"set user groups clear", "delete", 1, func(t *testing.T, db *gorm.DB) func() error {
			user := newTestUser(t, db)
			return func() error { return NewAuthzStore(db).SetUserGroups(ctx, user.ID, []string{""}) }
		}},
		{"set user groups insert", "create", 1, func(t *testing.T, db *gorm.DB) func() error {
			user := newTestUser(t, db)
			groups := []string{newTestGroup(t, db)}
			return func() error { return NewAuthzStore(db).SetUserGroups(ctx, user.ID, groups) }
		}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			db := openGovernanceDB(t)
			run := tc.prep(t, db)
			expectStatementFault(t, db, tc.family, tc.n, run)
		})
	}
}

func TestAuthzStoreGrantStatementFailures(t *testing.T) {
	ctx := context.Background()

	t.Run("group principal", func(t *testing.T) {
		db := openGovernanceDB(t)
		expectStatementFault(t, db, "query", 1, func() error {
			return NewAuthzStore(db).CreateGrant(ctx, &authz.Grant{
				ResourceID: uniqueID("res"), PrincipalKind: authz.PrincipalGroup,
				PrincipalID: uniqueID("group"), Level: authz.LevelRead,
			})
		})
	})

	t.Run("resource lookup", func(t *testing.T) {
		db := openGovernanceDB(t)
		user := newTestUser(t, db)
		expectStatementFault(t, db, "query", 2, func() error {
			return NewAuthzStore(db).CreateGrant(ctx, &authz.Grant{
				ResourceID: uniqueID("res"), PrincipalKind: authz.PrincipalUser,
				PrincipalID: user.ID, Level: authz.LevelRead,
			})
		})
	})
}

func TestAuthzStoreRejectsAnOrphanGroupRole(t *testing.T) {
	// A role id that does not exist must fail at the insert: the FK is the guard,
	// and the comment on setGroupRoles says so.
	db := openGovernanceDB(t)
	err := NewAuthzStore(db).CreateGroup(context.Background(), &authz.Group{
		ID: uniqueID("group"), Name: uniqueName("orphan"), Roles: []string{uniqueID("role")},
	})
	if err == nil {
		t.Fatal("CreateGroup accepted a role id that does not exist")
	}
}
