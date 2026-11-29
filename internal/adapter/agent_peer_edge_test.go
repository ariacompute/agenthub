package adapter

// The peer client's boundary conditions: the context that expires without a
// transport error, frames a peer sends that cannot be read, and the allowed
// target check every one of its calls shares. The happy paths live in
// agent_peer_test.go; these are the arms only a broken peer or a guarded
// allowlist reaches.

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"agenthub/internal/registry"
	"agenthub/internal/sandbox"
)

func TestAgentResultNamesTheSyntheticApprovalPrompt(t *testing.T) {
	res := agentResult(&agentConnector{}, InvokeRequest{ResourceID: "res-7"}, nil, peerTurn{State: "input-required"})
	if !res.RequiresInput {
		t.Fatal("input-required must park, not report finished work")
	}
	if res.Prompt != "approval_required:res-7" {
		t.Fatalf("prompt = %q, want the synthetic one naming the resource", res.Prompt)
	}
}

func TestPeerTransportErrorReportsACancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// The transport error is unrelated; the caller's own budget expiring is what
	// makes this a timeout rather than an unreachable peer.
	if code := adapterCode(t, peerTransportError(ctx, errors.New("transport lost"))); code != CodeAdapterTimeout {
		t.Fatalf("code = %s, want the adapter timeout", code)
	}
}

func TestTurnFromResultRejectsAnUnreadableFrame(t *testing.T) {
	if _, err := turnFromResult("http://peer.test", json.RawMessage(`{"status":`)); adapterCode(t, err) != CodeProviderMalformed {
		t.Fatalf("code = %s, want provider_malformed", adapterCode(t, err))
	}
}

func TestPeerIdentityIgnoresAnUnreadableFrame(t *testing.T) {
	taskID, contextID := peerIdentity(json.RawMessage(`["not","an","object"]`))
	if taskID != "" || contextID != "" {
		t.Fatalf("identity = %q/%q, want empty for a frame that is not an object", taskID, contextID)
	}
}

func TestPeerCallsRefuseATargetOutsideTheAllowlist(t *testing.T) {
	peer := PeerTask{ResourceID: "agent-1", Endpoint: "http://denied.test/a2a", TaskID: "task-1", ContextID: "ctx-1"}
	conn := agentFor(t, "", "allowed.test")

	cases := []struct {
		name string
		call func() error
	}{
		{"resume", func() error {
			_, err := conn.ResumePeer(context.Background(), peer, "yes")
			return err
		}},
		{"poll", func() error {
			_, _, err := conn.PollPeer(context.Background(), peer)
			return err
		}},
		{"cancel", func() error {
			return conn.CancelPeer(context.Background(), peer)
		}},
		{"poll once", func() error {
			_, err := conn.pollTurn(context.Background(), peer)
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if code := adapterCode(t, tc.call()); code != sandbox.CodePolicyDenied {
				t.Fatalf("code = %s, want policy_denied", code)
			}
		})
	}
}

func TestAwaitPeerStopsWhenTheCallerGivesUp(t *testing.T) {
	conn := peerFor(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// No tick has fired yet, so the caller's own deadline is the only ready
	// case: a peer that was never polled is a timeout, not an unreachable host.
	_, err := conn.awaitPeer(ctx, peerTurn{Endpoint: "http://peer.test/a2a", TaskID: "task-1"})
	if code := adapterCode(t, err); code != CodeAdapterTimeout {
		t.Fatalf("code = %s, want the adapter timeout", code)
	}
}

func TestAwaitPeerReturnsThePollFailure(t *testing.T) {
	conn := peerFor(t, "")
	conn.egress = []string{"allowed.test"}
	// The first tick polls a target the allowlist refuses; that error is the
	// answer, not a timeout for a peer that was never called.
	_, err := conn.awaitPeer(context.Background(), peerTurn{Endpoint: "http://denied.test/a2a", TaskID: "task-1"})
	if code := adapterCode(t, err); code != sandbox.CodePolicyDenied {
		t.Fatalf("code = %s, want policy_denied", code)
	}
}

func TestPollTurnReportsAPeerFailure(t *testing.T) {
	rig := newPeerRig(t, func(string, map[string]any) string { return "not-json" })
	conn := peerFor(t, rig.server.URL)

	_, err := conn.pollTurn(context.Background(), PeerTask{Endpoint: rig.server.URL, TaskID: "task-1"})
	if code := adapterCode(t, err); code != CodeProviderMalformed {
		t.Fatalf("code = %s, want provider_malformed", code)
	}
}

func TestCancelPeerAcceptsASuccessfulCancel(t *testing.T) {
	rig := newPeerRig(t, func(string, map[string]any) string {
		return `{"jsonrpc":"2.0","id":"x","result":{}}`
	})
	conn := peerFor(t, rig.server.URL)

	if err := conn.CancelPeer(context.Background(), PeerTask{Endpoint: rig.server.URL, TaskID: "task-1"}); err != nil {
		t.Fatalf("cancel: %v", err)
	}
}

func TestCarryPeerIdentityFillsEveryOmittedField(t *testing.T) {
	peer := PeerTask{Endpoint: "http://peer.test", TaskID: "task-1", ContextID: "ctx-1"}

	turn := carryPeerIdentity(peerTurn{}, peer)
	if turn.Endpoint != peer.Endpoint || turn.TaskID != peer.TaskID || turn.ContextID != peer.ContextID {
		t.Fatalf("turn = %+v, want the peer's address carried over", turn)
	}
}

func TestAgentTimeoutComesFromTheEntry(t *testing.T) {
	entry := &registry.Entry{
		Kind: registry.KindAgent,
		Name: "budgeted",
		KindConfig: &registry.KindConfig{Agent: &registry.AgentConfig{
			CardURL:   "http://peer.test/.well-known/agent-card.json",
			TimeoutMS: 1234,
		}},
	}
	conn, err := For(entry, Options{})
	if err != nil {
		t.Fatalf("For: %v", err)
	}
	agent, ok := conn.(*agentConnector)
	if !ok {
		t.Fatalf("connector = %T, want an agent connector", conn)
	}
	if agent.timeout != 1234*time.Millisecond {
		t.Fatalf("timeout = %v, want the entry's 1234ms", agent.timeout)
	}
}
