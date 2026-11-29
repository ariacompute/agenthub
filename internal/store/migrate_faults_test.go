package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"gorm.io/gorm"

	"agenthub/internal/testdb"
)

// The migration path is mostly failure handling: read the embedded files, take
// the lock, re-check, apply, record, commit. Each step gets its own case, and
// the scratch schema keeps a half-applied migration away from the shared one.

// emptySchemaDB opens a schema that exists but has no tables, so a case can arm
// a fault before Migrate runs.
func emptySchemaDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, _ := emptySchema(t)
	return db
}

// emptySchema is emptySchemaDB plus the DSN it opened, so a case can open the
// same schema with different session settings.
func emptySchema(t *testing.T) (*gorm.DB, string) {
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
	schema := "store_cov_" + strings.NewReplacer("-", "_", ".", "_").Replace(uniqueID("m"))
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
	q.Set("options", "-c app.system=on -c search_path="+schema)
	u.RawQuery = q.Encode()
	db, err := Open(u.String(), false)
	if err != nil {
		t.Fatalf("open scratch db: %v", err)
	}
	t.Cleanup(func() { _ = Close(db) })
	return db, u.String()
}

func TestMigrateReportsAnUnreadableCatalogue(t *testing.T) {
	// The bootstrap table is written with Exec; the first query is the applied
	// list, so failing it separates "cannot read the catalogue" from "cannot
	// create it".
	//
	// Migrate still creates schema_migrations on the deployed schema before that
	// query, so a DML-only role is refused there first and the injected fault is
	// never reached: this case needs the role that runs DDL.
	testdb.RequireDDL(t, context.Background(), testdb.DSN(t))
	db := openGovernanceDB(t)
	expectStatementFault(t, db, "query", 1, func() error {
		return Migrate(db)
	})
}

func TestMigrateReportsAFailedMigration(t *testing.T) {
	// A scratch schema with no tables has every migration pending: the first one
	// applies and its catalogue insert is what fails, which is the error
	// Migrate's loop has to return.
	db := emptySchemaDB(t)
	failNthStatement(t, db, "create", 1)
	// The bootstrap does not insert through Create, so the first Create is the
	// migration record.
	if err := Migrate(db); !errors.Is(err, errStatementFault) {
		t.Fatalf("Migrate = %v, want the injected record failure", err)
	}
}

func TestApplyMigrationStatementFailures(t *testing.T) {
	t.Run("begin", func(t *testing.T) {
		// A closed pool cannot begin a transaction; the file and its statements
		// are read before anything else.
		if err := applyMigration(closedDB(t), "001_resources.sql"); err == nil {
			t.Fatal("applyMigration began a transaction on a closed pool")
		}
	})

	t.Run("lock", func(t *testing.T) {
		holdMigrationLock(t)
		db := openStatementTimeoutDB(t, 150)
		err := applyMigration(db, "001_resources.sql")
		if err == nil || !strings.Contains(err.Error(), "lock migration") {
			t.Fatalf("applyMigration = %v, want the lock timeout", err)
		}
	})

	t.Run("recheck", func(t *testing.T) {
		// No schema_migrations table: the lock is fine, the re-check is not.
		db := emptySchemaDB(t)
		err := applyMigration(db, "001_resources.sql")
		if err == nil || !strings.Contains(err.Error(), "recheck migration") {
			t.Fatalf("applyMigration = %v, want the re-check failure", err)
		}
	})

	t.Run("statement", func(t *testing.T) {
		// A read-only session can take the lock and read the catalogue, but the
		// first DDL statement is refused.
		writable, dsn := emptySchema(t)
		execSQL(t, writable, `CREATE TABLE schema_migrations (filename TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`)
		db := openWithOption(t, dsn, "-c default_transaction_read_only=on")
		err := applyMigration(db, "001_resources.sql")
		if err == nil || !strings.Contains(err.Error(), "failed") {
			t.Fatalf("applyMigration = %v, want the statement failure", err)
		}
	})

	t.Run("record", func(t *testing.T) {
		// The statements apply, the catalogue insert does not: the transaction
		// must be rolled back rather than half committed.
		db := emptySchemaDB(t)
		execSQL(t, db, `CREATE TABLE schema_migrations (filename TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`)
		failNthStatement(t, db, "create", 1)
		err := applyMigration(db, "001_resources.sql")
		if !errors.Is(err, errStatementFault) {
			t.Fatalf("applyMigration = %v, want the injected record failure", err)
		}
	})
}

func TestApplyMigrationReportsAFailedCommit(t *testing.T) {
	// A commit can fail in production (the connection dies between the last
	// statement and COMMIT), and the migration must not be reported as applied.
	// The transaction itself is real; only its commit is made to fail.
	db := emptySchemaDB(t)
	execSQL(t, db, `CREATE TABLE schema_migrations (filename TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`)
	// The handle has already run statements, so its Statement carries the pool
	// it was created with; both fields have to point at the wrapper.
	db.Config.ConnPool = &commitFailPool{ConnPool: db.Config.ConnPool}
	db.Statement.ConnPool = db.Config.ConnPool

	err := applyMigration(db, "001_resources.sql")
	if err == nil || !strings.Contains(err.Error(), "commit migration") {
		t.Fatalf("applyMigration = %v, want the commit failure", err)
	}
}

// commitFailPool hands out transactions whose Commit always fails.
type commitFailPool struct{ gorm.ConnPool }

func (p *commitFailPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	// PrepareStmt wraps the pool, so the beginner is ConnPoolBeginner rather
	// than a *sql.DB.
	beginner, ok := p.ConnPool.(gorm.ConnPoolBeginner)
	if !ok {
		return nil, gorm.ErrInvalidTransaction
	}
	tx, err := beginner.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &commitFailTx{ConnPool: tx}, nil
}

type commitFailTx struct{ gorm.ConnPool }

func (t *commitFailTx) Commit() error {
	// Roll the real transaction back so the pooled connection is not left in a
	// transaction block for the next borrower.
	if committer, ok := t.ConnPool.(gorm.TxCommitter); ok {
		_ = committer.Rollback()
	}
	return errors.New("store test: commit refused")
}

func (*commitFailTx) Rollback() error { return nil }

// openStatementTimeoutDB opens the shared database with a statement timeout, so
// a lock wait fails instead of blocking the suite.
func openStatementTimeoutDB(t *testing.T, ms int) *gorm.DB {
	t.Helper()
	u, err := url.Parse(testdb.DSN(t))
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	q := u.Query()
	q.Set("options", "-c app.system=on -c statement_timeout="+strconv.Itoa(ms))
	u.RawQuery = q.Encode()
	db, err := Open(u.String(), false)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(func() { _ = Close(db) })
	return db
}

// openWithOption opens dsn with one more libpq option appended.
func openWithOption(t *testing.T, dsn, option string) *gorm.DB {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	q := u.Query()
	q.Set("options", q.Get("options")+" "+option)
	u.RawQuery = q.Encode()
	db, err := Open(u.String(), false)
	if err != nil {
		t.Fatalf("open read-only pool: %v", err)
	}
	t.Cleanup(func() { _ = Close(db) })
	return db
}
