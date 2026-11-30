package a2a

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"agenthub/internal/httputil"
)

// The e2e suites branch on two wire facts: the JSON-RPC number a sandbox
// failure reports, and the local codes that mean "this host has no container
// runtime". Both read them from e2e/lib/a2a-wire.json — the API suite under
// Bun, the UI suite through Playwright's Node-style loader. Go stays the
// authority: this test fails the moment the constants move and the manifest is
// not updated with them, so the failure mode v1 F1 was about — a silently stale
// e2e guard that turns a SKIP into a FAIL on a host without a container runtime
// — cannot come back.
func TestE2EWireCodesTrackTheGoConstants(t *testing.T) {
	path := filepath.Join("..", "..", "e2e", "lib", "a2a-wire.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the e2e wire manifest: %v", err)
	}
	var manifest struct {
		ResourceUnreachable     int      `json:"resource_unreachable"`
		SandboxEnvironmentCodes []string `json:"sandbox_environment_codes"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("parse the e2e wire manifest: %v", err)
	}

	if manifest.ResourceUnreachable != CodeResourceUnreachable {
		t.Fatalf("e2e resource_unreachable = %d, want a2a.CodeResourceUnreachable (%d)",
			manifest.ResourceUnreachable, CodeResourceUnreachable)
	}

	want := []string{
		string(httputil.CodeSandboxDisabled),
		string(httputil.CodeSandboxNodeOffline),
		string(httputil.CodeSandboxUnsupported),
	}
	slices.Sort(want)
	got := slices.Clone(manifest.SandboxEnvironmentCodes)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("e2e sandbox environment codes = %v, want %v", manifest.SandboxEnvironmentCodes, want)
	}

	// Playwright's globalSetup shares assertions.js with the Bun API runner.
	// A bare JSON import passes under Bun but makes `make e2e-ui` fail before
	// /healthz with "needs an import attribute of type: json".
	assertionsPath := filepath.Join("..", "..", "e2e", "lib", "assertions.js")
	assertions, err := os.ReadFile(assertionsPath)
	if err != nil {
		t.Fatalf("read the e2e assertions module: %v", err)
	}
	source := string(assertions)
	if !strings.Contains(source, "readFileSync") || !strings.Contains(source, "./a2a-wire.json") {
		t.Fatalf("e2e/lib/assertions.js must read a2a-wire.json with node:fs so Bun and Playwright both load it")
	}
	if strings.Contains(source, "from './a2a-wire.json'") || strings.Contains(source, "from \"./a2a-wire.json\"") {
		t.Fatalf("e2e/lib/assertions.js reintroduced a JSON import; Playwright needs an import attribute for that")
	}
}
