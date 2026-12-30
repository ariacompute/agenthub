package runtimeversions

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func tokenFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func newService(t *testing.T, handler http.Handler) *Service {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	s, err := New(Options{
		Interval:  time.Hour,
		Timeout:   time.Second,
		Targets:   []string{srv.URL},
		TokenFile: tokenFile(t, "secret-token\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestNilServiceReturnsEmptySnapshot(t *testing.T) {
	var s *Service
	var source Source = s
	if got := source.Snapshot(); got.AgentVersion != "" || got.DshVersion != "" {
		t.Fatalf("nil service snapshot = %+v", got)
	}
}

func TestRunOnceCachesSnapshot(t *testing.T) {
	var gotAuth string
	s := newService(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != VersionPath {
			t.Errorf("path = %q, want %q", r.URL.Path, VersionPath)
		}
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"agent_version":"1.20.0","dsh_version":"0.2.2-rc.2"}`))
	}))

	if got := s.Snapshot(); got.AgentVersion != "" || got.DshVersion != "" {
		t.Fatalf("snapshot before first poll = %+v", got)
	}
	results := s.RunOnce(context.Background())
	if len(results) != 1 || !results[0].OK {
		t.Fatalf("results = %+v", results)
	}
	if gotAuth != "Bearer secret-token" {
		t.Fatalf("authorization = %q", gotAuth)
	}
	snap := s.Snapshot()
	if snap.AgentVersion != "1.20.0" || snap.DshVersion != "0.2.2-rc.2" {
		t.Fatalf("snapshot = %+v", snap)
	}
	if snap.UpdatedAt.IsZero() {
		t.Fatal("snapshot has no UpdatedAt")
	}
}

func TestFailedPollKeepsLastGoodSnapshot(t *testing.T) {
	status := http.StatusOK
	s := newService(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		_, _ = w.Write([]byte(`{"agent_version":"1.20.0","dsh_version":"0.3.0"}`))
	}))

	if results := s.RunOnce(context.Background()); len(results) != 1 || !results[0].OK {
		t.Fatalf("first poll = %+v", results)
	}
	first := s.Snapshot()
	status = http.StatusServiceUnavailable
	if results := s.RunOnce(context.Background()); len(results) != 1 || results[0].OK {
		t.Fatalf("second poll = %+v", results)
	}
	got := s.Snapshot()
	if got.AgentVersion != first.AgentVersion || got.DshVersion != first.DshVersion || !got.UpdatedAt.Equal(first.UpdatedAt) {
		t.Fatalf("snapshot changed after failure: %+v -> %+v", first, got)
	}
}

func TestRunOnceRejectsMalformedPayloads(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{name: "bad json", body: "not json"},
		{name: "missing agent version", body: `{"dsh_version":"0.3.0"}`},
		{name: "whitespace agent version", body: `{"agent_version":"   ","dsh_version":"0.3.0"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newService(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			results := s.RunOnce(context.Background())
			if len(results) != 1 || results[0].OK || results[0].Err == "" {
				t.Fatalf("results = %+v", results)
			}
			if got := s.Snapshot(); got.AgentVersion != "" {
				t.Fatalf("malformed payload was cached: %+v", got)
			}
		})
	}
}

func TestNewRejectsBadOptions(t *testing.T) {
	valid := tokenFile(t, "secret-token")
	cases := []struct {
		name   string
		mutate func(*Options)
	}{
		{name: "zero interval", mutate: func(o *Options) { o.Interval = 0 }},
		{name: "zero timeout", mutate: func(o *Options) { o.Timeout = 0 }},
		{name: "no targets", mutate: func(o *Options) { o.Targets = nil }},
		{name: "bad target", mutate: func(o *Options) { o.Targets = []string{"ftp://agent.local"} }},
		{name: "multiline token", mutate: func(o *Options) { o.TokenFile = tokenFile(t, "a\nb") }},
		{name: "blank token", mutate: func(o *Options) { o.TokenFile = tokenFile(t, " \n\t") }},
		{name: "missing token", mutate: func(o *Options) { o.TokenFile = filepath.Join(t.TempDir(), "missing") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := Options{Interval: time.Minute, Timeout: time.Second, Targets: []string{"https://agent.local"}, TokenFile: valid}
			tc.mutate(&opts)
			if _, err := New(opts); err == nil {
				t.Fatal("New accepted invalid options")
			}
		})
	}
}

func TestTargetsAreDeduplicated(t *testing.T) {
	s, err := New(Options{
		Interval:  time.Minute,
		Timeout:   time.Second,
		Targets:   []string{" https://agent.local/ ", "https://agent.local"},
		TokenFile: tokenFile(t, "secret-token"),
	})
	if err != nil {
		t.Fatal(err)
	}
	got := s.Targets()
	if len(got) != 1 || got[0] != "https://agent.local" {
		t.Fatalf("targets = %v", got)
	}
	got[0] = "mutated"
	if fresh := s.Targets(); len(fresh) != 1 || fresh[0] != "https://agent.local" {
		t.Fatalf("Targets did not return a copy: %v", fresh)
	}
}

func TestRunOnceSkipsAnOverlappingPass(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()

	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		_, _ = w.Write([]byte(`{"agent_version":"1.20.0","dsh_version":"0.2.2-rc.2"}`))
	}))
	defer srv.Close()
	s, err := New(Options{
		Interval:  time.Minute,
		Timeout:   5 * time.Second,
		Targets:   []string{srv.URL},
		TokenFile: tokenFile(t, "secret-token"),
	})
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan []Result, 1)
	go func() { done <- s.RunOnce(context.Background()) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first pass never reached the target")
	}
	if got := s.RunOnce(context.Background()); len(got) != 0 {
		t.Fatalf("overlapping pass = %+v, want it skipped", got)
	}
	unblock()
	results := <-done
	if len(results) != 1 || !results[0].OK || results[0].Snapshot.AgentVersion != "1.20.0" {
		t.Fatalf("first pass = %+v", results)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("target calls = %d, want 1", got)
	}
}

func TestRunPollsAtStartupAndUntilContextCancellation(t *testing.T) {
	var calls atomic.Int64
	reached := make(chan struct{}, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) >= 2 {
			select {
			case reached <- struct{}{}:
			default:
			}
		}
		_, _ = w.Write([]byte(`{"agent_version":"1.20.0"}`))
	}))
	defer srv.Close()
	s, err := New(Options{
		Interval:  10 * time.Millisecond,
		Timeout:   time.Second,
		Targets:   []string{srv.URL},
		TokenFile: tokenFile(t, "secret-token"),
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.Run(ctx)
		close(done)
	}()
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		cancel()
		<-done
		t.Fatalf("scheduler calls = %d, want at least two ticks", calls.Load())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler did not stop after its context was cancelled")
	}
	stopped := calls.Load()
	time.Sleep(50 * time.Millisecond)
	if after := calls.Load(); after != stopped {
		t.Fatalf("scheduler kept polling after cancellation: %d -> %d", stopped, after)
	}
}

func TestRunOnceSkipsTargetsWhenContextIsAlreadyCancelled(t *testing.T) {
	var calls atomic.Int64
	s := newService(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"agent_version":"1.20.0"}`))
	}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if results := s.RunOnce(ctx); len(results) != 0 {
		t.Fatalf("results = %+v, want none", results)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("calls = %d, want 0", got)
	}
}

func TestRunOnceIsolatesATimedOutTarget(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer slow.Close()
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"agent_version":"1.20.0","dsh_version":"0.2.2-rc.2"}`))
	}))
	defer healthy.Close()
	s, err := New(Options{
		Interval:  time.Minute,
		Timeout:   100 * time.Millisecond,
		Targets:   []string{slow.URL, healthy.URL},
		TokenFile: tokenFile(t, "secret-token"),
	})
	if err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	results := s.RunOnce(context.Background())
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("pass took %v; one slow target blocked the others", elapsed)
	}
	if len(results) != 2 {
		t.Fatalf("results = %+v, want one per target", results)
	}
	if results[0].OK || results[0].Target != strings.TrimRight(slow.URL, "/") || results[0].Err == "" {
		t.Fatalf("slow target result = %+v", results[0])
	}
	if !results[1].OK || results[1].Target != strings.TrimRight(healthy.URL, "/") {
		t.Fatalf("healthy target result = %+v", results[1])
	}
	if snap := s.Snapshot(); snap.AgentVersion != "1.20.0" || snap.DshVersion != "0.2.2-rc.2" {
		t.Fatalf("snapshot = %+v", snap)
	}
}

func TestRunOnceReportsNonSuccessStatus(t *testing.T) {
	s := newService(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("agent-cloud is warming up\n"))
	}))
	results := s.RunOnce(context.Background())
	if len(results) != 1 || results[0].OK || results[0].Status != http.StatusServiceUnavailable {
		t.Fatalf("results = %+v", results)
	}
	if !strings.Contains(results[0].Err, "503") || !strings.Contains(results[0].Err, "agent-cloud is warming up") {
		t.Fatalf("error = %q, want status and body", results[0].Err)
	}
	if snap := s.Snapshot(); snap.AgentVersion != "" || snap.DshVersion != "" {
		t.Fatalf("failed response was cached: %+v", snap)
	}
}

func TestRunOnceTrimsVersionsAndAllowsMissingDsh(t *testing.T) {
	cases := []struct {
		name  string
		body  string
		agent string
		dsh   string
	}{
		{name: "trims both", body: `{"agent_version":"  1.20.0  ","dsh_version":" 0.2.2-rc.2 "}`, agent: "1.20.0", dsh: "0.2.2-rc.2"},
		{name: "missing dsh", body: `{"agent_version":"1.20.0"}`, agent: "1.20.0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newService(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			results := s.RunOnce(context.Background())
			if len(results) != 1 || !results[0].OK {
				t.Fatalf("results = %+v", results)
			}
			snap := s.Snapshot()
			if snap.AgentVersion != tc.agent || snap.DshVersion != tc.dsh {
				t.Fatalf("snapshot = %+v, want %q/%q", snap, tc.agent, tc.dsh)
			}
			if results[0].Snapshot != snap {
				t.Fatalf("result snapshot = %+v, cache = %+v", results[0].Snapshot, snap)
			}
		})
	}
}

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("body read failed") }
func (failingBody) Close() error             { return nil }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRunOnceReportsResponseReadErrors(t *testing.T) {
	var got *http.Request
	s, err := New(Options{
		Interval:  time.Minute,
		Timeout:   time.Second,
		Targets:   []string{"https://agent.local"},
		TokenFile: tokenFile(t, "secret-token"),
		Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			got = r
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(failingBody{}),
			}, nil
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	results := s.RunOnce(context.Background())
	if len(results) != 1 || results[0].OK || results[0].Status != http.StatusOK {
		t.Fatalf("results = %+v", results)
	}
	if !strings.Contains(results[0].Err, "read agent response") || !strings.Contains(results[0].Err, "body read failed") {
		t.Fatalf("error = %q, want the read failure", results[0].Err)
	}
	if got == nil || got.URL.Path != VersionPath || got.Header.Get("Authorization") != "Bearer secret-token" || got.Header.Get("Accept") != "application/json" {
		t.Fatalf("request = %+v", got)
	}
	if snap := s.Snapshot(); snap.AgentVersion != "" {
		t.Fatalf("read error cached a snapshot: %+v", snap)
	}
}

func TestSnapshotIsOrderIndependentAndKeepsPerTargetValues(t *testing.T) {
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"agent_version":"1.40.0","dsh_version":"0.5.0"}`))
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"agent_version":"1.41.0","dsh_version":"0.4.0"}`))
	}))
	defer second.Close()

	newWithTargets := func(targets ...string) *Service {
		t.Helper()
		s, err := New(Options{
			Interval:  time.Hour,
			Timeout:   time.Second,
			Targets:   targets,
			TokenFile: tokenFile(t, "secret-token"),
		})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	forward := newWithTargets(first.URL, second.URL)
	reverse := newWithTargets(second.URL, first.URL)
	if results := forward.RunOnce(context.Background()); len(results) != 2 || !results[0].OK || !results[1].OK {
		t.Fatalf("forward results = %+v", results)
	}
	if results := reverse.RunOnce(context.Background()); len(results) != 2 || !results[0].OK || !results[1].OK {
		t.Fatalf("reverse results = %+v", results)
	}

	snapA, snapB := forward.Snapshot(), reverse.Snapshot()
	if snapA.AgentVersion != snapB.AgentVersion || snapA.DshVersion != snapB.DshVersion {
		t.Fatalf("snapshot depends on target order: %+v vs %+v", snapA, snapB)
	}
	if !snapA.Mixed || !snapB.Mixed {
		t.Fatalf("disagreeing targets must report Mixed: %+v / %+v", snapA, snapB)
	}
	wantByTarget := map[string][2]string{
		strings.TrimRight(first.URL, "/"):  {"1.40.0", "0.5.0"},
		strings.TrimRight(second.URL, "/"): {"1.41.0", "0.4.0"},
	}
	keys := []string{strings.TrimRight(first.URL, "/"), strings.TrimRight(second.URL, "/")}
	sort.Strings(keys)
	if want := wantByTarget[keys[0]]; snapA.AgentVersion != want[0] || snapA.DshVersion != want[1] {
		t.Fatalf("summary = %q/%q, want lexicographically first target %s = %v",
			snapA.AgentVersion, snapA.DshVersion, keys[0], want)
	}
	perTarget := forward.TargetSnapshots()
	if len(perTarget) != 2 {
		t.Fatalf("per-target snapshots = %+v, want 2", perTarget)
	}
	for target, want := range wantByTarget {
		got, ok := perTarget[target]
		if !ok || got.AgentVersion != want[0] || got.DshVersion != want[1] {
			t.Fatalf("target %s snapshot = %+v, want %v", target, got, want)
		}
		if got.UpdatedAt.IsZero() || got.Stale {
			t.Fatalf("target %s freshness = %+v", target, got)
		}
	}
	perTarget[keys[0]] = Snapshot{AgentVersion: "mutated"}
	if again := forward.TargetSnapshots(); again[keys[0]].AgentVersion == "mutated" {
		t.Fatal("TargetSnapshots did not return a copy")
	}
	var nilService *Service
	if got := nilService.TargetSnapshots(); len(got) != 0 {
		t.Fatalf("nil TargetSnapshots = %+v, want empty", got)
	}
}

func TestSnapshotMarksStaleValuesAfterTwoIntervals(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"agent_version":"1.20.0","dsh_version":"0.3.0"}`))
	}))
	defer srv.Close()
	s, err := New(Options{
		Interval:  time.Hour,
		Timeout:   time.Second,
		Targets:   []string{srv.URL},
		TokenFile: tokenFile(t, "secret-token"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot(); got.Stale || !got.UpdatedAt.IsZero() {
		t.Fatalf("empty snapshot = %+v, want not stale", got)
	}
	if results := s.RunOnce(context.Background()); len(results) != 1 || !results[0].OK {
		t.Fatalf("poll = %+v", results)
	}
	fresh := s.Snapshot()
	if fresh.Stale || fresh.UpdatedAt.IsZero() {
		t.Fatalf("fresh snapshot = %+v", fresh)
	}
	// Age the cached answer past two poll intervals: the last good value is
	// still returned, but marked stale both in the summary and per target.
	s.mu.Lock()
	for target, snap := range s.snapshots {
		snap.UpdatedAt = time.Now().Add(-3 * time.Hour)
		s.snapshots[target] = snap
	}
	s.mu.Unlock()
	stale := s.Snapshot()
	if !stale.Stale || stale.AgentVersion != "1.20.0" || stale.DshVersion != "0.3.0" {
		t.Fatalf("stale snapshot = %+v, want last good value marked stale", stale)
	}
	for target, snap := range s.TargetSnapshots() {
		if !snap.Stale || snap.UpdatedAt.IsZero() {
			t.Fatalf("target %s stale snapshot = %+v", target, snap)
		}
	}
	if s.Snapshot().Mixed {
		t.Fatal("an all-stale fleet must not be reported as mixed")
	}
}

// v27-N1: every configured target appears in TargetSnapshots even when it
// never answers, and a stale last-good value does not count toward Mixed.
func TestTargetSnapshotsIncludeFailingTargetsAndMixedIgnoresStale(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"agent_version":"1.80.0","dsh_version":"0.9.0"}`))
	}))
	defer good.Close()
	s, err := New(Options{
		Interval:  time.Hour,
		Timeout:   time.Second,
		Targets:   []string{bad.URL, "http://127.0.0.1:1", good.URL},
		TokenFile: tokenFile(t, "secret-token"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if results := s.RunOnce(context.Background()); len(results) != 3 || !results[2].OK {
		t.Fatalf("poll results = %+v", results)
	}
	perTarget := s.TargetSnapshots()
	if len(perTarget) != 3 {
		t.Fatalf("target snapshots = %+v, want all 3 targets", perTarget)
	}
	for _, target := range s.Targets() {
		snap, ok := perTarget[target]
		if !ok {
			t.Fatalf("target %s missing from TargetSnapshots", target)
		}
		if target == good.URL && (snap.AgentVersion != "1.80.0" || snap.Stale) {
			t.Fatalf("healthy target snapshot = %+v", snap)
		}
		if target != good.URL && (snap.AgentVersion != "" || snap.Stale || !snap.UpdatedAt.IsZero()) {
			t.Fatalf("failed target snapshot = %+v, want empty", snap)
		}
	}
	if snap := s.Snapshot(); snap.Mixed || snap.AgentVersion != "1.80.0" {
		t.Fatalf("summary with one healthy target = %+v, want mixed=false", snap)
	}

	// Two fresh disagreeing targets are mixed; aging one past two intervals
	// clears mixed so stale values cannot masquerade as a mixed fleet.
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"agent_version":"1.40.0","dsh_version":"0.5.0"}`))
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"agent_version":"1.41.0","dsh_version":"0.4.0"}`))
	}))
	defer second.Close()
	mixed, err := New(Options{
		Interval:  time.Hour,
		Timeout:   time.Second,
		Targets:   []string{first.URL, second.URL},
		TokenFile: tokenFile(t, "secret-token"),
	})
	if err != nil {
		t.Fatal(err)
	}
	mixed.RunOnce(context.Background())
	if !mixed.Snapshot().Mixed {
		t.Fatal("fresh disagreeing targets must be mixed")
	}
	mixed.mu.Lock()
	aged := mixed.snapshots[second.URL]
	aged.UpdatedAt = time.Now().Add(-3 * time.Hour)
	mixed.snapshots[second.URL] = aged
	mixed.mu.Unlock()
	if mixed.Snapshot().Mixed {
		t.Fatal("a stale disagreeing target must not make the fleet mixed")
	}
}
