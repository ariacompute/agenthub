// Package dshreclaim schedules dsh sandbox reclaim calls to agent instances.
//
// Scheduling lives here; the actual reclaim runs inside each agent because only
// that process knows which local dsh sessions still have a turn in flight.
package dshreclaim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// ReclaimPath is the admin endpoint exposed by every agent-cloud instance.
const ReclaimPath = "/v1/admin/dsh-sandboxes/reclaim"

// Options configures the scheduler.
type Options struct {
	Interval  time.Duration
	Timeout   time.Duration
	Targets   []string
	TokenFile string
	Client    *http.Client
}

// Report mirrors agent-cloud's reclaim counters.
type Report struct {
	IdleSessions      int `json:"idle_sessions"`
	ContainersRemoved int `json:"containers_removed"`
	VolumesRemoved    int `json:"volumes_removed"`
	Failures          int `json:"failures"`
}

// Result is one target's outcome in a pass.
type Result struct {
	Target string
	OK     bool
	Status int
	Report Report
	Err    string
}

// Service is a single-flight periodic reclaim scheduler.
type Service struct {
	interval time.Duration
	timeout  time.Duration
	targets  []string
	token    string
	client   *http.Client
	passMu   sync.Mutex
}

// New validates options and reads the bearer token from disk once.
func New(opts Options) (*Service, error) {
	if opts.Interval <= 0 {
		return nil, errors.New("dsh reclaim interval must be positive")
	}
	if opts.Timeout <= 0 {
		return nil, errors.New("dsh reclaim timeout must be positive")
	}
	if len(opts.Targets) == 0 {
		return nil, errors.New("dsh reclaim requires at least one target")
	}
	seen := make(map[string]bool, len(opts.Targets))
	targets := make([]string, 0, len(opts.Targets))
	for _, raw := range opts.Targets {
		target := strings.TrimRight(strings.TrimSpace(raw), "/")
		if err := ValidateTarget(target); err != nil {
			return nil, err
		}
		if seen[target] {
			continue
		}
		seen[target] = true
		targets = append(targets, target)
	}
	token, err := ReadTokenFile(opts.TokenFile)
	if err != nil {
		return nil, err
	}
	client := opts.Client
	if client == nil {
		client = &http.Client{
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &Service{
		interval: opts.Interval,
		timeout:  opts.Timeout,
		targets:  targets,
		token:    token,
		client:   client,
	}, nil
}

// ReadTokenFile reads the single-line admin token shared by agent-cloud's
// admin endpoints. Runtime version polling uses the same file as reclaim, so
// the validation lives here rather than being duplicated.
func ReadTokenFile(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("dsh reclaim token file is required")
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("read dsh reclaim token file: %w", err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("dsh reclaim token file %q is a directory, not a regular token file", path)
	}
	rawToken, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read dsh reclaim token file: %w", err)
	}
	token := strings.TrimSpace(string(rawToken))
	if token == "" {
		return "", errors.New("dsh reclaim token file is empty")
	}
	if strings.ContainsAny(token, "\r\n") {
		return "", errors.New("dsh reclaim token must be one line")
	}
	return token, nil
}

// isLoopbackHost reports whether a target stays on the local machine. Plain
// http is only safe for these hosts: the shared admin bearer never leaves the
// host, so local stubs and dev bridges keep working while a network target
// cannot receive the token in cleartext.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// ValidateTarget accepts a base URL with no embedded credentials or query.
// Non-loopback targets must use https because every call carries the shared
// admin bearer token (v19-N3).
func ValidateTarget(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("dsh reclaim target must be an absolute http(s) URL, got %q", raw)
	}
	if u.User != nil {
		return fmt.Errorf("dsh reclaim target must not embed credentials, got %q", raw)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("dsh reclaim target must be a base URL without query or fragment, got %q", raw)
	}
	if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
		return fmt.Errorf("dsh reclaim target must use https:// for non-loopback hosts (admin bearer would cross the network in plaintext), got %q", raw)
	}
	return nil
}

// Targets returns the validated, deduplicated target list.
func (s *Service) Targets() []string {
	out := make([]string, len(s.targets))
	copy(out, s.targets)
	return out
}

// Run ticks until ctx is cancelled. It does not overlap passes.
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.RunOnce(ctx)
		}
	}
}

// RunOnce calls every target once. A busy pass is skipped rather than stacked.
func (s *Service) RunOnce(ctx context.Context) []Result {
	if !s.passMu.TryLock() {
		slog.Warn("dsh reclaim: previous pass still running; skipping this tick")
		return nil
	}
	defer s.passMu.Unlock()
	results := make([]Result, 0, len(s.targets))
	for _, target := range s.targets {
		if ctx.Err() != nil {
			return results
		}
		res := s.call(ctx, target)
		results = append(results, res)
		if res.OK {
			slog.Info("dsh reclaim: target finished",
				"target", target,
				"idle_sessions", res.Report.IdleSessions,
				"containers_removed", res.Report.ContainersRemoved,
				"volumes_removed", res.Report.VolumesRemoved,
				"failures", res.Report.Failures,
			)
		} else {
			slog.Warn("dsh reclaim: target failed; will retry next tick",
				"target", target, "status", res.Status, "error", res.Err)
		}
	}
	return results
}

func (s *Service) call(parent context.Context, target string) Result {
	ctx, cancel := context.WithTimeout(parent, s.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target+ReclaimPath, nil)
	if err != nil {
		return Result{Target: target, Err: err.Error()}
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return Result{Target: target, Err: err.Error()}
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			slog.Debug("dsh reclaim: close response", "error", err)
		}
	}()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	res := Result{Target: target, Status: resp.StatusCode}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		res.Err = fmt.Sprintf("agent returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		return res
	}
	if readErr != nil {
		res.Err = fmt.Sprintf("read agent response: %v", readErr)
		return res
	}
	if err := json.Unmarshal(body, &res.Report); err != nil {
		res.Err = fmt.Sprintf("decode agent response: %v", err)
		return res
	}
	res.OK = true
	return res
}
