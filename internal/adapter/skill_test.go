package adapter

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agenthub/internal/httputil"
	"agenthub/internal/registry"
)

func skillEntry(endpoint string) *registry.Entry {
	return &registry.Entry{
		ID:        "skill-1",
		Kind:      registry.KindSkill,
		Name:      "anthropics-pdf",
		Version:   "1.0.0",
		Namespace: "default",
		Endpoint:  endpoint,
	}
}

func skillConnectorFor(t *testing.T) Connector {
	t.Helper()
	conn, err := For(&registry.Entry{Kind: registry.KindSkill}, options())
	if err != nil {
		t.Fatalf("skill connector: %v", err)
	}
	return conn
}

func TestSkillHealthNoEndpointIsUnknown(t *testing.T) {
	conn := skillConnectorFor(t)
	if health, err := conn.Health(context.Background(), skillEntry("")); err != nil || health != registry.HealthUnknown {
		t.Fatalf("health = %v, %v; want unknown for empty endpoint", health, err)
	}
	if health, err := conn.Health(context.Background(), nil); err != nil || health != registry.HealthUnknown {
		t.Fatalf("health = %v, %v; want unknown for nil entry", health, err)
	}
}

func TestSkillHealthHTTPProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	conn := skillConnectorFor(t)
	if health, err := conn.Health(context.Background(), skillEntry(srv.URL)); err != nil || health != registry.HealthHealthy {
		t.Fatalf("health = %v, %v; want healthy for http endpoint", health, err)
	}
}

func TestSkillHealthLocalDirectory(t *testing.T) {
	t.Run("present with SKILL.md is healthy", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("name: pdf\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		conn := skillConnectorFor(t)
		health, err := conn.Health(context.Background(), skillEntry("file://"+dir))
		if err != nil || health != registry.HealthHealthy {
			t.Fatalf("health = %v, %v; want healthy", health, err)
		}
	})

	t.Run("directory without SKILL.md is unhealthy", func(t *testing.T) {
		dir := t.TempDir()
		conn := skillConnectorFor(t)
		health, err := conn.Health(context.Background(), skillEntry("file://"+dir))
		if err != nil || health != registry.HealthUnhealthy {
			t.Fatalf("health = %v, %v; want unhealthy", health, err)
		}
	})

	t.Run("missing directory is unhealthy", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "does-not-exist")
		conn := skillConnectorFor(t)
		health, err := conn.Health(context.Background(), skillEntry("file://"+dir))
		if err != nil || health != registry.HealthUnhealthy {
			t.Fatalf("health = %v, %v; want unhealthy", health, err)
		}
	})

	t.Run("a file where the directory should be is unhealthy", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		conn := skillConnectorFor(t)
		health, err := conn.Health(context.Background(), skillEntry("file://"+f))
		if err != nil || health != registry.HealthUnhealthy {
			t.Fatalf("health = %v, %v; want unhealthy", health, err)
		}
	})
}

func TestSkillHealthUnknownSchemeStaysUnknown(t *testing.T) {
	conn := skillConnectorFor(t)
	health, err := conn.Health(context.Background(), skillEntry("command://git"))
	if err != nil || health != registry.HealthUnknown {
		t.Fatalf("health = %v, %v; want unknown for unmeasurable scheme", health, err)
	}
}

func skillData(t *testing.T, res InvokeResult) map[string]any {
	t.Helper()
	for _, part := range res.Parts {
		if part.Data != nil {
			return part.Data
		}
	}
	t.Fatal("invoke result carried no data part")
	return nil
}

func TestSkillInvokeReadsALocalManual(t *testing.T) {
	dir := t.TempDir()
	manual := "# PDF toolkit\n\n1. open the file\n2. extract text\n- [ ] summarise\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(manual), 0o644); err != nil {
		t.Fatal(err)
	}
	e := skillEntry("file://" + dir)
	conn, err := For(e, options())
	if err != nil {
		t.Fatal(err)
	}
	res, err := conn.Invoke(context.Background(), InvokeRequest{ResourceID: e.ID, Entry: *e, Prompt: "pdf"})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	data := skillData(t, res)
	steps, _ := data["steps"].([]string)
	want := []string{"open the file", "extract text", "summarise"}
	if len(steps) != len(want) {
		t.Fatalf("steps = %v, want %v", steps, want)
	}
	for i := range want {
		if steps[i] != want[i] {
			t.Fatalf("steps = %v, want %v", steps, want)
		}
	}
	if data["provider"] != "skill:manual" || data["manual_title"] != "PDF toolkit" {
		t.Fatalf("data = %+v", data)
	}
	// Three resolved steps plus the manual artifact.
	if len(res.Artifacts) != 4 {
		t.Fatalf("artifacts = %d, want 4", len(res.Artifacts))
	}
	if res.Artifacts[len(res.Artifacts)-1].Name != "skill.manual" {
		t.Fatalf("last artifact = %q", res.Artifacts[len(res.Artifacts)-1].Name)
	}
}

func TestSkillDeclaredStepsWinOverTheManual(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# T\n\n1. from manual\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := skillEntry("file://" + dir)
	e.KindConfig = &registry.KindConfig{Skill: &registry.SkillConfig{Steps: []string{"declared one", "declared two"}}}
	conn, _ := For(e, options())
	res, err := conn.Invoke(context.Background(), InvokeRequest{ResourceID: e.ID, Entry: *e, Prompt: "go"})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	steps, _ := skillData(t, res)["steps"].([]string)
	if len(steps) != 2 || steps[0] != "declared one" {
		t.Fatalf("steps = %v", steps)
	}
}

func TestSkillWithoutAManualKeepsTheOfflinePlan(t *testing.T) {
	e := skillEntry("")
	e.Capabilities = []string{"translate"}
	conn, _ := For(e, options())
	res, err := conn.Invoke(context.Background(), InvokeRequest{ResourceID: e.ID, Entry: *e, Prompt: "go"})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	data := skillData(t, res)
	if data["provider"] != MockProviderName {
		t.Fatalf("provider = %v", data["provider"])
	}
	steps, _ := data["steps"].([]string)
	if len(steps) != 6 || !strings.HasPrefix(steps[5], "apply_capability:") {
		t.Fatalf("steps = %v", steps)
	}
	if len(res.Artifacts) != 1 {
		t.Fatalf("the offline plan must stay a single artifact, got %d", len(res.Artifacts))
	}
}

func TestSkillManualWithoutStepsFallsBackToThePlan(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# No steps here\n\njust prose\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := skillEntry("file://" + dir)
	conn, _ := For(e, options())
	res, err := conn.Invoke(context.Background(), InvokeRequest{ResourceID: e.ID, Entry: *e, Prompt: "go"})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	data := skillData(t, res)
	if data["provider"] != "skill:manual" {
		t.Fatalf("provider = %v", data["provider"])
	}
	steps, _ := data["steps"].([]string)
	if len(steps) != len(defaultSkillSteps()) {
		t.Fatalf("steps = %v, want the offline plan", steps)
	}
}

func TestSkillInvokeFetchesAnHTTPManual(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("# Remote\n\n1. fetch\n2. run\n"))
	}))
	defer srv.Close()

	e := skillEntry(srv.URL)
	conn := &skillConnector{client: srv.Client()}
	res, err := conn.Invoke(context.Background(), InvokeRequest{ResourceID: e.ID, Entry: *e, Prompt: "go"})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	data := skillData(t, res)
	if data["provider"] != "skill:manual" {
		t.Fatalf("provider = %v", data["provider"])
	}
	steps, _ := data["steps"].([]string)
	if len(steps) != 2 || steps[0] != "fetch" {
		t.Fatalf("steps = %v", steps)
	}
}

func TestSkillUnreachableHTTPManualFallsBackToThePlan(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	e := skillEntry(srv.URL)
	conn := &skillConnector{client: srv.Client()}
	res, err := conn.Invoke(context.Background(), InvokeRequest{ResourceID: e.ID, Entry: *e, Prompt: "go"})
	if err != nil {
		t.Fatalf("an unreachable manual must not fail the skill: %v", err)
	}
	if skillData(t, res)["provider"] != MockProviderName {
		t.Fatalf("provider = %v", skillData(t, res)["provider"])
	}
}

func TestSkillRejectsAnOversizedManual(t *testing.T) {
	t.Run("local", func(t *testing.T) {
		dir := t.TempDir()
		big := strings.Repeat("x", maxSkillManualBytes+1)
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(big), 0o644); err != nil {
			t.Fatal(err)
		}
		e := skillEntry("file://" + dir)
		conn, _ := For(e, options())
		if _, err := conn.Invoke(context.Background(), InvokeRequest{ResourceID: e.ID, Entry: *e, Prompt: "go"}); httputil.AsError(err).Code != CodeProviderMalformed {
			t.Fatalf("code = %q, want model_provider_malformed", httputil.AsError(err).Code)
		}
	})

	t.Run("http", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(strings.Repeat("x", maxSkillManualBytes+1)))
		}))
		defer srv.Close()
		e := skillEntry(srv.URL)
		conn := &skillConnector{client: srv.Client()}
		if _, err := conn.Invoke(context.Background(), InvokeRequest{ResourceID: e.ID, Entry: *e, Prompt: "go"}); httputil.AsError(err).Code != CodeProviderMalformed {
			t.Fatalf("code = %q, want model_provider_malformed", httputil.AsError(err).Code)
		}
	})
}

func TestSkillLocalDirHandlesADriveLetter(t *testing.T) {
	got, err := localSkillDir(`file://C:\skills\pdf`)
	if err != nil {
		t.Fatalf("localSkillDir: %v", err)
	}
	if !strings.Contains(got, "skills") {
		t.Fatalf("path = %q", got)
	}
	if _, err := localSkillDir("https://example.test"); err == nil {
		t.Fatal("a non-file endpoint must not resolve to a local directory")
	}
}

// ReadSkillManual is the surface an agent runtime pulls from, so it has to
// answer the same manual an invocation would read — never a mock, and never a
// silent empty answer.
func TestSkillReadManualServesTheLocalManual(t *testing.T) {
	dir := t.TempDir()
	body := "# PDF toolkit\n\n1. open the file\n2. extract text\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	conn := newSkillConnector()
	manual, err := conn.ReadSkillManual(context.Background(), skillEntry("file://"+dir))
	if err != nil {
		t.Fatalf("ReadSkillManual: %v", err)
	}
	if manual.Title != "PDF toolkit" || manual.Body != body {
		t.Fatalf("manual = %+v", manual)
	}
	if len(manual.Steps) != 2 || manual.Steps[0] != "open the file" {
		t.Fatalf("steps = %v", manual.Steps)
	}
}

func TestSkillReadManualMissing(t *testing.T) {
	dirWithManual := t.TempDir()
	if err := os.WriteFile(filepath.Join(dirWithManual, "SKILL.md"), []byte("# T\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := map[string]*registry.Entry{
		"no endpoint":           skillEntry(""),
		"nil entry":             nil,
		"missing directory":     skillEntry("file://" + filepath.Join(t.TempDir(), "absent")),
		"no SKILL.md":           skillEntry("file://" + t.TempDir()),
		"a file, not a dir":     skillEntry("file://" + filepath.Join(dirWithManual, "SKILL.md")),
		"an unknown scheme":     skillEntry("command://git"),
		"an unparsable file://": skillEntry("file://%zz"),
	}
	for name, e := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := newSkillConnector().ReadSkillManual(context.Background(), e); !errors.Is(err, ErrSkillManualMissing) {
				t.Fatalf("err = %v, want ErrSkillManualMissing", err)
			}
		})
	}
}

func TestSkillReadManualHTTPFailures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	// The plain test client reaches loopback; the shipping client refuses it,
	// which is the SSRF guard and not this reader's decision.
	conn := &skillConnector{client: srv.Client()}
	if _, err := conn.ReadSkillManual(context.Background(), skillEntry(srv.URL)); httputil.AsError(err).Code != CodeResourceUnreachable {
		t.Fatalf("code = %q, want resource_unreachable", httputil.AsError(err).Code)
	}
}

// The strict reader answers the same manual an invocation would read, so an
// agent runtime can pull exactly the text the skill runs from.
func TestSkillReadManualServesAnHTTPManual(t *testing.T) {
	body := "# Remote\n\n1. fetch\n2. run\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	conn := &skillConnector{client: srv.Client()}
	manual, err := conn.ReadSkillManual(context.Background(), skillEntry(srv.URL))
	if err != nil {
		t.Fatalf("ReadSkillManual: %v", err)
	}
	if manual.Title != "Remote" || manual.Body != body {
		t.Fatalf("manual = %+v", manual)
	}
	if len(manual.Steps) != 2 || manual.Steps[0] != "fetch" || manual.Steps[1] != "run" {
		t.Fatalf("steps = %v", manual.Steps)
	}
}

// A puller that already gave up must not be handed a manual: the read checks
// the context before touching a file or a socket.
func TestSkillReadManualStopsOnACancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := newSkillConnector().ReadSkillManual(ctx, skillEntry("")); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestSkillReadManualRejectsAnOversizedManual(t *testing.T) {
	big := strings.Repeat("x", maxSkillManualBytes+1)

	t.Run("local", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(big), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := newSkillConnector().ReadSkillManual(context.Background(), skillEntry("file://"+dir)); httputil.AsError(err).Code != CodeProviderMalformed {
			t.Fatalf("code = %q, want model_provider_malformed", httputil.AsError(err).Code)
		}
	})

	// The cap belongs to the reader, not the transport: a serving endpoint with
	// a manual past the limit is refused exactly like a local file.
	t.Run("http", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(big))
		}))
		defer srv.Close()
		conn := &skillConnector{client: srv.Client()}
		if _, err := conn.ReadSkillManual(context.Background(), skillEntry(srv.URL)); httputil.AsError(err).Code != CodeProviderMalformed {
			t.Fatalf("code = %q, want model_provider_malformed", httputil.AsError(err).Code)
		}
	})
}

// Invocation must stay offline-friendly: a skill with no manual, or one whose
// endpoint nobody serves, still runs on the deterministic step plan. Only a
// malformed (oversized) manual stops it.
func TestSkillLoadManualStaysLenient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	cases := map[string]struct {
		entry *registry.Entry
		conn  *skillConnector
	}{
		"no endpoint":       {skillEntry(""), newSkillConnector()},
		"missing directory": {skillEntry("file://" + filepath.Join(t.TempDir(), "absent")), newSkillConnector()},
		"http not found":    {skillEntry(srv.URL), &skillConnector{client: srv.Client()}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			manual, err := tc.conn.loadManual(context.Background(), tc.entry)
			if err != nil || manual != nil {
				t.Fatalf("loadManual = %v, %v; want nil, nil", manual, err)
			}
		})
	}
}

// v13-N2: AGENTHUB_SKILL_ROOT bounds file:// endpoints, including traversal
// and symlink escapes, while an empty root keeps the historical behaviour.
func TestValidateSkillEndpoint(t *testing.T) {
	root := t.TempDir()
	inside := filepath.Join(root, "onboarding")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}

	valid := []string{"file://" + inside, "http://127.0.0.1:1/SKILL.md"}
	for _, endpoint := range valid {
		if err := ValidateSkillEndpoint(endpoint, root); err != nil {
			t.Fatalf("ValidateSkillEndpoint(%q, root) rejected: %v", endpoint, err)
		}
	}
	invalid := []string{
		"file://" + outside,
		"file://" + filepath.Join(root, "..", filepath.Base(outside)),
		"file://" + filepath.Join(root, "escape"),
	}
	for _, endpoint := range invalid {
		if err := ValidateSkillEndpoint(endpoint, root); err == nil {
			t.Fatalf("ValidateSkillEndpoint(%q, root) accepted an escape", endpoint)
		}
		if err := ValidateSkillEndpoint(endpoint, ""); err != nil {
			t.Fatalf("ValidateSkillEndpoint(%q, no root) rejected: %v", endpoint, err)
		}
	}
	if err := ValidateSkillEndpoint("file://%zz", root); err == nil {
		t.Fatal("malformed file:// endpoint accepted")
	}

	// The connector also enforces the root on read and health checks, so a
	// record seeded before the root was configured cannot escape it.
	conn := newSkillConnector()
	conn.root = root
	entry := skillEntry("file://" + outside)
	if _, err := conn.ReadSkillManual(context.Background(), entry); !errors.Is(err, ErrSkillManualMissing) {
		t.Fatalf("ReadSkillManual outside root = %v, want ErrSkillManualMissing", err)
	}
	if health, err := conn.Health(context.Background(), entry); err != nil || health != nothingMeasured {
		t.Fatalf("Health outside root = %q, %v; want nothingMeasured", health, err)
	}
}

// v30-N1: the directory can be inside the root while its SKILL.md symlink
// escapes it. The manual must not be served from outside the root.
func TestSkillManualSymlinkCannotEscapeRoot(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	outsideManual := filepath.Join(outside, "SKILL.md")
	if err := os.WriteFile(outsideManual, []byte("# Outside\nOUTSIDE_MARKER\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(root, "symlinked")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideManual, filepath.Join(inside, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	conn := newSkillConnector()
	conn.root = root
	entry := skillEntry("file://" + inside)
	if _, err := conn.ReadSkillManual(context.Background(), entry); !errors.Is(err, ErrSkillManualMissing) {
		t.Fatalf("ReadSkillManual escaped root = %v, want ErrSkillManualMissing", err)
	}
	if health, err := conn.Health(context.Background(), entry); err != nil || health != registry.HealthUnhealthy {
		t.Fatalf("Health escaped root = %q, %v; want unhealthy", health, err)
	}
	// A symlink whose target is still inside the root remains readable.
	innerManual := filepath.Join(root, "real.md")
	if err := os.WriteFile(innerManual, []byte("# Inside\nINSIDE_MARKER\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	allowed := filepath.Join(root, "allowed")
	if err := os.MkdirAll(allowed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(innerManual, filepath.Join(allowed, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	manual, err := conn.ReadSkillManual(context.Background(), skillEntry("file://"+allowed))
	if err != nil || manual == nil || !strings.Contains(manual.Body, "INSIDE_MARKER") {
		t.Fatalf("in-root symlink manual = %+v, %v", manual, err)
	}
}
