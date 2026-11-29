package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"agenthub/internal/auth"
)

// The identity store is three tables behind three ports: users (with their roles
// and groups attached), server side sessions, and third-party account bindings.
// The cases below pin the guards, the soft delete, the login lockout, and the
// "empty hash means keep the current one" rule that keeps a rename from wiping a
// password.

func TestUserStoreIdentityCreateAndRead(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewUserStore(db)
	email := uniqueName("create") + "@example.com"
	u := &auth.User{ID: uniqueID("user"), Email: email, Name: "Ada"}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM users WHERE id = ?`, u.ID).Error })

	if err := store.Create(ctx, nil); err == nil {
		t.Fatal("Create(nil) succeeded")
	}
	if err := store.Create(ctx, &auth.User{Email: email}); err == nil {
		t.Fatal("Create(no id) succeeded")
	}
	if err := store.Create(ctx, u); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if u.Status != auth.StatusActive || u.CreatedAt.IsZero() || u.UpdatedAt.IsZero() {
		t.Fatalf("Create did not fill the defaults: %+v", u)
	}

	// The email is unique, and the violation is mapped onto the domain error.
	if err := store.Create(ctx, &auth.User{ID: uniqueID("user"), Email: email}); !errors.Is(err, auth.ErrEmailTaken) {
		t.Fatalf("Create(duplicate email) = %v, want ErrEmailTaken", err)
	}

	// An email-less account is allowed: WeChat logins have none, and the unique
	// index treats NULLs as distinct.
	wechat := &auth.User{ID: uniqueID("user"), Name: "wechat"}
	if err := store.Create(ctx, wechat); err != nil {
		t.Fatalf("Create(no email): %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM users WHERE id = ?`, wechat.ID).Error })

	got, err := store.Get(ctx, u.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got == nil || got.Email != email || got.Name != "Ada" || got.Status != auth.StatusActive {
		t.Fatalf("Get = %+v", got)
	}
	if got, err := store.Get(ctx, uniqueID("user-missing")); err != nil || got != nil {
		t.Fatalf("Get(missing) = %+v, %v", got, err)
	}

	// Email lookup is trimmed and case folded, so a differently cased login
	// finds the same account.
	byEmail, err := store.GetByEmail(ctx, "  "+uniqueUpper(email)+"  ")
	if err != nil {
		t.Fatalf("GetByEmail: %v", err)
	}
	if byEmail == nil || byEmail.ID != u.ID {
		t.Fatalf("GetByEmail = %+v", byEmail)
	}
	if got, err := store.GetByEmail(ctx, "   "); err != nil || got != nil {
		t.Fatalf("GetByEmail(blank) = %+v, %v", got, err)
	}
	if got, err := store.GetByEmail(ctx, uniqueName("nobody")+"@example.com"); err != nil || got != nil {
		t.Fatalf("GetByEmail(unknown) = %+v, %v", got, err)
	}

	// Roles and groups are attached on read.
	if err := db.Exec(`INSERT INTO user_roles (user_id, role_id) VALUES (?, 'role-viewer')`, u.ID).Error; err != nil {
		t.Fatalf("attach role: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM user_roles WHERE user_id = ?`, u.ID).Error })
	got, err = store.Get(ctx, u.ID)
	if err != nil {
		t.Fatalf("Get(role): %v", err)
	}
	if len(got.Roles) != 1 || got.Roles[0] != "role-viewer" {
		t.Fatalf("roles = %v", got.Roles)
	}

	list, err := store.List(ctx, "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	found := false
	for _, item := range list {
		if item.ID == u.ID {
			found = true
			if len(item.Roles) != 1 {
				t.Fatalf("listed user = %+v", item)
			}
		}
	}
	if !found {
		t.Fatalf("List did not include %s", u.ID)
	}
	searched, err := store.List(ctx, "ADA-")
	if err != nil {
		t.Fatalf("List(query): %v", err)
	}
	for _, item := range searched {
		if item.ID == u.ID {
			t.Fatalf("a name query matched the wrong user: %+v", item)
		}
	}
	if n, err := store.Count(ctx); err != nil || n < 2 {
		t.Fatalf("Count = %d, %v", n, err)
	}
}

func TestUserStoreIdentityUpdateAndStatus(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewUserStore(db)
	switcher := store.(*userStore) // SetStatus is the admin switch, outside the port
	taken := newTestUser(t, db)
	u := newTestUser(t, db)
	u.PasswordHash = "hash-1"
	if err := store.Update(ctx, u); err != nil {
		t.Fatalf("Update(password): %v", err)
	}

	if err := store.Update(ctx, nil); err == nil {
		t.Fatal("Update(nil) succeeded")
	}
	if err := store.Update(ctx, &auth.User{}); err == nil {
		t.Fatal("Update(no id) succeeded")
	}

	// Renaming without a hash keeps the stored one.
	rename := &auth.User{ID: u.ID, Email: u.Email, Name: "renamed", Status: auth.StatusActive}
	if err := store.Update(ctx, rename); err != nil {
		t.Fatalf("Update(rename): %v", err)
	}
	got, err := store.Get(ctx, u.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Name != "renamed" || got.PasswordHash != "hash-1" {
		t.Fatalf("user after rename = %+v", got)
	}

	// Disabling stamps disabled_at; a second edit keeps the original date.
	disabledAt := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	disabled := &auth.User{ID: u.ID, Email: u.Email, Name: "renamed", Status: auth.StatusDisabled, DisabledAt: &disabledAt}
	if err := store.Update(ctx, disabled); err != nil {
		t.Fatalf("Update(disable): %v", err)
	}
	got, err = store.Get(ctx, u.ID)
	if err != nil {
		t.Fatalf("Get(disabled): %v", err)
	}
	if got.Status != auth.StatusDisabled || got.DisabledAt == nil || !got.DisabledAt.Equal(disabledAt) {
		t.Fatalf("disabled user = %+v", got)
	}
	// Re-enabling clears the stamp.
	if err := store.Update(ctx, &auth.User{ID: u.ID, Email: u.Email, Name: "renamed", Status: auth.StatusActive}); err != nil {
		t.Fatalf("Update(enable): %v", err)
	}
	got, err = store.Get(ctx, u.ID)
	if err != nil {
		t.Fatalf("Get(enabled): %v", err)
	}
	if got.Status != auth.StatusActive || got.DisabledAt != nil {
		t.Fatalf("enabled user = %+v", got)
	}

	// Taking another account's email is refused, not silently written.
	if err := store.Update(ctx, &auth.User{ID: u.ID, Email: taken.Email, Status: auth.StatusActive}); !errors.Is(err, auth.ErrEmailTaken) {
		t.Fatalf("Update(duplicate email) = %v, want ErrEmailTaken", err)
	}

	// The admin switch derives disabled_at from the status.
	if err := switcher.SetStatus(ctx, u.ID, auth.StatusDisabled); err != nil {
		t.Fatalf("SetStatus(disabled): %v", err)
	}
	got, err = store.Get(ctx, u.ID)
	if err != nil {
		t.Fatalf("Get(disabled): %v", err)
	}
	if got.Status != auth.StatusDisabled || got.DisabledAt == nil {
		t.Fatalf("SetStatus(disabled) = %+v", got)
	}
	if err := switcher.SetStatus(ctx, u.ID, auth.StatusActive); err != nil {
		t.Fatalf("SetStatus(active): %v", err)
	}
	got, err = store.Get(ctx, u.ID)
	if err != nil {
		t.Fatalf("Get(active): %v", err)
	}
	if got.DisabledAt != nil {
		t.Fatalf("SetStatus(active) left disabled_at = %v", got.DisabledAt)
	}

	// A delete is a soft delete: the row stays, marked deleted.
	if err := store.Delete(ctx, u.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	got, err = store.Get(ctx, u.ID)
	if err != nil {
		t.Fatalf("Get(deleted): %v", err)
	}
	if got == nil || got.Status != auth.StatusDeleted {
		t.Fatalf("deleted user = %+v", got)
	}
	var rows int64
	if err := db.Table("users").Where("id = ?", u.ID).Count(&rows).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if rows != 1 {
		t.Fatalf("users rows = %d, want the soft-deleted row", rows)
	}
}

func TestUserStoreLoginLockCoversTheReset(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewUserStore(db)
	u := newTestUser(t, db)

	// A fresh account is not locked.
	if until, err := store.LockedUntil(ctx, u.Email); err != nil || until != nil {
		t.Fatalf("LockedUntil(fresh) = %v, %v", until, err)
	}

	for i := 0; i < auth.MaxLoginAttempts-1; i++ {
		if err := store.RecordLoginFailure(ctx, u.Email); err != nil {
			t.Fatalf("RecordLoginFailure %d: %v", i, err)
		}
	}
	if until, err := store.LockedUntil(ctx, u.Email); err != nil || until != nil {
		t.Fatalf("LockedUntil(below threshold) = %v, %v", until, err)
	}
	// The threshold call locks the account, and the lookup is case-insensitive.
	if err := store.RecordLoginFailure(ctx, uniqueUpper(u.Email)); err != nil {
		t.Fatalf("RecordLoginFailure(threshold): %v", err)
	}
	until, err := store.LockedUntil(ctx, u.Email)
	if err != nil {
		t.Fatalf("LockedUntil: %v", err)
	}
	if until == nil || !until.After(time.Now()) {
		t.Fatalf("LockedUntil = %v, want a future lock", until)
	}
	var attempts int
	if err := db.Raw(`SELECT failed_login_attempts FROM users WHERE id = ?`, u.ID).Scan(&attempts).Error; err != nil {
		t.Fatalf("read attempts: %v", err)
	}
	if attempts != auth.MaxLoginAttempts {
		t.Fatalf("failed_login_attempts = %d, want %d", attempts, auth.MaxLoginAttempts)
	}

	if err := store.ResetLoginAttempts(ctx, u.Email); err != nil {
		t.Fatalf("ResetLoginAttempts: %v", err)
	}
	until, err = store.LockedUntil(ctx, u.Email)
	if err != nil {
		t.Fatalf("LockedUntil(reset): %v", err)
	}
	if until != nil {
		t.Fatalf("LockedUntil after reset = %v", until)
	}
	// An unknown address is simply not locked.
	if until, err := store.LockedUntil(ctx, uniqueName("ghost")+"@example.com"); err != nil || until != nil {
		t.Fatalf("LockedUntil(unknown) = %v, %v", until, err)
	}
}

func TestSessionStoreLifecycle(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewSessionStore(db)
	u := newTestUser(t, db)
	now := time.Now().UTC().Truncate(time.Second)
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM sessions WHERE user_id = ?`, u.ID).Error })

	session := &auth.Session{
		ID:         uniqueID("sess"),
		UserID:     u.ID,
		CreatedAt:  now,
		ExpiresAt:  now.Add(time.Hour),
		LastSeenAt: now,
		UserAgent:  "test-agent",
		IP:         "127.0.0.1",
	}
	if err := store.Create(ctx, nil, "h"); err == nil {
		t.Fatal("Create(nil) succeeded")
	}
	if err := store.Create(ctx, &auth.Session{}, "h"); err == nil {
		t.Fatal("Create(no id) succeeded")
	}
	if err := store.Create(ctx, session, ""); err == nil {
		t.Fatal("Create(no hash) succeeded")
	}
	if err := store.Create(ctx, session, uniqueName("hash")); err != nil {
		t.Fatalf("Create: %v", err)
	}

	got, err := store.ByTokenHash(ctx, uniqueName("hash"))
	if err != nil {
		t.Fatalf("ByTokenHash: %v", err)
	}
	if got != nil {
		t.Fatalf("ByTokenHash(other hash) = %+v", got)
	}
	if got, err := store.ByTokenHash(ctx, ""); err != nil || got != nil {
		t.Fatalf("ByTokenHash(\"\") = %+v, %v", got, err)
	}

	sessions, err := store.ListForUser(ctx, u.ID)
	if err != nil {
		t.Fatalf("ListForUser: %v", err)
	}
	if len(sessions) != 1 || sessions[0].ID != session.ID || sessions[0].UserAgent != "test-agent" {
		t.Fatalf("ListForUser = %+v", sessions)
	}

	seen := now.Add(5 * time.Minute)
	if err := store.Touch(ctx, session.ID, seen); err != nil {
		t.Fatalf("Touch: %v", err)
	}
	sessions, err = store.ListForUser(ctx, u.ID)
	if err != nil {
		t.Fatalf("ListForUser: %v", err)
	}
	if !sessions[0].LastSeenAt.Equal(seen) {
		t.Fatalf("last_seen_at = %v, want %v", sessions[0].LastSeenAt, seen)
	}

	if err := store.Revoke(ctx, session.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	sessions, err = store.ListForUser(ctx, u.ID)
	if err != nil {
		t.Fatalf("ListForUser: %v", err)
	}
	if sessions[0].RevokedAt == nil {
		t.Fatalf("Revoke did not stamp revoked_at: %+v", sessions[0])
	}

	// RevokeForUser is the "kick every browser" switch.
	second := &auth.Session{ID: uniqueID("sess"), UserID: u.ID, CreatedAt: now, ExpiresAt: now.Add(time.Hour), LastSeenAt: now}
	if err := store.Create(ctx, second, uniqueName("hash2")); err != nil {
		t.Fatalf("Create(second): %v", err)
	}
	if err := store.RevokeForUser(ctx, u.ID); err != nil {
		t.Fatalf("RevokeForUser: %v", err)
	}
	sessions, err = store.ListForUser(ctx, u.ID)
	if err != nil {
		t.Fatalf("ListForUser: %v", err)
	}
	for _, s := range sessions {
		if s.RevokedAt == nil {
			t.Fatalf("session %s survived RevokeForUser", s.ID)
		}
	}

	// Expired sessions are swept; a live one stays.
	expired := &auth.Session{ID: uniqueID("sess"), UserID: u.ID, CreatedAt: now.Add(-2 * time.Hour), ExpiresAt: now.Add(-time.Hour), LastSeenAt: now}
	if err := store.Create(ctx, expired, uniqueName("hash3")); err != nil {
		t.Fatalf("Create(expired): %v", err)
	}
	if err := store.DeleteExpired(ctx, now); err != nil {
		t.Fatalf("DeleteExpired: %v", err)
	}
	sessions, err = store.ListForUser(ctx, u.ID)
	if err != nil {
		t.Fatalf("ListForUser: %v", err)
	}
	for _, s := range sessions {
		if s.ID == expired.ID {
			t.Fatalf("expired session survived the sweep")
		}
	}
}

func TestOAuthStoreLifecycle(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewOAuthStore(db)
	u := newTestUser(t, db)
	subject := uniqueName("subject")
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM oauth_accounts WHERE user_id = ?`, u.ID).Error })

	if got, err := store.Find(ctx, "", subject); err != nil || got != nil {
		t.Fatalf("Find(no provider) = %+v, %v", got, err)
	}
	if got, err := store.Find(ctx, "wechat", ""); err != nil || got != nil {
		t.Fatalf("Find(no subject) = %+v, %v", got, err)
	}
	if got, err := store.Find(ctx, "wechat", subject); err != nil || got != nil {
		t.Fatalf("Find(missing) = %+v, %v", got, err)
	}

	if err := store.Link(ctx, nil); err == nil {
		t.Fatal("Link(nil) succeeded")
	}
	if err := store.Link(ctx, &auth.OAuthAccount{Provider: "wechat", Subject: subject}); err == nil {
		t.Fatal("Link(no user) succeeded")
	}
	if err := store.Link(ctx, &auth.OAuthAccount{UserID: u.ID, Subject: subject}); err == nil {
		t.Fatal("Link(no provider) succeeded")
	}
	if err := store.Link(ctx, &auth.OAuthAccount{UserID: u.ID, Provider: "wechat"}); err == nil {
		t.Fatal("Link(no subject) succeeded")
	}

	account := &auth.OAuthAccount{UserID: u.ID, Provider: "wechat", Subject: subject, Email: "wx@example.com"}
	if err := store.Link(ctx, account); err != nil {
		t.Fatalf("Link: %v", err)
	}
	if account.ID == "" {
		t.Fatal("Link did not generate an id")
	}
	got, err := store.Find(ctx, "wechat", subject)
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if got == nil || got.ID != account.ID || got.UserID != u.ID || got.Email != "wx@example.com" {
		t.Fatalf("Find = %+v", got)
	}
	// Re-linking the same provider identity is a no-op, not a unique violation.
	if err := store.Link(ctx, &auth.OAuthAccount{UserID: u.ID, Provider: "wechat", Subject: subject}); err != nil {
		t.Fatalf("Link(again): %v", err)
	}
	// A second binding for the same user is fine.
	if err := store.Link(ctx, &auth.OAuthAccount{UserID: u.ID, Provider: "github", Subject: uniqueName("gh")}); err != nil {
		t.Fatalf("Link(github): %v", err)
	}

	list, err := store.ListForUser(ctx, u.ID)
	if err != nil {
		t.Fatalf("ListForUser: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("ListForUser = %d bindings", len(list))
	}
	if none, err := store.ListForUser(ctx, uniqueID("user-missing")); err != nil || len(none) != 0 {
		t.Fatalf("ListForUser(unknown) = %d, %v", len(none), err)
	}
}

func TestAuthStoresReportDeadPool(t *testing.T) {
	ctx := context.Background()
	users := NewUserStore(closedDB(t))
	userSwitch := users.(*userStore)
	if err := users.Create(ctx, &auth.User{ID: "u", Email: "u@example.com"}); err == nil {
		t.Fatal("Create on a closed pool succeeded")
	}
	if _, err := users.Get(ctx, "u"); err == nil {
		t.Fatal("Get on a closed pool succeeded")
	}
	if _, err := users.GetByEmail(ctx, "u@example.com"); err == nil {
		t.Fatal("GetByEmail on a closed pool succeeded")
	}
	if err := users.Update(ctx, &auth.User{ID: "u"}); err == nil {
		t.Fatal("Update on a closed pool succeeded")
	}
	if _, err := users.List(ctx, ""); err == nil {
		t.Fatal("List on a closed pool succeeded")
	}
	if _, err := users.Count(ctx); err == nil {
		t.Fatal("Count on a closed pool succeeded")
	}
	if err := users.Delete(ctx, "u"); err == nil {
		t.Fatal("Delete on a closed pool succeeded")
	}
	if err := users.RecordLoginFailure(ctx, "u@example.com"); err == nil {
		t.Fatal("RecordLoginFailure on a closed pool succeeded")
	}
	if err := users.ResetLoginAttempts(ctx, "u@example.com"); err == nil {
		t.Fatal("ResetLoginAttempts on a closed pool succeeded")
	}
	if _, err := users.LockedUntil(ctx, "u@example.com"); err == nil {
		t.Fatal("LockedUntil on a closed pool succeeded")
	}
	if err := userSwitch.SetStatus(ctx, "u", auth.StatusActive); err == nil {
		t.Fatal("SetStatus on a closed pool succeeded")
	}

	sessions := NewSessionStore(closedDB(t))
	if err := sessions.Create(ctx, &auth.Session{ID: "s"}, "h"); err == nil {
		t.Fatal("session Create on a closed pool succeeded")
	}
	if _, err := sessions.ByTokenHash(ctx, "h"); err == nil {
		t.Fatal("ByTokenHash on a closed pool succeeded")
	}
	if err := sessions.Touch(ctx, "s", time.Now()); err == nil {
		t.Fatal("Touch on a closed pool succeeded")
	}
	if err := sessions.Revoke(ctx, "s"); err == nil {
		t.Fatal("Revoke on a closed pool succeeded")
	}
	if err := sessions.RevokeForUser(ctx, "u"); err == nil {
		t.Fatal("RevokeForUser on a closed pool succeeded")
	}
	if _, err := sessions.ListForUser(ctx, "u"); err == nil {
		t.Fatal("ListForUser on a closed pool succeeded")
	}
	if err := sessions.DeleteExpired(ctx, time.Now()); err == nil {
		t.Fatal("DeleteExpired on a closed pool succeeded")
	}

	oauth := NewOAuthStore(closedDB(t))
	if _, err := oauth.Find(ctx, "wechat", "s"); err == nil {
		t.Fatal("oauth Find on a closed pool succeeded")
	}
	if err := oauth.Link(ctx, &auth.OAuthAccount{UserID: "u", Provider: "wechat", Subject: "s"}); err == nil {
		t.Fatal("oauth Link on a closed pool succeeded")
	}
	if _, err := oauth.ListForUser(ctx, "u"); err == nil {
		t.Fatal("oauth ListForUser on a closed pool succeeded")
	}
}

// uniqueUpper is strings.ToUpper, kept local so the case reads as "the login is
// typed in capitals" without importing strings into every file.
func uniqueUpper(s string) string {
	out := []rune(s)
	for i, r := range out {
		if r >= 'a' && r <= 'z' {
			out[i] = r - ('a' - 'A')
		}
	}
	return string(out)
}
