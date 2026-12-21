package runtimeversions

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := Options{Interval: time.Minute, Timeout: time.Second, Targets: []string{"http://agent.local"}, TokenFile: valid}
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
		Targets:   []string{"http://agent.local/", "http://agent.local"},
		TokenFile: tokenFile(t, "secret-token"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Targets(); len(got) != 1 || got[0] != "http://agent.local" {
		t.Fatalf("targets = %v", got)
	}
}
