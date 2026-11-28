package adapter

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agenthub/internal/a2a"
	"agenthub/internal/httputil"
)

// peerRig is a remote agent that answers every JSON-RPC method from a script and
// records what it was asked. Peer operations never fetch the card: they carry
// the endpoint and task id learned when the task parked.
type peerRig struct {
	mu     sync.Mutex
	calls  []string
	params []map[string]any
	server *httptest.Server
}

func newPeerRig(t *testing.T, respond func(method string, params map[string]any) string) *peerRig {
	t.Helper()
	rig := &peerRig{}
	rig.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

func (r *peerRig) methods() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func (r *peerRig) param(i int) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.params[i]
}

func peerFor(t *testing.T, endpoint string) *agentConnector {
	t.Helper()
	// The poll interval is a second in production; a test does not wait for it.
	old := peerPollInterval
	peerPollInterval = 5 * time.Millisecond
	t.Cleanup(func() { peerPollInterval = old })
	return &agentConnector{client: &http.Client{Timeout: 2 * time.Second}, timeout: 2 * time.Second}
}

func TestSendMessageCarriesTheLearnedContext(t *testing.T) {
	rig := newPeerRig(t, func(string, map[string]any) string {
		return `{"jsonrpc":"2.0","id":"x","result":{"id":"task-1","contextId":"ctx-9","status":{"state":"completed","message":{"parts":[{"kind":"text","text":"ok"}]}}}}`
	})
	conn := peerFor(t, rig.server.URL)

	turn, err := conn.sendMessage(context.Background(), rig.server.URL, InvokeRequest{Prompt: "hello", PeerContext: "ctx-9"})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	message, ok := rig.param(0)["message"].(map[string]any)
	if !ok {
		t.Fatalf("params = %+v", rig.param(0))
	}
	if message["contextId"] != "ctx-9" {
		t.Fatalf("contextId = %v, want the context learned on an earlier turn", message["contextId"])
	}
	if turn.TaskID != "task-1" || turn.ContextID != "ctx-9" {
		t.Fatalf("turn = %+v, want the peer's ids", turn)
	}
}

func TestSendMessageOmitsAnEmptyContext(t *testing.T) {
	rig := newPeerRig(t, func(string, map[string]any) string {
		return `{"jsonrpc":"2.0","id":"x","result":{"status":{"state":"completed"}}}`
	})
	conn := peerFor(t, rig.server.URL)

	if _, err := conn.sendMessage(context.Background(), rig.server.URL, InvokeRequest{Prompt: "hello"}); err != nil {
		t.Fatalf("send: %v", err)
	}
	message := rig.param(0)["message"].(map[string]any)
	if _, present := message["contextId"]; present {
		t.Fatalf("contextId = %v, want the field omitted so the peer starts a context", message["contextId"])
	}
}

func TestResumePeerAnswersThenFollowsTheTask(t *testing.T) {
	rig := newPeerRig(t, func(method string, _ map[string]any) string {
		if method == a2a.MethodTasksGet {
			return `{"jsonrpc":"2.0","id":"x","result":{"id":"task-1","contextId":"ctx-1","status":{"state":"completed","message":{"parts":[{"kind":"text","text":"done"}]}}}}`
		}
		return `{"jsonrpc":"2.0","id":"x","result":{"id":"task-1","contextId":"ctx-1","status":{"state":"working"}}}`
	})
	conn := peerFor(t, rig.server.URL)
	peer := PeerTask{ResourceID: "agent-1", Endpoint: rig.server.URL, TaskID: "task-1", ContextID: "ctx-1"}

	res, err := conn.ResumePeer(context.Background(), peer, "yes please")
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if res.Text != "done" {
		t.Fatalf("text = %q, want the polled answer", res.Text)
	}
	if got := rig.methods(); len(got) != 2 || got[0] != a2a.MethodTasksResume || got[1] != a2a.MethodTasksGet {
		t.Fatalf("calls = %v, want resume then get", got)
	}
	metadata, ok := rig.param(0)["metadata"].(map[string]any)
	if !ok || metadata["answer"] != "yes please" {
		t.Fatalf("metadata = %+v, want the free-text answer", rig.param(0)["metadata"])
	}
	if rig.param(0)["id"] != "task-1" {
		t.Fatalf("id = %v, want the parked task", rig.param(0)["id"])
	}
}

func TestResumePeerRetriesWithADecision(t *testing.T) {
	var attempts int32
	rig := newPeerRig(t, func(string, map[string]any) string {
		if atomic.AddInt32(&attempts, 1) == 1 {
			return `{"jsonrpc":"2.0","error":{"code":-32602,"message":"invalid_params"}}`
		}
		return `{"jsonrpc":"2.0","id":"x","result":{"id":"task-1","status":{"state":"completed","message":{"parts":[{"kind":"text","text":"denied"}]}}}}`
	})
	conn := peerFor(t, rig.server.URL)

	res, err := conn.ResumePeer(context.Background(),
		PeerTask{ResourceID: "agent-1", Endpoint: rig.server.URL, TaskID: "task-1"}, "no")
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if res.Text != "denied" {
		t.Fatalf("text = %q", res.Text)
	}
	if got := rig.methods(); len(got) != 2 {
		t.Fatalf("calls = %v, want one retry", got)
	}
	metadata, ok := rig.param(1)["metadata"].(map[string]any)
	if !ok || metadata["decision"] != "deny" {
		t.Fatalf("second metadata = %+v, want a deny decision", rig.param(1)["metadata"])
	}
}

func TestResumePeerLeavesAnUnresumableTaskToTheCaller(t *testing.T) {
	rig := newPeerRig(t, func(string, map[string]any) string {
		return `{"jsonrpc":"2.0","error":{"code":-32008,"message":"task_not_resumable"}}`
	})
	conn := peerFor(t, rig.server.URL)

	_, err := conn.ResumePeer(context.Background(), PeerTask{Endpoint: rig.server.URL, TaskID: "task-1"}, "yes")
	if code := adapterCode(t, err); code != httputil.Code("task_not_resumable") {
		t.Fatalf("code = %s, want task_not_resumable", code)
	}
	// -32008 must not be retried as a decision: nothing is parked.
	if got := rig.methods(); len(got) != 1 {
		t.Fatalf("calls = %v, want a single attempt", got)
	}
}

func TestCancelPeerIsIdempotentAndReportsRealFailures(t *testing.T) {
	t.Run("already finished", func(t *testing.T) {
		rig := newPeerRig(t, func(string, map[string]any) string {
			return `{"jsonrpc":"2.0","error":{"code":-32002,"message":"task_not_cancelable"}}`
		})
		conn := peerFor(t, rig.server.URL)
		if err := conn.CancelPeer(context.Background(), PeerTask{Endpoint: rig.server.URL, TaskID: "t"}); err != nil {
			t.Fatalf("cancel: %v", err)
		}
	})
	t.Run("gone", func(t *testing.T) {
		rig := newPeerRig(t, func(string, map[string]any) string {
			return `{"jsonrpc":"2.0","error":{"code":-32001,"message":"task_not_found"}}`
		})
		conn := peerFor(t, rig.server.URL)
		if err := conn.CancelPeer(context.Background(), PeerTask{Endpoint: rig.server.URL, TaskID: "t"}); err != nil {
			t.Fatalf("cancel: %v", err)
		}
	})
	t.Run("real failure", func(t *testing.T) {
		rig := newPeerRig(t, func(string, map[string]any) string {
			return `{"jsonrpc":"2.0","error":{"code":-32603,"message":"internal_error"}}`
		})
		conn := peerFor(t, rig.server.URL)
		if err := conn.CancelPeer(context.Background(), PeerTask{Endpoint: rig.server.URL, TaskID: "t"}); adapterCode(t, err) != CodeA2ARemoteError {
			t.Fatalf("code = %s", adapterCode(t, err))
		}
	})
}

func TestPollPeerReadsOneTask(t *testing.T) {
	rig := newPeerRig(t, func(string, map[string]any) string {
		return `{"jsonrpc":"2.0","id":"x","result":{"id":"task-1","contextId":"ctx-1","status":{"state":"failed","message":{"parts":[{"kind":"text","text":"it broke"}]}}}}`
	})
	conn := peerFor(t, rig.server.URL)

	res, state, err := conn.PollPeer(context.Background(), PeerTask{Endpoint: rig.server.URL, TaskID: "task-1"})
	if err != nil {
		t.Fatalf("poll: %v", err)
	}
	if state != "failed" || res.Text != "it broke" {
		t.Fatalf("state = %q text = %q", state, res.Text)
	}
}

func TestResumePeerGivesUpWhenThePeerNeverSettles(t *testing.T) {
	rig := newPeerRig(t, func(string, map[string]any) string {
		return `{"jsonrpc":"2.0","id":"x","result":{"id":"task-1","status":{"state":"working"}}}`
	})
	conn := peerFor(t, rig.server.URL)
	conn.timeout = 40 * time.Millisecond

	_, err := conn.ResumePeer(context.Background(), PeerTask{Endpoint: rig.server.URL, TaskID: "task-1"}, "yes")
	if code := adapterCode(t, err); code != CodeAdapterTimeout {
		t.Fatalf("code = %s, want a timeout the caller can report", code)
	}
}

func TestEveryRemoteTurnReportsItsContext(t *testing.T) {
	// A finished turn has no parked task to resume but it still names the
	// conversation: that is what the next turn of the same thread continues.
	rig := newPeerRig(t, func(string, map[string]any) string {
		return `{"jsonrpc":"2.0","id":"x","result":{"id":"task-1","contextId":"ctx-3","status":{"state":"completed","message":{"parts":[{"kind":"text","text":"ok"}]}}}}`
	})
	conn := peerFor(t, rig.server.URL)
	turn, err := conn.sendMessage(context.Background(), rig.server.URL, InvokeRequest{Prompt: "hello"})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	done := agentResult(conn, InvokeRequest{ResourceID: "agent-1"}, nil, turn)
	if done.PeerContext != "ctx-3" {
		t.Fatalf("PeerContext = %q, want the peer's context", done.PeerContext)
	}
	if done.Peer != nil {
		t.Fatalf("peer = %+v, want no parked task for a finished turn", done.Peer)
	}

	// A parked turn carries the same conversation, so answering it and sending
	// the next fresh prompt both continue one session.
	parked := agentResult(conn, InvokeRequest{ResourceID: "agent-1"}, nil, peerTurn{
		Endpoint: "http://peer.example", TaskID: "task-2", ContextID: "ctx-4",
		State: "input-required", Text: "approve?",
	})
	if parked.PeerContext != "ctx-4" || parked.Peer == nil || parked.Peer.ContextID != "ctx-4" {
		t.Fatalf("parked = %+v peer = %+v", parked, parked.Peer)
	}
}

func TestDecisionFromReadsARefusal(t *testing.T) {
	cases := map[string]string{
		"yes":                   "allow",
		"approved":              "allow",
		"":                      "allow",
		"no":                    "deny",
		"deny please":           "deny",
		"拒绝":                    "deny",
		"I cannot do this, no.": "deny",
		"now":                   "allow",
	}
	for answer, want := range cases {
		if got := decisionFrom(answer); got != want {
			t.Fatalf("decisionFrom(%q) = %s, want %s", answer, got, want)
		}
	}
}
