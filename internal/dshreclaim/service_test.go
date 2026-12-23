package dshreclaim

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
	for calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not stop after context cancellation")
	}
	if calls.Load() < 2 {
		t.Fatal("scheduler did not tick more than once")
	}
}

func TestRunOnceSkipsOverlappingPass(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		close(entered)
		<-release
		_, _ = w.Write([]byte(`{"idle_sessions":0,"containers_removed":0,"volumes_removed":0,"failures":0}`))
	}))
	defer server.Close()

	svc, err := New(Options{
		Interval:  time.Second,
		Timeout:   time.Second,
		Targets:   []string{server.URL},
		TokenFile: tokenFile(t, "t"),
	})
	if err != nil {
		t.Fatal(err)
	}

	first := make(chan []Result, 1)
	go func() {
		first <- svc.RunOnce(context.Background())
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("first pass never reached the target")
	}

	if second := svc.RunOnce(context.Background()); second != nil {
		t.Fatalf("overlapping pass = %+v, want nil (skipped)", second)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls while first pass is in flight = %d, want 1", got)
	}

	close(release)
	select {
	case results := <-first:
		if len(results) != 1 || !results[0].OK {
			t.Fatalf("first pass results = %+v", results)
		}
	case <-time.After(time.Second):
		t.Fatal("first pass never finished")
	}
}

func TestRunOnceDoesNothingWithCancelledContext(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
	}))
	defer server.Close()

	svc, err := New(Options{
		Interval:  time.Second,
		Timeout:   time.Second,
		Targets:   []string{server.URL},
		TokenFile: tokenFile(t, "t"),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if results := svc.RunOnce(ctx); len(results) != 0 {
		t.Fatalf("cancelled pass results = %+v, want none", results)
	}
	if calls.Load() != 0 {
		t.Fatalf("cancelled pass made %d calls, want 0", calls.Load())
	}
}

func TestRunOnceReportsTransportAndResponseErrors(t *testing.T) {
	token := tokenFile(t, "secret")

	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := closed.URL
	closed.Close()

	truncated := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 64\r\nConnection: close\r\n\r\n{\"idle_sessions\":1")
		_ = buf.Flush()
		_ = conn.Close()
	}))
	defer truncated.Close()

	malformed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"idle_sessions":`))
	}))
	defer malformed.Close()

	plainError := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "maintenance window\n", http.StatusServiceUnavailable)
	}))
	defer plainError.Close()

	full := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"idle_sessions":4,"containers_removed":5,"volumes_removed":6,"failures":7}`))
	}))
	defer full.Close()

	cases := []struct {
		name       string
		target     string
		wantStatus int
		wantOK     bool
		wantErr    string
	}{
		{name: "transport error", target: closedURL, wantStatus: 0, wantOK: false, wantErr: "connect"},
		{name: "truncated response", target: truncated.URL, wantStatus: http.StatusOK, wantOK: false, wantErr: "read agent response"},
		{name: "malformed json", target: malformed.URL, wantStatus: http.StatusOK, wantOK: false, wantErr: "decode agent response"},
		{name: "plain text error", target: plainError.URL, wantStatus: http.StatusServiceUnavailable, wantOK: false, wantErr: "agent returned status 503: maintenance window"},
		{name: "success counters", target: full.URL, wantStatus: http.StatusOK, wantOK: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, err := New(Options{
				Interval:  time.Second,
				Timeout:   time.Second,
				Targets:   []string{tc.target},
				TokenFile: token,
			})
			if err != nil {
				t.Fatal(err)
			}
			results := svc.RunOnce(context.Background())
			if len(results) != 1 {
				t.Fatalf("results = %+v, want one", results)
			}
			got := results[0]
			if got.OK != tc.wantOK || got.Status != tc.wantStatus {
				t.Fatalf("result = %+v, want ok=%v status=%d", got, tc.wantOK, tc.wantStatus)
			}
			if tc.wantErr != "" && !strings.Contains(strings.ToLower(got.Err), tc.wantErr) {
				t.Fatalf("err = %q, want substring %q", got.Err, tc.wantErr)
			}
			if tc.wantOK {
				want := Report{IdleSessions: 4, ContainersRemoved: 5, VolumesRemoved: 6, Failures: 7}
				if got.Report != want {
					t.Fatalf("report = %+v, want %+v", got.Report, want)
				}
			}
		})
	}
}

func TestDefaultClientDoesNotFollowRedirects(t *testing.T) {
	var followed atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		followed.Add(1)
		_, _ = w.Write([]byte(`{"idle_sessions":0,"containers_removed":0,"volumes_removed":0,"failures":0}`))
	}))
	defer destination.Close()

	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL+ReclaimPath, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()

	svc, err := New(Options{
		Interval:  time.Second,
		Timeout:   time.Second,
		Targets:   []string{redirect.URL},
		TokenFile: tokenFile(t, "t"),
	})
	if err != nil {
		t.Fatal(err)
	}
	results := svc.RunOnce(context.Background())
	if len(results) != 1 || results[0].OK || results[0].Status != http.StatusTemporaryRedirect {
		t.Fatalf("redirect result = %+v, want the 307 response without following", results)
	}
	if !strings.Contains(results[0].Err, "agent returned status 307") {
		t.Fatalf("redirect error = %q", results[0].Err)
	}
	if followed.Load() != 0 {
		t.Fatalf("redirect destination was followed %d times, want 0", followed.Load())
	}
}

func TestTargetsReturnsDefensiveCopyAndAcceptsHTTPS(t *testing.T) {
	svc, err := New(Options{
		Interval: time.Second,
		Timeout:  time.Second,
		Targets: []string{
			" https://agent-b.local/ ",
			"https://agent-b.local",
			"https://agent-a.local/",
		},
		TokenFile: tokenFile(t, "t"),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"https://agent-b.local", "https://agent-a.local"}
	got := svc.Targets()
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("Targets() = %v, want %v", got, want)
	}
	got[0] = "https://mutated"
	got = append(got, "https://extra")
	again := svc.Targets()
	if len(again) != len(want) || again[0] != want[0] || again[1] != want[1] {
		t.Fatalf("mutating the returned slice changed the service: %v", again)
	}
}

func TestNewRejectsInvalidOptions(t *testing.T) {
	valid := tokenFile(t, "secret")
	base := func() Options {
		return Options{
			Interval:  time.Second,
			Timeout:   time.Second,
			Targets:   []string{"https://agent-a.local"},
			TokenFile: valid,
		}
	}
	cases := []struct {
		name   string
		mutate func(*Options)
		want   string
	}{
		{name: "zero interval", mutate: func(o *Options) { o.Interval = 0 }, want: "interval"},
		{name: "negative interval", mutate: func(o *Options) { o.Interval = -time.Second }, want: "interval"},
		{name: "zero timeout", mutate: func(o *Options) { o.Timeout = 0 }, want: "timeout"},
		{name: "negative timeout", mutate: func(o *Options) { o.Timeout = -time.Second }, want: "timeout"},
		{name: "no targets", mutate: func(o *Options) { o.Targets = nil }, want: "target"},
		{name: "blank targets", mutate: func(o *Options) { o.Targets = []string{"   "} }, want: "target"},
		{name: "empty token file path", mutate: func(o *Options) { o.TokenFile = "" }, want: "token file"},
		{name: "blank token file path", mutate: func(o *Options) { o.TokenFile = "   " }, want: "token file"},
		{name: "missing token file", mutate: func(o *Options) { o.TokenFile = filepath.Join(t.TempDir(), "missing") }, want: "token file"},
		{name: "token file is a directory", mutate: func(o *Options) { o.TokenFile = t.TempDir() }, want: "is a directory"},
		{name: "multiline token", mutate: func(o *Options) { o.TokenFile = tokenFile(t, "line1\nline2") }, want: "one line"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := base()
			tc.mutate(&opts)
			_, err := New(opts)
			if err == nil {
				t.Fatal("invalid options were accepted")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.want)
			}
		})
	}
	if _, err := New(Options{
		Interval: time.Second, Timeout: time.Second,
		Targets: []string{"https://agent.local"}, TokenFile: valid,
	}); err != nil {
		t.Fatalf("valid options rejected: %v", err)
	}
}

func TestNewRejectsUnsafeOrMissingConfig(t *testing.T) {
	valid := tokenFile(t, "secret")
	for _, target := range []string{
		"agent:8080",
		"ftp://agent.local",
		"https://user:pass@agent.local",
		"https://agent.local/?x=1",
		"https://agent.local/#frag",
		// The admin bearer must never cross the network in plaintext (v19-N3).
		"http://agent.local",
		"http://192.168.1.10:3000",
		"   ",
	} {
		if err := ValidateTarget(target); err == nil {
			t.Fatalf("ValidateTarget(%q) accepted", target)
		}
	}
	for _, target := range []string{
		"http://127.0.0.1:8080",
		"http://localhost:8080",
		"http://[::1]:8080",
	} {
		if err := ValidateTarget(target); err != nil {
			t.Fatalf("ValidateTarget(%q) rejected loopback: %v", target, err)
		}
	}
	if _, err := New(Options{
		Interval: time.Second, Timeout: time.Second,
		Targets: []string{"https://agent.local"}, TokenFile: filepath.Join(t.TempDir(), "missing"),
	}); err == nil {
		t.Fatal("missing token file was accepted")
	}
	if _, err := New(Options{
		Interval: time.Second, Timeout: time.Second,
		Targets: []string{"https://agent.local"}, TokenFile: tokenFile(t, " "),
	}); err == nil {
		t.Fatal("empty token was accepted")
	}
	svc, err := New(Options{
		Interval: time.Second, Timeout: time.Second,
		Targets: []string{"https://agent-a.local/", "https://agent-a.local"}, TokenFile: valid,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := svc.Targets(); len(got) != 1 || got[0] != "https://agent-a.local" {
		t.Fatalf("targets were not normalized/deduplicated: %v", got)
	}
}
