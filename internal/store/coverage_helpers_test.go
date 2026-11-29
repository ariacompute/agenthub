package store

import (
	"context"
	"math"
	"os"
	"testing"

	"gorm.io/gorm"

	"agenthub/internal/a2a"
	"agenthub/internal/auth"
)

// closedDB is the fault injector for the "the database refused the statement"
// branch of a repository. It opens a pool of its own and closes it before
// returning, so every later statement fails with "sql: database is closed" while
// the shared handle handed out by openGovernanceDB keeps working. No production
// code is changed to make the failure reachable: a closed pool is exactly what a
// repository sees when its connection dies mid-request.
func closedDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set: skipping DB-backed store test (make db-up)")
	}
	db, err := Open(dsn, false)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("sql handle: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	return db
}

// newTestUser writes one account and removes it afterwards. Users are
// referenced by sessions, api keys, roles and grants, so most cases need a real
// row to satisfy the foreign keys.
func newTestUser(t *testing.T, db *gorm.DB) *auth.User {
	t.Helper()
	u := &auth.User{
		ID:    uniqueID("user"),
		Email: uniqueName("cov") + "@example.com",
		Name:  uniqueName("cov-user"),
	}
	if err := NewUserStore(db).Create(context.Background(), u); err != nil {
		t.Fatalf("create user: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM users WHERE id = ?`, u.ID).Error })
	return u
}

// newTaskRow writes a task row so the tables whose foreign key points at
// tasks(id) can be filled.
func newTaskRow(t *testing.T, db *gorm.DB, owner string) string {
	t.Helper()
	id := uniqueID("task")
	if err := db.Exec(
		`INSERT INTO tasks (id, kind, state, owner_id, created_at, updated_at) VALUES (?, '', 'submitted', ?, now(), now())`,
		id, owner).Error; err != nil {
		t.Fatalf("insert task: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM tasks WHERE id = ?`, id).Error })
	return id
}

// taskStatusWithNaN is a status frame json.Marshal refuses: NaN has no JSON
// representation. It is how the encoder's error branch is reached without a
// fake or a production change.
func taskStatusWithNaN() a2a.TaskStatusUpdateEvent {
	return a2a.TaskStatusUpdateEvent{Metadata: map[string]any{"temperature": math.NaN()}}
}

// metaWithNaN is the same trick for the repositories whose jsonb column is a
// free-form object.
func metaWithNaN() map[string]any { return map[string]any{"temperature": math.NaN()} }
