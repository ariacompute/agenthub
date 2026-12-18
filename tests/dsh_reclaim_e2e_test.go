package tests

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"agenthub/internal/config"
	"agenthub/internal/dshreclaim"
)

// TestE2EDshReclaimSchedulerDrivesAgentInstances is the wire-level half of the
// reclaim feature: environment -> config.Load -> dshreclaim.New -> Run, with
// real HTTP calls to two loopback agent stubs. One agent is healthy from the
// first tick, the other answers 503 once and must be retried on the next tick;
// both must receive the configured bearer token on the admin reclaim path, and
// the scheduler must stop when its context is cancelled.
func TestE2EDshReclaimSchedulerDrivesAgentInstances(t *testing.T) {
	const token = "e2e-reclaim-admin-key"
	var healthyCalls atomic.Int64
	var recoveringCalls atomic.Int64
	var badRequests atomic.Int64

	checkRequest := func(r *http.Request) {
		if r.Method != http.MethodPost ||
			r.URL.Path != dshreclaim.ReclaimPath ||
			r.Header.Get("Authorization") != "Bearer "+token ||
			r.Header.Get("Accept") != "application/json" {
			badRequests.Add(1)
		}
	}

	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkRequest(r)
		healthyCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"idle_sessions":2,"containers_removed":1,"volumes_removed":1,"failures":0}`))
	}))
	defer healthy.Close()

	recovering := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkRequest(r)
		if recoveringCalls.Add(1) == 1 {
			http.Error(w, "reclaim endpoint starting", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"idle_sessions":0,"containers_removed":0,"volumes_removed":0,"failures":1}`))
	}))
	defer recovering.Close()

	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATABASE_URL", "postgres://agenthub:agenthub@localhost:5434/agenthub")
	t.Setenv("AGENTHUB_DSH_RECLAIM_INTERVAL_SEC", "1")
	// The first target carries a trailing slash; New must normalize it away.
	t.Setenv("AGENTHUB_DSH_RECLAIM_TARGETS", healthy.URL+"/,"+recovering.URL)
	t.Setenv("AGENTHUB_DSH_RECLAIM_TOKEN_FILE", tokenPath)
	t.Setenv("AGENTHUB_DSH_RECLAIM_TIMEOUT_SEC", "2")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if !cfg.DshReclaimEnabled() {
		t.Fatal("reclaim should be enabled by the environment")
	}
	svc, err := dshreclaim.New(dshreclaim.Options{
		Interval:  cfg.DshReclaimInterval,
		Timeout:   cfg.DshReclaimTimeout,
		Targets:   cfg.DshReclaimTargets,
		TokenFile: cfg.DshReclaimTokenFile,
	})
	if err != nil {
		t.Fatalf("dshreclaim.New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		svc.Run(ctx)
		close(done)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for (healthyCalls.Load() < 2 || recoveringCalls.Load() < 2) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if healthyCalls.Load() < 2 || recoveringCalls.Load() < 2 {
		cancel()
		<-done
		t.Fatalf("scheduler calls healthy=%d recovering=%d, want at least two ticks each",
			healthyCalls.Load(), recoveringCalls.Load())
	}
	if got := badRequests.Load(); got != 0 {
		cancel()
		<-done
		t.Fatalf("targets received %d malformed reclaim requests", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler did not stop after its context was cancelled")
	}
}
