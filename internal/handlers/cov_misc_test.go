package handlers

// The single-arm leftovers: a catalogue whose store is down while listing
// connectors, an owner row that cannot be deleted, the default-role grant with
// no authorisation store, malformed source bodies, the static handler's
// degenerate path, and /healthz with a database that is up and then gone.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agenthub/internal/auth"
	"agenthub/internal/authz"
	"agenthub/internal/registry"
	"agenthub/internal/store"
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
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = testConfig().DatabaseURL
	}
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
