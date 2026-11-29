package store

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"gorm.io/gorm"

	"agenthub/internal/testdb"
)

// freshSchemaDB opens a database whose only reachable tables are the ones
// migrations create in scratch: a brand new PostgreSQL schema, migrated from
// scratch and dropped when the case ends.
//
// It exists for two things a shared database cannot give a test honestly:
//
//   - the empty-table branch (a trail with no tail, a cache with no rows), which
//     on the shared database depends on what other cases happened to write;
//   - a statement that is expected to fail, forced by renaming or dropping one
//     table inside this schema. On the shared database the same trick would
//     break every other package running in parallel.
//
// Nothing outside scratch is touched, so the case leaves no trace. A role that
// may not create a schema is not an error: the case skips with the grant named
// (testdb.RequireSchemaCreation), the same way the rest of the DB-backed cases
// treat a least-privilege deployment.
func freshSchemaDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set: skipping DB-backed store test (make db-up)")
	}
	testdb.RequireSchemaCreation(t, context.Background(), dsn)
	admin, err := Open(dsn, false)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	schema := "store_cov_" + strings.NewReplacer("-", "_", ".", "_").Replace(uniqueID("s")) // generated here; PostgreSQL cannot parameterise an identifier
	if err := admin.Exec(`CREATE SCHEMA ` + schema).Error; err != nil {
		t.Fatalf("create schema %s: %v", schema, err)
	}
	t.Cleanup(func() {
		if err := admin.Exec(`DROP SCHEMA ` + schema + ` CASCADE`).Error; err != nil {
			t.Errorf("drop schema %s: %v", schema, err)
		}
		_ = Close(admin)
	})

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	q := u.Query()
	// app.system=on relaxes row level security the same way openGovernanceDB
	// does; search_path keeps every unqualified table in scratch.
	q.Set("options", "-c app.system=on -c search_path="+schema)
	u.RawQuery = q.Encode()
	db, err := Open(u.String(), false)
	if err != nil {
		t.Fatalf("open scratch db: %v", err)
	}
	t.Cleanup(func() { _ = Close(db) })
	if err := Migrate(db); err != nil {
		t.Fatalf("migrate scratch schema: %v", err)
	}
	return db
}

// withHiddenTable makes one table unreachable for the duration of fn, so a
// statement against it fails the way it would after an operator dropped it. The
// table is renamed, never dropped, and restored before the case continues.
func withHiddenTable(t *testing.T, db *gorm.DB, table string, fn func()) {
	t.Helper()
	hidden := table + "__hidden"
	if err := db.Exec(`ALTER TABLE ` + table + ` RENAME TO ` + hidden).Error; err != nil {
		t.Fatalf("hide table %s: %v", table, err)
	}
	restored := false
	restore := func() {
		if restored {
			return
		}
		restored = true
		if err := db.Exec(`ALTER TABLE ` + hidden + ` RENAME TO ` + table).Error; err != nil {
			t.Fatalf("restore table %s: %v", table, err)
		}
	}
	defer restore()
	fn()
	restore()
}

var (
	auditScratchOnce  sync.Once
	auditScratchDB    *gorm.DB
	auditScratchDSN   string
	auditScratchName  string
	auditScratchAdmin *gorm.DB
	auditScratchErr   error
)

// TestMain drops the schema the audit cases share. That schema is created on
// first use and outlives every single case, so t.Cleanup cannot be the one to
// remove it.
func TestMain(m *testing.M) {
	code := m.Run()
	if auditScratchAdmin != nil {
		if err := auditScratchAdmin.Exec(`DROP SCHEMA ` + auditScratchName + ` CASCADE`).Error; err != nil {
			fmt.Fprintf(os.Stderr, "drop audit scratch schema %s: %v\n", auditScratchName, err)
		}
		_ = Close(auditScratchAdmin)
	}
	os.Exit(code)
}

// auditScratchSchema is the schema the audit cases run in. One for the whole
// package is enough: the twelve cases run in sequence and only need to be apart
// from the deployed ledger, not from each other (see requireAuditLedger).
func auditScratchSchema(t *testing.T) (*gorm.DB, string) {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set: skipping DB-backed audit test (make db-up)")
	}
	// The cases that reach this point already hold the ledger grants (see
	// requireAuditLedger), but a role can be allowed to expire rows and still be
	// refused a schema of its own: that is a database-level CREATE.
	testdb.RequireSchemaCreation(t, context.Background(), dsn)
	auditScratchOnce.Do(func() {
		auditScratchDB, auditScratchDSN, auditScratchName, auditScratchAdmin, auditScratchErr = newScratchSchema()
	})
	if auditScratchErr != nil {
		t.Fatalf("create the audit scratch schema: %v", auditScratchErr)
	}
	return auditScratchDB, auditScratchDSN
}

// newScratchSchema creates and migrates one schema and returns everything needed
// to use it and to drop it later: the pool the cases share, its DSN for a case
// that needs a second pool, the name, and the admin pool that outlives them.
func newScratchSchema() (*gorm.DB, string, string, *gorm.DB, error) {
	base := os.Getenv("DATABASE_URL")
	admin, err := Open(base, false)
	if err != nil {
		return nil, "", "", nil, err
	}
	name := "store_audit_" + strings.NewReplacer("-", "_", ".", "_").Replace(uniqueID("s"))
	if err := admin.Exec(`CREATE SCHEMA ` + name).Error; err != nil {
		_ = Close(admin)
		return nil, "", "", nil, err
	}
	u, err := url.Parse(base)
	if err != nil {
		_ = Close(admin)
		return nil, "", "", nil, err
	}
	q := u.Query()
	q.Set("options", "-c app.system=on -c search_path="+name)
	u.RawQuery = q.Encode()
	dsn := u.String()
	db, err := Open(dsn, false)
	if err != nil {
		_ = Close(admin)
		return nil, "", "", nil, err
	}
	if err := Migrate(db); err != nil {
		_ = Close(db)
		_ = Close(admin)
		return nil, "", "", nil, err
	}
	return db, dsn, name, admin, nil
}
