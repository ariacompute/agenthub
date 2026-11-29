package store

import (
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"strings"

	"gorm.io/gorm"

	"agenthub/internal/model"
	"agenthub/migrations"
)

// migrationLockKey is the advisory lock key that serialises migrators. Any
// fixed number works; this one is "agenthub" read as eight ASCII bytes.
const migrationLockKey int64 = 0x6167656e74687562

// Migrate applies every embedded migration that has not run yet.
//
// Each file executes inside one transaction and is recorded in
// schema_migrations on success, so a restart skips what is already applied. The
// SQL itself is idempotent (CREATE TABLE / INDEX IF NOT EXISTS), which keeps a
// manual rollback-and-replay safe.
//
// Idempotent is not the same as concurrency-safe, so the bootstrap and every
// file run under a transaction-scoped advisory lock: two migrators that start
// together — two replicas, or two test packages sharing a database — otherwise
// both find `IF NOT EXISTS` satisfied and both insert the same catalog row, and
// the loser aborts a migration that had nothing wrong with it (23505 from
// pg_type_typname_nsp_index for a table, pg_proc_proname_args_nsp_index for a
// function).
func Migrate(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("store: migrate: db is nil")
	}
	// The bootstrap CREATE TABLE races the same way, and it cannot assume the
	// lock is held already: taking the lock does not need the table to exist.
	if err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(?)`, migrationLockKey).Error; err != nil {
			return err
		}
		return tx.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		filename  TEXT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`).Error
	}); err != nil {
		return fmt.Errorf("store: create schema_migrations: %w", err)
	}

	// The migrations are embedded in this binary: reading their root cannot
	// fail, and the embed directive guarantees the .sql files are there.
	entries, _ := fs.ReadDir(migrations.FS, ".")
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	applied, err := appliedMigrations(db)
	if err != nil {
		return err
	}
	for _, name := range names {
		if applied[name] {
			slog.Debug("store: migration already applied", "file", name)
			continue
		}
		if err := applyMigration(db, name); err != nil {
			return err
		}
	}
	return nil
}

// Applied reports the migration filenames this database has run, oldest first.
//
// The backup layer records the same list inside every archive, which is how a
// restore can tell an archive taken at a newer schema from one that is merely
// older than this build.
func Applied(db *gorm.DB) ([]string, error) {
	applied, err := appliedMigrations(db)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(applied))
	for name := range applied {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

func appliedMigrations(db *gorm.DB) (map[string]bool, error) {
	var rows []model.SchemaMigration
	if err := db.Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("store: read schema_migrations: %w", err)
	}
	out := make(map[string]bool, len(rows))
	for _, r := range rows {
		out[r.Filename] = true
	}
	return out, nil
}

func applyMigration(db *gorm.DB, name string) error {
	data, err := migrations.FS.ReadFile(name)
	if err != nil {
		return fmt.Errorf("store: read migration %s: %w", name, err)
	}
	// A file with no statements (comments only) still counts as applied when it
	// is recorded, which is what a placeholder migration wants.
	stmts := splitStatements(string(data))
	tx := db.Begin()
	if tx.Error != nil {
		return fmt.Errorf("store: begin migration %s: %w", name, tx.Error)
	}
	// Wait for whoever is migrating right now, then look again: the pre-scan in
	// Migrate can be stale by the time this transaction owns the lock. Holding
	// the lock until commit is what makes check-apply-record one step.
	if err := tx.Exec(`SELECT pg_advisory_xact_lock(?)`, migrationLockKey).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("store: lock migration %s: %w", name, err)
	}
	var done int64
	if err := tx.Raw(`SELECT count(*) FROM schema_migrations WHERE filename = ?`, name).Scan(&done).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("store: recheck migration %s: %w", name, err)
	}
	if done > 0 {
		tx.Rollback()
		slog.Debug("store: migration applied by another migrator while waiting", "file", name)
		return nil
	}
	for _, stmt := range stmts {
		if err := tx.Exec(stmt).Error; err != nil {
			tx.Rollback()
			return fmt.Errorf("store: migration %s failed: %w", name, err)
		}
	}
	if err := tx.Create(&model.SchemaMigration{Filename: name}).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("store: record migration %s: %w", name, err)
	}
	if err := tx.Commit().Error; err != nil {
		return fmt.Errorf("store: commit migration %s: %w", name, err)
	}
	slog.Info("store: migration applied", "file", name, "statements", len(stmts))
	return nil
}

// splitStatements splits SQL on line-ending semicolons, skipping comments and
// blank lines. The migrations are plain DDL, so a line based split is enough
// and keeps the files readable without a SQL parser dependency.
//
// Dollar quoted bodies ($$ ... $$) are tracked so a PL/pgSQL function or a DO
// block stays one statement: its internal semicolons are part of the body, not
// statement separators. Only the untagged form is supported, which is all the
// migrations use.
func splitStatements(content string) []string {
	var out []string
	var buf strings.Builder
	inDollar := false
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if !inDollar && strings.HasPrefix(line, "--") {
			continue
		}
		inDollar = toggleDollarQuote(inDollar, line)
		buf.WriteString(line)
		buf.WriteString(" ")
		if !inDollar && strings.HasSuffix(line, ";") {
			if stmt := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(buf.String()), ";")); stmt != "" {
				out = append(out, stmt)
			}
			buf.Reset()
		}
	}
	if tail := strings.TrimSpace(buf.String()); tail != "" {
		out = append(out, tail)
	}
	return out
}

// toggleDollarQuote flips the dollar quoting state when line carries an odd
// number of $$ delimiters, i.e. when it opens or closes such a body.
func toggleDollarQuote(in bool, line string) bool {
	if strings.Count(line, "$$")%2 == 1 {
		return !in
	}
	return in
}
