package backup

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"os"
)

// readRandom is the CSPRNG behind the archive nonce and the checkpoint id. It
// is a variable for the same reason lookPath is one: whether the system's
// randomness can be read is a property of the machine, and both callers have a
// documented answer for the day it cannot — EncryptFile refuses, newID falls
// back to a timestamp. Every build uses crypto/rand.
var readRandom = rand.Read

// backupKey derives the 32-byte AES key from the provided secret. Reusing one
// derivation keeps the backup encryption consistent with the rest of the
// project's "sha256 of the configured secret" convention.
func backupKey(secret []byte) []byte {
	sum := sha256.Sum256(secret)
	return sum[:]
}

// EncryptFile encrypts the file at src into dst with AES-256-GCM. The output is
// nonce || ciphertext || tag, so the whole archive is opaque at rest and a stolen
// backup volume yields nothing without the key.
func EncryptFile(src, dst string, secret []byte) error {
	plain, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	// backupKey returns sha256 output, which is always 32 bytes, so the AES-256
	// block cannot fail to build; GCM accepts every AES block size, so the AEAD
	// cannot fail either. The two error returns the standard library declares are
	// dead by construction and are not carried.
	block, _ := aes.NewCipher(backupKey(secret))
	gcm, _ := cipher.NewGCM(block)
	nonce := make([]byte, gcm.NonceSize())
	if _, err := readRandom(nonce); err != nil {
		return err
	}
	ciphertext := gcm.Seal(nil, nonce, plain, nil)
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	if _, err := out.Write(nonce); err != nil {
		return err
	}
	if _, err := out.Write(ciphertext); err != nil {
		return err
	}
	return out.Sync()
}

// DecryptFile reverses EncryptFile.
func DecryptFile(src, dst string, secret []byte) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	// The same two constructors as EncryptFile, with the same reasoning: neither
	// can fail for a sha256 key, so neither error is carried.
	block, _ := aes.NewCipher(backupKey(secret))
	gcm, _ := cipher.NewGCM(block)
	ns := gcm.NonceSize()
	if len(data) < ns {
		return errors.New("backup: encrypted file too short")
	}
	nonce, ct := data[:ns], data[ns:]
	plain, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, plain, 0o600)
}
