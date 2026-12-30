// docs/docs.md and docs/docs_cn.md are generated from
// web/src/lib/docs-content.js by `make docs-md`; the route registry in
// internal/handlers/handlers.go is maintained separately. Nothing used to
// compare them, which is how `DELETE /api/computers/{id}` shipped live while
// missing from the table.
//
// These tests derive the truth from the Go source and compare it in both
// directions against BOTH generated files:
//
//   - a registered route with no row in either table;
//   - a table row for a path the router does not serve.
//
// Because the tables are generated, a route added to the JS but not regenerated
// fails here too; the failure message carries the command. The screen's own
// copy keys and access classes are guarded by web/tests/docs-content.spec.js.

package tests

import (
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// handlerRegistration matches `mux.HandleFunc("GET /api/x", …)` and the
// method-less form the protocol endpoints use.
var handlerRegistration = regexp.MustCompile(`HandleFunc\(\s*"(?:([A-Z]+) )?(/[^" ]+)"`)

// documentedEndpoint matches a row of the docs table:
// `| `GET` | `/api/computers/{id}` | …`.
var documentedEndpoint = regexp.MustCompile("\\|\\s*`([A-Z]+)`\\s*\\|\\s*`(/[^`]+)`")

type routeEndpoint struct {
	method string
	path   string
}

func (r routeEndpoint) String() string { return r.method + " " + r.path }

// registeredRoutes reads every registration the table is expected to carry.
// The protocol surface (/a2a, /.well-known, /healthz) is in the table too, so
// there is no prefix filter — the static fallback is not registered with a
// method and would be caught by the assertion below if one ever appears.
func registeredRoutes(t *testing.T) []routeEndpoint {
	t.Helper()
	raw, err := os.ReadFile("../internal/handlers/handlers.go")
	if err != nil {
		t.Fatalf("read the route registry: %v", err)
	}
	seen := map[routeEndpoint]bool{}
	var out []routeEndpoint
	for _, m := range handlerRegistration.FindAllStringSubmatch(string(raw), -1) {
		method, path := m[1], m[2]
		if method == "" {
			t.Fatalf("route %q has no method: the docs table has a method column", path)
		}
		r := routeEndpoint{method: method, path: path}
		if seen[r] {
			continue
		}
		seen[r] = true
		out = append(out, r)
	}
	if len(out) < 100 {
		t.Fatalf("parsed only %d routes; the registry format changed and this guard is blind", len(out))
	}
	return out
}

// generatedDocs is every markdown the generator writes. The Chinese table used
// to be invisible to this guard, so a stale zh file could ship unnoticed.
var generatedDocs = []string{"../docs/docs.md", "../docs/docs_cn.md"}

func documentedRoutes(t *testing.T, file string) map[routeEndpoint]bool {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	out := map[routeEndpoint]bool{}
	for _, m := range documentedEndpoint.FindAllStringSubmatch(string(raw), -1) {
		out[routeEndpoint{method: m[1], path: m[2]}] = true
	}
	if len(out) < 100 {
		t.Fatalf("parsed only %d documented routes from %s; the table format changed and this guard is blind", len(out), file)
	}
	return out
}

// TestEveryRouteIsDocumented is the set-difference guard: registered but
// undocumented is the failure that shipped a live DELETE with no table row.
func TestEveryRouteIsDocumented(t *testing.T) {
	registered := registeredRoutes(t)
	for _, file := range generatedDocs {
		documented := documentedRoutes(t, file)
		var missing []string
		for _, route := range registered {
			if !documented[route] {
				missing = append(missing, route.String())
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			t.Fatalf(
				"these routes are registered in internal/handlers/handlers.go but absent from %s:\n  %s\n"+
					"add them to web/src/lib/docs-content.js (group + descKey) and run `make docs-md`",
				file, strings.Join(missing, "\n  "),
			)
		}
	}
}

// TestNoDocumentedRouteIsDead is the other direction: a row for a path nobody
// serves teaches an integrator to call a 404.
func TestNoDocumentedRouteIsDead(t *testing.T) {
	registered := map[routeEndpoint]bool{}
	for _, route := range registeredRoutes(t) {
		registered[route] = true
	}
	for _, file := range generatedDocs {
		var stale []string
		for route := range documentedRoutes(t, file) {
			if !registered[route] {
				stale = append(stale, route.String())
			}
		}
		if len(stale) > 0 {
			sort.Strings(stale)
			t.Fatalf(
				"%s documents routes that no handler serves:\n  %s\n"+
					"either register them or drop them from web/src/lib/docs-content.js and run `make docs-md`",
				file, strings.Join(stale, "\n  "),
			)
		}
	}
}

// ---- docs/api.md §1 endpoint summary table --------------------------------
//
// d24bb9b added a hand-written §1 table (method + path + permission) to the
// front of docs/api.md. It is the page an integrator is most likely to treat
// as the authoritative index, but unlike the generated docs above it had no
// gate at all. These checks derive the expected method/path/permission from
// the same Go source and compare it in both directions, plus the permission
// column.

// authzConstant maps `PermXxx` identifiers to their permission codes as
// declared in internal/authz/authz.go.
var authzConstant = regexp.MustCompile(`Perm(\w+)\s*=\s*"([^"]+)"`)

func authzPermissionCodes(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile("../internal/authz/authz.go")
	if err != nil {
		t.Fatalf("read authz permission codes: %v", err)
	}
	out := map[string]string{}
	for _, m := range authzConstant.FindAllStringSubmatch(string(raw), -1) {
		out["Perm"+m[1]] = m[2]
	}
	if len(out) < 10 {
		t.Fatalf("parsed only %d permission codes from authz.go; the declaration format changed and this guard is blind", len(out))
	}
	return out
}

// registeredRoutePermissions reads every method/path registration with the
// permission its wrapper enforces: requirePermission(authz.PermXxx) → code,
// requireAuth → `session`, nothing → `public`.
var permissionWrapper = regexp.MustCompile(`requirePermission\(authz\.(\w+)`)

func registeredRoutePermissions(t *testing.T) map[routeEndpoint]string {
	t.Helper()
	raw, err := os.ReadFile("../internal/handlers/handlers.go")
	if err != nil {
		t.Fatalf("read the route registry: %v", err)
	}
	codes := authzPermissionCodes(t)
	out := map[routeEndpoint]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		m := handlerRegistration.FindStringSubmatch(line)
		if m == nil || m[1] == "" {
			continue
		}
		route := routeEndpoint{method: m[1], path: m[2]}
		perm := "public"
		if wrapper := permissionWrapper.FindStringSubmatch(line); wrapper != nil {
			code, ok := codes[wrapper[1]]
			if !ok {
				t.Fatalf("route %s uses authz.%s, which has no permission code in authz.go", route, wrapper[1])
			}
			perm = code
		} else if strings.Contains(line, "requireResourceWriteOrSkillManual(") {
			// The narrow file:// skill path still requires resources:write
			// unless the caller submits a manual inside AGENTHUB_SKILL_ROOT.
			perm = codes["PermResourcesWrite"]
		} else if strings.Contains(line, "requireAuth(") {
			perm = "session"
		}
		out[route] = perm
	}
	if len(out) < 100 {
		t.Fatalf("parsed only %d routes with permissions; the registry format changed and this guard is blind", len(out))
	}
	return out
}

// apiSummaryRow matches a §1 row: `| `GET` | `/api/x` | `perm` | … |`.
var apiSummaryRow = regexp.MustCompile("^\\|\\s*`([A-Z]+)`\\s*\\|\\s*`(/[^`]+)`\\s*\\|\\s*`([^`]+)`\\s*\\|")

func apiSummaryPermissions(t *testing.T) map[routeEndpoint]string {
	t.Helper()
	raw, err := os.ReadFile("../docs/api.md")
	if err != nil {
		t.Fatalf("read docs/api.md: %v", err)
	}
	text := string(raw)
	start := strings.Index(text, "## 1. 端点总表")
	if start < 0 {
		t.Fatal("docs/api.md has no §1 端点总表 heading")
	}
	end := strings.Index(text[start:], "\n## 2.")
	if end < 0 {
		t.Fatal("docs/api.md §1 has no following §2 heading")
	}
	block := text[start : start+end]
	out := map[routeEndpoint]string{}
	for _, line := range strings.Split(block, "\n") {
		m := apiSummaryRow.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		out[routeEndpoint{method: m[1], path: m[2]}] = m[3]
	}
	if len(out) < 100 {
		t.Fatalf("parsed only %d rows from docs/api.md §1; the table format changed and this guard is blind", len(out))
	}
	return out
}

type endpointDrift struct {
	missing    []string
	extra      []string
	mismatched []string
}

func (d endpointDrift) clean() bool {
	return len(d.missing) == 0 && len(d.extra) == 0 && len(d.mismatched) == 0
}

// compareEndpointTables is the shared comparison so a synthetic positive
// control can exercise exactly the logic the real gate runs.
func compareEndpointTables(registered, documented map[routeEndpoint]string) endpointDrift {
	var d endpointDrift
	for route, perm := range registered {
		docPerm, ok := documented[route]
		if !ok {
			d.missing = append(d.missing, route.String()+" (perm="+perm+")")
			continue
		}
		if docPerm != perm {
			d.mismatched = append(d.mismatched, route.String()+" (doc="+docPerm+", code="+perm+")")
		}
	}
	for route := range documented {
		if _, ok := registered[route]; !ok {
			d.extra = append(d.extra, route.String())
		}
	}
	sort.Strings(d.missing)
	sort.Strings(d.extra)
	sort.Strings(d.mismatched)
	return d
}

// TestApiSummaryMatchesRoutes is the gate §1 never had: both set directions
// and the permission column must agree with the router.
func TestApiSummaryMatchesRoutes(t *testing.T) {
	registered := registeredRoutePermissions(t)
	documented := apiSummaryPermissions(t)
	drift := compareEndpointTables(registered, documented)
	if !drift.clean() {
		t.Fatalf(
			"docs/api.md §1 endpoint table drifted from internal/handlers/handlers.go:\n"+
				"  MISSING (registered but not in §1): %v\n"+
				"  EXTRA (in §1 but not registered): %v\n"+
				"  PERM MISMATCH: %v\n"+
				"add the row to §1 and update the §9.1 maintenance convention",
			drift.missing, drift.extra, drift.mismatched,
		)
	}
}

// TestEndpointTableDriftHasTeeth is the positive control: inject one of each
// fault into a synthetic table and require the comparator to report all three.
func TestEndpointTableDriftHasTeeth(t *testing.T) {
	registered := map[routeEndpoint]string{
		{method: "GET", path: "/api/audit"}:       "audit:read",
		{method: "POST", path: "/api/auth/login"}: "public",
		{method: "GET", path: "/healthz"}:         "public",
	}
	documented := map[routeEndpoint]string{
		{method: "GET", path: "/api/audit"}:       "tasks:read", // wrong permission
		{method: "GET", path: "/healthz"}:         "public",
		{method: "GET", path: "/api/probe-drift"}: "audit:read", // not registered
		// POST /api/auth/login is missing from the table.
	}
	drift := compareEndpointTables(registered, documented)
	if len(drift.missing) != 1 || !strings.Contains(drift.missing[0], "POST /api/auth/login") {
		t.Fatalf("expected MISSING=1 for the injected route, got %v", drift.missing)
	}
	if len(drift.extra) != 1 || !strings.Contains(drift.extra[0], "GET /api/probe-drift") {
		t.Fatalf("expected EXTRA=1 for the injected row, got %v", drift.extra)
	}
	if len(drift.mismatched) != 1 || !strings.Contains(drift.mismatched[0], "GET /api/audit") {
		t.Fatalf("expected PERM MISMATCH=1 for the injected permission, got %v", drift.mismatched)
	}
}

// httpCodeDeclaration matches `CodeFileNotFound Code = "file_not_found"`.
var httpCodeDeclaration = regexp.MustCompile(`Code\w+\s+Code\s*=\s*"([a-z0-9_]+)"`)

// TestEveryErrorCodeIsDocumented closes the other half of the same door. The
// route table was compared against the router; the error table never was, so
// six codes added with shared files and the approval queue (and the five API-key
// codes before them) reached a deployment without reaching /docs. The console is
// where an operator looks a code up, and "not in the table" reads as "not real".
//
// The truth is derived from internal/httputil/json.go, the same file whose
// status mapping another test already pins. A code may appear either in
// errorGroups (the by-status table) or in adapterCodes (the adapter-owned ones,
// which say something about the resource rather than the caller).
func TestEveryErrorCodeIsDocumented(t *testing.T) {
	source, err := os.ReadFile("../internal/httputil/json.go")
	if err != nil {
		t.Fatalf("read httputil codes: %v", err)
	}
	docs, err := os.ReadFile("../web/src/lib/docs-content.js")
	if err != nil {
		t.Fatalf("read docs-content.js: %v", err)
	}

	documented := map[string]bool{}
	for _, m := range regexp.MustCompile(`codes: '([^']+)'`).FindAllStringSubmatch(string(docs), -1) {
		for _, code := range strings.Split(m[1], ",") {
			documented[strings.TrimSpace(code)] = true
		}
	}
	for _, m := range regexp.MustCompile(`code: '([a-z0-9_]+)'`).FindAllStringSubmatch(string(docs), -1) {
		documented[m[1]] = true
	}

	var missing []string
	for _, m := range httpCodeDeclaration.FindAllStringSubmatch(string(source), -1) {
		if !documented[m[1]] {
			missing = append(missing, m[1])
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf(
			"error codes the server can return but /docs never lists:\n  %s\n"+
				"add them to errorGroups (or adapterCodes) in web/src/lib/docs-content.js and run `make docs-md`",
			strings.Join(missing, "\n  "),
		)
	}
}

// ---- docs/api.md §5.4.1 `q` parameter field list ---------------------------
//
// §1 guards method/path/permission, but the parameter tables are hand-written
// too: when registry.matches gained DisplayName, `q` kept documenting five
// fields while the handler searched six. Derive the searched fields from the
// Go source and compare them in both directions against the `q` row.

var queryFieldWireNames = map[string]string{
	"ID":          "id",
	"Name":        "name",
	"DisplayName": "display_name",
	"Description": "description",
	"Endpoint":    "endpoint",
	"Tags":        "tags",
}

var queryMatchExpr = regexp.MustCompile(`e\.([A-Z]\w+)`)

func codeQueryFields(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile("../internal/registry/registry.go")
	if err != nil {
		t.Fatalf("read registry.matches: %v", err)
	}
	text := string(raw)
	start := strings.Index(text, "func matches(")
	if start < 0 {
		t.Fatal("registry.go has no matches() function; the q guard is blind")
	}
	end := strings.Index(text[start:], "\n}")
	if end < 0 {
		t.Fatal("registry.go matches() has no closing brace")
	}
	block := text[start : start+end]
	var out []string
	seen := map[string]bool{}
	for _, m := range queryMatchExpr.FindAllStringSubmatch(block, -1) {
		wire, ok := queryFieldWireNames[m[1]]
		if !ok {
			t.Fatalf("matches() reads e.%s, which has no wire-name mapping in queryFieldWireNames", m[1])
		}
		if !seen[wire] {
			seen[wire] = true
			out = append(out, wire)
		}
	}
	if len(out) < 5 {
		t.Fatalf("parsed only %d searched fields from matches(); the guard is blind", len(out))
	}
	return out
}

func documentedQueryFields(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile("../docs/api.md")
	if err != nil {
		t.Fatalf("read docs/api.md: %v", err)
	}
	text := string(raw)
	start := strings.Index(text, "### 5.4.1 `GET /api/resources`")
	if start < 0 {
		t.Fatal("docs/api.md has no §5.4.1 resources heading")
	}
	end := strings.Index(text[start:], "\n### 5.4.2")
	if end < 0 {
		t.Fatal("docs/api.md §5.4.1 has no following §5.4.2 heading")
	}
	block := text[start : start+end]
	qRow := regexp.MustCompile("(?m)^\\|\\s*`q`\\s*\\|.*$").FindString(block)
	if qRow == "" {
		t.Fatal("docs/api.md §5.4.1 has no `q` parameter row")
	}
	var out []string
	for _, m := range regexp.MustCompile("`([a-z_]+)`").FindAllStringSubmatch(qRow, -1) {
		if m[1] != "q" {
			out = append(out, m[1])
		}
	}
	if len(out) < 5 {
		t.Fatalf("parsed only %d field names from the `q` row: %s", len(out), qRow)
	}
	return out
}

func compareQueryFields(code, doc []string) (missing, extra []string) {
	want := map[string]bool{}
	got := map[string]bool{}
	for _, f := range code {
		want[f] = true
	}
	for _, f := range doc {
		got[f] = true
	}
	for f := range want {
		if !got[f] {
			missing = append(missing, f)
		}
	}
	for f := range got {
		if !want[f] {
			extra = append(extra, f)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	return missing, extra
}

// TestApiResourceQueryFieldsMatchCode is the parameter-table gate the §1
// endpoint table could not provide.
func TestApiResourceQueryFieldsMatchCode(t *testing.T) {
	missing, extra := compareQueryFields(codeQueryFields(t), documentedQueryFields(t))
	if len(missing) > 0 || len(extra) > 0 {
		t.Fatalf(
			"docs/api.md §5.4.1 `q` field list drifted from internal/registry/registry.go matches():\n"+
				"  MISSING (searched by code, absent from docs): %v\n"+
				"  EXTRA (in docs, not searched by code): %v\n"+
				"update the `q` row in §5.4.1 and §9.1 of docs/api.md",
			missing, extra,
		)
	}
}

// TestApiQueryFieldDriftHasTeeth is the positive control: a field added to
// matches() but missing from the docs, and a stale field in the docs, must both
// be reported.
func TestApiQueryFieldDriftHasTeeth(t *testing.T) {
	missing, extra := compareQueryFields(
		[]string{"id", "name", "display_name", "endpoint"},
		[]string{"id", "name", "endpoint", "legacy_alias"},
	)
	if len(missing) != 1 || missing[0] != "display_name" {
		t.Fatalf("expected MISSING=[display_name], got %v", missing)
	}
	if len(extra) != 1 || extra[0] != "legacy_alias" {
		t.Fatalf("expected EXTRA=[legacy_alias], got %v", extra)
	}
}

// ---- removed env vars in release notes / deployment baseline --------------
//
// v22-N3: the compose baseline switched from TOKEN_HOST_FILE to
// TOKEN_HOST_DIR, while §24 of the release notes kept teaching the old name
// with no migration note. Release notes may mention a removed variable only
// in an explicit removal/migration sentence; the deployment baseline must not
// mention it at all.
func TestRemovedReclaimEnvVarIsDocumentedAsRemoved(t *testing.T) {
	const removed = "AGENTHUB_DSH_RECLAIM_TOKEN_HOST_FILE"
	for _, file := range []string{
		"../releasenotes.md", "../releasenotes_cn.md", "../releasenotes_emoji.md",
	} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		for i, line := range strings.Split(string(raw), "\n") {
			if !strings.Contains(line, removed) {
				continue
			}
			if !strings.Contains(line, "removed") && !strings.Contains(line, "removal") &&
				!strings.Contains(line, "已删除") && !strings.Contains(line, "删除") &&
				!strings.Contains(line, "不再停留") && !strings.Contains(line, "HOST_DIR") {
				t.Fatalf("%s:%d mentions %s as a live setting without a migration note: %s",
					file, i+1, removed, strings.TrimSpace(line))
			}
		}
	}
	for _, file := range []string{"../.env.example", "../docker-compose.yml"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if strings.Contains(string(raw), removed) {
			t.Fatalf("%s still mentions removed %s", file, removed)
		}
	}
}

// v31-N3: the A2A file attachment surface has its own error codes and limits.
// Keep the API contract documented so a new attachment error cannot ship
// without a line in §4.12.
func TestAttachmentContractIsDocumented(t *testing.T) {
	raw, err := os.ReadFile("../docs/api.md")
	if err != nil {
		t.Fatalf("read docs/api.md: %v", err)
	}
	docs := string(raw)
	start := strings.Index(docs, "### 4.12 文件附件")
	if start < 0 {
		t.Fatal("docs/api.md has no §4.12 attachment contract")
	}
	section := docs[start:]
	if end := strings.Index(section, "## 5. 控制面端点"); end > 0 {
		section = section[:end]
	}
	for _, token := range []string{
		"file_unsupported", "file_not_found", "file_too_large", "files_disabled",
		"[Further attachments omitted]", "[truncated:", "700 KiB", "1 MiB",
		"/api/files/file_0123456789ab/content", "tasks/resume", "image_url",
		"200", "-32602", "413",
	} {
		if !strings.Contains(section, token) {
			t.Errorf("§4.12 does not document %q", token)
		}
	}
	// v32-N2: the two file_too_large conditions have different HTTP statuses:
	// > 1 MiB request body gets 413, > 700 KiB decoded inline gets 200 + -32602.
	var largeRows []string
	for _, line := range strings.Split(section, "\n") {
		if strings.HasPrefix(line, "| `file_too_large` |") {
			largeRows = append(largeRows, line)
		}
	}
	if len(largeRows) < 2 {
		t.Fatalf("§4.12 must split file_too_large into 413 (body) and 200 + -32602 (inline) rows; got %d", len(largeRows))
	}
	joined := strings.Join(largeRows, "\n")
	for _, token := range []string{"`413`", "`200` + `-32602", "1 MiB", "700 KiB"} {
		if !strings.Contains(joined, token) {
			t.Errorf("§4.12 file_too_large error rows lack %q", token)
		}
	}
}

// v32-N3: /healthz runtimeVersions semantics changed with v27-N1 (targets
// include never-answered targets with empty versions and stale=false; mixed
// compares only fresh, versioned targets). Keep the API contract and the
// generated docs aligned with the implementation.
func TestRuntimeVersionsContractIsDocumented(t *testing.T) {
	read := func(path string) string {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		return string(raw)
	}
	api := read("../docs/api.md")
	for _, token := range []string{
		"有版本且未陈旧", "全挂或", "从未应答的目标仍列出", "stale: false", "零时间戳即从未应答",
	} {
		if !strings.Contains(api, token) {
			t.Errorf("docs/api.md runtimeVersions paragraph lacks %q", token)
		}
	}
	content := read("../web/src/lib/docs-content.js")
	for _, token := range []string{
		"never-answered targets", "stale: false", "only fresh, versioned targets", "zero timestamp is not stale",
	} {
		if !strings.Contains(content, token) {
			t.Errorf("web/src/lib/docs-content.js /healthz row lacks %q", token)
		}
		for name, doc := range map[string]string{
			"docs/docs.md":    read("../docs/docs.md"),
			"docs/docs_cn.md": read("../docs/docs_cn.md"),
		} {
			if !strings.Contains(doc, token) {
				t.Errorf("%s is out of sync with docs/api.md: lacks %q", name, token)
			}
		}
	}
}

// v31-N3 / alignment rule: the console /docs screen (docs-content.js +
// docs-copy.js) and its generated docs/docs.md + docs/docs_cn.md must carry the
// same attachment and prune contract as docs/api.md. The endpoint table itself
// is gated by TestApiSummaryMatchesRoutes; this pins the prose and options that
// live outside the table.
func TestWebDocsMatchesApiDocs(t *testing.T) {
	read := func(path string) string {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		return string(raw)
	}
	api := read("../docs/api.md")
	content := read("../web/src/lib/docs-content.js")
	en := read("../docs/docs.md")
	cn := read("../docs/docs_cn.md")

	attachmentTokens := []string{
		"file_unsupported", "file_not_found", "file_too_large", "files_disabled",
		"700 KiB", "1 MiB", "256 KiB", "-32602", "[Further attachments omitted]",
		"/api/files/{id}/content", "image/*", "tasks/resume",
	}
	pruneTokens := []string{
		"dry_run", "confirm_all", "prune_confirm_required", "candidates",
	}
	for _, token := range append(attachmentTokens, pruneTokens...) {
		if !strings.Contains(api, token) {
			t.Errorf("docs/api.md lacks %q", token)
		}
		for name, doc := range map[string]string{"docs/docs.md": en, "docs/docs_cn.md": cn} {
			if !strings.Contains(doc, token) {
				t.Errorf("%s is out of sync with docs/api.md: lacks %q", name, token)
			}
		}
	}
	for _, token := range []string{"dry_run", "confirm_all", "candidates", "confirm_required"} {
		if !strings.Contains(content, token) {
			t.Errorf("web/src/lib/docs-content.js prune row lacks %q", token)
		}
	}
	// Both generated docs render the same machine data (endpoint rows and shapes).
	enRows := regexp.MustCompile("(?m)^\\| `(?:GET|POST|PUT|PATCH|DELETE)` \\| `[^`]+` \\|").FindAllString(en, -1)
	cnRows := regexp.MustCompile("(?m)^\\| `(?:GET|POST|PUT|PATCH|DELETE)` \\| `[^`]+` \\|").FindAllString(cn, -1)
	if len(enRows) != 152 || !reflect.DeepEqual(enRows, cnRows) {
		t.Fatalf("generated docs endpoint rows drifted: en=%d cn=%d", len(enRows), len(cnRows))
	}
}
