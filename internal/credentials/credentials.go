// Package credentials seals, stores and resolves provider credentials saved on
// resources. Encryption reuses internal/secure; this package owns the lifecycle
// of a model API key: never returned over the API, only resolved at call time.
package credentials

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"agenthub/internal/httputil"
	"agenthub/internal/secure"
)

// CodeEncryptionUnavailable is returned when a direct API key is saved on an
// instance with no AGENTHUB_ENCRYPTION_KEY configured.
const CodeEncryptionUnavailable = httputil.Code("credential_encryption_unavailable")

// Store errors returned by the cipher source are wrapped; these sentinels let
// the adapter distinguish a missing key from a decryption failure without
// exposing the underlying value.
var (
	ErrUnavailable = errors.New("credential encryption unavailable")
	ErrMissing     = errors.New("credential not found")
	ErrDecrypt     = errors.New("credential could not be decrypted")
)

// CipherSource reads the encrypted credential of one resource.
type CipherSource interface {
	ModelAPIKeyCiphertext(ctx context.Context, resourceID string) (string, error)
}

// Service owns credential encryption and runtime resolution.
type Service struct {
	source CipherSource
}

// New builds a credential service over source. A nil source is valid: sealing
// still works and resolution reports ErrMissing.
func New(source CipherSource) *Service {
	return &Service{source: source}
}

// SealModelAPIKey encrypts a console-entered provider key. It refuses when no
// encryption key is configured rather than sealing with an empty secret.
func SealModelAPIKey(plaintext string) (string, error) {
	key := strings.TrimSpace(plaintext)
	if key == "" {
		return "", ErrMissing
	}
	if !secure.Configured() {
		return "", ErrUnavailable
	}
	return secure.EncryptDefault(key)
}

// ResolveModelAPIKey returns the decrypted provider key for a resource. A
// missing or undecryptable secret is an error: callers must not silently send
// an unauthenticated request when the resource is configured to use a stored
// key.
func (s *Service) ResolveModelAPIKey(ctx context.Context, resourceID string) (string, error) {
	if s == nil || s.source == nil {
		return "", ErrMissing
	}
	ciphertext, err := s.source.ModelAPIKeyCiphertext(ctx, resourceID)
	if err != nil {
		return "", fmt.Errorf("load model credential: %w", err)
	}
	if strings.TrimSpace(ciphertext) == "" {
		return "", ErrMissing
	}
	key, err := secure.DecryptDefault(ciphertext)
	if err != nil {
		return "", ErrDecrypt
	}
	return key, nil
}
