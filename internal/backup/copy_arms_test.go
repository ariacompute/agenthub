package backup

// The COPY engine's SQL layer. Every failure arm here is a database answering
// something other than the expected catalogue shape, so the cases drive the
// engine against the wire level stub in fake_pg_test.go (or a real database
// where the state, not the protocol, is what fails). Nothing in copy.go was
// changed to make these reachable.

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

// replyWith answers message to every statement that contains marker and the
// healthy catalogue to the rest.
func replyWith(marker, message string) func(string) pgReply {
	return func(sql string) pgReply {
		if strings.Contains(sql, marker) {
			return pgReply{err: message}
		}
		return pgOK(sql)
	}
}

// payloadBlock is one table block of a native payload.
type payloadBlock struct {
	table string
	cols  []string
	body  string
}

// nativePayload builds a payload the way the engine writes one: the framing
// magic, then one block per table.
func nativePayload(t *testing.T, blocks ...payloadBlock) string {
	t.Helper()
	var b strings.Builder
	b.WriteString(payloadMagic)
	for _, blk := range blocks {
		if err := writeFrame(&b, blk.table, blk.cols, strings.NewReader(blk.body), int64(len(blk.body))); err != nil {
			t.Fatalf("write the %s frame: %v", blk.table, err)
		}
	}
	return b.String()
}

// errAfterReader serves the bytes it was given and then fails: a dump volume
// that goes away mid-copy.
type errAfterReader struct {
	prefix []byte
	err    error
}

func (r *errAfterReader) Read(p []byte) (int, error) {
	if len(r.prefix) == 0 {
		return 0, r.err
	}
	n := copy(p, r.prefix)
	r.prefix = r.prefix[n:]
	return n, nil
}

func TestCopyEngineDumpReportsWhatTheCatalogueCouldNotTellIt(t *testing.T) {
	ctx := context.Background()

	t.Run("no connection", func(t *testing.T) {
		// A server that is not listening: the engine reports the reason instead
		// of an empty archive.
		_, err := newCopyEngine("postgres://agenthub@127.0.0.1:1/agenthub?sslmode=disable&connect_timeout=1").Dump(ctx, io.Discard)
		if !errors.Is(err, ErrEngineUnavailable) {
			t.Fatalf("dump without a server = %v, want ErrEngineUnavailable", err)
		}
	})

	t.Run("the session cannot declare itself the system identity", func(t *testing.T) {
		// connect() sets app.system before it reads anything: a server that
		// refuses that one statement must not hand back a partial dump.
		engine := newCopyEngine(startFakePostgres(t, 0, replyWith("set_config", "stub: set_config denied")).dsn())
		_, err := engine.Dump(ctx, io.Discard)
		if !errors.Is(err, ErrEngineUnavailable) || !strings.Contains(err.Error(), "set_config denied") {
			t.Fatalf("dump = %v, want ErrEngineUnavailable carrying the server's answer", err)
		}
	})

	t.Run("the table list is refused", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, replyWith("information_schema.tables", "stub: no table list")).dsn())
		if _, err := engine.Dump(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), "no table list") {
			t.Fatalf("dump = %v, want the refused table list", err)
		}
	})

	t.Run("the table name comes back NULL", func(t *testing.T) {
		// pgx turns any non-null text value into a string, so a NULL is the
		// answer the scan has to refuse rather than absorb.
		engine := newCopyEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.Contains(sql, "information_schema.tables") {
				return pgReply{rows: [][]*string{{nil}}, tag: "SELECT 1"}
			}
			return pgOK(sql)
		}).dsn())
		if _, err := engine.Dump(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), "read table name") {
			t.Fatalf("dump = %v, want the table name scan to fail", err)
		}
	})

	t.Run("the table list breaks after its first row", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.Contains(sql, "information_schema.tables") {
				return pgReply{rows: [][]*string{{pgText("tasks")}}, err: "stub: table list cut", tag: "SELECT 1"}
			}
			return pgOK(sql)
		}).dsn())
		if _, err := engine.Dump(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), "table list cut") {
			t.Fatalf("dump = %v, want the truncated table list", err)
		}
	})

	t.Run("the trigger list is refused", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, replyWith("pg_trigger", "stub: no trigger list")).dsn())
		if _, err := engine.Dump(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), "no trigger list") {
			t.Fatalf("dump = %v, want the refused trigger list", err)
		}
	})

	t.Run("the trigger type comes back NULL", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.Contains(sql, "pg_trigger") {
				return pgReply{oids: []uint32{oidText, oidInt2}, rows: [][]*string{{pgText("tasks"), nil}}, tag: "SELECT 1"}
			}
			return pgOK(sql)
		}).dsn())
		if _, err := engine.Dump(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), "read trigger") {
			t.Fatalf("dump = %v, want the trigger scan to fail", err)
		}
	})

	t.Run("the trigger list breaks after its first row", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.Contains(sql, "pg_trigger") {
				return pgReply{oids: []uint32{oidText, oidInt2}, rows: [][]*string{{pgText("other"), pgText("0")}}, err: "stub: trigger list cut", tag: "SELECT 1"}
			}
			return pgOK(sql)
		}).dsn())
		if _, err := engine.Dump(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), "trigger list cut") {
			t.Fatalf("dump = %v, want the truncated trigger list", err)
		}
	})

	t.Run("the column list is refused", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, replyWith("information_schema.columns", "stub: no column list")).dsn())
		if _, err := engine.Dump(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), "no column list") {
			t.Fatalf("dump = %v, want the refused column list", err)
		}
	})

	t.Run("the column name comes back NULL", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.Contains(sql, "information_schema.columns") {
				return pgReply{rows: [][]*string{{nil}}, tag: "SELECT 1"}
			}
			return pgOK(sql)
		}).dsn())
		if _, err := engine.Dump(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), "read column of tasks") {
			t.Fatalf("dump = %v, want the column scan to fail", err)
		}
	})

	t.Run("the column list breaks after its first row", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.Contains(sql, "information_schema.columns") {
				return pgReply{rows: [][]*string{{pgText("id")}}, err: "stub: column list cut", tag: "SELECT 1"}
			}
			return pgOK(sql)
		}).dsn())
		if _, err := engine.Dump(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), "column list cut") {
			t.Fatalf("dump = %v, want the truncated column list", err)
		}
	})

	t.Run("the payload copy is refused", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.HasPrefix(sql, "COPY (") {
				return pgReply{err: "stub: copy out refused"}
			}
			return pgOK(sql)
		}).dsn())
		_, err := engine.Dump(ctx, io.Discard)
		if !errors.Is(err, ErrEngineFailed) || !strings.Contains(err.Error(), "copy out refused") {
			t.Fatalf("dump = %v, want ErrEngineFailed naming the refused copy", err)
		}
	})

	t.Run("the staging directory cannot be made", func(t *testing.T) {
		// The catalogue answers, the dump itself has nowhere to stage a table.
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "gone"))
		engine := newCopyEngine(startFakePostgres(t, 0, nil).dsn())
		if _, err := engine.Dump(ctx, io.Discard); err == nil {
			t.Fatal("a dump without a temporary directory must fail")
		}
	})

	t.Run("a table name cannot be a staging file prefix", func(t *testing.T) {
		// Table names are not validated on the way out (the database already
		// accepted them), so one carrying a separator must fail the dump rather
		// than write outside the staging directory.
		engine := newCopyEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.Contains(sql, "information_schema.tables") {
				return pgReply{rows: [][]*string{{pgText("a/b")}}, tag: "SELECT 1"}
			}
			return pgOK(sql)
		}).dsn())
		if _, err := engine.Dump(ctx, io.Discard); err == nil {
			t.Fatal("staging a table whose name is a path must fail")
		}
	})

	t.Run("the migration list is refused", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, replyWith("schema_migrations", "stub: no migration table")).dsn())
		if _, err := engine.Dump(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), "no migration table") {
			t.Fatalf("dump = %v, want the refused migration list", err)
		}
	})

	t.Run("the migration name comes back NULL", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.Contains(sql, "schema_migrations") {
				return pgReply{rows: [][]*string{{nil}}, tag: "SELECT 1"}
			}
			return pgOK(sql)
		}).dsn())
		if _, err := engine.Dump(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), "read migration") {
			t.Fatalf("dump = %v, want the migration scan to fail", err)
		}
	})

	t.Run("the migration list breaks after its first row", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.Contains(sql, "schema_migrations") {
				return pgReply{rows: [][]*string{{pgText("001_x.sql")}}, err: "stub: migration list cut", tag: "SELECT 1"}
			}
			return pgOK(sql)
		}).dsn())
		if _, err := engine.Dump(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), "migration list cut") {
			t.Fatalf("dump = %v, want the truncated migration list", err)
		}
	})
}

func TestCopyEngineDumpReportsAWriterThatStopsTakingBytes(t *testing.T) {
	dsn := testDSN(t)

	// The framing magic is the first thing written; a destination that refuses
	// it never sees a table.
	if _, err := newCopyEngine(dsn).Dump(context.Background(), failWriter{err: errInjected}); !errors.Is(err, errInjected) {
		t.Fatalf("dump with a dead destination = %v, want the injected failure", err)
	}

	// With the magic accepted, the failure lands in the first frame. Frames are
	// a sequence of writes, so "one accepted write" is exactly "magic only".
	if _, err := newCopyEngine(dsn).Dump(context.Background(), &shortWriter{writes: 1}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("dump with a destination that dies after the magic = %v, want the closed pipe", err)
	}
}

func TestCopyEngineDumpWithoutSchemaMigrations(t *testing.T) {
	dsn := testDSN(t)
	ctx := context.Background()
	schema := isolatedSchema(t, ctx, dsn)
	// A schema with tables but no migrator table: the payload can be written,
	// but the manifest cannot say what schema it was taken at.
	execOn(t, ctx, withSearchPath(t, dsn, schema), `CREATE TABLE only_table (id int)`)

	_, err := newCopyEngine(withSearchPath(t, dsn, schema)).Dump(ctx, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "schema_migrations") {
		t.Fatalf("dump = %v, want the missing migration table", err)
	}
}

func TestCopyEngineRestoreRefusesWhatItCannotRead(t *testing.T) {
	ctx := context.Background()
	healthy := startFakePostgres(t, 0, nil)

	t.Run("no connection", func(t *testing.T) {
		err := newCopyEngine("postgres://agenthub@127.0.0.1:1/agenthub?sslmode=disable&connect_timeout=1").
			Restore(ctx, strings.NewReader(payloadMagic), Manifest{})
		if !errors.Is(err, ErrEngineUnavailable) {
			t.Fatalf("restore without a server = %v, want ErrEngineUnavailable", err)
		}
	})

	t.Run("the payload is empty", func(t *testing.T) {
		err := newCopyEngine(healthy.dsn()).Restore(ctx, strings.NewReader(""), Manifest{})
		if !errors.Is(err, ErrArchive) {
			t.Fatalf("restore of an empty payload = %v, want ErrArchive", err)
		}
	})

	t.Run("the framing is not this engine's", func(t *testing.T) {
		err := newCopyEngine(healthy.dsn()).Restore(ctx, strings.NewReader("PGDMP-something\n"), Manifest{})
		if !errors.Is(err, ErrArchive) || !strings.Contains(err.Error(), "unsupported payload framing") {
			t.Fatalf("restore of a foreign payload = %v, want the framing refusal", err)
		}
	})

	t.Run("the table list is refused", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, replyWith("information_schema.tables", "stub: no table list")).dsn())
		err := engine.Restore(ctx, strings.NewReader(payloadMagic), Manifest{})
		if err == nil || !strings.Contains(err.Error(), "no table list") {
			t.Fatalf("restore = %v, want the refused table list", err)
		}
	})

	t.Run("the manifest names a table this database lacks", func(t *testing.T) {
		err := newCopyEngine(healthy.dsn()).Restore(ctx, strings.NewReader(payloadMagic), Manifest{Tables: []string{"ghost"}})
		if !errors.Is(err, ErrUnknownTable) || !strings.Contains(err.Error(), "ghost") {
			t.Fatalf("restore = %v, want ErrUnknownTable naming the table", err)
		}
	})

	t.Run("a table refuses to be truncated", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.Contains(sql, "pg_trigger") {
				// BEFORE | TRUNCATE, the mask of a guard.
				return pgReply{oids: []uint32{oidText, oidInt2}, rows: [][]*string{{pgText("tasks"), pgText("34")}}, tag: "SELECT 1"}
			}
			return pgOK(sql)
		}).dsn())
		err := engine.Restore(ctx, strings.NewReader(payloadMagic), Manifest{})
		if !errors.Is(err, ErrTableGuarded) || !strings.Contains(err.Error(), "tasks") {
			t.Fatalf("restore = %v, want ErrTableGuarded naming the table", err)
		}
	})

	t.Run("the scratch directory cannot be made", func(t *testing.T) {
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "gone"))
		err := newCopyEngine(startFakePostgres(t, 0, nil).dsn()).Restore(ctx, strings.NewReader(payloadMagic), Manifest{})
		if err == nil {
			t.Fatal("a restore without a temporary directory must fail")
		}
	})

	t.Run("a frame is truncated", func(t *testing.T) {
		// The magic is read, then the frame header lies about what follows.
		body := payloadMagic + "\x10tasks"
		err := newCopyEngine(healthy.dsn()).Restore(ctx, strings.NewReader(body), Manifest{})
		if !errors.Is(err, ErrArchive) {
			t.Fatalf("restore of a truncated frame = %v, want ErrArchive", err)
		}
	})

	t.Run("a block names a table this database lacks", func(t *testing.T) {
		body := nativePayload(t, payloadBlock{table: "ghost", cols: []string{"id"}})
		err := newCopyEngine(healthy.dsn()).Restore(ctx, strings.NewReader(body), Manifest{})
		if !errors.Is(err, ErrUnknownTable) || !strings.Contains(err.Error(), "ghost") {
			t.Fatalf("restore = %v, want ErrUnknownTable naming the block", err)
		}
	})

	t.Run("an excluded block is dropped, not refused", func(t *testing.T) {
		// The archive still carries audit_log. It is consumed and thrown away,
		// because an archive taken before the exclusion must stay loadable.
		body := nativePayload(t, payloadBlock{table: "audit_log", cols: []string{"id"}, body: "1\n"})
		if err := newCopyEngine(healthy.dsn()).Restore(ctx, strings.NewReader(body), Manifest{}); err != nil {
			t.Fatalf("restore of an archive carrying an excluded block: %v", err)
		}
	})

	t.Run("a dropped block cannot be drained", func(t *testing.T) {
		// An archive from before audit_log was excluded carries a block for it.
		// Reading that block is still I/O, and a payload that dies inside it
		// must fail the restore rather than be skipped as empty. The block is
		// cut short so the drain, not the next header, meets the failure.
		block := nativePayload(t, payloadBlock{table: "audit_log", cols: []string{"id"}, body: strings.Repeat("1\n", 50)})
		r := &errAfterReader{prefix: []byte(block[:len(block)-20]), err: errInjected}
		err := newCopyEngine(healthy.dsn()).Restore(ctx, r, Manifest{})
		if !errors.Is(err, errInjected) {
			t.Fatalf("restore = %v, want the injected read failure", err)
		}
	})

	t.Run("a block name cannot be a staging file", func(t *testing.T) {
		// The block's table name passed the identifier rule, but a name long
		// enough cannot also be a file name. The restore must fail instead of
		// writing a truncated path.
		long := strings.Repeat("a", 250)
		engine := newCopyEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.Contains(sql, "information_schema.tables") {
				return pgReply{rows: [][]*string{{pgText(long)}}, tag: "SELECT 1"}
			}
			return pgOK(sql)
		}).dsn())
		body := nativePayload(t, payloadBlock{table: long, cols: []string{"id"}})
		err := engine.Restore(ctx, strings.NewReader(body), Manifest{Tables: []string{long}})
		// Not a framing refusal: the block was accepted and the filesystem is
		// what stopped it (the wording of that error is the platform's).
		if err == nil || errors.Is(err, ErrArchive) || errors.Is(err, ErrUnknownTable) {
			t.Fatalf("restore = %v, want the staging name refused by the filesystem", err)
		}
	})

	t.Run("a block cannot be staged", func(t *testing.T) {
		block := nativePayload(t, payloadBlock{table: "tasks", cols: []string{"id"}, body: strings.Repeat("1\n", 50)})
		r := &errAfterReader{prefix: []byte(block[:len(block)-20]), err: errInjected}
		err := newCopyEngine(healthy.dsn()).Restore(ctx, r, Manifest{})
		if !errors.Is(err, errInjected) {
			t.Fatalf("restore = %v, want the injected read failure", err)
		}
	})

	t.Run("the transaction cannot start", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.HasPrefix(sql, "begin") {
				return pgReply{err: "stub: no transaction"}
			}
			return pgOK(sql)
		}).dsn())
		err := engine.Restore(ctx, strings.NewReader(payloadMagic), Manifest{})
		if err == nil || !strings.Contains(err.Error(), "no transaction") {
			t.Fatalf("restore = %v, want the refused transaction", err)
		}
	})

	t.Run("the rewrite cannot empty the schema", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.HasPrefix(sql, "TRUNCATE") {
				return pgReply{err: "stub: truncate refused"}
			}
			return pgOK(sql)
		}).dsn())
		err := engine.Restore(ctx, strings.NewReader(payloadMagic), Manifest{})
		if !errors.Is(err, ErrEngineFailed) || !strings.Contains(err.Error(), "truncate refused") {
			t.Fatalf("restore = %v, want ErrEngineFailed naming the refused truncate", err)
		}
	})

	t.Run("the foreign key list is refused", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, replyWith("table_constraints", "stub: no foreign keys")).dsn())
		err := engine.Restore(ctx, strings.NewReader(payloadMagic), Manifest{})
		if err == nil || !strings.Contains(err.Error(), "no foreign keys") {
			t.Fatalf("restore = %v, want the refused foreign key list", err)
		}
	})

	t.Run("a foreign key row comes back NULL", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.Contains(sql, "table_constraints") {
				return pgReply{rows: [][]*string{{nil, pgText("tasks")}}, tag: "SELECT 1"}
			}
			return pgOK(sql)
		}).dsn())
		err := engine.Restore(ctx, strings.NewReader(payloadMagic), Manifest{})
		if err == nil || !strings.Contains(err.Error(), "read foreign key") {
			t.Fatalf("restore = %v, want the foreign key scan to fail", err)
		}
	})

	t.Run("the foreign key list breaks after its first row", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.Contains(sql, "table_constraints") {
				return pgReply{rows: [][]*string{{pgText("events"), pgText("tasks")}}, err: "stub: foreign keys cut", tag: "SELECT 1"}
			}
			return pgOK(sql)
		}).dsn())
		err := engine.Restore(ctx, strings.NewReader(payloadMagic), Manifest{})
		if err == nil || !strings.Contains(err.Error(), "foreign keys cut") {
			t.Fatalf("restore = %v, want the truncated foreign key list", err)
		}
	})

	t.Run("the rows cannot be written back", func(t *testing.T) {
		srv := startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.HasPrefix(sql, "COPY ") {
				return pgReply{err: "stub: copy in refused"}
			}
			return pgOK(sql)
		})
		body := nativePayload(t, payloadBlock{table: "tasks", cols: []string{"id"}, body: "1\n"})
		err := newCopyEngine(srv.dsn()).Restore(ctx, strings.NewReader(body), Manifest{Tables: []string{"tasks"}})
		if !errors.Is(err, ErrEngineFailed) || !strings.Contains(err.Error(), "copy in refused") {
			t.Fatalf("restore = %v, want ErrEngineFailed naming the refused copy", err)
		}
		// The block was staged and the transaction opened: the failure is the
		// write back, not something earlier that happened to carry the message.
		var copied bool
		for _, sql := range srv.statements() {
			if strings.HasPrefix(sql, "COPY ") {
				copied = true
			}
		}
		if !copied {
			t.Fatalf("the restore never issued the COPY: %v", srv.statements())
		}
	})

	t.Run("the sequences cannot be listed", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, replyWith("pg_attribute", "stub: no sequences")).dsn())
		err := engine.Restore(ctx, strings.NewReader(payloadMagic), Manifest{})
		if err == nil || !strings.Contains(err.Error(), "no sequences") {
			t.Fatalf("restore = %v, want the refused sequence list", err)
		}
	})

	t.Run("a sequence row comes back NULL", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.Contains(sql, "pg_attribute") {
				return pgReply{rows: [][]*string{{nil, pgText("tasks"), pgText("id")}}, tag: "SELECT 1"}
			}
			return pgOK(sql)
		}).dsn())
		err := engine.Restore(ctx, strings.NewReader(payloadMagic), Manifest{})
		if err == nil || !strings.Contains(err.Error(), "read sequence") {
			t.Fatalf("restore = %v, want the sequence scan to fail", err)
		}
	})

	t.Run("the sequence list breaks after its first row", func(t *testing.T) {
		engine := newCopyEngine(startFakePostgres(t, 0, func(sql string) pgReply {
			if strings.Contains(sql, "pg_attribute") {
				return pgReply{rows: [][]*string{{pgText("tasks_id_seq"), pgText("tasks"), pgText("id")}}, err: "stub: sequences cut", tag: "SELECT 1"}
			}
			return pgOK(sql)
		}).dsn())
		err := engine.Restore(ctx, strings.NewReader(payloadMagic), Manifest{})
		if err == nil || !strings.Contains(err.Error(), "sequences cut") {
			t.Fatalf("restore = %v, want the truncated sequence list", err)
		}
	})
}

// TestCopyEngineHelpersRefuseWhatTheyCannotName keeps the identifier gates that
// stand between an archive and a SQL string honest.
func TestCopyEngineHelpersRefuseWhatTheyCannotName(t *testing.T) {
	ctx := context.Background()

	// A manifest table that is not a plain identifier cannot be counted.
	if _, err := rowCounts(ctx, nil, []string{"Tasks"}); !errors.Is(err, ErrArchive) {
		t.Fatalf("rowCounts with a crafted name = %v, want ErrArchive", err)
	}
	// An empty table set is not work: both helpers answer without a query.
	if guarded, err := guardedTables(ctx, nil, nil); err != nil || len(guarded) != 0 {
		t.Fatalf("guardedTables(nil) = %v, %v, want no guards and no error", guarded, err)
	}
	if err := truncateAll(ctx, nil, nil); err != nil {
		t.Fatalf("truncateAll(nil) = %v, want no statement", err)
	}
	// A table name from an archive may not reach the TRUNCATE statement.
	if err := truncateAll(ctx, nil, []string{"Tasks"}); !errors.Is(err, ErrArchive) {
		t.Fatalf("truncateAll with a crafted name = %v, want ErrArchive", err)
	}
}

// TestOrderTablesKeepsTheRestOfAPartialCycle covers the branch that re-adds
// tables a cycle left behind while other tables did get ordered.
func TestOrderTablesKeepsTheRestOfAPartialCycle(t *testing.T) {
	// sessions <-> tasks is a cycle; events hangs off tasks, alone stands free.
	got := orderTables(
		[]string{"tasks", "sessions", "events", "alone"},
		map[string]string{"tasks": "sessions", "sessions": "tasks", "events": "tasks"},
	)
	want := []string{"alone", "events", "sessions", "tasks"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v (the cycle members appended after the free one)", got, want)
	}
}
