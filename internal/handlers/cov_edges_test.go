package handlers

// Remaining single-arm edges of the smaller handlers: a hub that is drained,
// stores that refuse one named call, and request shapes that are rejected before
// any work starts. Each case drives the real handler through its normal path.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agenthub/internal/a2a"
	"agenthub/internal/audit"
	"agenthub/internal/auth"
	"agenthub/internal/authz"
	"agenthub/internal/computers"
	"agenthub/internal/registry"
	"agenthub/internal/sandbox"
	"agenthub/internal/schedules"
)

// TestMessageSendReportsADrainedHub: Send is refused while the process restores
// a checkpoint, and the A2A answer has to be an error frame, not a silent 200.
func TestMessageSendReportsADrainedHub(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindAgent, Name: "drained", Visibility: registry.VisibilityPublic}
	d := testDeps(t, openConfig(""), entry)
	if err := d.Hub.Drain(context.Background()); err != nil {
		t.Fatalf("drain: %v", err)
	}
	t.Cleanup(d.Hub.Allow)

	body := `{"jsonrpc":"2.0","id":1,"method":"message/send","params":{"message":{"role":"user","parts":[{"type":"text","text":"hi"}]},"metadata":{"resourceId":"` + entry.ID + `"}}}`
	req := httptest.NewRequest(http.MethodPost, "/a2a", strings.NewReader(body))
	req = withPrincipal(req, authz.DevPrincipal())
	rec := httptest.NewRecorder()
	d.handleJSONRPC(rec, req)
	var resp a2a.Response
	decodeJSON(t, rec, &resp)
	if resp.Error == nil {
		t.Fatalf("a drained hub must answer an error, got %+v", resp)
	}
}

// TestPushDistributionReportsADrainedHub covers the push half when the delivery
// itself fails: the operator must not be told the package was sent.
func TestPushDistributionReportsADrainedHub(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindAgent, Name: "drained", Visibility: registry.VisibilityPublic}
	d := testDeps(t, openConfig(""), entry)
	if err := d.Hub.Drain(context.Background()); err != nil {
		t.Fatalf("drain: %v", err)
	}
	t.Cleanup(d.Hub.Allow)

	req := httptest.NewRequest(http.MethodPost, "/api/resources/"+entry.ID+"/distribution", nil)
	req.SetPathValue("id", entry.ID)
	rec := httptest.NewRecorder()
	d.handlePushResourceDistribution(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d (%s), want 500", rec.Code, rec.Body.String())
	}
}

// TestWorkspaceSortsAgentsAndCapsActivity: two agents exercise the ordering, and
// nine tasks prove the strip is capped at the eight most recent.
func TestWorkspaceSortsAgentsAndCapsActivity(t *testing.T) {
	d := testDeps(t, openConfig(""))
	for _, name := range []string{"zeta", "alpha"} {
		if _, err := d.Reg.Register(&registry.Entry{Kind: registry.KindAgent, Name: name, Visibility: registry.VisibilityPublic}); err != nil {
			t.Fatalf("register %s: %v", name, err)
		}
	}
	for i := 0; i < 9; i++ {
		d.Hub.Store().Create(context.Background(), "res-1", a2a.NewMessage(a2a.RoleUser, a2a.NewTextPart("turn")))
	}
	rec := httptest.NewRecorder()
	d.handleWorkspace(rec, httptest.NewRequest(http.MethodGet, "/api/workspace", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
	}
	var body struct {
		Agents   []registry.Entry `json:"agents"`
		Activity []map[string]any `json:"activity"`
	}
	decodeJSON(t, rec, &body)
	if len(body.Agents) != 2 || body.Agents[0].ID >= body.Agents[1].ID {
		t.Fatalf("agents = %+v, want ascending ids", body.Agents)
	}
	if len(body.Activity) != 8 {
		t.Fatalf("activity = %d rows, want the eight most recent", len(body.Activity))
	}
}

func TestCallerIDWithoutAPrincipalIsEmpty(t *testing.T) {
	if got := callerID(httptest.NewRequest(http.MethodGet, "/", nil)); got != "" {
		t.Fatalf("callerID = %q, want empty", got)
	}
}

// recordingSink is the audit sink the wrap test attaches; it only has to exist.
type recordingSink struct{ events int }

func (s *recordingSink) Record(audit.Event) { s.events++ }

func TestWrapWithAuditAttachesTheTap(t *testing.T) {
	sink := &recordingSink{}
	h := WrapWithAudit(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), openConfig(""), sink)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/workspace", nil))
	if rec.Code != http.StatusNoContent || sink.events == 0 {
		t.Fatalf("status = %d, audit events = %d", rec.Code, sink.events)
	}
}

// TestUploadWithoutAnOwnerIsForbidden: the files service keys every row on the
// caller, so an ownerless upload is refused before the multipart body is read.
func TestUploadWithoutAnOwnerIsForbidden(t *testing.T) {
	d, _ := filesDeps(t, 1<<20)
	rec := httptest.NewRecorder()
	d.handleUploadFile(rec, httptest.NewRequest(http.MethodPost, "/api/files", strings.NewReader("x")))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d (%s), want 403", rec.Code, rec.Body.String())
	}
}

func TestScheduleCreateRejectsAnUndecodableBody(t *testing.T) {
	d := testDeps(t, openConfig(""))
	d.Schedules = &memSchedules{}
	w := do(t, Register(d), http.MethodPost, "/api/schedules", `{"goal":`, nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d (%s), want 400", w.Code, w.Body.String())
	}
}

// TestScheduleUpdateAppliesGoalAndTrigger covers the two fields the earlier
// cases left out: a non-empty goal and a recognised trigger.
func TestScheduleUpdateAppliesGoalAndTrigger(t *testing.T) {
	d := testDeps(t, openConfig(""))
	d.Schedules = &memSchedules{}
	h := Register(d)

	w := do(t, h, http.MethodPost, "/api/schedules", `{"goal":"first"}`, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d (%s)", w.Code, w.Body.String())
	}
	var created schedules.Schedule
	decodeJSON(t, w, &created)

	w = do(t, h, http.MethodPut, "/api/schedules/"+created.ID,
		`{"goal":"second","trigger":"cron","cronExpr":"0 1 * * *","enabled":true}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("update: %d (%s)", w.Code, w.Body.String())
	}
	var updated schedules.Schedule
	decodeJSON(t, w, &updated)
	if updated.Goal != "second" || updated.Trigger != string(schedules.TriggerCron) || !updated.Enabled {
		t.Fatalf("updated = %+v", updated)
	}

	if w := do(t, h, http.MethodPut, "/api/schedules/"+created.ID, `{"goal":`, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("malformed update: %d", w.Code)
	}
}

// failingUpdateSchedules refuses the write that follows a successful read.
type failingUpdateSchedules struct{ *memSchedules }

func (failingUpdateSchedules) Update(context.Context, *schedules.Schedule, string) (*schedules.Schedule, error) {
	return nil, errStoreDown
}

func TestScheduleUpdateReportsAStoreFailure(t *testing.T) {
	d := testDeps(t, openConfig(""))
	d.Schedules = failingUpdateSchedules{memSchedules: &memSchedules{}}
	h := Register(d)
	if w := do(t, h, http.MethodPost, "/api/schedules", `{"goal":"first"}`, nil); w.Code != http.StatusCreated {
		t.Fatalf("create: %d", w.Code)
	}
	if w := do(t, h, http.MethodPut, "/api/schedules/sched-1", `{"goal":"second"}`, nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("update: %d (%s), want 500", w.Code, w.Body.String())
	}
}

// TestComputerCreateTimesOutWhileAcquiring: the lease context inherits the
// request's expired deadline, and a failing rollback must not hide the timeout.
func TestComputerCreateTimesOutWhileAcquiring(t *testing.T) {
	d := computerPathsDeps(t, &deleteFailingComputers{memComputers: &memComputers{}})
	d.Sandboxes = sandboxServiceWithStore(t, deadlineSandboxStore{Store: sandbox.NewMemoryStore()}, sandbox.NewJobQueue())
	rec := sandboxRecorder()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/api/computers", strings.NewReader(`{"agentId":"a1"}`)).WithContext(ctx)
	req = withPrincipal(req, &authz.Principal{UserID: "dev"})
	d.handleCreateComputer(rec, req)
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("status = %d (%s), want 504", rec.Code, rec.Body.String())
	}
}

// updateFailingComputers refuses the second write of the create flow.
type updateFailingComputers struct{ *memComputers }

func (updateFailingComputers) Update(context.Context, *computers.Computer, string) (*computers.Computer, error) {
	return nil, errStoreDown
}

func TestComputerCreateReportsAFailedCardWrite(t *testing.T) {
	d := computerPathsDeps(t, &updateFailingComputers{memComputers: &memComputers{}})
	rec := sandboxRecorder()
	d.handleCreateComputer(rec, sandboxRequest(http.MethodPost, "/api/computers", `{"agentId":"a1"}`, &authz.Principal{UserID: "dev"}, ""))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d (%s), want 500", rec.Code, rec.Body.String())
	}
}

func TestNamespaceUpdateRejectsUnknownAndStoreFailure(t *testing.T) {
	d := testDeps(t, openConfig(""))

	req := httptest.NewRequest(http.MethodPut, "/api/registries/missing", strings.NewReader(`{"name":"x"}`))
	req.SetPathValue("id", "missing")
	rec := httptest.NewRecorder()
	d.handleUpdateNamespace(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown: status = %d (%s)", rec.Code, rec.Body.String())
	}

	if _, err := d.Reg.UpsertNamespace(&registry.Namespace{ID: "curated", Name: "Curated"}); err != nil {
		t.Fatalf("seed namespace: %v", err)
	}
	d.Reg.WithNamespaceStore(failingNamespaceStore{err: errStoreDown})
	req = httptest.NewRequest(http.MethodPut, "/api/registries/curated", strings.NewReader(`{"name":"Renamed"}`))
	req.SetPathValue("id", "curated")
	rec = httptest.NewRecorder()
	d.handleUpdateNamespace(rec, req)
	if rec.Code != http.StatusInternalServerError || decodeErrorCode(t, rec) != "internal_error" {
		t.Fatalf("store failure: status = %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestSourceWritesAndUnknownSyncReportTheirFailure(t *testing.T) {
	d := testDeps(t, openConfig(""))
	store := newFakeSourceStore()
	d.Sources = registry.NewSourceService(d.Reg, store)
	h := Register(d)

	store.upsertErr = errStoreDown
	if w := do(t, h, http.MethodPost, "/api/registry-sources",
		`{"kind":"mcp","name":"MCP","url":"https://registry.test/servers","enabled":true}`, nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("create source: %d (%s)", w.Code, w.Body.String())
	}
	if w := do(t, h, http.MethodPut, "/api/registry-sources/src-1",
		`{"kind":"mcp","name":"MCP","url":"https://registry.test/servers","enabled":true}`, nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("update source: %d (%s)", w.Code, w.Body.String())
	}
	store.upsertErr = nil

	// The in-memory source map (no SourceStore) answers "missing" properly; with
	// a store attached GetSource currently reports (nil, true) and Sync would
	// dereference it. That is a registry bug, reported separately.
	d.Sources = registry.NewSourceService(d.Reg, nil)
	h = Register(d)
	if w := do(t, h, http.MethodPost, "/api/registry-sources/missing/sync", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("sync unknown: %d (%s), want 404", w.Code, w.Body.String())
	}
}

func TestAPIKeyMintReportsATokenFailure(t *testing.T) {
	k := newAPIKeyPaths(t)
	old := newAPIKeyToken
	newAPIKeyToken = func() (string, string, string, error) { return "", "", "", errStoreDown }
	t.Cleanup(func() { newAPIKeyToken = old })

	w := do(t, k.h, http.MethodPost, "/api/api-keys", `{"name":"ci","scopes":["resources:read"]}`, authHeader(k.owner))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d (%s), want 500", w.Code, w.Body.String())
	}
}

func TestAPIKeyReadReportsAStoreFailure(t *testing.T) {
	k := newAPIKeyPaths(t)
	k.keys.getErr = errStoreDown
	w := do(t, k.h, http.MethodGet, "/api/api-keys/key-1", "", authHeader(k.owner))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d (%s), want 500", w.Code, w.Body.String())
	}
}

func TestUserUpdateRejectsAnUndecodableBody(t *testing.T) {
	d, _, _ := adminUserDeps(t)
	h := Register(d)
	owner := backupOwner(t, h)

	var created struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	decodeJSON(t, do(t, h, http.MethodPost, "/api/users",
		`{"email":"bob@example.com","password":"correct horse","name":"Bob"}`, authHeader(owner)), &created)

	w := do(t, h, http.MethodPut, "/api/users/"+created.User.ID, `{"email":`, authHeader(owner))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d (%s), want 400", w.Code, w.Body.String())
	}
}

func TestUserUpdateReportsAPasswordHashFailure(t *testing.T) {
	d, _, _ := adminUserDeps(t)
	h := Register(d)
	owner := backupOwner(t, h)
	var created struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	decodeJSON(t, do(t, h, http.MethodPost, "/api/users",
		`{"email":"bob@example.com","password":"correct horse","name":"Bob"}`, authHeader(owner)), &created)

	old := hashPassword
	hashPassword = func(string) (string, error) { return "", errStoreDown }
	t.Cleanup(func() { hashPassword = old })

	w := do(t, h, http.MethodPut, "/api/users/"+created.User.ID, `{"password":"another good one"}`, authHeader(owner))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d (%s), want 500", w.Code, w.Body.String())
	}
}

func TestUserDeleteOfAMissingRowIsNotFound(t *testing.T) {
	d, _, _ := adminUserDeps(t)
	h := Register(d)
	owner := backupOwner(t, h)
	w := do(t, h, http.MethodDelete, "/api/users/never-existed", "", authHeader(owner))
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d (%s), want 404", w.Code, w.Body.String())
	}
}

func TestAuthConfigListsConfiguredProviders(t *testing.T) {
	d, _ := authTestDepsWith(t, "", func(o *auth.Options) {
		o.OAuth = auth.OAuthConfig{
			Enabled: true,
			Google:  auth.ProviderConfig{ClientID: "id", ClientSecret: "secret"},
		}
	})
	rec := httptest.NewRecorder()
	d.handleAuthConfig(rec, httptest.NewRequest(http.MethodGet, "/api/auth/config", nil))
	var body struct {
		Providers []map[string]string `json:"providers"`
	}
	decodeJSON(t, rec, &body)
	if len(body.Providers) != 1 || body.Providers[0]["name"] != "google" {
		t.Fatalf("providers = %+v", body.Providers)
	}
}

func TestGrantDefaultRoleReportsAStoreFailure(t *testing.T) {
	d, _ := authTestDeps(t, "")
	d.Authz = authz.New(failingMembership{rolesErr: errStoreDown})
	if d.grantDefaultRole(context.Background(), &auth.User{ID: "u-1"}) {
		t.Fatal("a refused role write must not be reported as granted")
	}
}

func TestOAuthCallbackReportsAProviderFailure(t *testing.T) {
	d, _ := authTestDeps(t, "")
	req := httptest.NewRequest(http.MethodGet, "/api/auth/oauth/google/callback?state=st&code=c", nil)
	req.SetPathValue("provider", "google")
	req.AddCookie(&http.Cookie{Name: oauthStateCookie, Value: "st"})
	req.AddCookie(&http.Cookie{Name: oauthVerifierCookie, Value: "vf"})
	rec := httptest.NewRecorder()
	d.handleOAuthCallback(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "oauth_not_configured") {
		t.Fatalf("location = %q, want the provider's machine code", loc)
	}
}

func TestCurrentSessionIDWithoutASessionIsEmpty(t *testing.T) {
	d, _ := authTestDeps(t, "")
	if got := d.currentSessionID(httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)); got != "" {
		t.Fatalf("session id = %q, want empty", got)
	}
}
