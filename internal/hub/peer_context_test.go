package hub

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"agenthub/internal/a2a"
	"agenthub/internal/registry"
)

// memoryPeerContexts is a PeerContextRepository that keeps its rows in a map and
// can be told to fail, so both halves of "a cache must never fail a task" are
// assertable.
type memoryPeerContexts struct {
	mu        sync.Mutex
	rows      map[string]string
	prunes    int
	pruneRows int64
	getErr    error
	putErr    error
	delErr    error
	pruneErr  error
}

func newMemoryPeerContexts() *memoryPeerContexts {
	return &memoryPeerContexts{rows: map[string]string{}}
}

func peerKey(resourceID, scope string) string { return resourceID + "\x00" + scope }

func (m *memoryPeerContexts) Get(_ context.Context, resourceID, scope string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.getErr != nil {
		return "", m.getErr
	}
	return m.rows[peerKey(resourceID, scope)], nil
}

func (m *memoryPeerContexts) Upsert(_ context.Context, resourceID, scope, contextID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.putErr != nil {
		return m.putErr
	}
	m.rows[peerKey(resourceID, scope)] = contextID
	return nil
}

func (m *memoryPeerContexts) Delete(_ context.Context, resourceID, scope string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.delErr != nil {
		return m.delErr
	}
	delete(m.rows, peerKey(resourceID, scope))
	return nil
}

func (m *memoryPeerContexts) Prune(_ context.Context, _ time.Duration) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prunes++
	return m.pruneRows, m.pruneErr
}

func (m *memoryPeerContexts) value(resourceID, scope string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rows[peerKey(resourceID, scope)]
}

func (m *memoryPeerContexts) pruneCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.prunes
}

func (m *memoryPeerContexts) empty() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.rows) == 0
}

// hubWithPeerContexts wires a hub whose conversation cache is the test's map.
func hubWithPeerContexts(t *testing.T, rig *remoteAgent, cache *memoryPeerContexts) *Hub {
	t.Helper()
	reg := registryWith(t, rig.entry())
	return New(testConfig(), reg, testOptions(), &MockNotifier{}, Persistence{PeerContext: cache})
}

func registryWith(t *testing.T, entries ...*registry.Entry) *registry.Registry {
	t.Helper()
	reg := registry.New()
	for _, e := range entries {
		stored, err := reg.Upsert(e)
		if err != nil {
			t.Fatalf("seed entry %q: %v", e.Name, err)
		}
		*e = *stored
	}
	return reg
}

// threadMessage sends a message that names its conversation the way the thread
// handler does.
func threadMessage(text, threadID string) a2a.MessageSendParams {
	msg := userMessage(text)
	msg.ContextID = threadID
	return a2a.MessageSendParams{Message: msg}
}

func TestHubReusesThePeerContext(t *testing.T) {
	rig := newRemoteAgent(t, func(method string, _ map[string]any) string {
		return `{"jsonrpc":"2.0","id":"x","result":{"id":"task-1","contextId":"ctx-9","status":{"state":"completed","message":{"parts":[{"kind":"text","text":"ok"}]}}}}`
	})
	cache := newMemoryPeerContexts()
	h := hubWithPeerContexts(t, rig, cache)
	t.Cleanup(h.Close)
	params := threadMessage("hello", "thread-1")
	params.Metadata = map[string]any{"resourceId": rig.entry().ID}

	if _, err := h.Send(context.Background(), params); err != nil {
		t.Fatalf("first send: %v", err)
	}
	// The peer named the conversation; keeping it is what lets the next turn
	// continue instead of paying a cold start.
	if got := cache.value(rig.entry().ID, "thread-1"); got != "ctx-9" {
		t.Fatalf("cached context = %q, want ctx-9", got)
	}
	first := rig.call(0)["message"].(map[string]any)
	if _, present := first["contextId"]; present {
		t.Fatalf("first message carried %v, want a new context", first["contextId"])
	}

	if _, err := h.Send(context.Background(), params); err != nil {
		t.Fatalf("second send: %v", err)
	}
	second := rig.call(1)["message"].(map[string]any)
	if second["contextId"] != "ctx-9" {
		t.Fatalf("second message contextId = %v, want the remembered one", second["contextId"])
	}
}

func TestHubDoesNotShareAContextAcrossAnonymousCalls(t *testing.T) {
	rig := newRemoteAgent(t, func(string, map[string]any) string {
		return `{"jsonrpc":"2.0","id":"x","result":{"id":"task-1","contextId":"ctx-9","status":{"state":"completed","message":{"parts":[{"kind":"text","text":"ok"}]}}}}`
	})
	cache := newMemoryPeerContexts()
	h := hubWithPeerContexts(t, rig, cache)
	t.Cleanup(h.Close)

	// No thread and no ticket: the scope is "default", the bucket every
	// anonymous call shares. Caching there would hand the next caller the
	// previous one's conversation.
	for i := 0; i < 2; i++ {
		params := sendParams("hello", map[string]any{"resourceId": rig.entry().ID})
		if _, err := h.Send(context.Background(), params); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	if !cache.empty() {
		t.Fatalf("cache = %v, want nothing stored for the anonymous scope", cache.rows)
	}
	for i := 0; i < 2; i++ {
		message := rig.call(i)["message"].(map[string]any)
		if _, present := message["contextId"]; present {
			t.Fatalf("message %d carried %v", i, message["contextId"])
		}
	}
}

func TestHubForgetsAContextThePeerRefuses(t *testing.T) {
	var calls int
	rig := newRemoteAgent(t, func(method string, params map[string]any) string {
		calls++
		message, _ := params["message"].(map[string]any)
		if calls == 1 {
			if message["contextId"] != "ctx-old" {
				t.Errorf("first call contextId = %v, want the cached one", message["contextId"])
			}
			// Another task still owns the context.
			return `{"jsonrpc":"2.0","error":{"code":-32005,"message":"invalid_state_transition"}}`
		}
		return `{"jsonrpc":"2.0","id":"x","result":{"id":"task-2","contextId":"ctx-new","status":{"state":"completed","message":{"parts":[{"kind":"text","text":"ok"}]}}}}`
	})
	cache := newMemoryPeerContexts()
	h := hubWithPeerContexts(t, rig, cache)
	t.Cleanup(h.Close)
	params := threadMessage("hello", "thread-2")
	params.Metadata = map[string]any{"resourceId": rig.entry().ID}
	// Seed the stale address the way a previous turn would have.
	if err := cache.Upsert(context.Background(), rig.entry().ID, "thread-2", "ctx-old"); err != nil {
		t.Fatalf("seed: %v", err)
	}

	task, err := h.Send(context.Background(), params)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if task.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("state = %s, want the retry to finish it", task.Status.State)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want one retry", calls)
	}
	retry := rig.call(1)["message"].(map[string]any)
	if _, present := retry["contextId"]; present {
		t.Fatalf("retry carried %v, want a fresh context", retry["contextId"])
	}
	// The retry's new context repairs the mapping, so the conversation is warm
	// again from the next turn on.
	if got := cache.value(rig.entry().ID, "thread-2"); got != "ctx-new" {
		t.Fatalf("cached context = %q, want the repaired one", got)
	}
}

func TestHubRunsWhenThePeerContextCacheIsBroken(t *testing.T) {
	rig := newRemoteAgent(t, func(string, map[string]any) string {
		return `{"jsonrpc":"2.0","id":"x","result":{"id":"task-1","contextId":"ctx-9","status":{"state":"completed","message":{"parts":[{"kind":"text","text":"ok"}]}}}}`
	})
	cache := newMemoryPeerContexts()
	cache.getErr = errors.New("cache down")
	cache.putErr = errors.New("cache down")
	h := hubWithPeerContexts(t, rig, cache)
	t.Cleanup(h.Close)
	params := threadMessage("hello", "thread-3")
	params.Metadata = map[string]any{"resourceId": rig.entry().ID}

	// The cache is an optimisation: a broken one costs a cold start per turn,
	// never a failed task.
	for i := 0; i < 2; i++ {
		if _, err := h.Send(context.Background(), params); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	for i := 0; i < 2; i++ {
		message := rig.call(i)["message"].(map[string]any)
		if _, present := message["contextId"]; present {
			t.Fatalf("message %d carried %v without a working cache", i, message["contextId"])
		}
	}
}

func TestHubPrunesPeerContextsAtMostOncePerInterval(t *testing.T) {
	rig := newRemoteAgent(t, func(string, map[string]any) string {
		return `{"jsonrpc":"2.0","id":"x","result":{"id":"task-1","contextId":"ctx-9","status":{"state":"completed","message":{"parts":[{"kind":"text","text":"ok"}]}}}}`
	})
	cache := newMemoryPeerContexts()
	h := hubWithPeerContexts(t, rig, cache)
	params := threadMessage("hello", "thread-4")
	params.Metadata = map[string]any{"resourceId": rig.entry().ID}

	for i := 0; i < 3; i++ {
		if _, err := h.Send(context.Background(), params); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	// Close waits for the sweep goroutine, so the count below is final.
	h.Close()
	if got := cache.pruneCount(); got != 1 {
		t.Fatalf("prunes = %d, want exactly one per interval", got)
	}
}

func TestPeerScopeOnlyAcceptsAConversation(t *testing.T) {
	for scope, want := range map[string]bool{
		"":          false,
		"   ":       false,
		"default":   false,
		" thread-1": true,
		"ticket-9":  true,
	} {
		if got := peerScope(scope); got != want {
			t.Fatalf("peerScope(%q) = %v, want %v", scope, got, want)
		}
	}
}
