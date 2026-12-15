package hub

// The last reachable statements in the hub: the retention ticker and the write
// failures a resumed peer turn can meet. They are here rather than in
// coverage2_test.go because each one needs a background worker or a remote peer
// rather than a single repository stub.

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"agenthub/internal/a2a"
	"agenthub/internal/adapter"
	"agenthub/internal/httputil"
	"agenthub/internal/registry"
)

// pruneProbe records what the retention worker asked and fails its first call,
// so both the success and the warning branch of the ticker body run.
type pruneProbe struct {
	*stubPushRepo
	mu    sync.Mutex
	calls int
	keep  chan int
}

func newPruneProbe() *pruneProbe {
	return &pruneProbe{stubPushRepo: &stubPushRepo{}, keep: make(chan int, 32)}
}

func (p *pruneProbe) Prune(_ context.Context, keepPerTask int) error {
	p.mu.Lock()
	p.calls++
	call := p.calls
	p.mu.Unlock()
	select {
	case p.keep <- keepPerTask:
	default:
	}
	if call == 1 {
		return errors.New("prune down")
	}
	return nil
}

func TestPushRetentionTickerPrunesAndLogsFailures(t *testing.T) {
	interval := pushPruneInterval
	pushPruneInterval = 5 * time.Millisecond
	t.Cleanup(func() { pushPruneInterval = interval })

	repo := newPruneProbe()
	cfg := testConfig()
	cfg.PushRecordLimit = 7
	h := New(cfg, registry.New(), testOptions(), &MockNotifier{}, Persistence{Pushes: repo})
	t.Cleanup(h.Close)

	// Two ticks: the first Prune fails (warning branch), the second succeeds.
	for i := 0; i < 2; i++ {
		select {
		case keep := <-repo.keep:
			if keep != cfg.PushRecordLimit {
				t.Fatalf("Prune(keep=%d), want the configured cap %d", keep, cfg.PushRecordLimit)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("the retention ticker did not fire (call %d)", i+1)
		}
	}
}

// resumeHubFor wires a hub whose task store is the flaky repository and whose
// only resource is the scripted peer.
func resumeHubFor(t *testing.T, rig *remoteAgent, repo TaskRepository, taskID string) (*Hub, *a2a.Task) {
	t.Helper()
	ctx := context.Background()
	task := a2a.NewTask(taskID, userMessage("ship it"), rig.entry().ID)
	task.Status.State = a2a.TaskStateInputRequired
	if err := repo.Create(ctx, task); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	h := New(testConfig(), registryWith(t, rig.entry()), testOptions(), &MockNotifier{}, Persistence{Tasks: repo})
	t.Cleanup(h.Close)
	return h, task
}

func TestResumePeerReportsRepositoryFailures(t *testing.T) {
	peerFrame := `{"jsonrpc":"2.0","id":"x","result":{"id":"peer-1","contextId":"ctx-1","status":{"state":"completed","message":{"parts":[{"kind":"text","text":"done"}]}}}}`
	errorFrame := `{"jsonrpc":"2.0","id":"x","error":{"code":-32603,"message":"internal_error"}}`
	peer := func(rig *remoteAgent) adapter.PeerTask {
		return adapter.PeerTask{
			ResourceID: rig.entry().ID,
			Endpoint:   rig.server.URL,
			TaskID:     "peer-1",
			ContextID:  "ctx-1",
		}
	}

	t.Run("history after a peer failure", func(t *testing.T) {
		rig := newRemoteAgent(t, func(string, map[string]any) string { return errorFrame })
		repo := newFlakyRepo()
		repo.historyErr = errors.New("history down")
		h, task := resumeHubFor(t, rig, repo, "task-history-peer-error")

		done, got, err := h.resumePeer(context.Background(), task.ID, userMessage("yes"), peer(rig))
		if !done || got != nil {
			t.Fatalf("done = %v task = %+v, want the caller to stop on the refusal", done, got)
		}
		var rpc *a2a.Error
		if !errors.As(err, &rpc) || rpc.Code != a2a.CodeTaskNotFound {
			t.Fatalf("error = %v, want task_not_found because the answer could not be recorded", err)
		}
	})

	t.Run("history after a successful peer turn", func(t *testing.T) {
		rig := newRemoteAgent(t, func(string, map[string]any) string { return peerFrame })
		repo := newFlakyRepo()
		repo.historyErr = errors.New("history down")
		h, task := resumeHubFor(t, rig, repo, "task-history-success")

		done, got, err := h.resumePeer(context.Background(), task.ID, userMessage("yes"), peer(rig))
		if !done || got != nil {
			t.Fatalf("done = %v task = %+v", done, got)
		}
		var rpc *a2a.Error
		if !errors.As(err, &rpc) || rpc.Code != a2a.CodeTaskNotFound {
			t.Fatalf("error = %v, want task_not_found for an unrecorded answer", err)
		}
	})

	t.Run("state transition", func(t *testing.T) {
		rig := newRemoteAgent(t, func(string, map[string]any) string { return peerFrame })
		repo := newFlakyRepo().failTransition(a2a.TaskStateWorking, ErrStateConflict)
		h, task := resumeHubFor(t, rig, repo, "task-state-conflict")

		done, got, err := h.resumePeer(context.Background(), task.ID, userMessage("yes"), peer(rig))
		if !done || got != nil {
			t.Fatalf("done = %v task = %+v", done, got)
		}
		var rpc *a2a.Error
		if !errors.As(err, &rpc) || rpc.Code != a2a.CodeInvalidStateTransition {
			t.Fatalf("error = %v, want invalid_state_transition", err)
		}
	})

	t.Run("artifact write", func(t *testing.T) {
		rig := newRemoteAgent(t, func(string, map[string]any) string { return peerFrame })
		repo := newFlakyRepo()
		repo.artifactErr = errors.New("artifact down")
		h, task := resumeHubFor(t, rig, repo, "task-artifact-down")

		done, got, err := h.resumePeer(context.Background(), task.ID, userMessage("yes"), peer(rig))
		if !done || got != nil {
			t.Fatalf("done = %v task = %+v", done, got)
		}
		if code := httputil.AsError(err).Code; code != httputil.CodeInternal {
			t.Fatalf("code = %q, want the persistence failure to surface", code)
		}
	})
}

func TestA2ACodeForNamesPushNotSupported(t *testing.T) {
	err := adapterError(&httputil.Error{Code: httputil.Code("push_notification_not_supported")})
	var rpc *a2a.Error
	if !errors.As(err, &rpc) {
		t.Fatalf("error = %v, want an A2A error", err)
	}
	if rpc.Code != a2a.CodePushNotificationNotSupported {
		t.Fatalf("code = %d, want %d", rpc.Code, a2a.CodePushNotificationNotSupported)
	}
}

func TestCanTransitionRefusesAnUnknownSource(t *testing.T) {
	if CanTransition(a2a.TaskStateUnknown, a2a.TaskStateWorking) {
		t.Fatal("a task in the unknown state must not start a run")
	}
}

// legacyResourceStore is a ResourceStore holding a row the in-memory registry
// would have rejected. The interface documents that it validates nothing, so a
// record written by an older release (or edited by hand) reaches the hub this
// way — and must be reported, not called.
type legacyResourceStore struct {
	entry *registry.Entry
}

func (s *legacyResourceStore) Upsert(_ context.Context, e *registry.Entry) (*registry.Entry, error) {
	cp := *e
	s.entry = &cp
	return &cp, nil
}

func (s *legacyResourceStore) UpsertWithModelCredential(ctx context.Context, e *registry.Entry, _ *registry.ModelCredentialChange) (*registry.Entry, error) {
	return s.Upsert(ctx, e)
}

func (s *legacyResourceStore) ModelAPIKeyCiphertext(context.Context, string) (string, error) {
	return "", nil
}

func (s *legacyResourceStore) Get(context.Context, string) (*registry.Entry, error) {
	return s.entry, nil
}

func (s *legacyResourceStore) List(context.Context, registry.Filter) ([]*registry.Entry, error) {
	return []*registry.Entry{s.entry}, nil
}

func (s *legacyResourceStore) GetMany(context.Context, []string) (map[string]*registry.Entry, error) {
	return map[string]*registry.Entry{s.entry.ID: s.entry}, nil
}

func (s *legacyResourceStore) Delete(context.Context, string) error { return nil }

func (s *legacyResourceStore) SetHealth(context.Context, string, registry.Health) error {
	return nil
}

func (s *legacyResourceStore) Counts(context.Context) (map[string]int, map[string]int, error) {
	return map[string]int{}, map[string]int{}, nil
}

func (s *legacyResourceStore) Size(context.Context) (int, error) { return 1, nil }

func TestAStoredKindNoConnectorAnswersForIsReported(t *testing.T) {
	store := &legacyResourceStore{entry: &registry.Entry{
		ID: "res-legacy", Kind: registry.Kind("legacy-kind"), Name: "old record",
	}}
	h := New(testConfig(), registry.NewWithStore(store), testOptions(), &MockNotifier{}, Persistence{})
	t.Cleanup(h.Close)

	if _, ok := h.peerClient("res-legacy"); ok {
		t.Fatal("a record with an unknown kind must not resolve to a peer client")
	}
	invoke := h.invoker(nil, Origin{})
	_, err := invoke(context.Background(), "task-1", "res-legacy", "go")
	if code := httputil.AsError(err).Code; code != adapter.CodeUnknownKind {
		t.Fatalf("code = %q, want %q for an unusable stored record", code, adapter.CodeUnknownKind)
	}
}

func TestPeerContextHousekeepingFailures(t *testing.T) {
	ctx := context.Background()
	cache := newMemoryPeerContexts()
	cache.delErr = errors.New("delete down")
	h := New(testConfig(), registry.New(), testOptions(), &MockNotifier{}, Persistence{PeerContext: cache})
	t.Cleanup(h.Close)

	// A broken delete costs a cache entry, never the turn: it is only logged.
	h.forgetPeerContext(ctx, "res-1", "thread-1")

	// The three ways there is nothing to forget.
	var nilHub *Hub
	nilHub.forgetPeerContext(ctx, "res-1", "thread-1")
	h.forgetPeerContext(ctx, "res-1", "default")
	bare := New(testConfig(), registry.New(), testOptions(), &MockNotifier{}, Persistence{})
	t.Cleanup(bare.Close)
	bare.forgetPeerContext(ctx, "res-1", "thread-1")

	cache.mu.Lock()
	cache.delErr = nil
	cache.pruneErr = errors.New("prune down")
	cache.mu.Unlock()
	h.sweepPeerContexts()
	h.pruneWG.Wait()

	// A successful sweep that dropped rows takes the info-log branch.
	cache.mu.Lock()
	cache.pruneErr = nil
	cache.pruneRows = 2
	cache.mu.Unlock()
	h.peerPruneMu.Lock()
	h.peerPruneAt = 0
	h.peerPruneMu.Unlock()
	h.sweepPeerContexts()
	h.pruneWG.Wait()

	if got := cache.pruneCount(); got != 2 {
		t.Fatalf("prunes = %d, want one failed and one successful sweep", got)
	}
}
