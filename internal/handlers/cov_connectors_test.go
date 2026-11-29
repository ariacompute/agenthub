package handlers

// The connector surface's remaining branches: an empty catalogue, a policy write
// the registry refuses, an action with no name, a park/send that fails, and the
// approval queue's unmarked rows.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"agenthub/internal/a2a"
	"agenthub/internal/registry"
)

func TestListConnectorsOnAnEmptyCatalogueReturnsAnArray(t *testing.T) {
	d := testDeps(t, openConfig(""))
	h := Register(d)
	w := do(t, h, http.MethodGet, "/api/connectors", "", nil)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
}

func TestConnectorPolicyRejectsAnUndecodableBody(t *testing.T) {
	mcp := &registry.Entry{Kind: registry.KindMCP, Name: "mcp1", Endpoint: "stdio://mcp1"}
	d := testDeps(t, openConfig(""), mcp)
	h := Register(d)
	w := do(t, h, http.MethodPut, "/api/connectors/"+mcp.ID+"/policy", `{"policy":`, nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d (%s), want 400", w.Code, w.Body.String())
	}
}

func TestConnectorPolicyReportsARegistryWriteFailure(t *testing.T) {
	store := newMemRegistryStore()
	store.seed(&registry.Entry{ID: "mcp-1", Kind: registry.KindMCP, Name: "mcp1", Visibility: registry.VisibilityPublic})
	store.upsertErr = errStoreDown
	d := testDeps(t, openConfig(""))
	d.Reg = registry.NewWithStores(store, nil)
	h := Register(d)
	w := do(t, h, http.MethodPut, "/api/connectors/mcp-1/policy", `{"policy":"allowed"}`, nil)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d (%s), want 500", w.Code, w.Body.String())
	}
}

func TestConnectorActionRequiresAName(t *testing.T) {
	mcp := &registry.Entry{Kind: registry.KindMCP, Name: "mcp1", Endpoint: "stdio://mcp1"}
	d := testDeps(t, openConfig(""), mcp)
	h := Register(d)
	w := do(t, h, http.MethodPost, "/api/connectors/"+mcp.ID+"/actions", `{"action":""}`, nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d (%s), want 400", w.Code, w.Body.String())
	}
}

func TestConnectorActionReportsAParkFailure(t *testing.T) {
	mcp := &registry.Entry{
		Kind: registry.KindMCP, Name: "mcp1", Endpoint: "stdio://mcp1", Visibility: registry.VisibilityPublic,
		KindConfig: &registry.KindConfig{ConnectorPolicy: registry.ConnectorPolicyAskFirst},
	}
	d := testDeps(t, openConfig(""), mcp)
	if err := d.Hub.Drain(context.Background()); err != nil {
		t.Fatalf("drain: %v", err)
	}
	t.Cleanup(d.Hub.Allow)
	h := Register(d)
	w := do(t, h, http.MethodPost, "/api/connectors/"+mcp.ID+"/actions", `{"action":"invoke"}`, nil)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d (%s), want 500", w.Code, w.Body.String())
	}
}

func TestConnectorActionCarriesArgsAndReportsASendFailure(t *testing.T) {
	mcp := &registry.Entry{
		Kind: registry.KindMCP, Name: "mcp1", Endpoint: "stdio://mcp1", Visibility: registry.VisibilityPublic,
		KindConfig: &registry.KindConfig{ConnectorPolicy: registry.ConnectorPolicyAllowed},
	}
	d := testDeps(t, openConfig(""), mcp)
	if err := d.Hub.Drain(context.Background()); err != nil {
		t.Fatalf("drain: %v", err)
	}
	t.Cleanup(d.Hub.Allow)
	h := Register(d)
	w := do(t, h, http.MethodPost, "/api/connectors/"+mcp.ID+"/actions", `{"action":"invoke","args":{"q":"x"}}`, nil)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d (%s), want 500", w.Code, w.Body.String())
	}
}

func TestApprovalViewCarriesTheRequester(t *testing.T) {
	mcp := &registry.Entry{Kind: registry.KindMCP, Name: "mcp1"}
	d := testDeps(t, openConfig(""), mcp)
	task := &a2a.Task{ID: "task-1"}
	view := d.approvalView(task, map[string]any{
		"resourceId": mcp.ID, "connectorAction": "invoke",
		"requestedBy": "u-1", "args": map[string]any{"q": "x"},
	})
	if view.RequestedBy != "u-1" || view.ConnectorName != "mcp1" || view.Action != "invoke" {
		t.Fatalf("view = %+v", view)
	}
}

// TestConnectorApprovalQueueSkipsNilAndUnmarkedRows keeps the queue honest when
// the task store contains something that is not an approval request.
func TestConnectorApprovalQueueSkipsNilAndUnmarkedRows(t *testing.T) {
	repo := newFakeTaskRepo()
	mcp := &registry.Entry{Kind: registry.KindMCP, Name: "mcp1", Visibility: registry.VisibilityPublic}
	d := depsWithRepo(t, openConfig(""), repo, nil)
	stored, err := d.Reg.Register(mcp)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	marked := &a2a.Task{
		ID: "task-marked",
		History: []a2a.Message{{Metadata: map[string]any{
			connectorApprovalMarker: true,
			"resourceId":            stored.ID,
			"connectorAction":       "invoke",
			"requestedBy":           "u-1",
		}}},
	}
	repo.listState = []*a2a.Task{nil, {ID: "task-plain"}, marked}

	rec := httptest.NewRecorder()
	d.handleListConnectorApprovals(rec, httptest.NewRequest(http.MethodGet, "/api/connectors/approvals", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
	}
	var views []connectorApprovalView
	decodeJSON(t, rec, &views)
	if len(views) != 1 || views[0].TaskID != "task-marked" || views[0].RequestedBy != "u-1" {
		t.Fatalf("views = %+v", views)
	}
}

func TestConnectorRejectReportsACancelFailure(t *testing.T) {
	mcp := &registry.Entry{Kind: registry.KindMCP, Name: "mcp1", Endpoint: "stdio://mcp1", Visibility: registry.VisibilityPublic}
	repo := newFakeTaskRepo()
	d := depsWithRepo(t, openConfig(""), repo, nil)
	stored, err := d.Reg.Register(mcp)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	task, err := d.Hub.ParkConnector(context.Background(), stored.ID, "invoke", nil)
	if err != nil {
		t.Fatalf("park: %v", err)
	}
	repo.setStateErr = errStoreDown

	req := httptest.NewRequest(http.MethodPost, "/api/connectors/approvals/"+task.ID+"/reject", nil)
	req.SetPathValue("id", task.ID)
	rec := httptest.NewRecorder()
	d.handleRejectConnectorAction(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d (%s), want 500", rec.Code, rec.Body.String())
	}
}

func TestConnectorApproveReportsAResumeFailure(t *testing.T) {
	mcp := &registry.Entry{Kind: registry.KindMCP, Name: "mcp1", Endpoint: "stdio://mcp1", Visibility: registry.VisibilityPublic}
	repo := newFakeTaskRepo()
	d := depsWithRepo(t, openConfig(""), repo, nil)
	stored, err := d.Reg.Register(mcp)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	task, err := d.Hub.ParkConnector(context.Background(), stored.ID, "invoke", nil)
	if err != nil {
		t.Fatalf("park: %v", err)
	}
	if err := d.Hub.Drain(context.Background()); err != nil {
		t.Fatalf("drain: %v", err)
	}
	t.Cleanup(d.Hub.Allow)

	req := httptest.NewRequest(http.MethodPost, "/api/connectors/approvals/"+task.ID+"/approve", nil)
	req.SetPathValue("id", task.ID)
	rec := httptest.NewRecorder()
	d.handleApproveConnectorAction(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d (%s), want 500", rec.Code, rec.Body.String())
	}
}
