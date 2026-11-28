package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"agenthub/internal/a2a"
	"agenthub/internal/adapter"
	"agenthub/internal/httputil"
	"agenthub/internal/registry"
)

// remoteAgent stands in for the A2A peer agenthub delegates to: it serves an
// Agent Card and answers JSON-RPC from a script, recording what it was asked.
//
// The card is served over the same httptest server as the RPC endpoint, so a
// test can assert that a peer operation targets the address learned at park
// time instead of re-fetching the card.
type remoteAgent struct {
	mu     sync.Mutex
	calls  []string
	params []map[string]any
	entryV *registry.Entry
	server *httptest.Server
}

func newRemoteAgent(t *testing.T, respond func(method string, params map[string]any) string) *remoteAgent {
	t.Helper()
	rig := &remoteAgent{}
	rig.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/agent-card.json" {
			_, _ = fmt.Fprintf(w, `{"name":"peer-agent","url":%q,"capabilities":{}}`, rig.server.URL)
			return
		}
		var body struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		rig.mu.Lock()
		rig.calls = append(rig.calls, body.Method)
		rig.params = append(rig.params, body.Params)
		rig.mu.Unlock()
		_, _ = w.Write([]byte(respond(body.Method, body.Params)))
	}))
	t.Cleanup(rig.server.Close)
	return rig
}

// entry is the registry record this peer is reachable through. The card URL
// carries the well-known path, so the endpoint is derived from its origin.
func (r *remoteAgent) entry() *registry.Entry {
	if r.entryV == nil {
		r.entryV = &registry.Entry{
			Kind: registry.KindAgent,
			Name: "peer-agent",
			KindConfig: &registry.KindConfig{Agent: &registry.AgentConfig{
				CardURL:   r.server.URL + "/.well-known/agent-card.json",
				TimeoutMS: 5000,
			}},
		}
	}
	return r.entryV
}

func (r *remoteAgent) methods() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func (r *remoteAgent) call(i int) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.params[i]
}

const peerParkedFrame = `{"jsonrpc":"2.0","id":"x","result":{"id":"peer-1","contextId":"ctx-1","status":{"state":"input-required","message":{"parts":[{"kind":"text","text":"deploy to prod?"}]}}}}`

const peerDoneFrame = `{"jsonrpc":"2.0","id":"x","result":{"id":"peer-1","contextId":"ctx-1","status":{"state":"completed","message":{"parts":[{"kind":"text","text":"deployed"}]}}}}`

// parkOnPeer sends one turn to the peer and returns the parked local task. It
// also asserts everything a park is expected to carry: without the address of
// the peer's task there is nothing to answer later, and the console would show
// a question whose owner is unknown.
func parkOnPeer(t *testing.T, rig *remoteAgent) (*Hub, *registry.Registry, *a2a.Task) {
	t.Helper()
	h, reg, _ := newTestHub(t, rig.entry())
	task, err := h.Send(context.Background(), sendParams("ship it", map[string]any{"resourceId": rig.entry().ID}))
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if task.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("state = %s, want input-required", task.Status.State)
	}
	pending := h.Store().Pending(task.ID)
	if pending == nil || pending.Peer == nil {
		t.Fatalf("pending = %+v, want the peer address", pending)
	}
	if pending.Peer.TaskID != "peer-1" || pending.Peer.ResourceID != rig.entry().ID {
		t.Fatalf("peer = %+v", *pending.Peer)
	}
	if pending.Peer.Endpoint != rig.server.URL {
		t.Fatalf("endpoint = %q, want the card's origin %q", pending.Peer.Endpoint, rig.server.URL)
	}
	// The question the person reads is the peer's, not a synthetic one: an
	// approval nobody can act on is worse than no approval at all.
	if pending.Prompt != "deploy to prod?" {
		t.Fatalf("prompt = %q, want the peer's question", pending.Prompt)
	}
	return h, reg, task
}

func TestHubResumeAnswersThePeerTask(t *testing.T) {
	rig := newRemoteAgent(t, func(method string, _ map[string]any) string {
		switch method {
		case a2a.MethodTasksResume:
			return peerDoneFrame
		default:
			return peerParkedFrame
		}
	})
	h, _, task := parkOnPeer(t, rig)

	resumed, err := h.Resume(context.Background(), a2a.TaskResumeParams{ID: task.ID, Message: userMessage("yes")})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if resumed.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("state = %s, want completed", resumed.Status.State)
	}
	if got := rig.methods(); len(got) != 2 || got[1] != a2a.MethodTasksResume {
		t.Fatalf("calls = %v, want send then resume", got)
	}
	// The answer goes to the task that asked, not to a new turn: re-sending the
	// prompt would leave the peer's task parked forever.
	if id := rig.call(1)["id"]; id != "peer-1" {
		t.Fatalf("resumed task = %v, want the parked one", id)
	}
	message, ok := rig.call(1)["message"].(map[string]any)
	if !ok || message["contextId"] != "ctx-1" {
		t.Fatalf("message = %+v, want the learned context", rig.call(1)["message"])
	}
	if parts, _ := message["parts"].([]any); len(parts) != 1 {
		t.Fatalf("parts = %+v", message["parts"])
	}
	// The answer and the peer's reply are both on the task: a person reading the
	// transcript has to see what was asked and what they said.
	history := resumed.History
	if len(history) < 2 || history[len(history)-2].Text() != "yes" || history[len(history)-1].Text() != "deployed" {
		t.Fatalf("history = %+v", history)
	}
	if pending := h.Store().Pending(task.ID); pending != nil {
		t.Fatalf("pending = %+v, want it cleared once answered", pending)
	}
}

func TestHubResumeKeepsTheParkWhenThePeerRefusesTheAnswer(t *testing.T) {
	rig := newRemoteAgent(t, func(method string, _ map[string]any) string {
		if method == a2a.MethodTasksResume {
			return `{"jsonrpc":"2.0","error":{"code":-32602,"message":"invalid_params"}}`
		}
		return peerParkedFrame
	})
	h, _, task := parkOnPeer(t, rig)
	before := len(h.Store().Get(context.Background(), task.ID).History)

	_, err := h.Resume(context.Background(), a2a.TaskResumeParams{ID: task.ID, Message: userMessage("maybe")})
	if code := httputil.AsError(err).Code; code != "invalid_params" {
		t.Fatalf("code = %s, want invalid_params", code)
	}
	// A refusal is not a failure of the run: the question is still open, so the
	// task has to stay resumable and the rejected answer must not enter the
	// transcript as if it had been accepted.
	stored := h.Store().Get(context.Background(), task.ID)
	if stored.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("state = %s, want input-required", stored.Status.State)
	}
	if len(stored.History) != before {
		t.Fatalf("history = %+v, want it untouched", stored.History)
	}
	if pending := h.Store().Pending(task.ID); pending == nil || pending.Peer == nil {
		t.Fatalf("pending = %+v, want the park kept", pending)
	}
}

func TestHubResumeFallsBackWhenThePeerLostTheTask(t *testing.T) {
	var sends int
	rig := newRemoteAgent(t, func(method string, _ map[string]any) string {
		switch method {
		case a2a.MethodTasksResume:
			return `{"jsonrpc":"2.0","error":{"code":-32008,"message":"task_not_resumable"}}`
		case a2a.MethodTasksCancel:
			return `{"jsonrpc":"2.0","error":{"code":-32001,"message":"task_not_found"}}`
		default:
			// The first send parks on the peer; the re-run after the fallback
			// is the new turn that finishes the task.
			sends++
			if sends == 1 {
				return peerParkedFrame
			}
			return peerDoneFrame
		}
	})
	h, _, task := parkOnPeer(t, rig)

	resumed, err := h.Resume(context.Background(), a2a.TaskResumeParams{ID: task.ID, Message: userMessage("yes")})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if resumed.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("state = %s, want the local re-run to finish it", resumed.Status.State)
	}
	// A task the peer no longer has is ended (best effort) and then answered by
	// re-running the flow, which is what this endpoint did before peers.
	got := rig.methods()
	want := []string{a2a.MethodMessageSend, a2a.MethodTasksResume, a2a.MethodTasksCancel, a2a.MethodMessageSend}
	if len(got) != len(want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("calls = %v, want %v", got, want)
		}
	}
}

func TestHubResumeFailsTheTaskWhenTheAnswerWasTaken(t *testing.T) {
	rig := newRemoteAgent(t, func(method string, _ map[string]any) string {
		if method == a2a.MethodTasksResume {
			return `{"jsonrpc":"2.0","error":{"code":-32603,"message":"internal_error"}}`
		}
		return peerParkedFrame
	})
	h, _, task := parkOnPeer(t, rig)

	_, err := h.Resume(context.Background(), a2a.TaskResumeParams{ID: task.ID, Message: userMessage("yes")})
	var rpc *a2a.Error
	if !errors.As(err, &rpc) {
		t.Fatalf("expected an rpc error, got %T (%v)", err, err)
	}
	// The numeric code is the pinned adapter mapping; data.code is the one that
	// says "the peer refused", which is what the console localises.
	if data, ok := rpc.Data.(map[string]string); !ok || data["code"] != "a2a_remote_error" {
		t.Fatalf("data = %+v, want the local code", rpc.Data)
	}
	// Nobody can say whether the peer took the answer before it broke, so the
	// task records what the person said and fails instead of asking again.
	stored := h.Store().Get(context.Background(), task.ID)
	if stored.Status.State != a2a.TaskStateFailed {
		t.Fatalf("state = %s, want failed", stored.Status.State)
	}
	history := stored.History
	if len(history) < 2 || history[len(history)-2].Text() != "yes" {
		t.Fatalf("history = %+v, want the answer recorded", history)
	}
}

func TestHubResumeReparksWhenThePeerAsksAgain(t *testing.T) {
	rig := newRemoteAgent(t, func(method string, _ map[string]any) string {
		if method == a2a.MethodTasksResume {
			return `{"jsonrpc":"2.0","id":"x","result":{"id":"peer-2","contextId":"ctx-1","status":{"state":"input-required","message":{"parts":[{"kind":"text","text":"really?"}]}}}}`
		}
		return peerParkedFrame
	})
	h, _, task := parkOnPeer(t, rig)

	resumed, err := h.Resume(context.Background(), a2a.TaskResumeParams{ID: task.ID, Message: userMessage("yes")})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if resumed.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("state = %s, want the second question to park", resumed.Status.State)
	}
	pending := h.Store().Pending(task.ID)
	if pending == nil || pending.Peer == nil || pending.Peer.TaskID != "peer-2" {
		t.Fatalf("pending = %+v, want the new peer task", pending)
	}
	if pending.Prompt != "really?" {
		t.Fatalf("prompt = %q", pending.Prompt)
	}
}

func TestHubCancelEndsThePeerTask(t *testing.T) {
	rig := newRemoteAgent(t, func(method string, _ map[string]any) string {
		if method == a2a.MethodTasksCancel {
			return `{"jsonrpc":"2.0","id":"x","result":{"id":"peer-1","status":{"state":"canceled"}}}`
		}
		return peerParkedFrame
	})
	h, _, task := parkOnPeer(t, rig)

	canceled, err := h.Cancel(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if canceled.Status.State != a2a.TaskStateCanceled {
		t.Fatalf("state = %s", canceled.Status.State)
	}
	got := rig.methods()
	if len(got) != 2 || got[1] != a2a.MethodTasksCancel {
		t.Fatalf("calls = %v, want the peer's task ended", got)
	}
	if id := rig.call(1)["id"]; id != "peer-1" {
		t.Fatalf("canceled %v, want the parked task", id)
	}
	if pending := h.Store().Pending(task.ID); pending != nil {
		t.Fatalf("pending = %+v, want it cleared", pending)
	}
}

func TestHubCancelIsLocalEvenWhenThePeerRefuses(t *testing.T) {
	rig := newRemoteAgent(t, func(method string, _ map[string]any) string {
		if method == a2a.MethodTasksCancel {
			return `{"jsonrpc":"2.0","error":{"code":-32603,"message":"internal_error"}}`
		}
		return peerParkedFrame
	})
	h, _, task := parkOnPeer(t, rig)

	if _, err := h.Cancel(context.Background(), task.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	// The peer's opinion does not decide the local answer: the caller watched
	// this task, and here it is canceled.
	if stored := h.Store().Get(context.Background(), task.ID); stored.Status.State != a2a.TaskStateCanceled {
		t.Fatalf("state = %s, want canceled", stored.Status.State)
	}
}

func TestHubResumeIgnoresAPeerWithoutATask(t *testing.T) {
	rig := newRemoteAgent(t, func(method string, _ map[string]any) string {
		return peerDoneFrame
	})
	h, _, _ := newTestHub(t, rig.entry())
	task, err := h.Send(context.Background(), sendParams("hello", map[string]any{"resourceId": rig.entry().ID}))
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if task.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("state = %s", task.Status.State)
	}
	// A peer that parked without naming a task leaves an address with no task
	// id; resuming must fall back to the local path instead of posting an empty
	// id at the peer.
	store := h.Store()
	parked := store.Create(context.Background(), rig.entry().ID, userMessage("hello"))
	if _, err := store.SetState(parked.ID, a2a.TaskStateWorking, nil); err != nil {
		t.Fatalf("working: %v", err)
	}
	if _, err := store.SetState(parked.ID, a2a.TaskStateInputRequired, nil); err != nil {
		t.Fatalf("park: %v", err)
	}
	if err := store.SetPending(parked.ID, "approval_required:x", &adapter.PeerTask{
		ResourceID: rig.entry().ID, Endpoint: rig.server.URL,
	}); err != nil {
		t.Fatalf("set pending: %v", err)
	}
	if _, err := h.Resume(context.Background(), a2a.TaskResumeParams{ID: parked.ID}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	for _, method := range rig.methods() {
		if method == a2a.MethodTasksResume {
			t.Fatalf("calls = %v, want no resume without a task id", rig.methods())
		}
	}
}

func TestHubResumeFallsBackWhenTheResourceIsGone(t *testing.T) {
	rig := newRemoteAgent(t, func(string, map[string]any) string { return peerParkedFrame })
	h, reg, task := parkOnPeer(t, rig)
	if err := reg.Delete(rig.entry().ID); err != nil {
		t.Fatalf("delete entry: %v", err)
	}

	// The agent was unregistered while it was waiting for an answer. There is
	// no connector left to answer, so the local path answers instead — and
	// fails loudly because the selector no longer resolves.
	if _, err := h.Resume(context.Background(), a2a.TaskResumeParams{ID: task.ID, Message: userMessage("yes")}); err == nil {
		t.Fatal("expected the missing resource to surface")
	}
	for _, method := range rig.methods() {
		if method == a2a.MethodTasksResume {
			t.Fatalf("calls = %v, want no resume for a removed resource", rig.methods())
		}
	}
}

func TestPeerGoneCoversOnlyLostTasks(t *testing.T) {
	gone := []httputil.Code{"task_not_found", "task_not_resumable", "method_not_found", "resource_not_found"}
	for _, code := range gone {
		if !peerGone(code) {
			t.Fatalf("peerGone(%s) = false, want true", code)
		}
	}
	for _, code := range []httputil.Code{"invalid_params", "a2a_remote_error", "adapter_timeout", "resource_unreachable"} {
		if peerGone(code) {
			t.Fatalf("peerGone(%s) = true, want the caller to see the failure", code)
		}
	}
}
