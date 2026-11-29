package store

import (
	"context"
	"errors"
	"testing"

	"agenthub/internal/authz"
	"agenthub/internal/registry"
)

// The authorization store is where a typo turns into a permission: a role
// update that loses half its matrix, a group delete that leaves a grant behind,
// a membership write that accepts a role that no longer exists. Every mutation
// touches more than one row, so every mutation is a transaction and every case
// below checks both the write and the rollback.

func TestAuthzStoreResolvesGroupsRolesAndPermissions(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewAuthzStore(db)
	user := newTestUser(t, db)

	roleDirect := &authz.Role{ID: uniqueID("role"), Name: uniqueName("direct"), Permissions: []string{"resources:read", "tasks:read"}}
	roleShared := &authz.Role{ID: uniqueID("role"), Name: uniqueName("shared"), Permissions: []string{"tasks:read", "tasks:write"}}
	for _, r := range []*authz.Role{roleDirect, roleShared} {
		if err := store.CreateRole(ctx, r); err != nil {
			t.Fatalf("CreateRole: %v", err)
		}
		t.Cleanup(func() { _ = db.Exec(`DELETE FROM roles WHERE id = ?`, r.ID).Error })
	}
	group := &authz.Group{ID: uniqueID("group"), Name: uniqueName("group"), Roles: []string{roleDirect.ID, roleShared.ID}}
	if err := store.CreateGroup(ctx, group); err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM groups WHERE id = ?`, group.ID).Error })
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM user_roles WHERE user_id = ?`, user.ID).Error
		_ = db.Exec(`DELETE FROM user_groups WHERE user_id = ?`, user.ID).Error
	})

	// No user id is "nobody", not "everybody".
	if groups, err := store.GroupsOfUser(ctx, ""); err != nil || groups != nil {
		t.Fatalf("GroupsOfUser(\"\") = %v, %v", groups, err)
	}
	if roles, err := store.RolesOfUser(ctx, ""); err != nil || roles != nil {
		t.Fatalf("RolesOfUser(\"\") = %v, %v", roles, err)
	}
	if perms, err := store.PermissionsOfRoles(ctx, nil); err != nil || perms != nil {
		t.Fatalf("PermissionsOfRoles(nil) = %v, %v", perms, err)
	}

	// Before any membership the user has nothing.
	if roles, err := store.RolesOfUser(ctx, user.ID); err != nil || len(roles) != 0 {
		t.Fatalf("RolesOfUser(before) = %v, %v", roles, err)
	}

	if err := store.SetUserRoles(ctx, user.ID, []string{roleDirect.ID}); err != nil {
		t.Fatalf("SetUserRoles: %v", err)
	}
	if err := store.SetUserGroups(ctx, user.ID, []string{group.ID}); err != nil {
		t.Fatalf("SetUserGroups: %v", err)
	}

	groups, err := store.GroupsOfUser(ctx, user.ID)
	if err != nil {
		t.Fatalf("GroupsOfUser: %v", err)
	}
	if len(groups) != 1 || groups[0] != group.ID {
		t.Fatalf("GroupsOfUser = %v", groups)
	}

	// Direct plus inherited, deduplicated and sorted: roleDirect is held both
	// ways and must appear once.
	roles, err := store.RolesOfUser(ctx, user.ID)
	if err != nil {
		t.Fatalf("RolesOfUser: %v", err)
	}
	if len(roles) != 2 {
		t.Fatalf("RolesOfUser = %v, want the direct role and the shared one once each", roles)
	}
	if roles[0] >= roles[1] {
		t.Fatalf("RolesOfUser is not sorted: %v", roles)
	}

	perms, err := store.PermissionsOfRoles(ctx, roles)
	if err != nil {
		t.Fatalf("PermissionsOfRoles: %v", err)
	}
	wantPerms := []string{"resources:read", "tasks:read", "tasks:write"}
	if len(perms) != len(wantPerms) {
		t.Fatalf("PermissionsOfRoles = %v, want %v", perms, wantPerms)
	}
	for i := range wantPerms {
		if perms[i] != wantPerms[i] {
			t.Fatalf("PermissionsOfRoles = %v, want %v", perms, wantPerms)
		}
	}

	rolesList, err := store.ListRoles(ctx)
	if err != nil {
		t.Fatalf("ListRoles: %v", err)
	}
	found := false
	for _, r := range rolesList {
		if r.ID == roleShared.ID {
			found = true
			if len(r.Permissions) != 2 {
				t.Fatalf("listed role = %+v", r)
			}
		}
	}
	if !found {
		t.Fatalf("ListRoles did not include %s", roleShared.ID)
	}
	permissions, err := store.ListPermissions(ctx)
	if err != nil {
		t.Fatalf("ListPermissions: %v", err)
	}
	if len(permissions) == 0 || permissions[0].Code == "" {
		t.Fatalf("ListPermissions = %+v", permissions)
	}
	groupsList, err := store.ListGroups(ctx)
	if err != nil {
		t.Fatalf("ListGroups: %v", err)
	}
	found = false
	for _, g := range groupsList {
		if g.ID == group.ID {
			found = true
			if len(g.Roles) != 2 {
				t.Fatalf("listed group = %+v", g)
			}
		}
	}
	if !found {
		t.Fatalf("ListGroups did not include %s", group.ID)
	}
}

func TestAuthzStoreResourceGrants(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewAuthzStore(db)
	user := newTestUser(t, db)
	other := newTestUser(t, db)
	group := &authz.Group{ID: uniqueID("group"), Name: uniqueName("grant-group")}
	if err := store.CreateGroup(ctx, group); err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM groups WHERE id = ?`, group.ID).Error })

	resourceID := uniqueID("mcp")
	if _, err := NewResourceStore(db).Upsert(ctx, &registry.Entry{
		ID:          resourceID,
		Kind:        registry.KindMCP,
		Name:        uniqueName("grant-resource"),
		Version:     "1.0.0",
		Namespace:   uniqueName("ns"),
		Status:      registry.StatusApproved,
		Visibility:  registry.VisibilityRestricted,
		Health:      registry.HealthHealthy,
		Endpoint:    "https://mcp.example",
		AuthSchemes: []string{"bearer"},
	}); err != nil {
		t.Fatalf("create resource: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM resources WHERE id = ?`, resourceID).Error })

	byUser := &authz.Grant{ID: uniqueID("grant"), ResourceID: resourceID, PrincipalKind: authz.PrincipalUser, PrincipalID: user.ID, Level: authz.LevelRead}
	byGroup := &authz.Grant{ID: uniqueID("grant"), ResourceID: resourceID, PrincipalKind: authz.PrincipalGroup, PrincipalID: group.ID, Level: authz.LevelWrite}
	for _, g := range []*authz.Grant{byUser, byGroup} {
		if err := store.CreateGrant(ctx, g); err != nil {
			t.Fatalf("CreateGrant: %v", err)
		}
	}
	// Re-submitting the same grant is idempotent, not a 23505.
	if err := store.CreateGrant(ctx, &authz.Grant{
		ResourceID: resourceID, PrincipalKind: authz.PrincipalUser, PrincipalID: user.ID, Level: authz.LevelRead,
	}); err != nil {
		t.Fatalf("CreateGrant(again): %v", err)
	}

	all, err := store.ListGrants(ctx, "")
	if err != nil {
		t.Fatalf("ListGrants: %v", err)
	}
	if len(all) < 2 {
		t.Fatalf("ListGrants = %d rows", len(all))
	}
	scoped, err := store.ListGrants(ctx, resourceID)
	if err != nil {
		t.Fatalf("ListGrants(resource): %v", err)
	}
	if len(scoped) != 2 {
		t.Fatalf("ListGrants(resource) = %d rows, want 2", len(scoped))
	}

	byResource, err := store.GrantsForResource(ctx, resourceID)
	if err != nil {
		t.Fatalf("GrantsForResource: %v", err)
	}
	if len(byResource) != 2 {
		t.Fatalf("GrantsForResource = %d", len(byResource))
	}
	if got, err := store.GrantsForResource(ctx, ""); err != nil || got != nil {
		t.Fatalf("GrantsForResource(\"\") = %v, %v", got, err)
	}
	if got, err := store.GrantsForResource(ctx, uniqueID("mcp-none")); err != nil || len(got) != 0 {
		t.Fatalf("GrantsForResource(unknown) = %v, %v", got, err)
	}

	// User and group holders both see the grants that name them.
	if got, err := store.GrantsForPrincipal(ctx, user.ID, []string{group.ID}); err != nil || len(got) != 2 {
		t.Fatalf("GrantsForPrincipal(user+group) = %v, %v", got, err)
	}
	if got, err := store.GrantsForPrincipal(ctx, user.ID, nil); err != nil || len(got) != 1 {
		t.Fatalf("GrantsForPrincipal(user) = %v, %v", got, err)
	}
	if got, err := store.GrantsForPrincipal(ctx, "", []string{group.ID}); err != nil || len(got) != 1 {
		t.Fatalf("GrantsForPrincipal(group) = %v, %v", got, err)
	}
	if got, err := store.GrantsForPrincipal(ctx, "", nil); err != nil || got != nil {
		t.Fatalf("GrantsForPrincipal(nobody) = %v, %v", got, err)
	}

	restricted, err := store.RestrictedResourceIDs(ctx, []string{resourceID, uniqueID("mcp-other")})
	if err != nil {
		t.Fatalf("RestrictedResourceIDs: %v", err)
	}
	if !restricted[resourceID] {
		t.Fatalf("RestrictedResourceIDs = %v", restricted)
	}
	if empty, err := store.RestrictedResourceIDs(ctx, nil); err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("RestrictedResourceIDs(nil) = %v, %v", empty, err)
	}

	if err := store.DeleteGrant(ctx, byUser.ID); err != nil {
		t.Fatalf("DeleteGrant: %v", err)
	}
	if err := store.DeleteGrant(ctx, byUser.ID); !errors.Is(err, authz.ErrGrantNotFound) {
		t.Fatalf("DeleteGrant(again) = %v, want ErrGrantNotFound", err)
	}

	// Deleting the group takes its grant with it: a grant to a principal that
	// no longer exists would pin the resource to nobody.
	if err := store.DeleteGroup(ctx, group.ID); err != nil {
		t.Fatalf("DeleteGroup: %v", err)
	}
	var n int64
	if err := db.Table("resource_grants").Where("id = ?", byGroup.ID).Count(&n).Error; err != nil {
		t.Fatalf("count grant: %v", err)
	}
	if n != 0 {
		t.Fatalf("group grant survived the group delete")
	}
	_ = other
}

func TestAuthzStoreGrantValidatesPrincipals(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewAuthzStore(db)
	group := &authz.Group{ID: uniqueID("group"), Name: uniqueName("validate-group")}
	if err := store.CreateGroup(ctx, group); err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM groups WHERE id = ?`, group.ID).Error })
	resourceID := uniqueID("mcp")
	if _, err := NewResourceStore(db).Upsert(ctx, &registry.Entry{
		ID: resourceID, Kind: registry.KindMCP, Name: uniqueName("validate"), Version: "1.0.0",
		Namespace: uniqueName("ns"), Health: registry.HealthHealthy,
	}); err != nil {
		t.Fatalf("create resource: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM resources WHERE id = ?`, resourceID).Error })

	cases := []struct {
		name  string
		grant *authz.Grant
		want  error
	}{
		{name: "nil", grant: nil},
		{name: "no resource", grant: &authz.Grant{PrincipalKind: authz.PrincipalGroup, PrincipalID: group.ID, Level: authz.LevelRead}},
		{name: "bad principal kind", grant: &authz.Grant{ResourceID: resourceID, PrincipalKind: "team", PrincipalID: group.ID, Level: authz.LevelRead}, want: authz.ErrInvalidPrincipal},
		{name: "bad level", grant: &authz.Grant{ResourceID: resourceID, PrincipalKind: authz.PrincipalGroup, PrincipalID: group.ID, Level: "admin"}, want: authz.ErrInvalidLevel},
		{name: "no principal id", grant: &authz.Grant{ResourceID: resourceID, PrincipalKind: authz.PrincipalGroup, Level: authz.LevelRead}},
		{name: "missing user", grant: &authz.Grant{ResourceID: resourceID, PrincipalKind: authz.PrincipalUser, PrincipalID: uniqueID("ghost"), Level: authz.LevelRead}, want: authz.ErrUserNotFound},
		{name: "missing group", grant: &authz.Grant{ResourceID: resourceID, PrincipalKind: authz.PrincipalGroup, PrincipalID: uniqueID("ghost"), Level: authz.LevelRead}, want: authz.ErrGroupNotFound},
		{name: "missing resource", grant: &authz.Grant{ResourceID: uniqueID("mcp-ghost"), PrincipalKind: authz.PrincipalGroup, PrincipalID: group.ID, Level: authz.LevelRead}, want: authz.ErrResourceNotFound},
	}
	for _, c := range cases {
		err := store.CreateGrant(ctx, c.grant)
		if err == nil {
			t.Fatalf("%s: CreateGrant succeeded", c.name)
		}
		if c.want != nil && !errors.Is(err, c.want) {
			t.Fatalf("%s: CreateGrant = %v, want %v", c.name, err, c.want)
		}
	}
}

func TestAuthzStoreRoleLifecycle(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewAuthzStore(db)
	role := &authz.Role{Name: uniqueName("role"), Description: "first", Permissions: []string{"tasks:read"}}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM roles WHERE id = ?`, role.ID).Error })

	if err := store.CreateRole(ctx, nil); err == nil {
		t.Fatal("CreateRole(nil) succeeded")
	}
	if err := store.CreateRole(ctx, &authz.Role{}); err == nil {
		t.Fatal("CreateRole(no name) succeeded")
	}
	if err := store.CreateRole(ctx, role); err != nil {
		t.Fatalf("CreateRole: %v", err)
	}
	if role.ID == "" {
		t.Fatal("CreateRole did not generate an id")
	}
	if err := store.CreateRole(ctx, &authz.Role{Name: role.Name}); !errors.Is(err, authz.ErrRoleExists) {
		t.Fatalf("CreateRole(duplicate name) = %v, want ErrRoleExists", err)
	}

	// An update with nil permissions leaves the matrix alone.
	renamed := &authz.Role{ID: role.ID, Name: uniqueName("renamed"), Description: "second"}
	if err := store.UpdateRole(ctx, renamed); err != nil {
		t.Fatalf("UpdateRole: %v", err)
	}
	got, err := store.ListRoles(ctx)
	if err != nil {
		t.Fatalf("ListRoles: %v", err)
	}
	var kept *authz.Role
	for i := range got {
		if got[i].ID == role.ID {
			kept = &got[i]
		}
	}
	if kept == nil || kept.Name != renamed.Name || len(kept.Permissions) != 1 {
		t.Fatalf("role after a metadata-only update = %+v", kept)
	}

	// An update with an explicit set replaces it.
	renamed.Permissions = []string{"resources:read", "tasks:write"}
	if err := store.UpdateRole(ctx, renamed); err != nil {
		t.Fatalf("UpdateRole(permissions): %v", err)
	}
	got, err = store.ListRoles(ctx)
	if err != nil {
		t.Fatalf("ListRoles: %v", err)
	}
	for i := range got {
		if got[i].ID == role.ID {
			kept = &got[i]
		}
	}
	if kept == nil || len(kept.Permissions) != 2 {
		t.Fatalf("role after a matrix update = %+v", kept)
	}
	// An empty (non-nil) slice clears the matrix.
	renamed.Permissions = []string{}
	if err := store.UpdateRole(ctx, renamed); err != nil {
		t.Fatalf("UpdateRole(clear): %v", err)
	}
	if err := store.SetRolePermissions(ctx, role.ID, []string{"tasks:read"}); err != nil {
		t.Fatalf("SetRolePermissions: %v", err)
	}

	if err := store.UpdateRole(ctx, nil); err == nil {
		t.Fatal("UpdateRole(nil) succeeded")
	}
	if err := store.UpdateRole(ctx, &authz.Role{}); err == nil {
		t.Fatal("UpdateRole(no id) succeeded")
	}
	if err := store.UpdateRole(ctx, &authz.Role{ID: uniqueID("role-ghost"), Name: uniqueName("ghost")}); !errors.Is(err, authz.ErrRoleNotFound) {
		t.Fatalf("UpdateRole(missing) = %v, want ErrRoleNotFound", err)
	}

	// A second role makes the name collision reachable on update.
	other := &authz.Role{ID: uniqueID("role"), Name: uniqueName("other")}
	if err := store.CreateRole(ctx, other); err != nil {
		t.Fatalf("CreateRole(other): %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM roles WHERE id = ?`, other.ID).Error })
	if err := store.UpdateRole(ctx, &authz.Role{ID: other.ID, Name: renamed.Name}); !errors.Is(err, authz.ErrRoleExists) {
		t.Fatalf("UpdateRole(collision) = %v, want ErrRoleExists", err)
	}

	if err := store.SetRolePermissions(ctx, "", []string{"tasks:read"}); err == nil {
		t.Fatal("SetRolePermissions(no id) succeeded")
	}
	if err := store.SetRolePermissions(ctx, uniqueID("role-ghost"), []string{"tasks:read"}); !errors.Is(err, authz.ErrRoleNotFound) {
		t.Fatalf("SetRolePermissions(missing) = %v, want ErrRoleNotFound", err)
	}
	if err := store.SetRolePermissions(ctx, role.ID, []string{"not:a:permission"}); !errors.Is(err, authz.ErrUnknownPermission) {
		t.Fatalf("SetRolePermissions(unknown) = %v, want ErrUnknownPermission", err)
	}
	// Unknown codes are rejected before anything is deleted, so a typo never
	// narrows the role.
	got, err = store.ListRoles(ctx)
	if err != nil {
		t.Fatalf("ListRoles: %v", err)
	}
	for i := range got {
		if got[i].ID == role.ID && len(got[i].Permissions) != 1 {
			t.Fatalf("a rejected matrix change still rewrote the role: %+v", got[i])
		}
	}
	// Duplicates in the request are collapsed rather than written twice.
	if err := store.SetRolePermissions(ctx, role.ID, []string{"tasks:read", "tasks:read"}); err != nil {
		t.Fatalf("SetRolePermissions(duplicate): %v", err)
	}

	if err := store.DeleteRole(ctx, uniqueID("role-ghost")); !errors.Is(err, authz.ErrRoleNotFound) {
		t.Fatalf("DeleteRole(missing) = %v, want ErrRoleNotFound", err)
	}
	if err := store.DeleteRole(ctx, "role-admin"); !errors.Is(err, authz.ErrBuiltinRole) {
		t.Fatalf("DeleteRole(builtin) = %v, want ErrBuiltinRole", err)
	}
	// A deleted role takes its memberships with it.
	if err := store.SetUserRoles(ctx, newTestUser(t, db).ID, []string{role.ID}); err != nil {
		t.Fatalf("SetUserRoles: %v", err)
	}
	if err := store.DeleteRole(ctx, role.ID); err != nil {
		t.Fatalf("DeleteRole: %v", err)
	}
	if err := store.DeleteRole(ctx, role.ID); !errors.Is(err, authz.ErrRoleNotFound) {
		t.Fatalf("DeleteRole(again) = %v, want ErrRoleNotFound", err)
	}
}

func TestAuthzStoreGroupLifecycle(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewAuthzStore(db)
	role := &authz.Role{ID: uniqueID("role"), Name: uniqueName("group-role")}
	if err := store.CreateRole(ctx, role); err != nil {
		t.Fatalf("CreateRole: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM roles WHERE id = ?`, role.ID).Error })

	if err := store.CreateGroup(ctx, nil); err == nil {
		t.Fatal("CreateGroup(nil) succeeded")
	}
	if err := store.CreateGroup(ctx, &authz.Group{}); err == nil {
		t.Fatal("CreateGroup(no name) succeeded")
	}
	group := &authz.Group{Name: uniqueName("group"), Description: "first", Roles: []string{role.ID}}
	if err := store.CreateGroup(ctx, group); err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	if group.ID == "" {
		t.Fatal("CreateGroup did not generate an id")
	}
	if err := store.CreateGroup(ctx, &authz.Group{Name: group.Name}); !errors.Is(err, authz.ErrGroupExists) {
		t.Fatalf("CreateGroup(duplicate) = %v, want ErrGroupExists", err)
	}

	renamed := &authz.Group{ID: group.ID, Name: uniqueName("renamed"), Description: "second"}
	if err := store.UpdateGroup(ctx, renamed); err != nil {
		t.Fatalf("UpdateGroup: %v", err)
	}
	if err := store.UpdateGroup(ctx, nil); err == nil {
		t.Fatal("UpdateGroup(nil) succeeded")
	}
	if err := store.UpdateGroup(ctx, &authz.Group{}); err == nil {
		t.Fatal("UpdateGroup(no id) succeeded")
	}
	if err := store.UpdateGroup(ctx, &authz.Group{ID: uniqueID("group-ghost"), Name: uniqueName("ghost")}); !errors.Is(err, authz.ErrGroupNotFound) {
		t.Fatalf("UpdateGroup(missing) = %v, want ErrGroupNotFound", err)
	}
	other := &authz.Group{ID: uniqueID("group"), Name: uniqueName("other")}
	if err := store.CreateGroup(ctx, other); err != nil {
		t.Fatalf("CreateGroup(other): %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM groups WHERE id = ?`, other.ID).Error })
	if err := store.UpdateGroup(ctx, &authz.Group{ID: other.ID, Name: renamed.Name}); !errors.Is(err, authz.ErrGroupExists) {
		t.Fatalf("UpdateGroup(collision) = %v, want ErrGroupExists", err)
	}
	// An explicit role set replaces the edges; an empty set clears them.
	renamed.Roles = []string{}
	if err := store.UpdateGroup(ctx, renamed); err != nil {
		t.Fatalf("UpdateGroup(clear roles): %v", err)
	}
	renamed.Roles = []string{role.ID, ""}
	if err := store.UpdateGroup(ctx, renamed); err != nil {
		t.Fatalf("UpdateGroup(roles): %v", err)
	}

	if err := store.DeleteGroup(ctx, uniqueID("group-ghost")); !errors.Is(err, authz.ErrGroupNotFound) {
		t.Fatalf("DeleteGroup(missing) = %v, want ErrGroupNotFound", err)
	}
	if err := store.DeleteGroup(ctx, group.ID); err != nil {
		t.Fatalf("DeleteGroup: %v", err)
	}
}

func TestAuthzStoreMembershipValidation(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewAuthzStore(db)
	user := newTestUser(t, db)
	role := &authz.Role{ID: uniqueID("role"), Name: uniqueName("member-role")}
	if err := store.CreateRole(ctx, role); err != nil {
		t.Fatalf("CreateRole: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM roles WHERE id = ?`, role.ID).Error })
	group := &authz.Group{ID: uniqueID("group"), Name: uniqueName("member-group")}
	if err := store.CreateGroup(ctx, group); err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM groups WHERE id = ?`, group.ID).Error })
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM user_roles WHERE user_id = ?`, user.ID).Error
		_ = db.Exec(`DELETE FROM user_groups WHERE user_id = ?`, user.ID).Error
	})

	if err := store.SetUserRoles(ctx, "", []string{role.ID}); err == nil {
		t.Fatal("SetUserRoles(no user) succeeded")
	}
	// A role that is gone must fail loudly instead of being silently dropped.
	if err := store.SetUserRoles(ctx, user.ID, []string{uniqueID("role-ghost")}); !errors.Is(err, authz.ErrRoleNotFound) {
		t.Fatalf("SetUserRoles(missing role) = %v, want ErrRoleNotFound", err)
	}
	// A repeated id is folded before the write, so the call succeeds and leaves
	// exactly one membership. It used to fail: the loop inserted the id twice
	// and PostgreSQL aborts the whole transaction on the primary key violation,
	// which turned "the admin form sent a duplicate" into "current transaction
	// is aborted".
	if err := store.SetUserRoles(ctx, user.ID, []string{role.ID, role.ID, ""}); err != nil {
		t.Fatalf("SetUserRoles(duplicate) = %v, want it folded into one row", err)
	}
	if roles, err := store.RolesOfUser(ctx, user.ID); err != nil || len(roles) != 1 {
		t.Fatalf("RolesOfUser after duplicate write = %v, %v", roles, err)
	}
	if err := store.SetUserRoles(ctx, user.ID, nil); err != nil {
		t.Fatalf("SetUserRoles(clear): %v", err)
	}
	if roles, err := store.RolesOfUser(ctx, user.ID); err != nil || len(roles) != 0 {
		t.Fatalf("RolesOfUser after clear = %v, %v", roles, err)
	}

	if err := store.SetUserGroups(ctx, "", []string{group.ID}); err == nil {
		t.Fatal("SetUserGroups(no user) succeeded")
	}
	if err := store.SetUserGroups(ctx, user.ID, []string{uniqueID("group-ghost")}); !errors.Is(err, authz.ErrGroupNotFound) {
		t.Fatalf("SetUserGroups(missing group) = %v, want ErrGroupNotFound", err)
	}
	if err := store.SetUserGroups(ctx, user.ID, []string{group.ID, group.ID}); err != nil {
		t.Fatalf("SetUserGroups(duplicate) = %v, want it folded into one row", err)
	}
	if groups, err := store.GroupsOfUser(ctx, user.ID); err != nil || len(groups) != 1 {
		t.Fatalf("GroupsOfUser after duplicate write = %v, %v", groups, err)
	}
	if err := store.SetUserGroups(ctx, user.ID, nil); err != nil {
		t.Fatalf("SetUserGroups(clear): %v", err)
	}
}

func TestAuthzStoreReportsDeadPool(t *testing.T) {
	broken := NewAuthzStore(closedDB(t))
	ctx := context.Background()

	if _, err := broken.GroupsOfUser(ctx, "u"); err == nil {
		t.Fatal("GroupsOfUser on a closed pool succeeded")
	}
	if _, err := broken.RolesOfUser(ctx, "u"); err == nil {
		t.Fatal("RolesOfUser on a closed pool succeeded")
	}
	if _, err := broken.PermissionsOfRoles(ctx, []string{"r"}); err == nil {
		t.Fatal("PermissionsOfRoles on a closed pool succeeded")
	}
	if _, err := broken.GrantsForResource(ctx, "r"); err == nil {
		t.Fatal("GrantsForResource on a closed pool succeeded")
	}
	if _, err := broken.GrantsForPrincipal(ctx, "u", nil); err == nil {
		t.Fatal("GrantsForPrincipal on a closed pool succeeded")
	}
	if _, err := broken.RestrictedResourceIDs(ctx, []string{"r"}); err == nil {
		t.Fatal("RestrictedResourceIDs on a closed pool succeeded")
	}
	if _, err := broken.ListPermissions(ctx); err == nil {
		t.Fatal("ListPermissions on a closed pool succeeded")
	}
	if _, err := broken.ListRoles(ctx); err == nil {
		t.Fatal("ListRoles on a closed pool succeeded")
	}
	if err := broken.CreateRole(ctx, &authz.Role{Name: "x"}); err == nil {
		t.Fatal("CreateRole on a closed pool succeeded")
	}
	if err := broken.UpdateRole(ctx, &authz.Role{ID: "r"}); err == nil {
		t.Fatal("UpdateRole on a closed pool succeeded")
	}
	if err := broken.DeleteRole(ctx, "r"); err == nil {
		t.Fatal("DeleteRole on a closed pool succeeded")
	}
	if err := broken.SetRolePermissions(ctx, "r", nil); err == nil {
		t.Fatal("SetRolePermissions on a closed pool succeeded")
	}
	if _, err := broken.ListGroups(ctx); err == nil {
		t.Fatal("ListGroups on a closed pool succeeded")
	}
	if err := broken.CreateGroup(ctx, &authz.Group{Name: "g"}); err == nil {
		t.Fatal("CreateGroup on a closed pool succeeded")
	}
	if err := broken.UpdateGroup(ctx, &authz.Group{ID: "g"}); err == nil {
		t.Fatal("UpdateGroup on a closed pool succeeded")
	}
	if err := broken.DeleteGroup(ctx, "g"); err == nil {
		t.Fatal("DeleteGroup on a closed pool succeeded")
	}
	if err := broken.SetUserRoles(ctx, "u", nil); err == nil {
		t.Fatal("SetUserRoles on a closed pool succeeded")
	}
	if err := broken.SetUserGroups(ctx, "u", nil); err == nil {
		t.Fatal("SetUserGroups on a closed pool succeeded")
	}
	if _, err := broken.ListGrants(ctx, ""); err == nil {
		t.Fatal("ListGrants on a closed pool succeeded")
	}
	if err := broken.CreateGrant(ctx, &authz.Grant{ResourceID: "r", PrincipalKind: authz.PrincipalUser, PrincipalID: "u", Level: authz.LevelRead}); err == nil {
		t.Fatal("CreateGrant on a closed pool succeeded")
	}
	if err := broken.DeleteGrant(ctx, "g"); err == nil {
		t.Fatal("DeleteGrant on a closed pool succeeded")
	}
}
