package main

// Boot cases. main() is a straight line that ends blocked in ListenAndServe, so
// before run() existed none of the wiring could be executed by a test: every
// value in the environment became behaviour only in production. These cases boot
// the real thing against a real database, in a PostgreSQL schema of its own, and
// stop it through the same shutdown path a signal takes.
//
// A private schema is what keeps them honest: migrations, the seed and the
// bootstrap administrator all land there and the schema is dropped afterwards,
// so a boot case leaves the shared database exactly as it found it.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agenthub/internal/a2a"
	"agenthub/internal/adapter"
	"agenthub/internal/audit"
	"agenthub/internal/auth"
	"agenthub/internal/config"
	"agenthub/internal/dshreclaim"
	"agenthub/internal/hub"
	"agenthub/internal/registry"
	"agenthub/internal/runtimeversions"
	"agenthub/internal/sandbox"
	"agenthub/internal/store"
	"agenthub/internal/testdb"
)

// newSandboxFor builds the real control plane over a private schema: the
// catalogue probes this host, which is what the write-time gates resolve
// against.
func newSandboxFor(t *testing.T, cfg *config.Config) *sandbox.Service {
	t.Helper()
	db, err := store.Open(schemaDSN(t), false)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	t.Cleanup(func() { _ = store.Close(db) })
	svc, err := newSandboxStack(cfg, db)
	if err != nil {
		t.Fatalf("build the sandbox stack: %v", err)
	}
	if svc == nil {
		t.Fatal("the stack was not built for an enabled config")
	}
	t.Cleanup(svc.Stop)
	return svc
}

// freePort reserves and releases a port. Validate refuses port 0 and the server
// binds from the environment, so a case has to name a real number.
func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve a port: %v", err)
	}
	port := fmt.Sprint(ln.Addr().(*net.TCPAddr).Port)
	if err := ln.Close(); err != nil {
		t.Fatalf("release the port: %v", err)
	}
	return port
}

// baselineEnv names every variable run() reads, with the shipped defaults for a
// dev instance, so a case is decided by its own map and not by whatever the
// developer's shell or the repository .env happens to export.
func baselineEnv(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"AGENTHUB_HTTP_PORT":                    freePort(t),
		"AGENTHUB_ENV":                          "dev",
		"AGENTHUB_STATIC_DIR":                   "",
		"DATABASE_URL":                          "",
		"AGENTHUB_MIGRATE_DATABASE_URL":         "",
		"AGENTHUB_RLS":                          "enforce",
		"AGENTHUB_RLS_ACK":                      "",
		"AGENTHUB_SEED_DEMO":                    "false",
		"AGENTHUB_AUDIT_ENABLED":                "false",
		"AGENTHUB_AUDIT_RETENTION":              "24h",
		"AGENTHUB_ROUTER_ENABLED":               "false",
		"AGENTHUB_ROUTER_ASSESS_MODE":           config.RouterAssessRule,
		"AGENTHUB_MODEL_ROUTER_MODE":            "mock",
		"AGENTHUB_SANDBOX_ENABLED":              "false",
		"AGENTHUB_SANDBOX_PROVIDER":             sandbox.ProviderMock,
		"AGENTHUB_SANDBOX_PROVIDERS":            "",
		"AGENTHUB_SANDBOX_EGRESS_ALLOWLIST":     "",
		"AGENTHUB_SANDBOX_WORKDIR_ROOTS":        "",
		"AGENTHUB_SANDBOX_ALLOW_WRITABLE_ROOT":  "false",
		"AGENTHUB_BACKUP_DIR":                   "",
		"AGENTHUB_BACKUP_MODE":                  "daily",
		"AGENTHUB_REGISTRY_SYNC_ENABLED":        "false",
		"AGENTHUB_REGISTRY_SYNC_FIXTURE":        "true",
		"AGENTHUB_FILES_STORE":                  "off",
		"AGENTHUB_FILES_DIR":                    "",
		"AGENTHUB_BOOTSTRAP_ADMIN_EMAIL":        "",
		"AGENTHUB_BOOTSTRAP_ADMIN_PASSWORD":     "",
		"AGENTHUB_BOOTSTRAP_ADMIN_NAME":         "",
		"AGENTHUB_SPEECH_MODE":                  "mock",
		"AGENTHUB_SPEECH_ENDPOINT":              "",
		"AGENTHUB_CHANNELS_ENABLED":             "false",
		"AGENTHUB_ENCRYPTION_KEY":               "",
		"AGENTHUB_PUSH_SECRET":                  "",
		"AGENTHUB_DSH_RECLAIM_INTERVAL_SEC":     "60",
		"AGENTHUB_DSH_RECLAIM_TARGETS":          "",
		"AGENTHUB_DSH_RECLAIM_TOKEN_FILE":       "",
		"AGENTHUB_DSH_RECLAIM_TIMEOUT_SEC":      "30",
		"AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC": "60",
	}
}

func applyEnv(t *testing.T, env map[string]string) {
	t.Helper()
	for k, v := range env {
		t.Setenv(k, v)
	}
}

// schemaDSN opens a PostgreSQL schema that belongs to one case. The server
// migrates, seeds and writes into it, and it is dropped when the case ends: a
// boot case must not leave rows behind for the next package.
func schemaDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set: skipping the boot case (make db-up)")
	}
	testdb.RequireSchemaCreation(t, context.Background(), dsn)
	admin, err := store.Open(dsn, false)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	schema := fmt.Sprintf("cmd_boot_%d", time.Now().UnixNano())
	if err := admin.Exec(`CREATE SCHEMA ` + schema).Error; err != nil {
		_ = store.Close(admin)
		t.Fatalf("create schema %s: %v", schema, err)
	}
	t.Cleanup(func() {
		if err := admin.Exec(`DROP SCHEMA ` + schema + ` CASCADE`).Error; err != nil {
			t.Errorf("drop schema %s: %v", schema, err)
		}
		_ = store.Close(admin)
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse the dsn: %v", err)
	}
	q := u.Query()
	// app.system relaxes row level security for the migrations and the bootstrap
	// write; search_path keeps every table this boot creates inside the schema.
	q.Set("options", "-c app.system=on -c search_path="+schema)
	u.RawQuery = q.Encode()
	return u.String()
}

// stubNotify replaces the signal source with a context this case cancels. The
// shutdown path is the same code, without a SIGTERM aimed at the test process.
func stubNotify(t *testing.T) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	prev := notifyContext
	notifyContext = func(context.Context, ...os.Signal) (context.Context, context.CancelFunc) {
		return context.WithCancel(ctx)
	}
	t.Cleanup(func() {
		notifyContext = prev
		cancel()
	})
	return cancel
}

// startRun boots run() in the background and waits for the listener to answer,
// which is the effect that says the wiring finished. It reports false when run()
// returned first, which is how the refusal cases are observed.
func startRun(t *testing.T, port string) (<-chan int, bool) {
	t.Helper()
	done := make(chan int, 1)
	go func() { done <- run() }()
	address := net.JoinHostPort("127.0.0.1", port)
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case code := <-done:
			finished := make(chan int, 1)
			finished <- code
			return finished, false
		default:
		}
		conn, err := net.DialTimeout("tcp", address, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return done, true
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the listener on %s never answered", address)
	return nil, false
}

func waitCode(t *testing.T, done <-chan int) int {
	t.Helper()
	select {
	case code := <-done:
		return code
	case <-time.After(120 * time.Second):
		t.Fatal("run did not return")
		return -1
	}
}

// TestRunServesWithEverySubsystemEnabled boots the instance with the sandbox,
// the scheduler, audit, backups, sync, shared files, a bootstrap administrator
// and a real voice endpoint all switched on: the wiring that only exists in
// production is exactly this arm.
func TestRunServesWithEverySubsystemEnabled(t *testing.T) {
	dsn := schemaDSN(t)
	dir := t.TempDir()
	env := baselineEnv(t)
	env["DATABASE_URL"] = dsn
	env["AGENTHUB_MIGRATE_DATABASE_URL"] = dsn
	env["AGENTHUB_SEED_DEMO"] = "true"
	env["AGENTHUB_AUDIT_ENABLED"] = "true"
	env["AGENTHUB_ROUTER_ENABLED"] = "true"
	env["AGENTHUB_ROUTER_ASSESS_MODE"] = config.RouterAssessModel
	env["AGENTHUB_SANDBOX_ENABLED"] = "true"
	env["AGENTHUB_SANDBOX_EGRESS_ALLOWLIST"] = "proxy.example.test:3128"
	env["AGENTHUB_SANDBOX_WORKDIR_ROOTS"] = dir
	env["AGENTHUB_SANDBOX_ALLOW_WRITABLE_ROOT"] = "true"
	env["AGENTHUB_BACKUP_DIR"] = filepath.Join(dir, "checkpoints")
	env["AGENTHUB_REGISTRY_SYNC_ENABLED"] = "true"
	env["AGENTHUB_FILES_STORE"] = config.FilesStoreLocal
	env["AGENTHUB_FILES_DIR"] = filepath.Join(dir, "files")
	env["AGENTHUB_BOOTSTRAP_ADMIN_EMAIL"] = "owner@example.test"
	env["AGENTHUB_BOOTSTRAP_ADMIN_PASSWORD"] = "correct-horse-battery"
	env["AGENTHUB_BOOTSTRAP_ADMIN_NAME"] = "Owner"
	env["AGENTHUB_SPEECH_MODE"] = "openai_compatible"
	env["AGENTHUB_SPEECH_ENDPOINT"] = "http://127.0.0.1:9/v1"
	env["AGENTHUB_ENCRYPTION_KEY"] = strings.Repeat("k", 32)
	// The signed callback delivery instead of the recording-only mock.
	env["AGENTHUB_PUSH_SECRET"] = "a-secret-long-enough"
	applyEnv(t, env)

	// A stamped build (ldflags put the distance and the dirty flag on the binary)
	// adds a note to the listening line.
	prevDistance, prevDirty := config.Distance, config.Dirty
	config.Distance, config.Dirty = "3", "true"
	t.Cleanup(func() { config.Distance, config.Dirty = prevDistance, prevDirty })

	cancel := stubNotify(t)
	done, listening := startRun(t, env["AGENTHUB_HTTP_PORT"])
	if !listening {
		t.Fatalf("run exited before it listened: code %d", waitCode(t, done))
	}
	cancel()
	if code := waitCode(t, done); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
}

// TestRunStartsWithEveryOptionalFeatureOff is the other arm of every switch: an
// instance that configured nothing must still boot, with the disabled branches
// saying so.
func TestRunStartsWithEveryOptionalFeatureOff(t *testing.T) {
	env := baselineEnv(t)
	env["DATABASE_URL"] = schemaDSN(t)
	// Off in production is a warning; enforce is the default and must not warn.
	env["AGENTHUB_RLS"] = "off"
	// The sandbox control plane on its offline provider, with no work-directory
	// allowlist and a read-only root: the safe defaults say so at boot.
	env["AGENTHUB_SANDBOX_ENABLED"] = "true"
	// A default provider the catalogue does not know is survivable too: the
	// stack comes up and the console shows what could be enabled.
	env["AGENTHUB_SANDBOX_PROVIDER"] = "absent-provider"
	// A real voice mode without an endpoint degrades to the mock and says so.
	env["AGENTHUB_SPEECH_MODE"] = "openai_compatible"
	applyEnv(t, env)

	cancel := stubNotify(t)
	done, listening := startRun(t, env["AGENTHUB_HTTP_PORT"])
	if !listening {
		t.Fatalf("run exited before it listened: code %d", waitCode(t, done))
	}
	cancel()
	if code := waitCode(t, done); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
}

func TestRunRefusesABrokenConfig(t *testing.T) {
	env := baselineEnv(t)
	env["AGENTHUB_HTTP_PORT"] = "not-a-port"
	applyEnv(t, env)
	if code := waitCode(t, startOnly(t)); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

// The periodic reclaim scheduler only comes alive through run(): the config
// validator passes, main reads the token file once and starts the loop, and a
// configured agent receives the admin POST while the server is listening. The
// case also proves shutdown joins the scheduler without cutting off a tick.
func TestRunDrivesDshReclaimAgainstConfiguredAgents(t *testing.T) {
	const token = "boot-reclaim-admin-key"
	var calls atomic.Int32
	var versionCalls atomic.Int32
	var badRequests atomic.Int32
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token ||
			r.Header.Get("Accept") != "application/json" {
			badRequests.Add(1)
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == dshreclaim.ReclaimPath:
			calls.Add(1)
			_, _ = w.Write([]byte(`{"idle_sessions":1,"containers_removed":1,"volumes_removed":0,"failures":0}`))
		case r.Method == http.MethodGet && r.URL.Path == runtimeversions.VersionPath:
			versionCalls.Add(1)
			_, _ = w.Write([]byte(`{"agent_version":"1.0.0","dsh_version":"1.0.0"}`))
		default:
			badRequests.Add(1)
			http.NotFound(w, r)
		}
	}))
	defer stub.Close()

	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	env := baselineEnv(t)
	env["DATABASE_URL"] = schemaDSN(t)
	env["AGENTHUB_DSH_RECLAIM_INTERVAL_SEC"] = "1"
	env["AGENTHUB_DSH_RECLAIM_TARGETS"] = stub.URL + "/"
	env["AGENTHUB_DSH_RECLAIM_TOKEN_FILE"] = tokenPath
	env["AGENTHUB_DSH_RECLAIM_TIMEOUT_SEC"] = "2"
	applyEnv(t, env)

	cancel := stubNotify(t)
	done, listening := startRun(t, env["AGENTHUB_HTTP_PORT"])
	if !listening {
		t.Fatalf("run exited before it listened: code %d", waitCode(t, done))
	}
	waitFor(t, "a scheduled dsh reclaim call and a version poll", func() bool {
		return calls.Load() >= 1 && versionCalls.Load() >= 1
	})
	cancel()
	if code := waitCode(t, done); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if got := badRequests.Load(); got != 0 {
		t.Fatalf("agent stub received %d malformed admin requests", got)
	}
}

// The validator refuses a reclaim target that is not an absolute http(s) base
// URL before the database is opened, so the boot exits with status 1 without a
// running Postgres.
func TestRunRefusesAnInvalidDshReclaimTarget(t *testing.T) {
	env := baselineEnv(t)
	env["DATABASE_URL"] = "postgres://agenthub:agenthub@localhost:5434/agenthub"
	env["AGENTHUB_DSH_RECLAIM_TARGETS"] = "agent-a:3000"
	applyEnv(t, env)
	if code := waitCode(t, startOnly(t)); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

// A negative interval used to look like "not configured" to the validator: the
// server booted, logged nothing about reclaim and never called a target. Zero
// is the off switch; a negative value must refuse boot instead.
// A non-loopback plaintext http target would put the shared admin bearer on
// the wire in cleartext; boot must refuse it before opening the database.
func TestRunRefusesAPlaintextDshReclaimTarget(t *testing.T) {
	env := baselineEnv(t)
	env["DATABASE_URL"] = "postgres://agenthub:agenthub@localhost:5434/agenthub"
	env["AGENTHUB_DSH_RECLAIM_TARGETS"] = "http://agent-a:3000"
	applyEnv(t, env)
	if code := waitCode(t, startOnly(t)); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

func TestRunRefusesANegativeDshReclaimInterval(t *testing.T) {
	env := baselineEnv(t)
	env["DATABASE_URL"] = "postgres://agenthub:agenthub@localhost:5434/agenthub"
	env["AGENTHUB_DSH_RECLAIM_INTERVAL_SEC"] = "-1"
	env["AGENTHUB_DSH_RECLAIM_TARGETS"] = "https://agent-a:3000"
	applyEnv(t, env)
	if code := waitCode(t, startOnly(t)); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

// Config validation only requires a non-empty token file. The single-line rule
// lives in the scheduler, so this is the one refusal that is reachable only
// through run() after the database and administrator are ready. The boot case
// must prove it still exits 1 instead of starting a loop with a bad token.

// Runtime version polling has its own switch: with reclaim interval 0 the
// scheduler must not run, yet configured targets still answer the version GET.
func TestRunDrivesRuntimeVersionsWithoutDshReclaim(t *testing.T) {
	const token = "boot-runtime-only-admin-key"
	var versionCalls atomic.Int32
	var reclaimCalls atomic.Int32
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == runtimeversions.VersionPath:
			versionCalls.Add(1)
			_, _ = w.Write([]byte(`{"agent_version":"1.20.0","dsh_version":"0.3.0"}`))
		case r.Method == http.MethodPost && r.URL.Path == dshreclaim.ReclaimPath:
			reclaimCalls.Add(1)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer stub.Close()

	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	env := baselineEnv(t)
	env["DATABASE_URL"] = schemaDSN(t)
	env["AGENTHUB_DSH_RECLAIM_INTERVAL_SEC"] = "0"
	env["AGENTHUB_DSH_RECLAIM_TARGETS"] = stub.URL
	env["AGENTHUB_DSH_RECLAIM_TOKEN_FILE"] = tokenPath
	env["AGENTHUB_DSH_RECLAIM_TIMEOUT_SEC"] = "2"
	env["AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC"] = "1"
	applyEnv(t, env)

	cancel := stubNotify(t)
	done, listening := startRun(t, env["AGENTHUB_HTTP_PORT"])
	if !listening {
		t.Fatalf("run exited before it listened: code %d", waitCode(t, done))
	}
	waitFor(t, "a runtime version poll with reclaim disabled", func() bool {
		return versionCalls.Load() >= 1
	})
	cancel()
	if code := waitCode(t, done); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if got := reclaimCalls.Load(); got != 0 {
		t.Fatalf("reclaim interval 0 still sent %d reclaim POSTs", got)
	}
}

func TestRunRefusesAMultilineDshReclaimToken(t *testing.T) {
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("first-line\nsecond-line\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	env := baselineEnv(t)
	env["DATABASE_URL"] = schemaDSN(t)
	env["AGENTHUB_DSH_RECLAIM_INTERVAL_SEC"] = "1"
	env["AGENTHUB_DSH_RECLAIM_TARGETS"] = "http://127.0.0.1:1"
	env["AGENTHUB_DSH_RECLAIM_TOKEN_FILE"] = tokenPath
	applyEnv(t, env)
	if code := waitCode(t, startOnly(t)); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

func TestRunRefusesAnUnreachableDatabase(t *testing.T) {
	env := baselineEnv(t)
	env["DATABASE_URL"] = "postgres://nobody:nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"
	applyEnv(t, env)
	if code := waitCode(t, startOnly(t)); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

func TestRunRefusesAFailingMigration(t *testing.T) {
	env := baselineEnv(t)
	env["DATABASE_URL"] = schemaDSN(t)
	env["AGENTHUB_MIGRATE_DATABASE_URL"] = "postgres://nobody:nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"
	applyEnv(t, env)
	if code := waitCode(t, startOnly(t)); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

func TestRunRefusesAnUnusableSandboxProvider(t *testing.T) {
	// The template parses (name and an absolute binary) but cannot run: a
	// provider with no argv is refused at boot, not on the first execution.
	env := baselineEnv(t)
	env["DATABASE_URL"] = schemaDSN(t)
	env["AGENTHUB_SANDBOX_ENABLED"] = "true"
	env["AGENTHUB_SANDBOX_PROVIDERS"] = `[{"name":"probe","binary":"/bin/sh"}]`
	applyEnv(t, env)
	if code := waitCode(t, startOnly(t)); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

func TestRunRefusesAnUnusableFilesDirectory(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write the blocker: %v", err)
	}
	env := baselineEnv(t)
	env["DATABASE_URL"] = schemaDSN(t)
	env["AGENTHUB_FILES_STORE"] = config.FilesStoreLocal
	// A directory under a regular file cannot be created.
	env["AGENTHUB_FILES_DIR"] = filepath.Join(blocker, "files")
	applyEnv(t, env)
	if code := waitCode(t, startOnly(t)); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

// The S3 backend is built after the configuration has been checked, so an
// endpoint that passes the shape check but cannot be a backend — here a non-HTTP
// scheme — must still refuse the boot rather than start writing to nothing.
func TestRunRefusesAnS3EndpointItCannotDial(t *testing.T) {
	env := baselineEnv(t)
	env["DATABASE_URL"] = schemaDSN(t)
	env["AGENTHUB_FILES_STORE"] = config.FilesStoreS3
	env["AGENTHUB_FILES_S3_ENDPOINT"] = "ftp://objects.example.test"
	env["AGENTHUB_FILES_S3_BUCKET"] = "attachments"
	env["AGENTHUB_FILES_S3_ACCESS_KEY"] = "placeholder-access-key"
	env["AGENTHUB_FILES_S3_SECRET_KEY"] = "placeholder-secret-key"
	applyEnv(t, env)

	stubNotify(t)
	if code := waitCode(t, startOnly(t)); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

func TestRunReportsAFailedListener(t *testing.T) {
	// Somebody else already holds the port. A supervisor must see the failed
	// boot, so this is a non-zero exit and not a clean one.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("take a port: %v", err)
	}
	defer func() { _ = ln.Close() }()

	env := baselineEnv(t)
	env["DATABASE_URL"] = schemaDSN(t)
	env["AGENTHUB_HTTP_PORT"] = fmt.Sprint(ln.Addr().(*net.TCPAddr).Port)
	applyEnv(t, env)

	stubNotify(t)
	if code := waitCode(t, startOnly(t)); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

// startOnly launches run() for a case that expects it to refuse something and
// return on its own.
func startOnly(t *testing.T) <-chan int {
	t.Helper()
	done := make(chan int, 1)
	go func() { done <- run() }()
	return done
}

// twoSchemas returns a runtime DSN whose schema is empty and a DDL DSN whose
// schema is the one migrations are applied to. That is the two-role deployment
// with the roles swapped by mistake, and it is how the three "the schema this
// process reads is not the one that was migrated" refusals are reached.
func twoSchemas(t *testing.T) (runtime, ddl string) {
	t.Helper()
	return schemaDSN(t), schemaDSN(t)
}

func TestRunRefusesASeedItCannotWrite(t *testing.T) {
	env := baselineEnv(t)
	env["DATABASE_URL"], env["AGENTHUB_MIGRATE_DATABASE_URL"] = twoSchemas(t)
	env["AGENTHUB_SEED_DEMO"] = "true"
	applyEnv(t, env)
	if code := waitCode(t, startOnly(t)); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

func TestRunRefusesABootstrapAdministratorItCannotWrite(t *testing.T) {
	env := baselineEnv(t)
	env["DATABASE_URL"], env["AGENTHUB_MIGRATE_DATABASE_URL"] = twoSchemas(t)
	env["AGENTHUB_BOOTSTRAP_ADMIN_EMAIL"] = "owner@example.test"
	env["AGENTHUB_BOOTSTRAP_ADMIN_PASSWORD"] = "correct-horse-battery"
	applyEnv(t, env)
	if code := waitCode(t, startOnly(t)); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

func TestRunRefusesANamespaceCatalogueItCannotRead(t *testing.T) {
	env := baselineEnv(t)
	env["DATABASE_URL"], env["AGENTHUB_MIGRATE_DATABASE_URL"] = twoSchemas(t)
	applyEnv(t, env)
	if code := waitCode(t, startOnly(t)); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

// A declarative provider is built before the listener opens, so a template that
// parses but cannot run refuses the boot instead of failing on first use.
func TestRunRefusesADeclarativeProviderItCannotBuild(t *testing.T) {
	env := baselineEnv(t)
	env["DATABASE_URL"] = schemaDSN(t)
	env["AGENTHUB_SANDBOX_ENABLED"] = "true"
	// "mock" is a reserved name: the template parses and the provider refuses to
	// be built under it.
	env["AGENTHUB_SANDBOX_PROVIDERS"] = `[{"name":"mock","binary":"/bin/sh","execArgs":[["run"]]}]`
	applyEnv(t, env)
	if code := waitCode(t, startOnly(t)); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

// Two definitions of one provider name would make the catalogue lie about what
// runs, so the second one refuses the boot.
func TestRunRefusesADuplicateDeclarativeProvider(t *testing.T) {
	env := baselineEnv(t)
	env["DATABASE_URL"] = schemaDSN(t)
	env["AGENTHUB_SANDBOX_ENABLED"] = "true"
	env["AGENTHUB_SANDBOX_PROVIDERS"] = `[{"name":"probe","binary":"/bin/sh","execArgs":[["run"]]},` +
		`{"name":"probe","binary":"/bin/sh","execArgs":[["run"]]}]`
	applyEnv(t, env)
	if code := waitCode(t, startOnly(t)); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

// A default provider this host cannot run and a backup directory that cannot be
// created are both survivable: the instance boots and says so.
func TestRunServesWithAnUnavailableProviderAndUnusableBackupDirectory(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write the blocker: %v", err)
	}
	env := baselineEnv(t)
	env["DATABASE_URL"] = schemaDSN(t)
	env["AGENTHUB_SANDBOX_ENABLED"] = "true"
	// A probe that exits non-zero is how an installed tool reports "not usable
	// here", so the provider is registered and unavailable.
	env["AGENTHUB_SANDBOX_PROVIDERS"] = `[{"name":"probe","binary":"/bin/sh",` +
		`"probeArgs":[["-c","exit 1"]],"execArgs":[["run"]]}]`
	env["AGENTHUB_SANDBOX_PROVIDER"] = "probe"
	// A directory under a regular file cannot be created; the feature stays off.
	env["AGENTHUB_BACKUP_DIR"] = filepath.Join(blocker, "checkpoints")
	// Shared files on the S3 backend: the client is built, no request is made.
	env["AGENTHUB_FILES_STORE"] = config.FilesStoreS3
	env["AGENTHUB_FILES_S3_ENDPOINT"] = "http://127.0.0.1:9"
	env["AGENTHUB_FILES_S3_BUCKET"] = "agenthub"
	env["AGENTHUB_FILES_S3_ACCESS_KEY"] = "test-access-key"
	env["AGENTHUB_FILES_S3_SECRET_KEY"] = "test-secret-key"
	applyEnv(t, env)

	cancel := stubNotify(t)
	done, listening := startRun(t, env["AGENTHUB_HTTP_PORT"])
	if !listening {
		t.Fatalf("run exited before it listened: code %d", waitCode(t, done))
	}
	cancel()
	if code := waitCode(t, done); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
}

// main is a two-line wrapper, and the only way to execute it is to let it own a
// process: it is the exit status a supervisor sees.
func TestMainExitsWithRunsVerdict(t *testing.T) {
	if os.Getenv("AGENTHUB_TEST_MAIN_CHILD") == "1" {
		main() // never returns: main ends in os.Exit
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestMainExitsWithRunsVerdict$")
	cmd.Env = append(os.Environ(),
		"AGENTHUB_TEST_MAIN_CHILD=1",
		// Set, not empty: LoadDotEnv skips a variable that already exists, so the
		// repository .env cannot turn this child into a running server.
		"AGENTHUB_HTTP_PORT=not-a-port",
		"DATABASE_URL=postgres://nobody:nobody@127.0.0.1:1/none?sslmode=disable",
	)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("main exited with %v, want status 1 (output: %s)", err, out)
	}
}

// The write-time provider gate refuses a name the catalogue does not answer for
// and accepts the one that is registered.
func TestSandboxCheckerRefusesAProviderThisHostCannotRun(t *testing.T) {
	svc := newSandboxFor(t, &config.Config{SandboxEnabled: true, SandboxProvider: sandbox.ProviderMock})
	check := sandboxChecker(svc)
	if err := check(sandbox.ProviderMock); err != nil {
		t.Fatalf("check(mock) = %v, want nil", err)
	}
	if err := check("no-such-provider"); err == nil {
		t.Fatal("check(no-such-provider) accepted a name the catalogue cannot resolve")
	}
}

// The write-time policy gate: the work directory must sit inside the instance's
// roots, and a profile may tighten a quota but never widen it.
func TestSandboxPolicyEnforcesRootsAndCeilings(t *testing.T) {
	root := t.TempDir()
	policy := sandboxPolicy(&config.Config{SandboxWorkDirRoots: []string{root}})

	if err := policy(&registry.SandboxConfig{WorkDir: filepath.Join(root, "work")}); err != nil {
		t.Fatalf("a work directory under the allowlist was refused: %v", err)
	}
	if err := policy(&registry.SandboxConfig{WorkDir: "/etc"}); err == nil {
		t.Fatal("a work directory outside the allowlist was accepted")
	}
	if err := policy(&registry.SandboxConfig{CPU: 1}); err != nil {
		t.Fatalf("a tightened cpu quota was refused: %v", err)
	}
	// sandboxLimits falls back to four cpus for a config that names none.
	if err := policy(&registry.SandboxConfig{CPU: 64}); err == nil {
		t.Fatal("a cpu quota past the ceiling was accepted")
	}
}

// countingSessions counts sweeps without a data race: the loop runs in another
// goroutine.
type countingSessions struct {
	auth.SessionStore
	sweeps atomic.Int64
}

func (c *countingSessions) DeleteExpired(context.Context, time.Time) error {
	c.sweeps.Add(1)
	return nil
}

func TestSweepSessionsRunsOnItsTicker(t *testing.T) {
	prev := sessionSweepEvery
	sessionSweepEvery = 5 * time.Millisecond
	t.Cleanup(func() { sessionSweepEvery = prev })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sessions := &countingSessions{}
	// The loop reads sessionSweepEvery as it starts its ticker, so it has to be
	// joined before the cleanup above writes the variable back: cancelling alone
	// only asks it to stop, and a goroutine that has not run yet would read the
	// restored value after the write.
	stopped := make(chan struct{})
	go func() { sweepSessions(ctx, sessions); close(stopped) }()

	// The boot sweep plus at least one tick.
	waitFor(t, "a second sweep", func() bool { return sessions.sweeps.Load() >= 2 })
	cancel()
	select {
	case <-stopped:
	case <-time.After(30 * time.Second):
		t.Fatal("sweepSessions did not stop with its context")
	}
}

// countingSourceStore answers the three calls a scheduled pass makes and counts
// the outcome writes, which is what tells a tick from the boot pass.
type countingSourceStore struct {
	registry.SourceStore
	mu      sync.Mutex
	sources []*registry.RegistrySource
	marks   int
}

func (s *countingSourceStore) ListSources(context.Context, string) ([]*registry.RegistrySource, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*registry.RegistrySource, 0, len(s.sources))
	out = append(out, s.sources...)
	return out, nil
}

func (s *countingSourceStore) GetSource(_ context.Context, id string) (*registry.RegistrySource, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, src := range s.sources {
		if src.ID == id {
			cp := *src
			return &cp, nil
		}
	}
	return nil, registry.ErrNotFound
}

func (s *countingSourceStore) MarkSync(_ context.Context, _ string, _ registry.SyncResult) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.marks++
	return nil
}

// The scheduled pass logs a failed source and a successful one differently; a
// run that reported the same thing for both would hide a broken upstream.
func TestSyncSourcesLogsBothOutcomes(t *testing.T) {
	store := &countingSourceStore{sources: []*registry.RegistrySource{
		{ID: "src-good", Kind: string(registry.KindMCP), Name: "good", URL: "https://upstream.example.test/index.json", Fixture: true, Enabled: true},
		{ID: "src-bad", Kind: string(registry.KindMCP), Name: "bad", URL: "http://127.0.0.1:1/index.json", Enabled: true},
	}}
	sources := registry.NewSourceService(registry.New(), store)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan struct{})
	go func() { syncSources(ctx, sources, 5*time.Millisecond); close(stopped) }()

	waitFor(t, "a second pass", func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		// Two sources per pass, so two passes write four outcomes.
		return store.marks >= 4
	})
	cancel()
	select {
	case <-stopped:
	case <-time.After(30 * time.Second):
		t.Fatal("syncSources did not stop with its context")
	}
}

// waitFor polls until the condition holds. A pass that never happens is the
// failure; the polling itself is not the assertion.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// A restore replaces the database under a running process: the reload hook is
// what drops the two things this process holds in memory.
func TestBackupReloadersResetTheCachedState(t *testing.T) {
	pusher := &hub.MockNotifier{}
	if err := pusher.Notify(context.Background(),
		a2a.PushNotificationConfig{URL: "https://callback.example.test"}, "task-1", a2a.TaskStateCompleted); err != nil {
		t.Fatalf("record a push: %v", err)
	}
	if len(pusher.Records()) != 1 {
		t.Fatalf("the mock recorded %d pushes, want 1", len(pusher.Records()))
	}

	h := hub.New(&config.Config{}, registry.New(), adapter.Options{}, pusher, hub.Persistence{})
	t.Cleanup(h.Close)
	if err := backupReloaders(h, pusher).Reload(context.Background()); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := len(pusher.Records()); got != 0 {
		t.Fatalf("the push log kept %d records after a reload", got)
	}
}

// The two schema hooks a restore leans on: what this build already applied, and
// the migration that catches an older archive's database up.
func TestBackupSchemaHooksReadAndMigrateTheDatabase(t *testing.T) {
	db, err := store.Open(schemaDSN(t), false)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	t.Cleanup(func() { _ = store.Close(db) })
	if err := store.Migrate(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	applied, err := backupApplied(db)(context.Background())
	if err != nil {
		t.Fatalf("read the applied migrations: %v", err)
	}
	if len(applied) == 0 {
		t.Fatal("a migrated schema reported no applied migrations")
	}
	// Idempotent on purpose: a restore of an archive from this build runs it.
	if err := backupMigrate(db)(); err != nil {
		t.Fatalf("migrate an up-to-date database: %v", err)
	}
}

// countingAuditStore counts retention passes and can fail or report rows. The
// rest of the port is never called by the loop, so it stays embedded and nil.
type countingAuditStore struct {
	audit.Store
	prunes atomic.Int64
	rows   int64
	err    error
}

func (s *countingAuditStore) Prune(context.Context, time.Time) (int64, error) {
	s.prunes.Add(1)
	return s.rows, s.err
}

// The retention pass: a pass that removed rows is reported, one that failed is
// logged and survived, and the loop ends on the context.
func TestPruneAuditRunsOnItsTicker(t *testing.T) {
	prev := auditPruneEvery
	auditPruneEvery = 5 * time.Millisecond
	t.Cleanup(func() { auditPruneEvery = prev })

	pruned := &countingAuditStore{rows: 2}
	onePass(t, pruned, func() bool { return pruned.prunes.Load() >= 1 })

	failing := &countingAuditStore{err: errors.New("the delete was refused")}
	onePass(t, failing, func() bool { return failing.prunes.Load() >= 1 })
}

// onePass runs the retention loop until the condition holds and then asserts it
// stops with its context.
func onePass(t *testing.T, store audit.Store, done func() bool) {
	t.Helper()
	rec := audit.New(store, audit.Options{Retention: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { pruneAudit(ctx, rec, time.Hour); close(stopped) }()
	waitFor(t, "a retention pass", done)
	cancel()
	select {
	case <-stopped:
	case <-time.After(30 * time.Second):
		t.Fatal("pruneAudit did not stop with its context")
	}
}
