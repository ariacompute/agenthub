package testdb

// Direct cases for the gate itself. Until now every helper was exercised only
// through the packages that call it, which leave the skip branches to whatever
// role CI happens to use; these cases pin both answers explicitly.

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// openGorm opens the handle a case will actually use, with gorm's SQL logging
// silenced so a deliberate failure does not flood the test output.
func openGorm(t *testing.T, dsn string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open gorm: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("read the underlying pool: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

// dsnAs rewrites the user (and optionally the database) of a URL-form DSN.
func dsnAs(t *testing.T, base, user, password, database string) string {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse DATABASE_URL: %v", err)
	}
	if user != "" {
		u.User = url.UserPassword(user, password)
	}
	if database != "" {
		u.Path = "/" + database
	}
	return u.String()
}

// createProbeRole makes a throwaway login role with no privileges beyond the
// ones every role has. It is dropped in a cleanup, after the connections the
// case opened have been closed.
func createProbeRole(t *testing.T, ctx context.Context, admin *pgx.Conn, base string) (name, restricted string) {
	t.Helper()
	name = fmt.Sprintf("testdb_probe_%d", time.Now().UnixNano())
	const password = "testdb-probe-pw"
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE ROLE "+ident+" LOGIN PASSWORD '"+password+"'"); err != nil {
		t.Skipf("cannot create a probe role (%v): the skip branches need CREATEROLE", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP ROLE IF EXISTS "+ident)
	})
	return name, dsnAs(t, base, name, password, "")
}

// createTempDatabase makes a database with no schema, for the migrate case that
// must tell "already migrated" apart from "nothing was ever created".
func createTempDatabase(t *testing.T, ctx context.Context, admin *pgx.Conn, base string) string {
	t.Helper()
	name := fmt.Sprintf("testdb_tmp_%d", time.Now().UnixNano())
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+ident); err != nil {
		t.Skipf("cannot create a probe database (%v): this case needs CREATEDB", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)")
	})
	return dsnAs(t, base, "", "", name)
}

// expectFatal runs f in an isolated *testing.T and requires it to fail. Only a
// handful of helpers can fail at all, and their failure must end the case:
// running them here proves the failure path without turning the suite red.
func expectFatal(t *testing.T, f func(*testing.T)) {
	t.Helper()
	prev := runtime.GOMAXPROCS(0)
	ok := testing.RunTests(
		func(string, string) (bool, error) { return true, nil },
		[]testing.InternalTest{{Name: "isolated-fails-the-case", F: f}},
	)
	runtime.GOMAXPROCS(prev)
	if ok {
		t.Fatal("the isolated case returned instead of failing")
	}
}

func TestPrivilegedRolePassesEveryGate(t *testing.T) {
	dsn := DSN(t)
	ctx := context.Background()

	conn := Connect(t, ctx, dsn)
	ok, err := CanDDL(ctx, conn)
	if err != nil {
		t.Fatalf("CanDDL: %v", err)
	}
	if !ok {
		t.Skip("the configured role cannot create objects: this case covers the migrator shape")
	}
	RequireDDL(t, ctx, dsn)
	RequireBypassRLS(t, ctx, dsn)
	RequireTablePrivilege(t, openGorm(t, dsn), "audit_log", "DELETE")
}

func TestRestrictedRoleSkipsEveryGate(t *testing.T) {
	dsn := DSN(t)
	ctx := context.Background()
	admin := Connect(t, ctx, dsn)
	role, restricted := createProbeRole(t, ctx, admin, dsn)

	t.Run("ddl", func(t *testing.T) {
		RequireDDL(t, ctx, restricted)
		t.Fatalf("RequireDDL returned for %q, which has no CREATE on the schema", role)
	})
	t.Run("table privilege", func(t *testing.T) {
		RequireTablePrivilege(t, openGorm(t, restricted), "audit_log", "DELETE")
		t.Fatalf("RequireTablePrivilege returned for %q, which has no DELETE on audit_log", role)
	})
	t.Run("schema creation", func(t *testing.T) {
		RequireSchemaCreation(t, ctx, restricted)
		t.Fatalf("RequireSchemaCreation returned for %q, which has no CREATE on the database", role)
	})
	t.Run("bypass rls", func(t *testing.T) {
		RequireBypassRLS(t, ctx, restricted)
		t.Fatalf("RequireBypassRLS returned for %q, which is neither superuser nor BYPASSRLS", role)
	})
}

func TestCanDDLReportsAFailedProbe(t *testing.T) {
	ctx := context.Background()
	conn := Connect(t, ctx, DSN(t))
	if err := conn.Close(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := CanDDL(ctx, conn); err == nil {
		t.Fatal("CanDDL on a closed connection must report the failure")
	}
}

// TestSchemaCreationGatePassesASchemaCapableRole is the positive half: the
// configured role may create a schema, so the gate must return instead of
// skipping. It skips itself under a least-privilege role, which is where the
// negative half (TestRestrictedRoleSkipsEveryGate) applies.
func TestSchemaCreationGatePassesASchemaCapableRole(t *testing.T) {
	dsn := DSN(t)
	ctx := context.Background()
	ok, err := CanCreateSchema(ctx, Connect(t, ctx, dsn))
	if err != nil {
		t.Fatalf("CanCreateSchema: %v", err)
	}
	if !ok {
		t.Skip("the configured role may not create a schema: this case covers the superuser shape")
	}
	RequireSchemaCreation(t, ctx, dsn)
}

func TestCanCreateSchemaReportsAFailedProbe(t *testing.T) {
	ctx := context.Background()
	conn := Connect(t, ctx, DSN(t))
	if err := conn.Close(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := CanCreateSchema(ctx, conn); err == nil {
		t.Fatal("CanCreateSchema on a closed connection must report the failure")
	}
}

func TestMigrateOrExistingToleratesAnExistingSchema(t *testing.T) {
	db := openGorm(t, DSN(t))

	t.Run("migration succeeds", func(t *testing.T) {
		called := false
		MigrateOrExisting(t, db, func(*gorm.DB) error {
			called = true
			return nil
		})
		if !called {
			t.Fatal("MigrateOrExisting did not run the migration")
		}
	})

	t.Run("migration fails but the schema is there", func(t *testing.T) {
		MigrateOrExisting(t, db, func(*gorm.DB) error {
			return errors.New("migration down")
		})
	})
}

func TestMigrateOrExistingFailsWithoutASchema(t *testing.T) {
	ctx := context.Background()
	dsn := DSN(t)
	admin := Connect(t, ctx, dsn)
	db := openGorm(t, createTempDatabase(t, ctx, admin, dsn))

	expectFatal(t, func(t *testing.T) {
		MigrateOrExisting(t, db, func(*gorm.DB) error {
			return errors.New("migration down")
		})
	})
}

func TestMigrateOrExistingFailsWhenTheSchemaCannotBeInspected(t *testing.T) {
	db := openGorm(t, DSN(t))
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("read the underlying pool: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	expectFatal(t, func(t *testing.T) {
		MigrateOrExisting(t, db, func(*gorm.DB) error {
			return errors.New("migration down")
		})
	})
}

func TestConnectFailsTheCaseOnABadDSN(t *testing.T) {
	expectFatal(t, func(t *testing.T) {
		Connect(t, context.Background(), "postgres://probe:probe@127.0.0.1:1/testdb?connect_timeout=1")
	})
}
