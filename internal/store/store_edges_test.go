package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"gorm.io/gorm"

	"agenthub/internal/a2a"
	"agenthub/internal/audit"
	"agenthub/internal/registry"
	"agenthub/internal/testdb"
)

// These cases pin the layers below the repositories: opening a pool (debug,
// malformed DSN, unreachable server), the scope helpers' error propagation, and
// the splitter's last-statement rule. They need no fixtures, so they run on the
// shared database.

func TestOpenWithOptionsHonoursDebugAndRefusesBadDSNs(t *testing.T) {
	dsn := testdb.DSN(t)

	// Debug only changes the log level; the connection must still work.
	db, err := Open(dsn, true)
	if err != nil {
		t.Fatalf("Open(debug): %v", err)
	}
	if err := Ping(db); err != nil {
		t.Fatalf("Ping(debug handle): %v", err)
	}
	if err := Close(db); err != nil {
		t.Fatalf("Close(debug handle): %v", err)
	}

	// A DSN the driver cannot parse fails at Open, not on the first query.
	if _, err := Open("postgres://user:secret@[::1/agenthub", false); err == nil {
		t.Fatal("Open accepted an unparsable DSN")
	}
	// A server that is not listening fails the mandatory ping and closes the
	// pool it just opened: Open never hands back a handle that cannot be used.
	if db, err := Open("postgres://agenthub:agenthub@127.0.0.1:1/agenthub?sslmode=disable&connect_timeout=1", false); err == nil {
		_ = Close(db)
		t.Fatal("Open succeeded against a closed port")
	}
}

func TestPingAndCloseReportAnUnusableHandle(t *testing.T) {
	if err := Ping(nil); !errors.Is(err, ErrNoDatabase) {
		t.Fatalf("Ping(nil) = %v, want ErrNoDatabase", err)
	}
	// A nil handle has nothing to release, so Close is a silent no-op.
	if err := Close(nil); err != nil {
		t.Fatalf("Close(nil) = %v", err)
	}

	// A handle whose Config carries no pool cannot resolve a *sql.DB; gorm
	// answers ErrInvalidDB and both helpers hand it back instead of panicking.
	bare := &gorm.DB{Config: &gorm.Config{}}
	if err := Ping(bare); err == nil {
		t.Fatal("Ping on a handle without a pool succeeded")
	}
	if err := Close(bare); err == nil {
		t.Fatal("Close on a handle without a pool succeeded")
	}

	// A pool that was already closed refuses the ping, while a second Close
	// stays a no-op (database/sql guarantees that).
	dead := closedDB(t)
	if err := Ping(dead); err == nil {
		t.Fatal("Ping on a closed pool succeeded")
	}
	if err := Close(dead); err != nil {
		t.Fatalf("Close on a closed pool = %v", err)
	}
}

// closeErrorPool is the smallest gorm.ConnPool that answers GetDBConn, which is
// all DB() needs. It exists so Close can be shown wrapping a driver error.
type closeErrorPool struct {
	gorm.ConnPool
	db *sql.DB
}

func (p closeErrorPool) GetDBConn() (*sql.DB, error) { return p.db, nil }

// closeErrorConnector is never dialled: sql.OpenDB only remembers it, and the
// failing Close is what the test is after.
type closeErrorConnector struct{}

func (closeErrorConnector) Connect(context.Context) (driver.Conn, error) {
	return nil, errors.New("connect refused")
}
func (closeErrorConnector) Driver() driver.Driver { return nil }
func (closeErrorConnector) Close() error          { return errors.New("closer failed") }

func TestCloseWrapsTheDriverError(t *testing.T) {
	// database/sql returns its connector's Close error verbatim; the store
	// must not swallow it.
	handle := &gorm.DB{Config: &gorm.Config{ConnPool: closeErrorPool{db: sql.OpenDB(closeErrorConnector{})}}}
	err := Close(handle)
	if err == nil || !strings.Contains(err.Error(), "store: close:") || !strings.Contains(err.Error(), "closer failed") {
		t.Fatalf("Close = %v, want the wrapped connector error", err)
	}
}

func TestScopedPropagatesTheWorkError(t *testing.T) {
	db := openGovernanceDB(t)
	boom := errors.New("work failed")

	// With an identity the work runs inside a transaction; its error must come
	// back instead of a zero value.
	ctx := taskOwnerCtx(uniqueName("scope-error"))
	if _, err := scoped(ctx, db, func(*gorm.DB) (int, error) { return 0, boom }); !errors.Is(err, boom) {
		t.Fatalf("scoped error = %v, want %v", err, boom)
	}
	if _, err := scopedTx(ctx, db, func(*gorm.DB) (int, error) { return 0, boom }); !errors.Is(err, boom) {
		t.Fatalf("scopedTx error = %v, want %v", err, boom)
	}
}

func TestSplitStatementsKeepsATailWithoutASeparator(t *testing.T) {
	// The migrations end every statement with a semicolon, but a hand written
	// file might not; the tail must still be executed rather than dropped.
	got := splitStatements("CREATE TABLE IF NOT EXISTS t (\n  id TEXT\n)")
	if len(got) != 1 {
		t.Fatalf("splitStatements = %#v, want the unterminated tail", got)
	}
	if !contains(got[0], "CREATE TABLE") {
		t.Fatalf("tail = %q", got[0])
	}
}

func TestAppliedReportsARefusedRead(t *testing.T) {
	if _, err := Applied(closedDB(t)); err == nil {
		t.Fatal("Applied on a closed pool succeeded")
	}
}

func TestMigrateRefusesAReadOnlyDatabase(t *testing.T) {
	dsn := testdb.DSN(t)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	q := u.Query()
	// A read-only session can take the advisory lock but cannot create the book
	// keeping table; Migrate must report that rather than pretend it worked.
	q.Set("options", "-c app.system=on -c default_transaction_read_only=on")
	u.RawQuery = q.Encode()
	db, err := Open(u.String(), false)
	if err != nil {
		t.Fatalf("open read-only pool: %v", err)
	}
	t.Cleanup(func() { _ = Close(db) })

	if err := Migrate(db); err == nil {
		t.Fatal("Migrate succeeded on a read-only session")
	}
	if err := Seed(db); err == nil {
		t.Fatal("Seed succeeded on a read-only session")
	}
}

// holdMigrationLock grabs the advisory lock Migrate serialises on, on a
// connection of its own, so the caller's Migrate has to wait. The lock is
// released before the case ends.
func holdMigrationLock(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, testdb.DSN(t))
	if err != nil {
		t.Fatalf("connect lock holder: %v", err)
	}
	if _, err := conn.Exec(ctx, "BEGIN"); err != nil {
		t.Fatalf("begin lock holder: %v", err)
	}
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", migrationLockKey); err != nil {
		t.Fatalf("take migration lock: %v", err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), "ROLLBACK")
		_ = conn.Close(context.Background())
	})
}

func TestMigrateReportsAWaitingLockTimeout(t *testing.T) {
	dsn := testdb.DSN(t)
	holdMigrationLock(t)

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	q := u.Query()
	q.Set("options", "-c app.system=on -c statement_timeout=150")
	u.RawQuery = q.Encode()
	db, err := Open(u.String(), false)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(func() { _ = Close(db) })

	if err := Migrate(db); err == nil {
		t.Fatal("Migrate succeeded while the migration lock was held")
	}
}

func TestApplyMigrationReportsAMissingFile(t *testing.T) {
	db := openGovernanceDB(t)
	if err := applyMigration(db, "999_no_such_migration.sql"); err == nil {
		t.Fatal("applyMigration accepted a missing file")
	}
}

func TestResourceStoreGetManyAndFilters(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewResourceStore(db)
	ns := uniqueName("ns-many")
	first := &registry.Entry{
		ID: uniqueID("mcp"), Kind: registry.KindMCP, Name: uniqueName("many"), Version: "1.0.0",
		Namespace: ns, Health: registry.HealthHealthy, Endpoint: "https://x/1",
	}
	second := &registry.Entry{
		ID: uniqueID("agent"), Kind: registry.KindAgent, Name: uniqueName("many"), Version: "1.0.0",
		Namespace: ns, Health: registry.HealthHealthy, Endpoint: "https://x/2",
	}
	for _, e := range []*registry.Entry{first, second} {
		if _, err := store.Upsert(ctx, e); err != nil {
			t.Fatalf("Upsert: %v", err)
		}
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM resources WHERE namespace = ?`, ns).Error })

	if _, err := store.Upsert(ctx, nil); err == nil {
		t.Fatal("Upsert(nil) succeeded")
	}
	if _, err := store.Upsert(ctx, &registry.Entry{Kind: registry.KindMCP}); err == nil {
		t.Fatal("Upsert(no id) succeeded")
	}

	batch, err := store.GetMany(ctx, []string{first.ID, second.ID, uniqueID("missing")})
	if err != nil {
		t.Fatalf("GetMany: %v", err)
	}
	if len(batch) != 2 || batch[first.ID] == nil || batch[second.ID] == nil {
		t.Fatalf("GetMany = %v", batch)
	}
	// No ids is an empty map, not nil: the batch endpoint renders {}.
	if empty, err := store.GetMany(ctx, nil); err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("GetMany(nil) = %v, %v", empty, err)
	}

	byKind, err := store.List(ctx, registry.Filter{Kind: string(registry.KindMCP), Namespace: ns})
	if err != nil {
		t.Fatalf("List(kind): %v", err)
	}
	if len(byKind) != 1 || byKind[0].ID != first.ID {
		t.Fatalf("List(kind) = %+v", byKind)
	}
	if byStatus, err := store.List(ctx, registry.Filter{Status: string(registry.StatusApproved), Namespace: ns}); err != nil || len(byStatus) != 2 {
		t.Fatalf("List(status) = %d, %v", len(byStatus), err)
	}

	if err := store.SetHealth(ctx, first.ID, registry.HealthDegraded); err != nil {
		t.Fatalf("SetHealth: %v", err)
	}
	got, err := store.Get(ctx, first.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Health != registry.HealthDegraded {
		t.Fatalf("health = %q", got.Health)
	}
	if err := store.SetHealth(ctx, uniqueID("missing"), registry.HealthHealthy); !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("SetHealth(missing) = %v, want ErrNotFound", err)
	}

	if size, err := store.Size(ctx); err != nil || size < 2 {
		t.Fatalf("Size = %d, %v", size, err)
	}
	byKindCount, byHealth, err := store.Counts(ctx)
	if err != nil {
		t.Fatalf("Counts: %v", err)
	}
	if byKindCount[string(registry.KindMCP)] < 1 || byHealth[string(registry.HealthDegraded)] < 1 {
		t.Fatalf("Counts = %v / %v", byKindCount, byHealth)
	}

	// An entry with no health gets the explicit "unknown" the console filters
	// on, rather than an empty cell.
	defaulted := &registry.Entry{
		ID: uniqueID("skill"), Kind: registry.KindSkill, Name: uniqueName("defaulted"),
		Version: "1.0.0", Namespace: ns,
	}
	created, err := store.Upsert(ctx, defaulted)
	if err != nil {
		t.Fatalf("Upsert(defaulted): %v", err)
	}
	if created.Health != registry.HealthUnknown {
		t.Fatalf("health = %q, want %q", created.Health, registry.HealthUnknown)
	}
}

func TestTaskStoreListStateAndFilters(t *testing.T) {
	db := openGovernanceDB(t)
	repo := NewTaskRepository(db)
	states := repo.(*taskRepository) // ListState is the queue read, outside the port
	owner := uniqueName("task-state")
	taskCtx := taskOwnerCtx(owner)

	submitted := newTestTask(uniqueName("task"), owner, "demo-agent")
	working := newTestTask(uniqueName("task"), owner, "demo-agent")
	working.Status.State = a2a.TaskStateWorking
	for _, task := range []*a2a.Task{submitted, working} {
		if err := repo.Create(taskCtx, task); err != nil {
			t.Fatalf("Create: %v", err)
		}
		t.Cleanup(func() { _ = db.Exec(`DELETE FROM tasks WHERE id = ?`, task.ID).Error })
	}

	parked, err := states.ListState(taskCtx, a2a.TaskStateSubmitted)
	if err != nil {
		t.Fatalf("ListState: %v", err)
	}
	if len(parked) != 1 || parked[0].ID != submitted.ID {
		t.Fatalf("ListState = %+v", parked)
	}
	if none, err := states.ListState(taskCtx, a2a.TaskStateCanceled); err != nil || len(none) != 0 {
		t.Fatalf("ListState(none) = %d, %v", len(none), err)
	}
	all, err := repo.List(taskCtx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("List = %d tasks", len(all))
	}
	// An owner with nothing sees an empty slice, not nil.
	empty, err := repo.List(taskOwnerCtx(uniqueName("nobody")))
	if err != nil {
		t.Fatalf("List(empty): %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("List(empty) = %#v", empty)
	}
}

func TestAuditStoreFiltersAndMixedBatch(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewAuditStore(db)
	actor := uniqueName("audit-mix")
	resourceID := uniqueName("res")
	now := time.Now().UTC()

	old := auditTestEvent(t, uniqueName("audit-mix"), actor, "tasks.get", now.Add(-2*time.Hour), 200, true)
	old.ResourceID = resourceID
	if _, err := store.Append(ctx, []audit.Event{old}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	// One already-stored event plus one fresh one: the fresh one is stamped and
	// the stored one does not move the tail.
	fresh := auditTestEvent(t, uniqueName("audit-mix"), actor, "tasks.get", now, 200, true)
	tail, err := store.Append(ctx, []audit.Event{old, fresh})
	if err != nil {
		t.Fatalf("Append(mixed): %v", err)
	}
	if tail == "" {
		t.Fatal("Append(mixed) returned no tail")
	}

	// The To and ResourceID filters narrow the same rows the list renders.
	if rows, err := store.List(ctx, audit.Query{ActorID: actor, ResourceID: resourceID}); err != nil || len(rows) != 1 {
		t.Fatalf("List(resource) = %d, %v", len(rows), err)
	}
	if rows, err := store.List(ctx, audit.Query{ActorID: actor, To: now.Add(-time.Hour)}); err != nil || len(rows) != 1 {
		t.Fatalf("List(to) = %d, %v", len(rows), err)
	}

	// Stats and List must agree on the same filter.
	stats, err := store.Stats(ctx, audit.Query{ActorID: actor})
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if stats.Total != 2 || stats.Denied != 0 || stats.Failed != 0 || stats.Written != 0 {
		t.Fatalf("Stats = %+v", stats)
	}
}
