package backup

// The pg_dump engine's failure arms. The client is the fake shell script the
// suite already uses (whether the real binary is installed is a property of the
// machine), the database side is the wire level stub, and the writer is a
// destination that stops taking bytes.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// installFakeClient points lookPath at the stand-in client script and restores
// the probe when the case ends.
func installFakeClient(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake PostgreSQL client is a POSIX shell script")
	}
	script := filepath.Join(t.TempDir(), "fake-pg-client")
	if err := os.WriteFile(script, []byte(fakeClientScript), 0o755); err != nil {
		t.Fatalf("write the fake client: %v", err)
	}
	original := lookPath
	t.Cleanup(func() { lookPath = original })
	lookPath = func(string) (string, error) { return script, nil }
}

func TestPgDumpEngineDumpReportsWhatTheCatalogueCouldNotTellIt(t *testing.T) {
	installFakeClient(t)
	ctx := context.Background()

	t.Run("the second connection is refused", func(t *testing.T) {
		// current_schema() takes a session of its own; a server that stops
		// listening after it must fail the dump, not the schema read.
		srv := startFakePostgres(t, 1, nil)
		engine, err := newPgDumpEngine(srv.dsn())
		if err != nil {
			t.Fatalf("build the engine: %v", err)
		}
		_, err = engine.Dump(ctx, io.Discard)
		if !errors.Is(err, ErrEngineUnavailable) || !strings.Contains(err.Error(), "connect") {
			t.Fatalf("dump = %v, want ErrEngineUnavailable from the second connect", err)
		}
	})

	t.Run("the table list is refused", func(t *testing.T) {
		engine, err := newPgDumpEngine(startFakePostgres(t, 0, replyWith("information_schema.tables", "stub: no table list")).dsn())
		if err != nil {
			t.Fatalf("build the engine: %v", err)
		}
		if _, err := engine.Dump(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), "no table list") {
			t.Fatalf("dump = %v, want the refused table list", err)
		}
	})

	t.Run("the sequence list is refused", func(t *testing.T) {
		engine, err := newPgDumpEngine(startFakePostgres(t, 0, replyWith("pg_namespace", "stub: no sequence list")).dsn())
		if err != nil {
			t.Fatalf("build the engine: %v", err)
		}
		if _, err := engine.Dump(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), "no sequence list") {
			t.Fatalf("dump = %v, want the refused sequence list", err)
		}
	})

	t.Run("a sequence name comes back NULL", func(t *testing.T) {
		engine, err := newPgDumpEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.Contains(sql, "pg_namespace") {
				return pgReply{rows: [][]*string{{nil}}, tag: "SELECT 1"}
			}
			return pgOK(sql)
		}).dsn())
		if err != nil {
			t.Fatalf("build the engine: %v", err)
		}
		if _, err := engine.Dump(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), "read sequence name") {
			t.Fatalf("dump = %v, want the sequence scan to fail", err)
		}
	})

	t.Run("the sequence list breaks after its first row", func(t *testing.T) {
		engine, err := newPgDumpEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.Contains(sql, "pg_namespace") {
				return pgReply{rows: [][]*string{{pgText("tasks_id_seq")}}, err: "stub: sequence list cut", tag: "SELECT 1"}
			}
			return pgOK(sql)
		}).dsn())
		if err != nil {
			t.Fatalf("build the engine: %v", err)
		}
		if _, err := engine.Dump(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), "sequence list cut") {
			t.Fatalf("dump = %v, want the truncated sequence list", err)
		}
	})

	t.Run("the destination dies mid-copy", func(t *testing.T) {
		// The client wrote its archive; the caller's writer cannot take it.
		engine, err := newPgDumpEngine(startFakePostgres(t, 0, nil).dsn())
		if err != nil {
			t.Fatalf("build the engine: %v", err)
		}
		if _, err := engine.Dump(ctx, failWriter{err: errInjected}); !errors.Is(err, errInjected) {
			t.Fatalf("dump = %v, want the injected write failure", err)
		}
	})

	t.Run("the row counts are refused", func(t *testing.T) {
		engine, err := newPgDumpEngine(startFakePostgres(t, 0, replyWith("count(*)", "stub: no row counts")).dsn())
		if err != nil {
			t.Fatalf("build the engine: %v", err)
		}
		if _, err := engine.Dump(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), "no row counts") {
			t.Fatalf("dump = %v, want the refused row count", err)
		}
	})

	t.Run("the migration list is refused", func(t *testing.T) {
		engine, err := newPgDumpEngine(startFakePostgres(t, 0, replyWith("schema_migrations", "stub: no migration list")).dsn())
		if err != nil {
			t.Fatalf("build the engine: %v", err)
		}
		if _, err := engine.Dump(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), "no migration list") {
			t.Fatalf("dump = %v, want the refused migration list", err)
		}
	})
}

func TestPgDumpEngineRestoreReportsTheSameArms(t *testing.T) {
	installFakeClient(t)
	ctx := context.Background()

	t.Run("the payload cannot be staged", func(t *testing.T) {
		// The archive is written to a temporary file first; a payload that dies
		// takes the restore with it, before any client runs.
		engine, err := newPgDumpEngine(startFakePostgres(t, 0, nil).dsn())
		if err != nil {
			t.Fatalf("build the engine: %v", err)
		}
		err = engine.Restore(ctx, failReader{err: errInjected}, Manifest{})
		if !errors.Is(err, errInjected) {
			t.Fatalf("restore = %v, want the injected read failure", err)
		}
	})

	t.Run("the schema cannot be read", func(t *testing.T) {
		engine, err := newPgDumpEngine(startFakePostgres(t, 0, replyWith("current_schema()", "stub: no current schema")).dsn())
		if err != nil {
			t.Fatalf("build the engine: %v", err)
		}
		err = engine.Restore(ctx, strings.NewReader("PGDMP-archive"), Manifest{})
		if err == nil || !strings.Contains(err.Error(), "no current schema") {
			t.Fatalf("restore = %v, want the refused schema read", err)
		}
	})

	t.Run("the connection after the client is refused", func(t *testing.T) {
		// The client restored the archive, and the session that would fix the
		// sequences cannot be opened: the restore has to report it.
		engine, err := newPgDumpEngine(startFakePostgres(t, 1, nil).dsn())
		if err != nil {
			t.Fatalf("build the engine: %v", err)
		}
		err = engine.Restore(ctx, strings.NewReader("PGDMP-archive"), Manifest{})
		if !errors.Is(err, ErrEngineUnavailable) {
			t.Fatalf("restore = %v, want ErrEngineUnavailable from the second connect", err)
		}
	})

	t.Run("the schema read cannot be decoded", func(t *testing.T) {
		// current_schema() answering NULL is not a schema name.
		engine, err := newPgDumpEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.Contains(sql, "current_schema()") {
				return pgReply{rows: [][]*string{{nil}}, tag: "SELECT 1"}
			}
			return pgOK(sql)
		}).dsn())
		if err != nil {
			t.Fatalf("build the engine: %v", err)
		}
		err = engine.Restore(ctx, bytes.NewReader([]byte("PGDMP-archive")), Manifest{})
		if err == nil || !strings.Contains(err.Error(), "read current schema") {
			t.Fatalf("restore = %v, want the schema scan to fail", err)
		}
	})
}
