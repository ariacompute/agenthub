package store

import (
	"context"
	"testing"
	"time"

	"agenthub/internal/auth"
	"agenthub/internal/model"
)

// The API key store is the credential catalogue: a key and its permission
// subset are written in one transaction, reads never surface the hash, and a
// revocation is a soft delete. Every branch — the validation guards, the
// transaction, the decorate join and the refusal to talk to a dead pool — is
// pinned here against a real database.

func newTestAPIKey(prefix, userID string) *auth.APIKey {
	return &auth.APIKey{
		ID:        uniqueID("key"),
		UserID:    userID,
		Name:      uniqueName(prefix),
		Prefix:    "ahk_test",
		Scopes:    []string{"tasks:read"},
		CreatedBy: userID,
	}
}

func TestAPIKeyStoreRoundTrip(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewAPIKeyStore(db)
	user := newTestUser(t, db)
	key := newTestAPIKey("apikey", user.ID)
	hash := uniqueName("hash")
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM api_keys WHERE id = ?`, key.ID).Error })

	if err := store.Create(ctx, key, hash); err != nil {
		t.Fatalf("Create: %v", err)
	}

	got, err := store.Get(ctx, key.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got == nil || got.ID != key.ID || got.UserID != user.ID || got.Name != key.Name {
		t.Fatalf("Get = %+v", got)
	}
	if len(got.Scopes) != 1 || got.Scopes[0] != "tasks:read" {
		t.Fatalf("scopes = %v", got.Scopes)
	}

	byHash, err := store.ByTokenHash(ctx, hash)
	if err != nil {
		t.Fatalf("ByTokenHash: %v", err)
	}
	if byHash == nil || byHash.ID != key.ID {
		t.Fatalf("ByTokenHash = %+v", byHash)
	}

	// An unknown id and an unknown hash are misses, not errors.
	if got, err := store.Get(ctx, uniqueID("missing")); err != nil || got != nil {
		t.Fatalf("Get(missing) = %+v, %v", got, err)
	}
	if got, err := store.ByTokenHash(ctx, uniqueName("nope")); err != nil || got != nil {
		t.Fatalf("ByTokenHash(missing) = %+v, %v", got, err)
	}
	// No hash is a miss by construction: the unique column never holds "".
	if got, err := store.ByTokenHash(ctx, ""); err != nil || got != nil {
		t.Fatalf("ByTokenHash(\"\") = %+v, %v", got, err)
	}

	list, err := store.ListForUser(ctx, user.ID)
	if err != nil {
		t.Fatalf("ListForUser: %v", err)
	}
	if len(list) != 1 || list[0].ID != key.ID || len(list[0].Scopes) != 1 {
		t.Fatalf("ListForUser = %+v", list)
	}

	all, err := store.ListAll(ctx)
	if err != nil {
		t.Fatalf("ListAll: %v", err)
	}
	found := false
	for _, k := range all {
		if k.ID == key.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("ListAll did not include %s", key.ID)
	}

	// SetScopes replaces the subset, including emptying it.
	if err := store.SetScopes(ctx, key.ID, []string{"tasks:write", "resources:read"}); err != nil {
		t.Fatalf("SetScopes: %v", err)
	}
	got, err = store.Get(ctx, key.ID)
	if err != nil {
		t.Fatalf("Get after SetScopes: %v", err)
	}
	if len(got.Scopes) != 2 {
		t.Fatalf("scopes after SetScopes = %v", got.Scopes)
	}
	if err := store.SetScopes(ctx, key.ID, []string{}); err != nil {
		t.Fatalf("SetScopes(empty): %v", err)
	}
	got, err = store.Get(ctx, key.ID)
	if err != nil {
		t.Fatalf("Get after SetScopes(empty): %v", err)
	}
	if len(got.Scopes) != 0 {
		t.Fatalf("scopes after clearing = %v", got.Scopes)
	}

	// Update touches the label and the expiry only.
	expires := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)
	key.Name = uniqueName("renamed")
	key.ExpiresAt = &expires
	if err := store.Update(ctx, key); err != nil {
		t.Fatalf("Update: %v", err)
	}
	got, err = store.Get(ctx, key.ID)
	if err != nil {
		t.Fatalf("Get after Update: %v", err)
	}
	if got.Name != key.Name {
		t.Fatalf("name = %q, want %q", got.Name, key.Name)
	}
	if got.ExpiresAt == nil || !got.ExpiresAt.Equal(expires) {
		t.Fatalf("expires_at = %v, want %v", got.ExpiresAt, expires)
	}

	used := time.Now().UTC().Truncate(time.Second)
	if err := store.Touch(ctx, key.ID, used); err != nil {
		t.Fatalf("Touch: %v", err)
	}
	got, err = store.Get(ctx, key.ID)
	if err != nil {
		t.Fatalf("Get after Touch: %v", err)
	}
	if got.LastUsedAt == nil || !got.LastUsedAt.Equal(used) {
		t.Fatalf("last_used_at = %v, want %v", got.LastUsedAt, used)
	}

	// A revoked key keeps its row (the audit trail) and disappears from every
	// live read.
	if err := store.Revoke(ctx, key.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if got, err := store.Get(ctx, key.ID); err != nil || got != nil {
		t.Fatalf("Get(revoked) = %+v, %v", got, err)
	}
	// ByTokenHash deliberately returns revoked keys (see auth.APIKeyStore): the
	// caller decides with Active, so a revoked credential must come back with
	// its revocation stamped rather than disappear into a 401 that looks like a
	// typo.
	if got, err := store.ByTokenHash(ctx, hash); err != nil || got == nil {
		t.Fatalf("ByTokenHash(revoked) = %+v, %v", got, err)
	} else if got.RevokedAt == nil || got.Active(time.Now()) {
		t.Fatalf("revoked key = %+v, want a revocation and Active()=false", got)
	}
	live, err := store.ListAll(ctx)
	if err != nil {
		t.Fatalf("ListAll after Revoke: %v", err)
	}
	for _, k := range live {
		if k.ID == key.ID {
			t.Fatalf("revoked key %s is still listed", key.ID)
		}
	}
}

func TestAPIKeyStoreRejectsIncompleteKeys(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewAPIKeyStore(db)
	user := newTestUser(t, db)

	cases := []struct {
		name string
		key  *auth.APIKey
		hash string
	}{
		{name: "nil key", key: nil, hash: "h"},
		{name: "no id", key: &auth.APIKey{UserID: user.ID}, hash: "h"},
		{name: "no hash", key: &auth.APIKey{ID: uniqueID("key"), UserID: user.ID}, hash: ""},
		{name: "no user", key: &auth.APIKey{ID: uniqueID("key")}, hash: "h"},
	}
	for _, c := range cases {
		if err := store.Create(ctx, c.key, c.hash); err == nil {
			t.Fatalf("%s: Create succeeded, want a validation error", c.name)
		}
	}

	if err := store.Update(ctx, nil); err == nil {
		t.Fatal("Update(nil) succeeded")
	}
	if err := store.Update(ctx, &auth.APIKey{}); err == nil {
		t.Fatal("Update(no id) succeeded")
	}
}

// A key never lands without its scopes, and a credential that cannot be written
// twice must not leave a half row behind.
func TestAPIKeyStoreTransactionRollsBackOnDuplicateScope(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewAPIKeyStore(db)
	user := newTestUser(t, db)
	key := newTestAPIKey("apikey-dup", user.ID)
	key.Scopes = []string{"tasks:read", "tasks:read"}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM api_keys WHERE id = ?`, key.ID).Error })

	if err := store.Create(ctx, key, uniqueName("hash")); err == nil {
		t.Fatal("Create with a duplicated scope succeeded")
	}
	var n int64
	if err := db.Model(&model.APIKey{}).Where("id = ?", key.ID).Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Fatalf("rolled back write left %d api_keys rows", n)
	}
}

func TestAPIKeyStoreSetScopesRefusesDuplicates(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewAPIKeyStore(db)
	user := newTestUser(t, db)
	key := newTestAPIKey("apikey-set", user.ID)
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM api_keys WHERE id = ?`, key.ID).Error })
	if err := store.Create(ctx, key, uniqueName("hash")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := store.SetScopes(ctx, key.ID, []string{"tasks:read", "tasks:read"}); err == nil {
		t.Fatal("SetScopes with a duplicated permission succeeded")
	}
	// The delete and the re-insert share a transaction, so the original subset
	// is still there after the refused write.
	got, err := store.Get(ctx, key.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(got.Scopes) != 1 || got.Scopes[0] != "tasks:read" {
		t.Fatalf("scopes after the refused write = %v", got.Scopes)
	}
}

func TestAPIKeyStoreReportsDeadPool(t *testing.T) {
	broken := NewAPIKeyStore(closedDB(t))
	ctx := context.Background()
	user := newTestUser(t, openGovernanceDB(t))

	if err := broken.Create(ctx, newTestAPIKey("apikey-dead", user.ID), "h"); err == nil {
		t.Fatal("Create on a closed pool succeeded")
	}
	if _, err := broken.Get(ctx, "k"); err == nil {
		t.Fatal("Get on a closed pool succeeded")
	}
	if _, err := broken.ByTokenHash(ctx, "h"); err == nil {
		t.Fatal("ByTokenHash on a closed pool succeeded")
	}
	if _, err := broken.ListForUser(ctx, user.ID); err == nil {
		t.Fatal("ListForUser on a closed pool succeeded")
	}
	if _, err := broken.ListAll(ctx); err == nil {
		t.Fatal("ListAll on a closed pool succeeded")
	}
	if err := broken.SetScopes(ctx, "k", []string{"tasks:read"}); err == nil {
		t.Fatal("SetScopes on a closed pool succeeded")
	}
	if err := broken.Update(ctx, &auth.APIKey{ID: "k"}); err == nil {
		t.Fatal("Update on a closed pool succeeded")
	}
	if err := broken.Revoke(ctx, "k"); err == nil {
		t.Fatal("Revoke on a closed pool succeeded")
	}
	if err := broken.Touch(ctx, "k", time.Now()); err == nil {
		t.Fatal("Touch on a closed pool succeeded")
	}
}

// decorate is reached through Get, but its two failure shapes — a nil key and a
// scope query that fails after the key was read — are pinned directly so a
// future refactor cannot drop the guard.
func TestAPIKeyStoreDecorateEdges(t *testing.T) {
	db := openGovernanceDB(t)
	s := &apiKeyStore{db: db}
	if got, err := s.decorate(context.Background(), nil); err != nil || got != nil {
		t.Fatalf("decorate(nil) = %+v, %v", got, err)
	}
	if _, err := s.decorate(context.Background(), &auth.APIKey{ID: "k"}); err != nil {
		t.Fatalf("decorate(unknown key) = %v", err)
	}

	broken := &apiKeyStore{db: closedDB(t)}
	if _, err := broken.decorate(context.Background(), &auth.APIKey{ID: "k"}); err == nil {
		t.Fatal("decorate on a closed pool succeeded")
	}
	if _, err := broken.decorateAll(context.Background(), []model.APIKey{{ID: "k"}}); err == nil {
		t.Fatal("decorateAll on a closed pool succeeded")
	}
	// No rows is not an error, and it is not nil either: the API renders [].
	out, err := s.decorateAll(context.Background(), nil)
	if err != nil {
		t.Fatalf("decorateAll(nil): %v", err)
	}
	if out == nil || len(out) != 0 {
		t.Fatalf("decorateAll(nil) = %#v", out)
	}
}
