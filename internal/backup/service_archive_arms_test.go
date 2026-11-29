package backup

// The last arms of the archive, service and schedule layers.

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestScheduleBoundsRefusesAMalformedRange(t *testing.T) {
	// A range with a non-numeric end is refused at the end that is malformed,
	// not treated as a single value or as a wildcard.
	if _, _, err := bounds("a-b", 0, 59); err == nil {
		t.Fatal("a range with a non-numeric start must be refused")
	}
	if _, _, err := bounds("1-b", 0, 59); err == nil {
		t.Fatal("a range with a non-numeric end must be refused")
	}
	// A range whose ends are numbers can still be outside the field.
	if _, _, err := bounds("70-80", 0, 59); err == nil {
		t.Fatal("a range outside the field must be refused")
	}
	// The well-formed range still works, so the refusals above are about the
	// numbers and not about ranges in general.
	if lo, hi, err := bounds("2-5", 0, 59); err != nil || lo != 2 || hi != 5 {
		t.Fatalf("bounds(2-5) = %d..%d, %v, want 2..5", lo, hi, err)
	}
}

func TestPackRefusesAManifestJSONCannotCarry(t *testing.T) {
	// The creation time comes from the caller. A value that fits a tar header
	// but not RFC 3339 (this one is in the year 10000) must fail the pack, and
	// the half written archive must not be left behind: a file whose manifest
	// cannot be read back is not a checkpoint.
	dst := filepath.Join(t.TempDir(), "futuristic.tar.gz")
	m := Manifest{Kind: KindManual, CreatedAt: time.Date(10000, 1, 2, 3, 4, 5, 0, time.UTC)}
	if _, err := Pack(dst, strings.NewReader("rows\n"), 5, m); err == nil {
		t.Fatal("packing a manifest whose time JSON cannot carry must fail")
	}
	if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the failed pack left %s behind: %v", dst, err)
	}
}

func TestFileSizeOfAMissingArchiveIsZero(t *testing.T) {
	// A catalogue row can outlive its file; the console then shows 0 bytes
	// rather than refusing to list the row.
	if got := fileSize(filepath.Join(t.TempDir(), "gone.tar.gz")); got != 0 {
		t.Fatalf("fileSize of a missing file = %d, want 0", got)
	}
}

// withoutRandomness makes the CSPRNG fail for the duration of a case.
func withoutRandomness(t *testing.T, err error) {
	t.Helper()
	original := readRandom
	t.Cleanup(func() { readRandom = original })
	readRandom = func([]byte) (int, error) { return 0, err }
}

func TestNewIDFallsBackWhenRandomnessIsUnavailable(t *testing.T) {
	withoutRandomness(t, errors.New("no entropy"))
	// An id is never the reason a backup fails, so the fallback is a timestamp
	// with the same prefix the console parses.
	id := newID()
	if len(id) <= len("bkp-") || id[:len("bkp-")] != "bkp-" {
		t.Fatalf("id = %q, want the bkp- prefix", id)
	}
}

func TestEncryptFileRefusesWhenRandomnessIsUnavailable(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "plain")
	if err := os.WriteFile(src, []byte("payload"), 0o600); err != nil {
		t.Fatalf("stage the payload: %v", err)
	}
	withoutRandomness(t, errors.New("no entropy"))

	dst := filepath.Join(dir, "plain.enc")
	if err := EncryptFile(src, dst, make([]byte, 32)); err == nil {
		t.Fatal("an archive that cannot be given a nonce must not be written")
	}
	// A ciphertext written without a fresh nonce would be a reused key stream:
	// the destination must not exist at all.
	if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the destination exists after a refused encrypt: %v", err)
	}
}

// closingEngine closes the payload stream it was handed and then reports
// success, which is the one claim WriteCheckpoint cannot take on trust: the
// staged payload is only usable if the file is still open.
type closingEngine struct{ fakeEngine }

func (e *closingEngine) Dump(ctx context.Context, w io.Writer) (DumpResult, error) {
	if closer, ok := w.(io.Closer); ok {
		_ = closer.Close()
	}
	return DumpResult{Tables: []string{"resources"}, RowCounts: map[string]int64{"resources": 0}}, nil
}

func TestWriteCheckpointDoesNotTrustADumpThatClosedItsStream(t *testing.T) {
	engine := &closingEngine{fakeEngine: fakeEngine{name: "closing"}}
	_, _, err := WriteCheckpoint(context.Background(), engine, t.TempDir(), Manifest{Kind: KindManual})
	if err == nil {
		t.Fatal("a dump whose payload cannot be rewound must fail the checkpoint")
	}
}

func TestContainsReportsAPathItCannotResolve(t *testing.T) {
	// The archive directory is absolute, so it resolves; the path in the
	// catalogue row is not, so it cannot. The row is refused rather than
	// compared as if it were relative to the archive directory.
	original, err := os.Getwd()
	if err != nil {
		t.Fatalf("read the working directory: %v", err)
	}
	dir := t.TempDir()
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("enter the temporary directory: %v", err)
	}
	defer func() {
		if err := os.Chdir(original); err != nil {
			t.Errorf("restore the working directory: %v", err)
		}
	}()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove the working directory: %v", err)
	}

	s := New(Options{Dir: t.TempDir(), Engine: &fakeEngine{name: "fake"}})
	if _, err := s.contains("relative.tar.gz"); err == nil {
		t.Fatal("a relative archive path must be refused when it cannot be resolved")
	}
}

func TestContainsReportsARemovedWorkingDirectory(t *testing.T) {
	original, err := os.Getwd()
	if err != nil {
		t.Fatalf("read the working directory: %v", err)
	}
	dir := t.TempDir()
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("enter the temporary directory: %v", err)
	}
	defer func() {
		if err := os.Chdir(original); err != nil {
			t.Errorf("restore the working directory: %v", err)
		}
	}()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove the working directory: %v", err)
	}

	// A relative archive directory cannot be resolved once the process has no
	// working directory: Delete must refuse rather than guess a path.
	s := New(Options{Dir: "backups", Engine: &fakeEngine{name: "fake"}})
	if _, err := s.contains(filepath.Join("backups", "a.tar.gz")); err == nil {
		t.Fatal("a path under a directory that cannot be resolved must be refused")
	}
}
