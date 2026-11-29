package handlers

// The backup tab under a catalogue that refuses one call at a time, plus the
// input guards (a malformed body, a 200-character label) and the quiesce strip.
// The identity stack is the real one, so the requests go through the same
// permission gate the console hits.

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"agenthub/internal/backup"
)

// failingBackupStore is the in-memory catalogue with per-method error switches.
type failingBackupStore struct {
	*memBackupStore
	listErr      error
	getErr       error
	deleteErr    error
	loadSchedErr error
	saveSchedErr error
}

func (s *failingBackupStore) List(ctx context.Context, limit int) ([]backup.Checkpoint, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.memBackupStore.List(ctx, limit)
}

func (s *failingBackupStore) Get(ctx context.Context, id string) (*backup.Checkpoint, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	return s.memBackupStore.Get(ctx, id)
}

func (s *failingBackupStore) Delete(ctx context.Context, id string) error {
	if s.deleteErr != nil {
		return s.deleteErr
	}
	return s.memBackupStore.Delete(ctx, id)
}

func (s *failingBackupStore) LoadSchedule(ctx context.Context) (*backup.Schedule, error) {
	if s.loadSchedErr != nil {
		return nil, s.loadSchedErr
	}
	return s.memBackupStore.LoadSchedule(ctx)
}

func (s *failingBackupStore) SaveSchedule(ctx context.Context, sched backup.Schedule, actor string) error {
	if s.saveSchedErr != nil {
		return s.saveSchedErr
	}
	return s.memBackupStore.SaveSchedule(ctx, sched, actor)
}

// fakeQuiesce is the barrier the console reads the in-flight count from.
type fakeQuiesce struct{ active int }

func (q fakeQuiesce) Drain(context.Context) error { return nil }
func (q fakeQuiesce) Allow()                      {}
func (q fakeQuiesce) ActiveTaskCount() int        { return q.active }

// newBackupDeps builds the service over a failing catalogue. tweak runs before
// the service is built, which is where the optional quiesce barrier is set.
func newBackupDeps(t *testing.T, tweak func(*backup.Options)) (Deps, *stubEngine, *failingBackupStore, http.Handler, string) {
	t.Helper()
	d, _ := authTestDeps(t, "")
	eng := &stubEngine{name: backup.EngineNative, payload: []byte("agenthub checkpoint payload\n")}
	st := &failingBackupStore{memBackupStore: newMemBackupStore()}
	opts := backup.Options{Dir: t.TempDir(), Engine: eng, Store: st, Log: testLogger()}
	if tweak != nil {
		tweak(&opts)
	}
	d.Backups = backup.New(opts)
	h := Register(d)
	return d, eng, st, h, backupOwner(t, h)
}

func TestBackupCatalogueFailures(t *testing.T) {
	_, _, st, h, token := newBackupDeps(t, func(opts *backup.Options) {
		opts.Quiesce = fakeQuiesce{active: 3}
	})

	// One checkpoint to read back by id.
	w := do(t, h, http.MethodPost, "/api/backups", `{"label":"one"}`, authHeader(token))
	if w.Code != http.StatusCreated {
		t.Fatalf("checkpoint: %d (%s)", w.Code, w.Body.String())
	}
	var made struct {
		Checkpoint backupView `json:"checkpoint"`
	}
	decodeJSON(t, w, &made)
	id := made.Checkpoint.ID
	if id == "" {
		t.Fatalf("checkpoint = %+v", made.Checkpoint)
	}

	if w := do(t, h, http.MethodGet, "/api/backups/"+id, "", authHeader(token)); w.Code != http.StatusOK {
		t.Fatalf("get: %d (%s)", w.Code, w.Body.String())
	}

	// A checksum short enough to print whole is passed through untouched.
	st.memBackupStore.Create(context.Background(), &backup.Checkpoint{
		ID: "bkp-short", Status: backup.StatusOK, Checksum: "abc123", CreatedAt: time.Now().UTC(),
	})
	w = do(t, h, http.MethodGet, "/api/backups", "", authHeader(token))
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d (%s)", w.Code, w.Body.String())
	}
	var overview backupOverview
	decodeJSON(t, w, &overview)
	if overview.ActiveTasks != 3 {
		t.Fatalf("active tasks = %d, want 3", overview.ActiveTasks)
	}
	short := ""
	for _, cp := range overview.Checkpoints {
		if cp.ID == "bkp-short" {
			short = cp.Checksum
		}
	}
	if short != "abc123" {
		t.Fatalf("short checksum = %q, want abc123", short)
	}

	st.getErr = errStoreDown
	if w := do(t, h, http.MethodGet, "/api/backups/"+id, "", authHeader(token)); w.Code != http.StatusInternalServerError {
		t.Fatalf("get: %d (%s)", w.Code, w.Body.String())
	}
	st.getErr = nil

	st.listErr = errStoreDown
	if w := do(t, h, http.MethodGet, "/api/backups", "", authHeader(token)); w.Code != http.StatusInternalServerError {
		t.Fatalf("list: %d (%s)", w.Code, w.Body.String())
	}
	st.listErr = nil

	// The schedule read is used twice: for the strip and for its own endpoint.
	st.loadSchedErr = errStoreDown
	if w := do(t, h, http.MethodGet, "/api/backups", "", authHeader(token)); w.Code != http.StatusInternalServerError {
		t.Fatalf("list schedule: %d (%s)", w.Code, w.Body.String())
	}
	if w := do(t, h, http.MethodGet, "/api/backups/schedule", "", authHeader(token)); w.Code != http.StatusInternalServerError {
		t.Fatalf("get schedule: %d (%s)", w.Code, w.Body.String())
	}
	st.loadSchedErr = nil
}

func TestBackupInputAndWriteFailures(t *testing.T) {
	_, eng, st, h, token := newBackupDeps(t, nil)

	// A malformed "take one now" body.
	if w := do(t, h, http.MethodPost, "/api/backups", `{"label":`, authHeader(token)); w.Code != http.StatusBadRequest {
		t.Fatalf("checkpoint decode: %d (%s)", w.Code, w.Body.String())
	}

	// The dump itself fails: the console learns the engine failed, not "busy".
	eng.failDump = true
	w := do(t, h, http.MethodPost, "/api/backups", `{"label":"boom"}`, authHeader(token))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("checkpoint: %d (%s)", w.Code, w.Body.String())
	}
	if code := errCode(t, w); code != "backup_engine_failed" {
		t.Fatalf("code = %q, want backup_engine_failed", code)
	}
	eng.failDump = false

	// A label longer than the column is cut, not refused.
	long := strings.Repeat("x", 200)
	w = do(t, h, http.MethodPost, "/api/backups", `{"label":"`+long+`"}`, authHeader(token))
	if w.Code != http.StatusCreated {
		t.Fatalf("long label: %d (%s)", w.Code, w.Body.String())
	}
	var made struct {
		Checkpoint backupView `json:"checkpoint"`
	}
	decodeJSON(t, w, &made)
	if len(made.Checkpoint.Label) != 120 {
		t.Fatalf("label length = %d, want 120", len(made.Checkpoint.Label))
	}

	st.deleteErr = errStoreDown
	if w := do(t, h, http.MethodDelete, "/api/backups/"+made.Checkpoint.ID, "", authHeader(token)); w.Code != http.StatusInternalServerError {
		t.Fatalf("delete: %d (%s)", w.Code, w.Body.String())
	}
	st.deleteErr = nil

	// A malformed confirmation never reaches the confirmation check.
	if w := do(t, h, http.MethodPost, "/api/backups/"+made.Checkpoint.ID+"/restore", `{"confirm":`, authHeader(token)); w.Code != http.StatusBadRequest {
		t.Fatalf("restore decode: %d (%s)", w.Code, w.Body.String())
	}

	if w := do(t, h, http.MethodPut, "/api/backups/schedule", `{"mode":`, authHeader(token)); w.Code != http.StatusBadRequest {
		t.Fatalf("save schedule decode: %d (%s)", w.Code, w.Body.String())
	}

	st.saveSchedErr = errStoreDown
	valid := `{"mode":"daily","enabled":true,"dailyTime":"04:30","timezone":"UTC","keepLast":5,"maxAgeDays":14}`
	if w := do(t, h, http.MethodPut, "/api/backups/schedule", valid, authHeader(token)); w.Code != http.StatusInternalServerError {
		t.Fatalf("save schedule: %d (%s)", w.Code, w.Body.String())
	}
}
