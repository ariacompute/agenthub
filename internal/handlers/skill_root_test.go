package handlers

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agenthub/internal/authz"
	"agenthub/internal/registry"
)

// v13-N2: a configured skills root bounds file:// skill endpoints and lets an
// ordinary user submit a skill manual from that root for curation, without
// granting them resources:write over the whole catalogue.
func TestSkillRootRegistrationAndManual(t *testing.T) {
	d, az := authTestDeps(t, "")
	inside := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(inside, "SKILL.md"), []byte("# Demo skill\n\nRead a doc.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "SKILL.md"), []byte("# Outside skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.Cfg.SkillRoot = inside
	h := Register(d)

	do(t, h, http.MethodPost, "/api/auth/register", `{"email":"owner@example.com","password":"correct horse"}`, nil)
	owner := sessionOf(t, h, "owner@example.com", "correct horse")
	do(t, h, http.MethodPost, "/api/auth/register", `{"email":"newbie@example.com","password":"correct horse"}`, nil)
	az.mu.Lock()
	az.rolePerm[authz.RoleViewer] = []string{authz.PermResourcesRead}
	az.mu.Unlock()
	newbie := sessionOf(t, h, "newbie@example.com", "correct horse")

	skillBody := func(name, dir, status string) string {
		return fmt.Sprintf(`{"id":%q,"kind":"skill","name":%q,"endpoint":"file://%s","status":%q,"version":"1.0.0"}`,
			name, name, dir, status)
	}

	// An ordinary user may submit a skill inside the root, but cannot
	// self-approve: the curation state is forced to pending.
	w := do(t, h, http.MethodPost, "/api/resources", skillBody("from-user", inside, "approved"), authHeader(newbie))
	if w.Code != http.StatusCreated {
		t.Fatalf("ordinary user skill in root: status = %d, body = %s", w.Code, w.Body.String())
	}
	var stored registry.Entry
	decodeJSON(t, w, &stored)
	if stored.Status != registry.StatusPending {
		t.Fatalf("submitted status = %q, want pending", stored.Status)
	}

	// The creator can read the manual through the granted ownership.
	manual := do(t, h, http.MethodGet, "/api/resources/from-user/manual", "", authHeader(newbie))
	if manual.Code != http.StatusOK || !strings.Contains(manual.Body.String(), "Demo skill") {
		t.Fatalf("manual: status = %d, body = %s", manual.Code, manual.Body.String())
	}

	// Outside the root is refused for both ordinary users and the owner.
	for _, token := range []string{newbie, owner} {
		w = do(t, h, http.MethodPost, "/api/resources", skillBody("escape-"+token[:4], outside, "pending"), authHeader(token))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), string(registry.CodeInvalidEntry)) {
			t.Fatalf("out-of-root skill with %s: status = %d, body = %s", token[:4], w.Code, w.Body.String())
		}
	}

	// Narrow path does not widen general writes, nor http skill endpoints.
	for _, body := range []string{
		`{"id":"other-model","kind":"model","name":"other-model","endpoint":"http://127.0.0.1:1"}`,
		fmt.Sprintf(`{"id":"http-skill","kind":"skill","name":"http-skill","endpoint":"http://%s"}`, inside),
	} {
		w = do(t, h, http.MethodPost, "/api/resources", body, authHeader(newbie))
		if w.Code != http.StatusForbidden {
			t.Fatalf("ordinary user general write: status = %d, body = %s", w.Code, w.Body.String())
		}
	}

	// Malformed, oversized and out-of-root file:// submissions are refused.
	w = do(t, h, http.MethodPost, "/api/resources", `{not json`, authHeader(newbie))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("malformed body: status = %d, want 400", w.Code)
	}
	w = do(t, h, http.MethodPost, "/api/resources", strings.Repeat("x", (1<<16)+1), authHeader(newbie))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body: status = %d, want 413", w.Code)
	}
	w = do(t, h, http.MethodPost, "/api/resources", skillBody("escape-user", outside, "pending"), authHeader(newbie))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("out-of-root ordinary user submission: status = %d, want 400", w.Code)
	}

	// Without a configured root the old RBAC boundary stays intact.
	d.Cfg.SkillRoot = ""
	w = do(t, h, http.MethodPost, "/api/resources", skillBody("no-root", inside, "pending"), authHeader(newbie))
	if w.Code != http.StatusForbidden {
		t.Fatalf("ordinary user without skill root: status = %d, want 403", w.Code)
	}
}
