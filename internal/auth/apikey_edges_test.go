package auth

// AuthenticateAPIKey resolves a raw key into a principal, so the two store reads
// behind it (the owner, and the owner's permissions) decide whether a valid key
// is usable at all. Both have to fail closed with an error the handler can map,
// never with a principal that carries no permissions but looks authenticated.

import (
	"context"
	"errors"
	"testing"
	"time"

	"agenthub/internal/authz"
)

func TestAuthenticateAPIKeyWithAMissingOwner(t *testing.T) {
	ctx := context.Background()
	users, keys := newMemUserStore(), newMemAPIKeys()
	svc := New(users, newMemSessionStore(), &memOAuthStore{}, keys, authz.New(nil), Options{TTL: time.Hour})
	// The key points at an account that no longer exists: a deleted user must
	// not keep a working credential alive.
	raw := seedKey(t, keys, &User{ID: "user-gone"}, nil)
	if _, _, err := svc.AuthenticateAPIKey(ctx, raw); err != ErrAPIKeyNotFound {
		t.Fatalf("err = %v, want ErrAPIKeyNotFound", err)
	}
}

func TestAuthenticateAPIKeyWhenPermissionsCannotBeLoaded(t *testing.T) {
	ctx := context.Background()
	users, keys := newMemUserStore(), newMemAPIKeys()
	if err := users.Create(ctx, &User{ID: "user-1", Email: "u@example.com", Name: "U", Status: StatusActive}); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	svc := New(users, newMemSessionStore(), &memOAuthStore{}, keys,
		authz.New(failingAuthz{err: errStoreDown}), Options{TTL: time.Hour})
	raw := seedKey(t, keys, &User{ID: "user-1"}, nil)
	// Degrading to "no permissions" would silently turn a misconfigured store
	// into 403s everywhere; the failure has to surface as a 500 instead.
	if _, _, err := svc.AuthenticateAPIKey(ctx, raw); !errors.Is(err, errStoreDown) {
		t.Fatalf("err = %v, want %v", err, errStoreDown)
	}
}
