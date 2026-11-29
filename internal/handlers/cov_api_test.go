package handlers

// Remaining reachable arms of api.go: the resource catalogue under a store that
// fails one operation at a time, the degenerate page slice, and the two task
// actions the console calls with a body.

import (
	"context"
	"net/http"
	"testing"

	"agenthub/internal/a2a"
	"agenthub/internal/registry"
)

func TestPageOfNeverReturnsNil(t *testing.T) {
	// A negative offset cannot come from pageWindow, but the function's contract
	// is "a slice, never nil" for every input, so it is pinned directly.
	if got := pageOf(nil, 0, -1); got == nil || len(got) != 0 {
		t.Fatalf("pageOf(nil, 0, -1) = %#v, want an empty slice", got)
	}
}

func TestCreateResourceRejectsAnUnknownVisibility(t *testing.T) {
	h := Register(testDeps(t, openConfig("")))
	w := do(t, h, http.MethodPost, "/api/resources", `{"kind":"model","name":"m1","visibility":"secret"}`, nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (%s)", w.Code, w.Body.String())
	}
	if code := errCode(t, w); code != string(registry.CodeInvalidVisibility) {
		t.Fatalf("code = %q, want %q", code, registry.CodeInvalidVisibility)
	}
}

func TestResourceHealthRejectsAnUndecodableBody(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindModel, Name: "m1"}
	h := Register(testDeps(t, openConfig(""), entry))
	w := do(t, h, http.MethodPost, "/api/resources/"+entry.ID+"/health", `{"health":`, nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
}

func TestResumeTaskRejectsAnUndecodableBody(t *testing.T) {
	h := Register(testDeps(t, openConfig("")))
	w := do(t, h, http.MethodPost, "/api/tasks/task-1/resume", `{"message":`, nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
}

func TestResumeTaskContinuesAParkedRun(t *testing.T) {
	agent := &registry.Entry{Kind: registry.KindAgent, Name: "a1"}
	d := testDeps(t, openConfig(""), agent)
	params := a2a.MessageSendParams{Message: a2a.NewMessage(a2a.RoleUser, a2a.NewTextPart("approve the transfer"))}
	params.Metadata = map[string]any{"resourceId": agent.ID}
	parked, err := d.Hub.Send(context.Background(), params)
	if err != nil {
		t.Fatalf("park: %v", err)
	}
	if parked.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("state = %s, want input-required", parked.Status.State)
	}

	w := do(t, Register(d), http.MethodPost, "/api/tasks/"+parked.ID+"/resume",
		`{"message":{"role":"user","parts":[{"type":"text","text":"approved"}]}}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("resume: status = %d, body = %s", w.Code, w.Body.String())
	}
	var resumed a2a.Task
	decodeJSON(t, w, &resumed)
	if resumed.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("state = %s, want completed", resumed.Status.State)
	}
}

// TestResourceCatalogueReportsAStoreFailure covers the reads that find the row
// and the writes that then fail. A store that refuses Get cannot express that
// split, so the in-memory store fails only the named operation.
func TestResourceCatalogueReportsAStoreFailure(t *testing.T) {
	cases := []struct {
		name   string
		method string
		path   string
		body   string
		wire   func(*memRegistryStore)
	}{
		{"create", http.MethodPost, "/api/resources", `{"kind":"model","name":"m2"}`, func(s *memRegistryStore) { s.upsertErr = errStoreDown }},
		{"update", http.MethodPut, "/api/resources/res-1", `{"kind":"model","name":"renamed"}`, func(s *memRegistryStore) { s.upsertErr = errStoreDown }},
		{"delete", http.MethodDelete, "/api/resources/res-1", "", func(s *memRegistryStore) { s.deleteErr = errStoreDown }},
		{"health", http.MethodPost, "/api/resources/res-1/health", `{"health":"healthy"}`, func(s *memRegistryStore) { s.healthErr = errStoreDown }},
		{"probe", http.MethodPost, "/api/resources/res-1/probe", "", func(s *memRegistryStore) { s.healthErr = errStoreDown }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newMemRegistryStore()
			store.seed(&registry.Entry{
				ID: "res-1", Kind: registry.KindModel, Name: "m1",
				Visibility: registry.VisibilityPublic, Health: registry.HealthHealthy,
				Endpoint: "mock://m1",
			})
			tc.wire(store)
			d := testDeps(t, openConfig(""))
			d.Reg = registry.NewWithStores(store, nil)
			w := do(t, Register(d), tc.method, tc.path, tc.body, nil)
			if w.Code < http.StatusInternalServerError {
				t.Fatalf("%s: status = %d, want 5xx (%s)", tc.name, w.Code, w.Body.String())
			}
		})
	}
}

// TestProbeReportsACorruptCatalogueRow: a row whose kind no longer parses is a
// record an older build wrote; the probe has to report it, not panic.
func TestProbeReportsACorruptCatalogueRow(t *testing.T) {
	store := newMemRegistryStore()
	store.seed(&registry.Entry{
		ID: "res-bad", Kind: registry.Kind("teleport"), Name: "bad",
		Visibility: registry.VisibilityPublic,
	})
	d := testDeps(t, openConfig(""))
	d.Reg = registry.NewWithStores(store, nil)
	w := do(t, Register(d), http.MethodPost, "/api/resources/res-bad/probe", "", nil)
	if w.Code < http.StatusInternalServerError {
		t.Fatalf("probe of a corrupt row: status = %d, want 5xx (%s)", w.Code, w.Body.String())
	}
}

func TestClearTasksReportsAStoreFailure(t *testing.T) {
	repo := newFakeTaskRepo()
	repo.clearErr = errStoreDown
	d := depsWithRepo(t, openConfig(""), repo, nil)
	w := do(t, Register(d), http.MethodDelete, "/api/tasks", "", nil)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (%s)", w.Code, w.Body.String())
	}
}
