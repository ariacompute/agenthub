package credentials

import (
	"context"
	"errors"
	"testing"

	"agenthub/internal/secure"
)

type stubSource struct {
	cipher string
	err    error
}

func (s stubSource) ModelAPIKeyCiphertext(context.Context, string) (string, error) {
	return s.cipher, s.err
}

func TestSealAndResolveModelAPIKey(t *testing.T) {
	secure.Configure("test-encryption-key", "test-encryption-key")
	t.Cleanup(func() { secure.Configure("", "") })

	ciphertext, err := SealModelAPIKey("  sk-test  ")
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if ciphertext == "" || ciphertext == "sk-test" {
		t.Fatalf("ciphertext = %q", ciphertext)
	}
	svc := New(stubSource{cipher: ciphertext})
	key, err := svc.ResolveModelAPIKey(context.Background(), "model-1")
	if err != nil || key != "sk-test" {
		t.Fatalf("resolve = %q, %v; want sk-test", key, err)
	}

	if _, err := New(stubSource{}).ResolveModelAPIKey(context.Background(), "model-1"); !errors.Is(err, ErrMissing) {
		t.Fatalf("empty ciphertext error = %v, want ErrMissing", err)
	}
	if _, err := New(stubSource{cipher: "not-ciphertext"}).ResolveModelAPIKey(context.Background(), "model-1"); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("bad ciphertext error = %v, want ErrDecrypt", err)
	}
}

func TestSealRefusesWithoutEncryptionKey(t *testing.T) {
	secure.Configure("", "")
	if _, err := SealModelAPIKey("sk-test"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("seal without key = %v, want ErrUnavailable", err)
	}
	if _, err := SealModelAPIKey("   "); !errors.Is(err, ErrMissing) {
		t.Fatalf("empty key = %v, want ErrMissing", err)
	}
}
