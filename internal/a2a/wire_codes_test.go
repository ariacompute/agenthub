package a2a

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"agenthub/internal/httputil"
)

// The e2e API suite branches on two wire facts: the JSON-RPC number a sandbox
// failure reports, and the local codes that mean "this host has no container
// runtime". It reads them from e2e/lib/a2a-wire.json because that suite runs
// under Bun, not Go. Go stays the authority: this test fails the moment the
// constants move and the manifest is not updated with them, so the failure mode
// v1 F1 was about — a silently stale e2e guard that turns a SKIP into a FAIL on
// a host without a container runtime — cannot come back.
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
}
