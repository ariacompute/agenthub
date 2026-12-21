package tests

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agenthub/internal/config"
	"agenthub/internal/handlers"
	"agenthub/internal/runtimeversions"
)

// TestE2ERuntimeVersionsReachHealthz is the wire-level half of runtime version
// discovery: environment -> config.Load -> runtimeversions.New -> Run -> the
// /healthz endpoint of a real agenthub server, with loopback agent-cloud stubs.
//
// The first target is always unavailable, so the second must not be blocked by
// it and its answer must be the one cached. A later 503 from the remaining
// healthy target keeps the last good snapshot, and a subsequent 200 replaces
// it. Cancelling the context stops the scheduler.
func TestE2ERuntimeVersionsReachHealthz(t *testing.T) {
	const token = "e2e-runtime-admin-key"
	var badRequests atomic.Int64
	var unavailableCalls atomic.Int64

	checkRequest := func(r *http.Request) {
		if r.Method != http.MethodGet ||
			r.URL.Path != runtimeversions.VersionPath ||
			r.Header.Get("Authorization") != "Bearer "+token ||
			r.Header.Get("Accept") != "application/json" {
			badRequests.Add(1)
		}
	}

	unavailable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkRequest(r)
		unavailableCalls.Add(1)
		http.Error(w, "agent-cloud unavailable", http.StatusServiceUnavailable)
	}))
	defer unavailable.Close()

	var mu sync.Mutex
	liveStatus := http.StatusOK
	livePayload := `{"agent_version":"1.20.0","dsh_version":"0.2.2-rc.2"}`
	var liveCalls atomic.Int64
	var failedResponses atomic.Int64
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkRequest(r)
		liveCalls.Add(1)
		mu.Lock()
		status, body := liveStatus, livePayload
		mu.Unlock()
		if status != http.StatusOK {
			failedResponses.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer live.Close()

	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATABASE_URL", testDatabaseURL)
	t.Setenv("AGENTHUB_DSH_RECLAIM_INTERVAL_SEC", "1")
	// The second target carries a trailing slash; New must normalize it away.
	t.Setenv("AGENTHUB_DSH_RECLAIM_TARGETS", unavailable.URL+","+live.URL+"/")
	t.Setenv("AGENTHUB_DSH_RECLAIM_TOKEN_FILE", tokenPath)
	t.Setenv("AGENTHUB_DSH_RECLAIM_TIMEOUT_SEC", "2")
	t.Setenv("AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC", "1")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if !cfg.RuntimeVersionEnabled() {
		t.Fatal("runtime version polling should be enabled by the environment")
	}
	svc, err := runtimeversions.New(runtimeversions.Options{
		Interval:  cfg.RuntimeVersionInterval,
		Timeout:   cfg.DshReclaimTimeout,
		Targets:   cfg.DshReclaimTargets,
		TokenFile: cfg.DshReclaimTokenFile,
	})
	if err != nil {
		t.Fatalf("runtimeversions.New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		svc.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("runtime version scheduler did not stop after its context was cancelled")
		}
	})

	h := newHarnessWith(t, func(d *handlers.Deps) {
		d.RuntimeVersions = svc
	})

	type healthTarget struct {
		AgentVersion string `json:"agentVersion"`
		DshVersion   string `json:"dshVersion"`
		UpdatedAt    string `json:"updatedAt"`
		Stale        bool   `json:"stale"`
	}
	type health struct {
		Status          string `json:"status"`
		AgentVersion    string `json:"agentVersion"`
		DshVersion      string `json:"dshVersion"`
		UpdatedAt       string `json:"updatedAt"`
		Stale           bool   `json:"stale"`
		Mixed           bool   `json:"mixed"`
		RuntimeVersions struct {
			UpdatedAt string                  `json:"updatedAt"`
			Stale     bool                    `json:"stale"`
			Mixed     bool                    `json:"mixed"`
			Targets   map[string]healthTarget `json:"targets"`
		} `json:"runtimeVersions"`
	}
	waitHealth := func(wantAgent, wantDsh string) health {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			var body health
			res := h.getJSON("/healthz", &body)
			if res.StatusCode != http.StatusOK {
				t.Fatalf("/healthz status = %d, want 200", res.StatusCode)
			}
			if body.Status != "ok" {
				t.Fatalf("/healthz status field = %q, want ok", body.Status)
			}
			if body.AgentVersion == wantAgent && body.DshVersion == wantDsh {
				if body.UpdatedAt == "" || body.RuntimeVersions.UpdatedAt == "" || body.Stale || body.RuntimeVersions.Stale || body.UpdatedAt != body.RuntimeVersions.UpdatedAt {
					t.Fatalf("/healthz runtimeVersions freshness = %+v top-level %q, want a fresh updatedAt", body.RuntimeVersions, body.UpdatedAt)
				}
				target, ok := body.RuntimeVersions.Targets[strings.TrimRight(live.URL, "/")]
				if !ok || target.AgentVersion != wantAgent || target.DshVersion != wantDsh || target.UpdatedAt == "" {
					t.Fatalf("/healthz runtimeVersions targets = %+v, want live target %s", body.RuntimeVersions.Targets, live.URL)
				}
				return body
			}
			if time.Now().After(deadline) {
				t.Fatalf("/healthz agent/dsh = %q/%q, want %q/%q",
					body.AgentVersion, body.DshVersion, wantAgent, wantDsh)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	waitHealth("1.20.0", "0.2.2-rc.2")
	if got := unavailableCalls.Load(); got == 0 {
		t.Fatal("the unavailable target was never polled")
	}
	if got := liveCalls.Load(); got == 0 {
		t.Fatal("the live target was never polled")
	}

	// Flip the live target to 503: the poller must keep serving the last good
	// values through /healthz instead of blanking them out.
	mu.Lock()
	liveStatus = http.StatusServiceUnavailable
	livePayload = `{"code":"service_unavailable"}`
	mu.Unlock()
	deadline := time.Now().Add(5 * time.Second)
	for failedResponses.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the live target never received a failing tick")
		}
		time.Sleep(20 * time.Millisecond)
	}
	kept := waitHealth("1.20.0", "0.2.2-rc.2")

	// A later successful tick replaces both versions.
	mu.Lock()
	liveStatus = http.StatusOK
	livePayload = `{"agent_version":"1.21.0","dsh_version":"0.3.0"}`
	mu.Unlock()
	updated := waitHealth("1.21.0", "0.3.0")
	if updated.Status != "ok" || kept.AgentVersion == updated.AgentVersion {
		t.Fatalf("health did not update: kept=%+v updated=%+v", kept, updated)
	}

	if got := badRequests.Load(); got != 0 {
		t.Fatalf("agent-cloud stubs received %d malformed version requests", got)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runtime version scheduler did not stop after its context was cancelled")
	}
}
