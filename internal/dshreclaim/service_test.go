package dshreclaim

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func tokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunOnceCallsEveryTargetAndIsolatesFailure(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{}
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != ReclaimPath {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		mu.Lock()
		seen["ok"] = r.Header.Get("Authorization")
		mu.Unlock()
		_, _ = w.Write([]byte(`{"idle_sessions":2,"containers_removed":3,"volumes_removed":1,"failures":0}`))
	}))
	defer ok.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen["bad"] = r.Header.Get("Authorization")
		mu.Unlock()
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer bad.Close()

	svc, err := New(Options{
		Interval:  time.Second,
		Timeout:   time.Second,
		Targets:   []string{bad.URL, ok.URL},
		TokenFile: tokenFile(t, "secret-token\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	results := svc.RunOnce(context.Background())
	if len(results) != 2 {
		t.Fatalf("results = %d, want 2", len(results))
	}
	if results[0].OK || results[0].Status != http.StatusInternalServerError {
		t.Fatalf("first target should fail: %+v", results[0])
	}
	if !results[1].OK || results[1].Report.IdleSessions != 2 || results[1].Report.VolumesRemoved != 1 {
		t.Fatalf("second target should succeed with counters: %+v", results[1])
	}
	mu.Lock()
	defer mu.Unlock()
	if seen["ok"] != "Bearer secret-token" || seen["bad"] != "Bearer secret-token" {
		t.Fatalf("authorization headers = %#v", seen)
	}
}

func TestRunOnceBoundsEachTargetIndependently(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer slow.Close()
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"idle_sessions":0,"containers_removed":0,"volumes_removed":0,"failures":0}`))
	}))
	defer fast.Close()

	svc, err := New(Options{
		Interval:  time.Second,
		Timeout:   80 * time.Millisecond,
		Targets:   []string{slow.URL, fast.URL},
		TokenFile: tokenFile(t, "t"),
	})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	results := svc.RunOnce(context.Background())
	if time.Since(start) > time.Second {
		t.Fatalf("pass took too long: %s", time.Since(start))
	}
	if len(results) != 2 || results[0].OK || !results[1].OK {
		t.Fatalf("unexpected results: %+v", results)
	}
}

func TestRunStopsWithContext(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"idle_sessions":0,"containers_removed":0,"volumes_removed":0,"failures":0}`))
	}))
	defer server.Close()
	svc, err := New(Options{
		Interval:  10 * time.Millisecond,
		Timeout:   time.Second,
		Targets:   []string{server.URL},
		TokenFile: tokenFile(t, "t"),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		svc.Run(ctx)
		close(done)
	}()
	deadline := time.Now().Add(time.Second)
	for calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not stop after context cancellation")
	}
	if calls.Load() == 0 {
		t.Fatal("scheduler never ran")
	}
}

func TestNewRejectsUnsafeOrMissingConfig(t *testing.T) {
	valid := tokenFile(t, "secret")
	for _, target := range []string{
		"agent:8080",
		"ftp://agent.local",
		"http://user:pass@agent.local",
		"http://agent.local/?x=1",
	} {
		if err := ValidateTarget(target); err == nil {
			t.Fatalf("ValidateTarget(%q) accepted", target)
		}
	}
	if _, err := New(Options{
		Interval: time.Second, Timeout: time.Second,
		Targets: []string{"http://agent.local"}, TokenFile: filepath.Join(t.TempDir(), "missing"),
	}); err == nil {
		t.Fatal("missing token file was accepted")
	}
	if _, err := New(Options{
		Interval: time.Second, Timeout: time.Second,
		Targets: []string{"http://agent.local"}, TokenFile: tokenFile(t, " "),
	}); err == nil {
		t.Fatal("empty token was accepted")
	}
	svc, err := New(Options{
		Interval: time.Second, Timeout: time.Second,
		Targets: []string{"http://agent-a.local/", "http://agent-a.local"}, TokenFile: valid,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := svc.Targets(); len(got) != 1 || got[0] != "http://agent-a.local" {
		t.Fatalf("targets were not normalized/deduplicated: %v", got)
	}
}
