package handlers

// The single-arm leftovers: a catalogue whose store is down while listing
// connectors, an owner row that cannot be deleted, the default-role grant with
// no authorisation store, malformed source bodies, the static handler's
// degenerate path, and /healthz with a database that is up and then gone.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/gorm"

	"agenthub/internal/auth"
	"agenthub/internal/authz"
	"agenthub/internal/registry"
	"agenthub/internal/store"
	"agenthub/internal/testdb"
)

func TestListConnectorsReportsAnEmptyCatalogue(t *testing.T) {
	d := testDeps(t, openConfig(""))
	d.Reg = registry.NewWithStores(failingRegistryStore{err: errStoreDown}, nil)
	h := Register(d)

	w := do(t, h, http.MethodGet, "/api/connectors", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", w.Code, w.Body.String())
	}
	// An empty JSON array, not null: the console maps over it.
	if body := strings.TrimSpace(w.Body.String()); body != "[]" {
		t.Fatalf("body = %q, want []", body)
	}
}

func TestDeleteUserRefusesAnOwner(t *testing.T) {
	d, users, _ := adminUserDeps(t)
	owner := &auth.User{ID: "user-owner", Email: "boss@example.com", IsOwner: true}
	if err := users.memUsers.Create(context.Background(), owner); err != nil {
		t.Fatalf("seed owner: %v", err)
	}

	// The caller is somebody else: deleting yourself is refused earlier.
	req := httptest.NewRequest(http.MethodDelete, "/api/users/"+owner.ID, nil)
	req.SetPathValue("id", owner.ID)
	req = withPrincipal(req, &authz.Principal{UserID: "someone-else"})
	rec := httptest.NewRecorder()
	d.handleDeleteUser(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestGrantDefaultRoleWithoutAnAuthorisationStore(t *testing.T) {
	// An instance with identities but no grant store cannot record a role; the
	// account still exists, which is why this answers false instead of failing.
	d := testDeps(t, openConfig(""))
	if d.grantDefaultRole(context.Background(), &auth.User{ID: "user-1"}) {
		t.Fatal("grantDefaultRole = true without an authorisation store")
	}
}

func TestRegistrySourceDecodeErrors(t *testing.T) {
	d := testDeps(t, openConfig(""))
	d.Sources = registry.NewSourceService(d.Reg, nil)
	h := Register(d)

	if w := do(t, h, http.MethodPost, "/api/registry-sources", `{"id":`, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("create: %d (%s)", w.Code, w.Body.String())
	}
	if w := do(t, h, http.MethodPut, "/api/registry-sources/src-1", `{"id":`, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("update: %d (%s)", w.Code, w.Body.String())
	}
}

func TestStaticHandlerServesDegeneratePathsWithoutTheSPAFallback(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>console</html>"), 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}
	d := testDeps(t, openConfig(dir))

	// Clean("/...") keeps the leading dots, so the path is handed to the file
	// server rather than being turned into the SPA's index page.
	rec := httptest.NewRecorder()
	d.staticOrIndex().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/...", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d (%q), want 404 from the file server", rec.Code, rec.Body.String())
	}
}

func TestHealthzReportsTheDatabaseState(t *testing.T) {
	dsn := testdb.DSN(t)
	db, err := store.Open(dsn, false)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	d := testDeps(t, openConfig(""))
	d.DB = db
	h := Register(d)

	w := do(t, h, http.MethodGet, "/healthz", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("up: %d (%s)", w.Code, w.Body.String())
	}
	var up healthResponse
	decodeJSON(t, w, &up)
	if up.Database != dbStateUp {
		t.Fatalf("database = %q, want up", up.Database)
	}

	// Closing the pool is what a lost connection looks like from the handler: the
	// probe fails and readiness drops instead of reporting a healthy instance.
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("raw handle: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	w = do(t, h, http.MethodGet, "/healthz", "", nil)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("down: %d (%s)", w.Code, w.Body.String())
	}
	var down healthResponse
	decodeJSON(t, w, &down)
	if down.Database != dbStateDown {
		t.Fatalf("database = %q, want down", down.Database)
	}
}

// The SQL pool probe behind /healthz has two answers: a reachable database
// reports "up" and 200, an unreachable one reports "down" and 503. These
// cases pin that mapping without a PostgreSQL server, so the offline coverage
// run exercises the handler's branch as well as the DB-gated integration case.
type healthConnector struct{ err error }

func (c healthConnector) Connect(context.Context) (driver.Conn, error) {
	if c.err != nil {
		return nil, c.err
	}
	return healthConn{}, nil
}

func (healthConnector) Driver() driver.Driver { return healthDriver{} }

type healthDriver struct{}

func (healthDriver) Open(string) (driver.Conn, error) { return healthConn{}, nil }

type healthConn struct{}

func (healthConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not used") }
func (healthConn) Close() error                        { return nil }
func (healthConn) Begin() (driver.Tx, error)           { return nil, errors.New("not used") }

type healthPool struct {
	gorm.ConnPool
	db *sql.DB
}

func (p healthPool) GetDBConn() (*sql.DB, error) { return p.db, nil }

func healthGormDB(t *testing.T, connectErr error) *gorm.DB {
	t.Helper()
	sqlDB := sql.OpenDB(healthConnector{err: connectErr})
	t.Cleanup(func() { _ = sqlDB.Close() })
	return &gorm.DB{Config: &gorm.Config{ConnPool: healthPool{db: sqlDB}}}
}

func TestHealthzMapsDatabaseProbeWithoutARealDatabase(t *testing.T) {
	for _, tc := range []struct {
		name       string
		connectErr error
		wantStatus int
		wantDB     string
	}{
		{name: "reachable", wantStatus: http.StatusOK, wantDB: dbStateUp},
		{name: "down", connectErr: errors.New("connect refused"), wantStatus: http.StatusServiceUnavailable, wantDB: dbStateDown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := testDeps(t, openConfig(""))
			d.DB = healthGormDB(t, tc.connectErr)
			w := do(t, Register(d), http.MethodGet, "/healthz", "", nil)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d (%s), want %d", w.Code, w.Body.String(), tc.wantStatus)
			}
			var body healthResponse
			decodeJSON(t, w, &body)
			if body.Database != tc.wantDB {
				t.Fatalf("database = %q, want %q", body.Database, tc.wantDB)
			}
			if tc.wantStatus != http.StatusOK && body.Status != "ok" {
				t.Fatalf("status body = %q, want ok", body.Status)
			}
		})
	}
}
