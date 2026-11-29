package backup

// The half of the COPY engine that needs a real database: state the server
// itself has to reject — a deferred foreign key at COMMIT, a sequence owned by a
// column that cannot be counted, a table with no columns at all. None of these
// can be expressed by the protocol stub, and none of them touch the shared
// public schema: each case builds a schema of its own and drops it afterwards.

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

// isolatedSchema creates a throwaway schema and registers its removal. Requiring
// the DDL privilege is the migration role's job; a runtime role skips instead of
// failing, the same way the rest of the DB-backed cases do.
func isolatedSchema(t *testing.T, ctx context.Context, dsn string) string {
	t.Helper()
	schema := "it_backup_arms_" + randomHex(t)
	admin := connectAdmin(t, ctx, dsn)
	if _, err := admin.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		_ = admin.Close(ctx)
		t.Skipf("cannot create an isolated schema: %v", err)
	}
	if err := admin.Close(ctx); err != nil {
		t.Fatalf("close the admin session: %v", err)
	}
	t.Cleanup(func() { dropIsolatedSchema(t, dsn, schema) })
	return schema
}

// execOn runs statements on a session of its own.
func execOn(t *testing.T, ctx context.Context, dsn string, statements ...string) {
	t.Helper()
	conn := connectAdmin(t, ctx, dsn)
	defer func() { _ = conn.Close(ctx) }()
	for _, stmt := range statements {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			t.Fatalf("prepare %s: %v", stmt, err)
		}
	}
}

// queryOn reads a single value, for the assertions that prove what the restore
// left behind.
func queryOn[T any](t *testing.T, ctx context.Context, dsn, sql string, args ...any) T {
	t.Helper()
	conn := connectAdmin(t, ctx, dsn)
	defer func() { _ = conn.Close(ctx) }()
	var value T
	if err := conn.QueryRow(ctx, sql, args...).Scan(&value); err != nil {
		t.Fatalf("query %s: %v", sql, err)
	}
	return value
}

func TestCopyEngineReportsASchemaWithNothingToDump(t *testing.T) {
	dsn := testDSN(t)
	ctx := context.Background()

	// A search_path that names no schema leaves current_schema() NULL, so the
	// catalogue answers with no tables. That is not an empty checkpoint, it is a
	// misconfiguration, and the engine says so before writing anything.
	missing := withSearchPath(t, dsn, "it_backup_absent_"+randomHex(t))
	_, err := newCopyEngine(missing).Dump(ctx, io.Discard)
	if !errors.Is(err, ErrEngineFailed) || !strings.Contains(err.Error(), "no application tables") {
		t.Fatalf("dump = %v, want ErrEngineFailed for a schema with no tables", err)
	}
}

func TestCopyEngineRefusesATableWithNoColumns(t *testing.T) {
	dsn := testDSN(t)
	ctx := context.Background()
	schema := isolatedSchema(t, ctx, dsn)
	scoped := withSearchPath(t, dsn, schema)
	// PostgreSQL allows a table without columns; COPY cannot name it.
	execOn(t, ctx, scoped, `CREATE TABLE zero_columns ()`)

	_, err := newCopyEngine(scoped).Dump(ctx, io.Discard)
	if !errors.Is(err, ErrEngineFailed) || !strings.Contains(err.Error(), "no columns") {
		t.Fatalf("dump = %v, want ErrEngineFailed for a column-less table", err)
	}
}

func TestCopyEngineRestoreLeavesTheDatabaseUntouchedWhenCommitRejectsIt(t *testing.T) {
	dsn := testDSN(t)
	ctx := context.Background()
	schema := isolatedSchema(t, ctx, dsn)
	scoped := withSearchPath(t, dsn, schema)
	execOn(t, ctx, scoped,
		`CREATE TABLE parent (id int PRIMARY KEY)`,
		// Deferred: the check runs at COMMIT, which is the only moment a restore
		// can still roll the whole rewrite back.
		`CREATE TABLE child (id int PRIMARY KEY, parent_id int REFERENCES parent (id) DEFERRABLE INITIALLY DEFERRED)`,
		`INSERT INTO parent (id) VALUES (1)`,
	)
	body := nativePayload(t,
		payloadBlock{table: "parent", cols: []string{"id"}, body: ""},
		payloadBlock{table: "child", cols: []string{"id", "parent_id"}, body: "1\t99\n"},
	)
	err := newCopyEngine(scoped).Restore(ctx, strings.NewReader(body), Manifest{Tables: []string{"child", "parent"}})
	if err == nil || !strings.Contains(err.Error(), "foreign key") {
		t.Fatalf("restore = %v, want the deferred foreign key to fail the commit", err)
	}
	// The rollback is the point: the row that was there before is still there.
	if got := queryOn[int64](t, ctx, scoped, `SELECT count(*) FROM parent`); got != 1 {
		t.Fatalf("parent has %d row(s) after a refused commit, want the original one", got)
	}
}

func TestCopyEngineRestoreEmptiesATableTheArchivePredates(t *testing.T) {
	dsn := testDSN(t)
	ctx := context.Background()
	schema := isolatedSchema(t, ctx, dsn)
	scoped := withSearchPath(t, dsn, schema)
	execOn(t, ctx, scoped,
		`CREATE TABLE kept (id int PRIMARY KEY)`,
		`CREATE TABLE added_later (id int PRIMARY KEY)`,
		`INSERT INTO added_later (id) VALUES (7)`,
	)
	// An archive written when only "kept" was checkpointed: the newer table has
	// no block, and a restore rewrites the schema as it was then, so it is
	// emptied rather than merged into.
	body := nativePayload(t, payloadBlock{table: "kept", cols: []string{"id"}, body: "1\n"})
	err := newCopyEngine(scoped).Restore(ctx, strings.NewReader(body), Manifest{Tables: []string{"kept", "added_later"}})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if got := queryOn[int64](t, ctx, scoped, `SELECT count(*) FROM added_later`); got != 0 {
		t.Fatalf("added_later has %d row(s), want the table emptied", got)
	}
	if got := queryOn[int64](t, ctx, scoped, `SELECT count(*) FROM kept`); got != 1 {
		t.Fatalf("kept has %d row(s), want the archived row", got)
	}
}

func TestCopyEngineRestoreSkipsTheSequencesOfExcludedTables(t *testing.T) {
	dsn := testDSN(t)
	ctx := context.Background()
	schema := isolatedSchema(t, ctx, dsn)
	scoped := withSearchPath(t, dsn, schema)
	// A catalogue-shaped table in this schema: its sequence is listed by the
	// query but must not be advanced, because the table is not checkpointed.
	execOn(t, ctx, scoped,
		`CREATE TABLE backup_checkpoints (id serial PRIMARY KEY, kind text)`,
		// discoverTables refuses a schema with nothing to checkpoint, and the
		// catalogue table does not count: the schema needs one application table.
		`CREATE TABLE notes (id int PRIMARY KEY)`,
	)

	if err := newCopyEngine(scoped).Restore(ctx, strings.NewReader(payloadMagic), Manifest{}); err != nil {
		t.Fatalf("restore over a schema whose only sequence is excluded: %v", err)
	}

	// The skipped sequence was never touched: a fresh one (1, never called)
	// still reports 1 after a restore that would have set it past MAX(id).
	if got := queryOn[int64](t, ctx, scoped, `SELECT last_value FROM backup_checkpoints_id_seq`); got != 1 {
		t.Fatalf("excluded sequence last_value = %d, want it untouched at 1", got)
	}
}

func TestCopyEngineRestoreRefusesASequenceItCannotName(t *testing.T) {
	dsn := testDSN(t)
	ctx := context.Background()
	schema := isolatedSchema(t, ctx, dsn)
	scoped := withSearchPath(t, dsn, schema)
	// The table is a plain identifier, its column is not, so the SERIAL's
	// sequence name is not either: that name may not reach a setval call.
	execOn(t, ctx, scoped, `CREATE TABLE parent ("ID" serial PRIMARY KEY)`)

	err := newCopyEngine(scoped).Restore(ctx, strings.NewReader(payloadMagic), Manifest{})
	if !errors.Is(err, ErrArchive) || !strings.Contains(err.Error(), "bad identifier in sequence") {
		t.Fatalf("restore = %v, want ErrArchive for the unnameable sequence", err)
	}
}

func TestCopyEngineRestoreReportsASequenceThatCannotBeAdvanced(t *testing.T) {
	dsn := testDSN(t)
	ctx := context.Background()
	schema := isolatedSchema(t, ctx, dsn)
	scoped := withSearchPath(t, dsn, schema)
	// A sequence may be owned by any column, and this one is owned by text:
	// GREATEST(text, 1) is not a number, so setval fails and the restore must
	// say so rather than leave the sequence where it was.
	execOn(t, ctx, scoped,
		`CREATE TABLE notes (body text)`,
		`CREATE SEQUENCE notes_seq`,
		`ALTER SEQUENCE notes_seq OWNED BY notes.body`,
	)

	err := newCopyEngine(scoped).Restore(ctx, strings.NewReader(payloadMagic), Manifest{})
	if err == nil || !strings.Contains(err.Error(), "setval notes_seq") {
		t.Fatalf("restore = %v, want the setval failure", err)
	}
}

// TestCopyEngineRestoreRefusesRowsTheDatabaseRejects is the same CopyFrom arm as
// the stub's, on a real server: the transaction is rolled back and the previous
// contents survive.
func TestCopyEngineRestoreRefusesRowsTheDatabaseRejects(t *testing.T) {
	dsn := testDSN(t)
	ctx := context.Background()
	schema := isolatedSchema(t, ctx, dsn)
	scoped := withSearchPath(t, dsn, schema)
	execOn(t, ctx, scoped,
		`CREATE TABLE tasks (id int PRIMARY KEY, state text NOT NULL)`,
		`INSERT INTO tasks (id, state) VALUES (1, 'completed')`,
	)
	// A NULL in a NOT NULL column: the server refuses the COPY itself.
	body := nativePayload(t, payloadBlock{table: "tasks", cols: []string{"id", "state"}, body: "2\t\\N\n"})
	err := newCopyEngine(scoped).Restore(ctx, strings.NewReader(body), Manifest{Tables: []string{"tasks"}})
	if !errors.Is(err, ErrEngineFailed) || !strings.Contains(err.Error(), "copy tasks") {
		t.Fatalf("restore = %v, want ErrEngineFailed naming the refused copy", err)
	}
	if got := queryOn[int64](t, ctx, scoped, `SELECT count(*) FROM tasks`); got != 1 {
		t.Fatalf("tasks has %d row(s) after a refused copy, want the original one", got)
	}
}
