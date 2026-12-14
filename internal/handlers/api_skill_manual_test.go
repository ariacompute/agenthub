package handlers

// The manual endpoint is the one place an agent runtime can obtain the text of
// a skill: the record carries metadata, the body lives at the endpoint. These
// cases pin the wire shape, the digest a puller compares, and the fact that the
// endpoint is no more readable than the record itself.

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agenthub/internal/httputil"
	"agenthub/internal/registry"
)

// skillWithManual seeds a skill whose endpoint is a local directory holding a
// SKILL.md — the shape a synced registry source produces.
func skillWithManual(t *testing.T, name, manual string) *registry.Entry {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(manual), 0o644); err != nil {
		t.Fatalf("write manual: %v", err)
	}
	return &registry.Entry{Kind: registry.KindSkill, Name: name, Version: "1.0.0", Endpoint: "file://" + dir}
}

func TestResourceManualServesTheSkillManual(t *testing.T) {
	manual := "# 故障定界（fault-scoping）\n\n1. 读取已入库告警\n2. 输出四要素结论\n"
	entry := skillWithManual(t, "fault-scoping", manual)
	h := Register(testDeps(t, openConfig(""), entry))

	w := do(t, h, http.MethodGet, "/api/resources/"+entry.ID+"/manual", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", w.Code, w.Body.String())
	}
	var body resourceManualResponse
	decodeJSON(t, w, &body)
	if body.ResourceID != entry.ID || body.Name != "fault-scoping" || body.Version != "1.0.0" {
		t.Fatalf("body = %+v", body)
	}
	if body.Title != "故障定界（fault-scoping）" || body.Content != manual || body.Bytes != len(manual) {
		t.Fatalf("body = %+v", body)
	}
	sum := sha256.Sum256([]byte(manual))
	if body.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("sha256 = %q, want %q", body.SHA256, hex.EncodeToString(sum[:]))
	}
	// The endpoint names a path inside this container; a puller has no business
	// learning it from the response.
	if strings.Contains(w.Body.String(), "file://") {
		t.Fatalf("response leaks the server-side endpoint: %s", w.Body.String())
	}
}

func TestResourceManualAnswers404WhenNothingIsBehindTheRecord(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindSkill, Name: "bare"}
	h := Register(testDeps(t, openConfig(""), entry))

	w := do(t, h, http.MethodGet, "/api/resources/"+entry.ID+"/manual", "", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d (%s)", w.Code, w.Body.String())
	}
	var body httputil.ErrorBody
	decodeJSON(t, w, &body)
	if body.Code != string(httputil.CodeNotFound) {
		t.Fatalf("code = %q, want not_found", body.Code)
	}
}

func TestResourceManualRefusesANonSkillRecord(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindModel, Name: "gpt"}
	h := Register(testDeps(t, openConfig(""), entry))

	w := do(t, h, http.MethodGet, "/api/resources/"+entry.ID+"/manual", "", nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d (%s)", w.Code, w.Body.String())
	}
	var body httputil.ErrorBody
	decodeJSON(t, w, &body)
	if body.Code != string(registry.CodeInvalidKind) {
		t.Fatalf("code = %q, want %q", body.Code, registry.CodeInvalidKind)
	}
}

func TestResourceManualReportsAnOversizedManual(t *testing.T) {
	entry := skillWithManual(t, "huge", strings.Repeat("x", (256<<10)+1))
	h := Register(testDeps(t, openConfig(""), entry))

	w := do(t, h, http.MethodGet, "/api/resources/"+entry.ID+"/manual", "", nil)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d (%s)", w.Code, w.Body.String())
	}
	var body httputil.ErrorBody
	decodeJSON(t, w, &body)
	if body.Code != string(httputil.CodePayloadTooLarge) {
		t.Fatalf("code = %q, want payload_too_large", body.Code)
	}
}

// A manual is exactly as visible as its record: a restricted skill with no
// grant answers 404, so its body (and the fact that it has one) is not leaked.
func TestResourceManualHidesARecordTheCallerCannotRead(t *testing.T) {
	private := &registry.Entry{
		Kind: registry.KindSkill, Name: "ledger", Visibility: registry.VisibilityRestricted,
		Endpoint: "file://" + t.TempDir(),
	}
	d, _ := accessDeps(t, newMemAuthz(), private)

	r := withPrincipal(httptest.NewRequest(http.MethodGet, "/api/resources/"+private.ID+"/manual", nil), reader("u-1"))
	r.SetPathValue("id", private.ID)
	w := httptest.NewRecorder()
	d.handleResourceManual(w, r)

	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d (%s)", w.Code, w.Body.String())
	}
	var body httputil.ErrorBody
	decodeJSON(t, w, &body)
	if body.Code != string(httputil.CodeNotFound) {
		t.Fatalf("code = %q, want not_found", body.Code)
	}
}
