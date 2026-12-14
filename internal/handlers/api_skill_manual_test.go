package handlers

// The manual endpoint is the one place an agent runtime can obtain the text of
// a skill: the record carries metadata, the body lives at the endpoint. These
// cases pin the wire shape, the digest a puller compares, and the fact that the
// endpoint is no more readable than the record itself.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agenthub/internal/adapter"
	"agenthub/internal/authz"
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

// An empty SKILL.md is still a manual: the caller learns the record has one and
// gets the digest of nothing, instead of having to guess why the body is blank.
func TestResourceManualServesAnEmptyManual(t *testing.T) {
	entry := skillWithManual(t, "blank", "")
	h := Register(testDeps(t, openConfig(""), entry))

	w := do(t, h, http.MethodGet, "/api/resources/"+entry.ID+"/manual", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", w.Code, w.Body.String())
	}
	var body resourceManualResponse
	decodeJSON(t, w, &body)
	if body.Content != "" || body.Bytes != 0 || body.Title != "" {
		t.Fatalf("body = %+v", body)
	}
	empty := sha256.Sum256(nil)
	if body.SHA256 != hex.EncodeToString(empty[:]) {
		t.Fatalf("sha256 = %q, want the empty digest", body.SHA256)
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

// An id nobody registered answers like the detail route: the manual never
// confirms which ids exist.
func TestResourceManualAnswers404ForAnUnknownRecord(t *testing.T) {
	h := Register(testDeps(t, openConfig("")))

	w := do(t, h, http.MethodGet, "/api/resources/e2e-does-not-exist/manual", "", nil)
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

// An endpoint nobody answers is "unreachable", not "missing": a gateway failure
// lets an operator tell a dead address from a skill that has no manual at all.
func TestResourceManualReportsAnUnreachableEndpoint(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindSkill, Name: "remote", Endpoint: "http://bad host/SKILL.md"}
	h := Register(testDeps(t, openConfig(""), entry))

	w := do(t, h, http.MethodGet, "/api/resources/"+entry.ID+"/manual", "", nil)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("status = %d (%s)", w.Code, w.Body.String())
	}
	var body httputil.ErrorBody
	decodeJSON(t, w, &body)
	if body.Code != string(adapter.CodeResourceUnreachable) {
		t.Fatalf("code = %q, want %q", body.Code, adapter.CodeResourceUnreachable)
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

// The same record opens for the principal it was granted to, and only for that
// principal: a grant widens the manual exactly as far as the record itself.
func TestResourceManualOpensToTheGranteeOfARestrictedRecord(t *testing.T) {
	dir := t.TempDir()
	content := "# Ledger\n\n1. reconcile the day\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatalf("write manual: %v", err)
	}
	private := &registry.Entry{
		Kind: registry.KindSkill, Name: "ledger", Visibility: registry.VisibilityRestricted,
		Endpoint: "file://" + dir,
	}
	az := newMemAuthz()
	d, _ := accessDeps(t, az, private)
	az.grant("u-1", private.ID, authz.LevelRead)

	call := func(user string) *httptest.ResponseRecorder {
		r := withPrincipal(httptest.NewRequest(http.MethodGet, "/api/resources/"+private.ID+"/manual", nil), reader(user))
		r.SetPathValue("id", private.ID)
		w := httptest.NewRecorder()
		d.handleResourceManual(w, r)
		return w
	}

	w := call("u-1")
	if w.Code != http.StatusOK {
		t.Fatalf("grantee status = %d (%s)", w.Code, w.Body.String())
	}
	var body resourceManualResponse
	decodeJSON(t, w, &body)
	if body.ResourceID != private.ID || body.Content != content || body.Bytes != len(content) {
		t.Fatalf("body = %+v", body)
	}

	if other := call("u-2"); other.Code != http.StatusNotFound {
		t.Fatalf("stranger status = %d (%s)", other.Code, other.Body.String())
	}
}

// TestResourceManualEndpointCoversTheDefensiveArms pins the three branches a
// healthy host never walks: a connector that cannot be built, one that is not a
// SkillManualReader, and a reader failure outside the mapped vocabulary. The
// manual route shares resourceConnector with the tool listing so these arms
// cannot silently rot again (evaluation v13-N1).
func TestResourceManualEndpointCoversTheDefensiveArms(t *testing.T) {
	entry := &registry.Entry{Kind: registry.KindSkill, Name: "manual-edges"}
	d := testDeps(t, openConfig(""), entry)

	old := resourceConnector
	t.Cleanup(func() { resourceConnector = old })

	t.Run("connector cannot be built", func(t *testing.T) {
		resourceConnector = func(*registry.Entry, adapter.Options) (adapter.Connector, error) {
			return nil, &httputil.Error{Code: adapter.CodeUnknownKind}
		}
		w := do(t, Register(d), http.MethodGet, "/api/resources/"+entry.ID+"/manual", "", nil)
		if !strings.Contains(w.Body.String(), string(adapter.CodeUnknownKind)) {
			t.Fatalf("the build failure must be reported, got %d (%s)", w.Code, w.Body.String())
		}
	})

	t.Run("connector does not read manuals", func(t *testing.T) {
		resourceConnector = func(*registry.Entry, adapter.Options) (adapter.Connector, error) {
			return notAManualReader{}, nil
		}
		w := do(t, Register(d), http.MethodGet, "/api/resources/"+entry.ID+"/manual", "", nil)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), string(registry.CodeInvalidKind)) {
			t.Fatalf("status = %d (%s), want invalid_kind", w.Code, w.Body.String())
		}
	})

	t.Run("reader failure outside the mapped codes", func(t *testing.T) {
		resourceConnector = func(*registry.Entry, adapter.Options) (adapter.Connector, error) {
			return failingManualReader{}, nil
		}
		w := do(t, Register(d), http.MethodGet, "/api/resources/"+entry.ID+"/manual", "", nil)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), string(httputil.CodeInternal)) {
			t.Fatalf("status = %d (%s), want internal_error", w.Code, w.Body.String())
		}
	})
}

// notAManualReader satisfies Connector but deliberately not SkillManualReader.
type notAManualReader struct{}

func (notAManualReader) Kind() registry.Kind { return registry.KindSkill }

func (notAManualReader) Invoke(context.Context, adapter.InvokeRequest) (adapter.InvokeResult, error) {
	return adapter.InvokeResult{}, nil
}

func (notAManualReader) Health(context.Context, *registry.Entry) (registry.Health, error) {
	return registry.HealthUnknown, nil
}

// failingManualReader reaches the default branch of writeSkillManualErr with a
// fault that is none of missing / oversized / unreachable.
type failingManualReader struct{ notAManualReader }

func (failingManualReader) ReadSkillManual(context.Context, *registry.Entry) (*adapter.SkillManual, error) {
	return nil, errors.New("unmapped reader fault")
}
