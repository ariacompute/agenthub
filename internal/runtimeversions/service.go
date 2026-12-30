// Package runtimeversions polls agent-cloud instances for the versions that
// are actually running on them and keeps the last good result in memory.
//
// The scheduler follows internal/dshreclaim's shape: one pass at a time, an
// independent timeout per target, and failures that never stop the other
// targets. /healthz reads the cache, so a slow or down agent-cloud cannot
// delay the health probe.
package runtimeversions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"agenthub/internal/dshreclaim"
)

// VersionPath is the admin endpoint every agent-cloud instance exposes.
const VersionPath = "/v1/admin/runtime-version"

// Snapshot is the last successful answer from one agent-cloud instance.
// Stale and Mixed are computed by Service.Snapshot: Stale when the answer is
// older than two poll intervals, Mixed when fresh successful targets disagree.
type Snapshot struct {
	AgentVersion string
	DshVersion   string
	UpdatedAt    time.Time
	Stale        bool
	Mixed        bool
}

// Source is the read-only view handlers need. The interface lets tests inject
// a fixed snapshot without running a scheduler.
type Source interface {
	Snapshot() Snapshot
}

// TargetSource is implemented by Service so /healthz can expose every
// configured target instead of only one summary value.
type TargetSource interface {
	TargetSnapshots() map[string]Snapshot
}

// Options configures the poller. Targets and TokenFile are the same values
// used by dsh reclaim: both point at the agent-cloud admin plane.
type Options struct {
	Interval  time.Duration
	Timeout   time.Duration
	Targets   []string
	TokenFile string
	Client    *http.Client
}

// Result is one target's outcome in a pass.
type Result struct {
	Target   string
	OK       bool
	Status   int
	Snapshot Snapshot
	Err      string
}

// Service is a single-flight periodic poller with an in-memory cache.
type Service struct {
	interval  time.Duration
	timeout   time.Duration
	targets   []string
	token     string
	client    *http.Client
	passMu    sync.Mutex
	mu        sync.RWMutex
	snapshots map[string]Snapshot
	failures  map[string]string
}

// New validates options and reads the admin token once.
func New(opts Options) (*Service, error) {
	if opts.Interval <= 0 {
		return nil, errors.New("runtime version interval must be positive")
	}
	if opts.Timeout <= 0 {
		return nil, errors.New("runtime version timeout must be positive")
	}
	if len(opts.Targets) == 0 {
		return nil, errors.New("runtime version polling requires at least one target")
	}
	seen := make(map[string]bool, len(opts.Targets))
	targets := make([]string, 0, len(opts.Targets))
	for _, raw := range opts.Targets {
		target := strings.TrimRight(strings.TrimSpace(raw), "/")
		if err := dshreclaim.ValidateTarget(target); err != nil {
			return nil, fmt.Errorf("runtime version target: %w", err)
		}
		if seen[target] {
			continue
		}
		seen[target] = true
		targets = append(targets, target)
	}
	token, err := dshreclaim.ReadTokenFile(opts.TokenFile)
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
		interval:  opts.Interval,
		timeout:   opts.Timeout,
		targets:   targets,
		token:     token,
		client:    client,
		snapshots: make(map[string]Snapshot, len(targets)),
		failures:  make(map[string]string, len(targets)),
	}, nil
}

// Targets returns the validated, deduplicated target list.
func (s *Service) Targets() []string {
	out := make([]string, len(s.targets))
	copy(out, s.targets)
	return out
}

// Run polls once at startup, then ticks until ctx is cancelled.
func (s *Service) Run(ctx context.Context) {
	s.RunOnce(ctx)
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
		slog.Warn("runtime versions: previous pass still running; skipping this tick")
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
			slog.Info("runtime versions: target answered",
				"target", target, "agent_version", res.Snapshot.AgentVersion,
				"dsh_version", res.Snapshot.DshVersion)
			s.mu.Lock()
			delete(s.failures, target)
			s.mu.Unlock()
		} else {
			// A persistently unreachable target is represented in TargetSnapshots
			// with an empty value; warn on the first failure (or a changed error)
			// and keep repeat failures at debug so a down fleet does not spam logs.
			s.mu.Lock()
			signature := fmt.Sprintf("%d:%s", res.Status, res.Err)
			changed := s.failures[target] != signature
			if changed {
				s.failures[target] = signature
			}
			s.mu.Unlock()
			if changed {
				slog.Warn("runtime versions: target failed; keeping last good value",
					"target", target, "status", res.Status, "error", res.Err)
			} else {
				slog.Debug("runtime versions: target still failing; keeping last good value",
					"target", target, "status", res.Status, "error", res.Err)
			}
		}
	}
	return results
}

// Snapshot returns a deterministic summary of the cached per-target values.
// The chosen target is the lexicographically first one that has answered, not
// the first configured target, so reordering TARGETS cannot change the answer.
// Mixed is true only when fresh successful targets disagree: a stale last-good
// value is not evidence of a mixed fleet, and an all-down fleet is not mixed.
// Callers that need every instance use TargetSnapshots. Callers hide empty
// versions in the console.
func (s *Service) Snapshot() Snapshot {
	// A nil *Service can reach the interface when polling is disabled: main
	// assigns the typed pointer unconditionally. Treat it as "no value yet".
	if s == nil {
		return Snapshot{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.snapshots) == 0 {
		return Snapshot{}
	}
	targets := make([]string, 0, len(s.snapshots))
	for target := range s.snapshots {
		targets = append(targets, target)
	}
	sort.Strings(targets)
	chosen := s.snapshots[targets[0]]
	distinct := make(map[string]struct{}, len(targets))
	now := time.Now()
	for _, target := range targets {
		snap := s.snapshots[target]
		if snap.AgentVersion == "" || s.isStale(now, snap.UpdatedAt) {
			continue
		}
		distinct[snap.AgentVersion+"\x00"+snap.DshVersion] = struct{}{}
	}
	chosen.Stale = s.isStale(now, chosen.UpdatedAt)
	chosen.Mixed = len(distinct) > 1
	return chosen
}

// TargetSnapshots returns a copy of every configured target's last good value
// with its own freshness flag, keyed by the normalized target base URL. A
// target that has never answered (or is currently failing) is still present
// with empty versions so /healthz never hides part of the fleet.
func (s *Service) TargetSnapshots() map[string]Snapshot {
	if s == nil {
		return make(map[string]Snapshot)
	}
	out := make(map[string]Snapshot, len(s.targets))
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now()
	for _, target := range s.targets {
		snap := s.snapshots[target]
		snap.Stale = s.isStale(now, snap.UpdatedAt)
		out[target] = snap
	}
	return out
}

// isStale marks a value stale once it has missed two whole poll intervals.
// A zero timestamp means no successful answer yet and is not stale.
func (s *Service) isStale(now, updated time.Time) bool {
	if updated.IsZero() {
		return false
	}
	return now.Sub(updated) > 2*s.interval
}

func (s *Service) call(parent context.Context, target string) Result {
	ctx, cancel := context.WithTimeout(parent, s.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target+VersionPath, nil)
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
			slog.Debug("runtime versions: close response", "error", err)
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
	var payload struct {
		AgentVersion string `json:"agent_version"`
		DshVersion   string `json:"dsh_version"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		res.Err = fmt.Sprintf("decode agent response: %v", err)
		return res
	}
	snap := Snapshot{
		AgentVersion: strings.TrimSpace(payload.AgentVersion),
		DshVersion:   strings.TrimSpace(payload.DshVersion),
		UpdatedAt:    time.Now(),
	}
	if snap.AgentVersion == "" {
		res.Err = "agent response has no agent_version"
		return res
	}
	s.mu.Lock()
	s.snapshots[target] = snap
	s.mu.Unlock()
	res.OK = true
	res.Snapshot = snap
	return res
}
