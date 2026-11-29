package auth

// Every credential this package mints (a salt, a session token, an id, an API
// key) comes from the kernel RNG. If that source fails the only safe answer is
// an error: a guessable session token or a reused salt is worse than a 500.
// randRead is the seam that lets these arms run without waiting for a real RNG
// failure, which is not something a test can provoke.

import (
	"context"
	"errors"
	"strings"
	"testing"
)

var errRandDown = errors.New("rng unavailable")

// withRandRead swaps the CSPRNG for the duration of the test and restores it.
func withRandRead(t *testing.T, fn func([]byte) (int, error)) {
	t.Helper()
	old := randRead
	randRead = fn
	t.Cleanup(func() { randRead = old })
}

// noEntropy makes every draw fail.
func noEntropy(t *testing.T) {
	t.Helper()
	withRandRead(t, func([]byte) (int, error) { return 0, errRandDown })
}

// firstDrawOnly lets the first draw succeed (a state token) and fails the rest
// (the verifier that follows it).
func firstDrawOnly(t *testing.T) {
	t.Helper()
	draws := 0
	withRandRead(t, func(p []byte) (int, error) {
		draws++
		if draws > 1 {
			return 0, errRandDown
		}
		for i := range p {
			p[i] = byte(i)
		}
		return len(p), nil
	})
}

func TestHashPasswordFailsWithoutEntropy(t *testing.T) {
	noEntropy(t)
	if _, err := HashPassword("correct horse"); !errors.Is(err, errRandDown) {
		t.Fatalf("HashPassword err = %v, want the RNG failure", err)
	}
}

func TestRegisterFailsWithoutEntropy(t *testing.T) {
	svc, users, _ := newTestService()
	noEntropy(t)
	if _, err := svc.Register(context.Background(), "u@example.com", "correct horse", "U"); !errors.Is(err, errRandDown) {
		t.Fatalf("Register err = %v, want the RNG failure", err)
	}
	// Nothing may be persisted: a row without a hash would be a password-less
	// account that the login path treats as OAuth-only.
	if got, _ := users.Count(context.Background()); got != 0 {
		t.Fatalf("user count = %d, want no row written", got)
	}
}

func TestBootstrapAdminFailsWithoutEntropy(t *testing.T) {
	svc, users, _ := newTestService()
	noEntropy(t)
	if err := svc.BootstrapAdmin(context.Background(), "root@example.com", "correct horse", ""); !errors.Is(err, errRandDown) {
		t.Fatalf("BootstrapAdmin err = %v, want the RNG failure", err)
	}
	if got, _ := users.Count(context.Background()); got != 0 {
		t.Fatalf("user count = %d, want no owner row written", got)
	}
}

func TestNewTokenFailsWithoutEntropy(t *testing.T) {
	noEntropy(t)
	if token, err := NewToken(); err == nil || token != "" {
		t.Fatalf("NewToken = %q / %v, want an empty token and an error", token, err)
	}
}

func TestNewVerifierFailsWithoutEntropy(t *testing.T) {
	noEntropy(t)
	if v, err := NewVerifier(); err == nil || v != "" {
		t.Fatalf("NewVerifier = %q / %v, want an empty verifier and an error", v, err)
	}
}

func TestNewIDFallsBackWithoutEntropy(t *testing.T) {
	noEntropy(t)
	id := NewID("user")
	// The fallback is a prefixed timestamp: still unique within the process,
	// which is all an id needs to be when the RNG is gone.
	if !strings.HasPrefix(id, "user-") || len(id) <= len("user-") {
		t.Fatalf("NewID = %q, want a prefixed fallback", id)
	}
}

func TestNewAPIKeyTokenFailsWithoutEntropy(t *testing.T) {
	noEntropy(t)
	raw, prefix, hash, err := NewAPIKeyToken()
	if !errors.Is(err, errRandDown) || raw != "" || prefix != "" || hash != "" {
		t.Fatalf("NewAPIKeyToken = %q / %q / %q / %v, want only an error", raw, prefix, hash, err)
	}
}

func TestLoginFailsWhenTheSessionTokenCannotBeMinted(t *testing.T) {
	svc, _, _ := newFailingService(t)
	noEntropy(t)
	if _, _, _, err := svc.Login(context.Background(), "u@example.com", "correct horse", "", ""); !errors.Is(err, errRandDown) {
		t.Fatalf("Login err = %v, want the RNG failure instead of a session", err)
	}
}

func TestBeginOAuthFailsWhenStateCannotBeMinted(t *testing.T) {
	svc, _, _ := newOAuthTestService(OAuthConfig{
		Enabled: true,
		Google:  ProviderConfig{ClientID: "g-id", ClientSecret: "g-sec"},
	})
	noEntropy(t)
	if _, _, _, err := svc.BeginOAuth("google", "https://app.example/cb"); !errors.Is(err, errRandDown) {
		t.Fatalf("BeginOAuth err = %v, want the RNG failure", err)
	}
}

func TestBeginOAuthFailsWhenVerifierCannotBeMinted(t *testing.T) {
	svc, _, _ := newOAuthTestService(OAuthConfig{
		Enabled: true,
		Google:  ProviderConfig{ClientID: "g-id", ClientSecret: "g-sec"},
	})
	firstDrawOnly(t)
	if _, _, _, err := svc.BeginOAuth("google", "https://app.example/cb"); !errors.Is(err, errRandDown) {
		t.Fatalf("BeginOAuth err = %v, want the verifier draw to fail", err)
	}
}
