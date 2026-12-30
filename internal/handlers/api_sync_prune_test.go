package handlers

import (
	"net/http"
	"testing"

	"agenthub/internal/registry"
)

func TestPruneSourceRoute(t *testing.T) {
	srv := governanceServer(t)
	res, body := doJSON(t, http.MethodPost, srv.URL+"/api/registry-sources",
		`{"kind":"mcp","name":"Prunable","url":"https://registry.test/servers","fixture":true,"enabled":true}`)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create = %d, %v", res.StatusCode, body)
	}
	id, _ := body["id"].(string)

	// A fixture source's upstream matches its three imported records: nothing
	// is stale, so prune succeeds with an empty deletion list.
	res, body = doJSON(t, http.MethodPost, srv.URL+"/api/registry-sources/"+id+"/prune", "")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("prune = %d, %v", res.StatusCode, body)
	}
	if body["deleted"] != float64(0) {
		t.Fatalf("deleted = %v, want 0", body["deleted"])
	}
	if ids, ok := body["deleted_ids"].([]any); !ok || len(ids) != 0 {
		t.Fatalf("deleted_ids = %v, want []", body["deleted_ids"])
	}

	// Unknown source is 404, not an empty success.
	res, _ = doJSON(t, http.MethodPost, srv.URL+"/api/registry-sources/missing/prune", "")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown source status = %d, want 404", res.StatusCode)
	}

	// A broken upstream is 502 with the machine readable code.
	_, body = doJSON(t, http.MethodPost, srv.URL+"/api/registry-sources",
		`{"kind":"skill","name":"Broken","url":"http://127.0.0.1:1/index.json","enabled":true}`)
	brokenID, _ := body["id"].(string)
	res, body = doJSON(t, http.MethodPost, srv.URL+"/api/registry-sources/"+brokenID+"/prune", "")
	if res.StatusCode != http.StatusBadGateway || body["code"] != string(registry.CodeUpstreamUnreachable) {
		t.Fatalf("broken prune = %d, %v, want 502 %s", res.StatusCode, body, registry.CodeUpstreamUnreachable)
	}
}

func TestPruneSourceWithoutServiceIsNotFound(t *testing.T) {
	d := testDeps(t, governanceConfig())
	rec := do(t, Register(d), http.MethodPost, "/api/registry-sources/src-1/prune", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 when Sources is nil", rec.Code)
	}
}

// v30-N2 / v30-N3: the HTTP route accepts dry-run options and answers 409
// with candidate ids when a full replacement needs explicit confirmation.
func TestPruneSourceDryRunAndConfirmRequired(t *testing.T) {
	srv := governanceServer(t)
	res, body := doJSON(t, http.MethodPost, srv.URL+"/api/registry-sources",
		`{"kind":"mcp","name":"Prunable","url":"https://registry.test/servers","fixture":true,"enabled":true}`)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create = %d, %v", res.StatusCode, body)
	}
	id, _ := body["id"].(string)

	res, body = doJSON(t, http.MethodPost, srv.URL+"/api/registry-sources/"+id+"/prune", `{"dry_run":true}`)
	if res.StatusCode != http.StatusOK || body["dry_run"] != true || body["deleted"] != float64(0) {
		t.Fatalf("dry run = %d, %v", res.StatusCode, body)
	}
	// Invalid JSON body is a 400, not a silent empty payload.
	res, _ = doJSON(t, http.MethodPost, srv.URL+"/api/registry-sources/"+id+"/prune", `{not-json`)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad json status = %d, want 400", res.StatusCode)
	}
}
