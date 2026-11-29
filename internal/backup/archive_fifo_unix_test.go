//go:build unix

package backup

// A named pipe is the one sink that accepts every byte of an archive and then
// refuses fsync: it is a stream, not a file, so the bytes cannot be made
// durable. That is the arm Pack has for "the archive was written but the
// operating system will not promise it survives a crash".
//
// The fixture is POSIX, so the case lives behind the unix build tag rather than
// pretending to work on Windows.

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPackReportsASyncTheDeviceRefuses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "archive.tar.gz")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("this platform has no named pipes: %v", err)
	}
	// A reader has to be present or opening the pipe for writing blocks. It
	// drains to EOF, which the deferred close in Pack provides.
	done := make(chan struct{})
	go func() {
		defer close(done)
		r, err := os.Open(path)
		if err != nil {
			return
		}
		defer func() { _ = r.Close() }()
		_, _ = io.Copy(io.Discard, r)
	}()

	_, err := Pack(path, strings.NewReader("rows\n"), 5, Manifest{Kind: KindManual, CreatedAt: time.Now().UTC()})
	if err == nil || !strings.Contains(err.Error(), "sync") {
		t.Fatalf("pack onto a pipe = %v, want the refused fsync", err)
	}
	<-done
}

// TestEncryptFileReportsACiphertextTheSinkWillNotTake drives the second write of
// EncryptFile. A named pipe whose reader takes exactly the nonce and leaves
// cannot accept the ciphertext: it is larger than the pipe buffer and there is
// nobody left to drain it, so the write fails instead of the archive being
// reported as written.
func TestEncryptFileReportsACiphertextTheSinkWillNotTake(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "plain")
	// Larger than any pipe buffer, so the write can never complete once the
	// reader is gone.
	if err := os.WriteFile(src, make([]byte, 1<<17), 0o600); err != nil {
		t.Fatalf("stage the payload: %v", err)
	}
	dst := filepath.Join(dir, "archive.enc")
	if err := syscall.Mkfifo(dst, 0o600); err != nil {
		t.Skipf("this platform has no named pipes: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r, err := os.Open(dst)
		if err != nil {
			return
		}
		// The nonce is the first 12 bytes; taking exactly those and closing
		// leaves the ciphertext with no consumer.
		nonce := make([]byte, 12)
		_, _ = io.ReadFull(r, nonce)
		_ = r.Close()
	}()

	if err := EncryptFile(src, dst, make([]byte, 32)); err == nil {
		t.Fatal("an encrypt whose ciphertext cannot be written must fail")
	}
	<-done
}
