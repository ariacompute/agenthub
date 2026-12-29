package adapter

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"

	"agenthub/internal/a2a"
	"agenthub/internal/httputil"
	"agenthub/internal/registry"
	"agenthub/internal/sandbox"
)

// agentConnector talks to an autonomous agent.
//
// When the entry publishes an Agent Card (kind_config.agent.card_url) the call is
// a real one: the card is fetched and the prompt is sent over A2A JSON-RPC, so a
// task only completes if an agent actually answered. Without a card the connector
// has no endpoint to speak to and falls back to the deterministic mock — which is
// why every mock result carries provider=mock (see MockProviderName): otherwise a
// fabricated answer is indistinguishable from a real one and a task against an
// agent nobody deployed reads "completed" with nothing to contradict it.
type agentConnector struct {
	cardURL string
	client  *http.Client
	timeout time.Duration
	// credentialEnv names the environment variable holding the credential. The
	// value is read here, in the process that makes the call, and never leaves
	// it: it is not put in the task metadata, the artifacts or the model's
	// context. That is the whole point — an agent that never sees the secret
	// cannot be talked into leaking it.
	credentialEnv string
	// egress is the allowlist a call must match. Empty means "the operator has
	// not declared one", and the connector keeps the pre-existing behaviour
	// rather than guessing a policy on their behalf.
	egress []string
}

func (c *agentConnector) Kind() registry.Kind { return registry.KindAgent }

func (c *agentConnector) Invoke(ctx context.Context, req InvokeRequest) (InvokeResult, error) {
	if err := ctx.Err(); err != nil {
		return InvokeResult{}, err
	}
	if strings.TrimSpace(c.cardURL) != "" {
		return c.invokeA2A(ctx, req)
	}
	return mockAgentInvoke(req), nil
}

// mockAgentInvoke emulates an autonomous agent: it plans, executes steps and can
// park the task in input-required when the request needs approval.
//
// It only runs when the entry names no Agent Card URL; with one, invokeA2A above
// performs the real fetch plus message/send or message/stream.
func mockAgentInvoke(req InvokeRequest) InvokeResult {
	if requiresApproval(req.Prompt) {
		return InvokeResult{
			Text:          "state=input-required resource=" + req.Entry.Name + " reason=approval",
			RequiresInput: true,
			Prompt:        "approval_required:" + req.ResourceID,
		}
	}
	steps := []string{"recall", "plan", "execute", "memorize"}
	if pick(req.Prompt, 2) == 0 {
		steps = append(steps, "verify")
	}
	out := "agent=" + req.Entry.Name + " steps=" + itoa(len(steps)) + " digest=" + digest(req.Prompt)[:16]
	data := map[string]any{
		"kind":     string(registry.KindAgent),
		"resource": req.Entry.Name,
		"provider": MockProviderName,
		"steps":    steps,
		"goal":     req.Prompt,
		"digest":   digest(req.Prompt)[:16],
	}
	// A mock cannot consume a package, but it can say what it was handed: an
	// operator reading the trace of a mock run should still see that the binds
	// resolved, and how many of them did not.
	if dist := req.Distribution; dist != nil && !dist.Empty() {
		data["distribution"] = map[string]any{
			"mcp":        len(dist.MCP),
			"skills":     len(dist.Skills),
			"unresolved": len(dist.Unresolved),
			"missing":    len(dist.Missing),
		}
	}
	return InvokeResult{
		Text:      out,
		Parts:     []a2a.Part{a2a.NewTextPart(out), a2a.NewDataPart(data)},
		Artifacts: []a2a.Artifact{artifact("agent.plan", 0, []a2a.Part{a2a.NewDataPart(data)}, "kind", string(registry.KindAgent), "provider", MockProviderName)},
	}
}

// agentCard is the subset of the A2A Agent Card this client needs: the endpoint to
// post to, and the identity to stamp on the result.
type agentCard struct {
	Name            string `json:"name"`
	Description     string `json:"description"`
	URL             string `json:"url"`
	Version         string `json:"version"`
	ProtocolVersion string `json:"protocolVersion"`
	// Capabilities is how A2A tells a client whether message/stream exists.
	// Without it the honest choice is message/send: posting /stream to a
	// server that does not implement it would turn a working agent into a 404.
	Capabilities struct {
		Streaming bool `json:"streaming"`
	} `json:"capabilities"`
}

func (c *agentConnector) fetchCard(ctx context.Context) (*agentCard, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cardURL, nil)
	if err != nil {
		return nil, &httputil.Error{Code: CodeResourceUnreachable}
	}
	c.authorize(req)
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, &httputil.Error{Code: CodeResourceUnreachable}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &httputil.Error{Code: remoteHTTPStatus(resp.StatusCode)}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, DefaultModelMaxBytes))
	if err != nil {
		return nil, &httputil.Error{Code: CodeResourceUnreachable}
	}
	var card agentCard
	if err := json.Unmarshal(raw, &card); err != nil {
		return nil, &httputil.Error{Code: CodeProviderMalformed}
	}
	return &card, nil
}

// endpointFor resolves the JSON-RPC endpoint. The card's own url wins; when it is
// absent the card was served from the well-known path, so the same origin is where
// the A2A server listens.
func endpointFor(card *agentCard, cardURL string) string {
	if card != nil && isHTTP(card.URL) {
		return strings.TrimSuffix(card.URL, "/")
	}
	if i := strings.Index(cardURL, "/.well-known/"); i > 0 {
		return strings.TrimSuffix(cardURL[:i], "/")
	}
	return strings.TrimSuffix(cardURL, "/")
}

func (c *agentConnector) invokeA2A(ctx context.Context, req InvokeRequest) (InvokeResult, error) {
	ctx, cancel := boundedContext(ctx, c.timeout)
	defer cancel()

	card, err := c.fetchCard(ctx)
	if err != nil {
		return InvokeResult{}, err
	}
	endpoint := endpointFor(card, c.cardURL)
	if err := c.allowedTarget(endpoint); err != nil {
		return InvokeResult{}, err
	}
	turn, err := c.converse(ctx, card, endpoint, req)
	if err != nil {
		return InvokeResult{}, err
	}
	return agentResult(c, req, card, turn), nil
}

// peerTurn is one exchange with a remote agent: the answer, the state it
// arrived in, and the identity of the task that produced it. The identity is
// what makes a parked task answerable later.
type peerTurn struct {
	Endpoint  string
	Text      string
	State     string
	TaskID    string
	ContextID string
}

// converse picks the transport the card advertises. Streaming is opt-in on both
// sides: the caller has to pass a sink and the card has to declare the
// capability, because a /stream posted to a send-only agent is a 404 dressed up
// as a broken agent.
func (c *agentConnector) converse(ctx context.Context, card *agentCard, endpoint string, req InvokeRequest) (peerTurn, error) {
	var (
		turn peerTurn
		err  error
	)
	if req.Stream != nil && card != nil && card.Capabilities.Streaming {
		turn, err = c.streamMessage(ctx, endpoint, req)
	} else {
		turn, err = c.sendMessage(ctx, endpoint, req)
	}
	if err != nil {
		return peerTurn{}, err
	}
	turn.Endpoint = endpoint
	return turn, nil
}

func agentResult(c *agentConnector, req InvokeRequest, card *agentCard, turn peerTurn) InvokeResult {
	text, state := turn.Text, turn.State
	// An agent that parked in input-required answered; the task must wait for a
	// human, not be reported as finished work. The question it asked is the
	// useful prompt; the synthetic one is only a fallback for a peer that parks
	// without saying why.
	if state == "input-required" {
		prompt := strings.TrimSpace(text)
		if prompt == "" {
			prompt = "approval_required:" + req.ResourceID
		}
		return InvokeResult{
			Text:          text,
			RequiresInput: true,
			Prompt:        prompt,
			PeerContext:   turn.ContextID,
			Peer: &PeerTask{
				ResourceID: req.ResourceID,
				Endpoint:   turn.Endpoint,
				TaskID:     turn.TaskID,
				ContextID:  turn.ContextID,
			},
		}
	}
	provider := "a2a"
	if card != nil && card.Name != "" {
		provider = "a2a:" + card.Name
	}
	out := text
	if out == "" {
		out = "agent=" + req.Entry.Name + " state=" + state + " (no text part returned)"
	}
	data := map[string]any{
		"kind":     string(registry.KindAgent),
		"resource": req.Entry.Name,
		"provider": provider,
		"card":     c.cardURL,
		"state":    state,
	}
	return InvokeResult{
		Text:        out,
		Parts:       []a2a.Part{a2a.NewTextPart(out), a2a.NewDataPart(data)},
		Artifacts:   []a2a.Artifact{artifact("agent.a2a", 0, []a2a.Part{a2a.NewDataPart(data)}, "kind", string(registry.KindAgent), "provider", provider, "state", state)},
		PeerContext: turn.ContextID,
	}
}

func (c *agentConnector) sendMessage(ctx context.Context, endpoint string, call InvokeRequest) (peerTurn, error) {
	// The message is written in the 1.0 shape on purpose. agenthub's own wire
	// format names the discriminator "type", and a 1.0 server validates "kind"
	// as a required field — send only what this repo speaks and every remote
	// agent answers "missing messageId" while the local tests pass, which is
	// exactly the kind of false negative this client exists to avoid.
	message := outboundMessage{
		Kind:      "message",
		Role:      a2a.RoleUser,
		MessageID: newMessageID(),
		ContextID: call.PeerContext,
		Parts:     partsFor(call),
	}
	message.Metadata = distributionMetadata(call.Distribution)
	return c.peerCall(ctx, endpoint, a2a.MethodMessageSend, map[string]any{"message": message})
}

// peerCall posts one JSON-RPC method and parses the result. Every peer operation
// goes through here so the error mapping, the credential and the identity
// parsing exist once instead of four times.
func (c *agentConnector) peerCall(ctx context.Context, endpoint, method string, params any) (peerTurn, error) {
	// Marshal cannot fail on these types (a fixed map of strings and structs of
	// strings), so the error is not a branch: a fake one would only be reachable
	// by breaking the type, which the compiler already forbids.
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": a2a.JSONRPCVersion,
		"id":      "agenthub-" + method,
		"method":  method,
		"params":  params,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return peerTurn{}, &httputil.Error{Code: CodeResourceUnreachable}
	}
	req.Header.Set("Content-Type", "application/json")
	c.authorize(req)
	resp, err := c.client.Do(req)
	if err != nil {
		return peerTurn{}, peerTransportError(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, DefaultModelMaxBytes))
	if err != nil {
		return peerTurn{}, peerTransportError(ctx, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return peerTurn{}, &httputil.Error{Code: remoteHTTPStatus(resp.StatusCode)}
	}

	var rpc struct {
		Result json.RawMessage `json:"result"`
		Error  *a2a.Error      `json:"error"`
	}
	if err := json.Unmarshal(raw, &rpc); err != nil {
		return peerTurn{}, &httputil.Error{Code: CodeProviderMalformed}
	}
	if rpc.Error != nil {
		return peerTurn{}, &httputil.Error{Code: remoteRPCError(rpc.Error)}
	}
	return turnFromResult(endpoint, rpc.Result)
}

// peerTransportError separates "the call ran out of time" from "the peer
// cannot be reached". Both look like a failed request, but only the first one
// is the caller's own budget expiring: reporting it as unreachability would
// mark a peer unhealthy for a slow answer, and would tell a resuming task the
// agent is down when it is merely still working.
func peerTransportError(ctx context.Context, err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(ctx.Err(), context.Canceled) {
		return &httputil.Error{Code: CodeAdapterTimeout}
	}
	return &httputil.Error{Code: CodeResourceUnreachable}
}

// turnFromResult reads the answer, the state and the task identity out of one
// result object. A Task and a bare Message are both accepted: a peer may answer
// with either.
func turnFromResult(endpoint string, raw json.RawMessage) (peerTurn, error) {
	text, state, err := textFromSendResult(raw)
	if err != nil {
		return peerTurn{}, err
	}
	taskID, contextID := peerIdentity(raw)
	return peerTurn{
		Endpoint:  endpoint,
		Text:      text,
		State:     state,
		TaskID:    taskID,
		ContextID: contextID,
	}, nil
}

// peerIdentity reads the task id and context id a result or update frame
// carries. A Task names them id/contextId; a status-update names taskId.
func peerIdentity(raw json.RawMessage) (taskID, contextID string) {
	var frame struct {
		ID        string `json:"id"`
		TaskID    string `json:"taskId"`
		ContextID string `json:"contextId"`
	}
	if err := json.Unmarshal(raw, &frame); err != nil {
		return "", ""
	}
	if frame.TaskID != "" {
		return frame.TaskID, frame.ContextID
	}
	return frame.ID, frame.ContextID
}

// streamMessage posts message/stream and translates the frames into
// incremental artifacts. A server that answers with a plain JSON-RPC body
// (streaming declared but not implemented) is read as one result instead of
// being reported as an empty stream.
func (c *agentConnector) streamMessage(ctx context.Context, endpoint string, call InvokeRequest) (peerTurn, error) {
	sink := call.Stream
	message := outboundMessage{
		Kind:      "message",
		Role:      a2a.RoleUser,
		MessageID: newMessageID(),
		ContextID: call.PeerContext,
		Parts:     partsFor(call),
	}
	// Streaming carries the same package as message/send: an agent must not lose
	// its abilities just because the caller asked for frames.
	message.Metadata = distributionMetadata(call.Distribution)
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": a2a.JSONRPCVersion,
		"id":      "agenthub-stream-1",
		"method":  a2a.MethodMessageStream,
		"params":  map[string]any{"message": message},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return peerTurn{}, &httputil.Error{Code: CodeResourceUnreachable}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	c.authorize(req)
	resp, err := c.client.Do(req)
	if err != nil {
		return peerTurn{}, peerTransportError(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return peerTurn{}, &httputil.Error{Code: remoteHTTPStatus(resp.StatusCode)}
	}
	if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, DefaultModelMaxBytes))
		if err != nil {
			return peerTurn{}, peerTransportError(ctx, err)
		}
		var rpc struct {
			Result json.RawMessage `json:"result"`
			Error  *a2a.Error      `json:"error"`
		}
		if err := json.Unmarshal(raw, &rpc); err != nil {
			return peerTurn{}, &httputil.Error{Code: CodeProviderMalformed}
		}
		if rpc.Error != nil {
			return peerTurn{}, &httputil.Error{Code: remoteRPCError(rpc.Error)}
		}
		return turnFromResult(endpoint, rpc.Result)
	}

	decoder := newSSEDecoder(resp.Body)
	var streamed, summary strings.Builder
	state := "completed"
	index := 0
	taskID, contextID := "", ""
	for {
		_, data, ok, err := decoder.Next()
		if err != nil {
			if errors.Is(err, errStreamTooLarge) {
				return peerTurn{}, &httputil.Error{Code: CodeProviderMalformed}
			}
			return peerTurn{}, peerTransportError(ctx, err)
		}
		if !ok {
			break
		}
		if strings.TrimSpace(data) == "" {
			continue
		}
		var rpc struct {
			Result json.RawMessage `json:"result"`
			Error  *a2a.Error      `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &rpc); err != nil {
			return peerTurn{}, &httputil.Error{Code: CodeProviderMalformed}
		}
		if rpc.Error != nil {
			return peerTurn{}, &httputil.Error{Code: remoteRPCError(rpc.Error)}
		}
		// Every frame of one run names the same task; the last non-empty value
		// wins so a peer that omits the ids on artifact updates still yields one.
		if id, ctxID := peerIdentity(rpc.Result); id != "" || ctxID != "" {
			if id != "" {
				taskID = id
			}
			if ctxID != "" {
				contextID = ctxID
			}
		}
		text, frameState, kind, final, err := agentFrame(rpc.Result)
		if err != nil {
			return peerTurn{}, err
		}
		if frameState != "" {
			state = frameState
		}
		if text != "" {
			if kind == a2a.KindStatusUpdate {
				// Status messages usually repeat the answer the artifacts
				// already carried; keep them as a fallback, not as chunks.
				summary.WriteString(text)
			} else {
				streamed.WriteString(text)
				if sink != nil {
					chunk := streamChunk("agent.stream", index, a2a.NewTextPart(text),
						"kind", string(registry.KindAgent), "provider", "a2a")
					if err := sink(chunk); err != nil {
						return peerTurn{Endpoint: endpoint, Text: streamed.String(), State: state, TaskID: taskID, ContextID: contextID}, err
					}
					index++
				}
			}
		}
		if final {
			break
		}
	}
	out := streamed.String()
	if out == "" {
		out = summary.String()
	}
	return peerTurn{Endpoint: endpoint, Text: out, State: state, TaskID: taskID, ContextID: contextID}, nil
}

// peerPollInterval is how often a resuming task is re-read while the peer says
// "working". A variable so a test need not wait a second per frame.
var peerPollInterval = time.Second

// ResumePeer answers the parked request and follows the task to its end.
//
// tasks/resume returns as soon as the peer accepts the answer (the task moves to
// working), so the reply is not the end of the run: the task still has to be
// followed. Doing that here keeps the hub free of polling.
func (c *agentConnector) ResumePeer(ctx context.Context, peer PeerTask, answer string) (InvokeResult, error) {
	if err := c.allowedTarget(peer.Endpoint); err != nil {
		return InvokeResult{}, err
	}
	ctx, cancel := boundedContext(ctx, c.timeout)
	defer cancel()

	turn, err := c.resumeOnce(ctx, peer, answer, "")
	if err != nil {
		var coded *httputil.Error
		if errors.As(err, &coded) && coded.Code == httputil.Code("invalid_params") {
			// The parked request wants a decision, not free text. The peer keeps
			// the task input-required when the answer does not fit, so the retry
			// cannot answer twice.
			turn, err = c.resumeOnce(ctx, peer, answer, decisionFrom(answer))
		}
	}
	if err != nil {
		return InvokeResult{}, err
	}
	turn = carryPeerIdentity(turn, peer)
	if turn.State == "" || turn.State == "working" || turn.State == "submitted" {
		turn, err = c.awaitPeer(ctx, turn)
		if err != nil {
			return InvokeResult{}, err
		}
	}
	return agentResult(c, InvokeRequest{ResourceID: peer.ResourceID}, nil, turn), nil
}

// resumeOnce sends one tasks/resume. decision is the metadata key an approval
// reads; empty sends metadata.answer instead, which is what a free-text
// question reads.
func (c *agentConnector) resumeOnce(ctx context.Context, peer PeerTask, answer, decision string) (peerTurn, error) {
	message := outboundMessage{
		Kind:      "message",
		Role:      a2a.RoleUser,
		MessageID: newMessageID(),
		ContextID: peer.ContextID,
		Parts:     []outboundPart{textPart(answer)},
	}
	metadata := map[string]any{"answer": answer}
	if decision != "" {
		metadata = map[string]any{"decision": decision}
	}
	return c.peerCall(ctx, peer.Endpoint, a2a.MethodTasksResume, map[string]any{
		"id":       peer.TaskID,
		"message":  message,
		"metadata": metadata,
	})
}

// awaitPeer polls tasks/get until the run leaves working. A peer that never
// settles is reported as a timeout, and the caller cancels it: a task nobody is
// watching must not sit in the peer's pool forever.
func (c *agentConnector) awaitPeer(ctx context.Context, turn peerTurn) (peerTurn, error) {
	ticker := time.NewTicker(peerPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return peerTurn{}, &httputil.Error{Code: CodeAdapterTimeout}
		case <-ticker.C:
			next, err := c.pollTurn(ctx, PeerTask{
				Endpoint:  turn.Endpoint,
				TaskID:    turn.TaskID,
				ContextID: turn.ContextID,
			})
			if err != nil {
				return peerTurn{}, err
			}
			if next.State != "" && next.State != "working" && next.State != "submitted" {
				return next, nil
			}
		}
	}
}

func (c *agentConnector) pollTurn(ctx context.Context, peer PeerTask) (peerTurn, error) {
	if err := c.allowedTarget(peer.Endpoint); err != nil {
		return peerTurn{}, err
	}
	turn, err := c.peerCall(ctx, peer.Endpoint, a2a.MethodTasksGet, map[string]any{
		"id":            peer.TaskID,
		"historyLength": 0,
	})
	if err != nil {
		return peerTurn{}, err
	}
	return carryPeerIdentity(turn, peer), nil
}

// PollPeer reads the task once, for a caller that gave up waiting.
func (c *agentConnector) PollPeer(ctx context.Context, peer PeerTask) (InvokeResult, string, error) {
	ctx, cancel := boundedContext(ctx, c.timeout)
	defer cancel()
	turn, err := c.pollTurn(ctx, peer)
	if err != nil {
		return InvokeResult{}, "", err
	}
	return agentResult(c, InvokeRequest{ResourceID: peer.ResourceID}, nil, turn), turn.State, nil
}

// CancelPeer ends the peer's task. A task the peer already finished is not an
// error: the end state the caller wanted is reached either way.
func (c *agentConnector) CancelPeer(ctx context.Context, peer PeerTask) error {
	if err := c.allowedTarget(peer.Endpoint); err != nil {
		return err
	}
	ctx, cancel := boundedContext(ctx, c.timeout)
	defer cancel()
	_, err := c.peerCall(ctx, peer.Endpoint, a2a.MethodTasksCancel, map[string]any{"id": peer.TaskID})
	if err == nil {
		return nil
	}
	var coded *httputil.Error
	if errors.As(err, &coded) {
		switch string(coded.Code) {
		case "task_not_cancelable", "task_not_found":
			return nil
		}
	}
	return err
}

// carryPeerIdentity keeps the ids a peer omitted on a follow-up answer.
func carryPeerIdentity(turn peerTurn, peer PeerTask) peerTurn {
	if turn.Endpoint == "" {
		turn.Endpoint = peer.Endpoint
	}
	if turn.TaskID == "" {
		turn.TaskID = peer.TaskID
	}
	if turn.ContextID == "" {
		turn.ContextID = peer.ContextID
	}
	return turn
}

// decisionFrom turns a free-text answer into the decision an approval expects.
// Anything that is not a clear refusal is an approval, which matches the A2A
// layer's own convention (an empty answer means "approved").
func decisionFrom(answer string) string {
	for _, field := range strings.Fields(strings.ToLower(strings.TrimSpace(answer))) {
		switch strings.Trim(field, ".,!?;:，。！？；：") {
		case "deny", "denied", "no", "nope", "reject", "cancel", "拒绝", "否", "不同意":
			return "deny"
		}
	}
	return "allow"
}

// agentFrame classifies one streamed result. A2A servers emit status-update,
// artifact-update and (for non-streaming answers) a bare task; all three are
// understood here so a gateway that mixes them does not lose text.
func agentFrame(raw json.RawMessage) (text, state, kind string, final bool, err error) {
	var frame struct {
		Kind   string `json:"kind"`
		Final  bool   `json:"final"`
		Status *struct {
			State   string `json:"state"`
			Message *struct {
				Parts []sendPart `json:"parts"`
			} `json:"message"`
		} `json:"status"`
		Artifact *struct {
			Parts []sendPart `json:"parts"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(raw, &frame); err != nil {
		return "", "", "", false, &httputil.Error{Code: CodeProviderMalformed}
	}
	switch frame.Kind {
	case a2a.KindArtifactUpdate:
		if frame.Artifact != nil {
			text = textOfParts(frame.Artifact.Parts)
		}
		return text, "", frame.Kind, false, nil
	case a2a.KindStatusUpdate:
		if frame.Status != nil {
			state = frame.Status.State
			if frame.Status.Message != nil {
				text = textOfParts(frame.Status.Message.Parts)
			}
		}
		return text, state, frame.Kind, frame.Final || isTerminalAgentState(state), nil
	default:
		text, state, err = textFromSendResult(raw)
		if err != nil {
			return "", "", "", false, err
		}
		return text, state, frame.Kind, isTerminalAgentState(state), nil
	}
}

func textOfParts(parts []sendPart) string {
	var b strings.Builder
	appendParts(&b, parts)
	return b.String()
}

func isTerminalAgentState(state string) bool {
	switch state {
	case "completed", "failed", "canceled", "cancelled", "input-required":
		return true
	}
	return false
}

// sendPart is a tolerant read of one A2A part. The specification names the
// discriminator "kind"; agenthub's own wire format uses "type". Accepting both is
// what lets this client talk to somebody else's server instead of silently
// dropping an answer it cannot classify.
type sendPart struct {
	Kind     string         `json:"kind"`
	Type     string         `json:"type"`
	Text     string         `json:"text"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// isAnswer reports whether a part carries the agent's answer. ADK publishes the
// model's reasoning as a part flagged adk_thought; echoing that back as the
// reply would present thinking as output.
func (p sendPart) isAnswer() bool {
	if p.Metadata != nil {
		if thought, ok := p.Metadata["adk_thought"]; ok && thought == true {
			return false
		}
	}
	return p.isText()
}

func (p sendPart) isText() bool {
	if strings.TrimSpace(p.Type) != "" {
		return p.Type == a2a.PartTypeText
	}
	return p.Kind == a2a.PartTypeText
}

// outboundPart is a part written the way a 1.0 server expects. Both
// discriminators are sent — "kind" for the specification, "type" for agenthub's
// own format — because the remote end may be either generation and guessing
// wrong turns a real answer into "(no text part returned)".
type outboundPart struct {
	Kind string         `json:"kind"`
	Type string         `json:"type,omitempty"`
	Text string         `json:"text,omitempty"`
	File *outboundFile  `json:"file,omitempty"`
	Data map[string]any `json:"data,omitempty"`
}

// outboundFile carries an attachment to a peer agent. It mirrors the A2A 1.0
// file part body: inline base64 bytes or a URI when the caller only had one.
type outboundFile struct {
	Name     string `json:"name,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	Bytes    string `json:"bytes,omitempty"`
	URI      string `json:"uri,omitempty"`
}

// outboundMessage is the message payload of one message/send call.
type outboundMessage struct {
	Kind      string         `json:"kind"`
	Role      string         `json:"role"`
	MessageID string         `json:"messageId"`
	Parts     []outboundPart `json:"parts"`
	// ContextID names the peer's session. A2A reads contextId (sessionId is the
	// v0.1 alias); omitting it asks the peer for a new context, which is what a
	// first call in a conversation must do — a client-supplied id the peer does
	// not already know is not adopted as a primary key.
	ContextID string `json:"contextId,omitempty"`
	// Metadata is A2A's extension channel. Today it carries exactly one key —
	// DistributionKey — and stays absent entirely when the agent has nothing
	// bound, so a call against an unbound agent is byte identical to one made
	// before distribution existed.
	Metadata map[string]any `json:"metadata,omitempty"`
}

// DistributionKey is the message metadata key the ability package travels under.
// It is namespaced so it cannot collide with a peer's own extension keys.
const DistributionKey = "agenthub.distribution"

// distributionMetadata renders the package as message metadata, or nil when
// there is nothing to deliver.
func distributionMetadata(dist *registry.Distribution) map[string]any {
	if dist == nil || dist.Empty() {
		return nil
	}
	return map[string]any{DistributionKey: dist}
}

func textPart(text string) outboundPart {
	return outboundPart{Kind: a2a.PartTypeText, Type: a2a.PartTypeText, Text: text}
}

// partsFor builds the outbound parts of one call: the text prompt plus any
// resolved file attachments forwarded to the peer agent.
func partsFor(call InvokeRequest) []outboundPart {
	parts := []outboundPart{textPart(call.Prompt)}
	for _, part := range call.Parts {
		if part.Type != a2a.PartTypeFile || part.File == nil {
			continue
		}
		file := &outboundFile{}
		if part.File.Name != nil {
			file.Name = *part.File.Name
		}
		if part.File.MimeType != nil {
			file.MimeType = *part.File.MimeType
		}
		if part.File.Bytes != nil {
			file.Bytes = *part.File.Bytes
		}
		if part.File.URI != nil {
			file.URI = *part.File.URI
		}
		if file.Bytes == "" && file.URI == "" {
			continue
		}
		parts = append(parts, outboundPart{Kind: a2a.PartTypeFile, Type: a2a.PartTypeFile, File: file})
	}
	return parts
}

// randRead is the entropy source behind newMessageID. It is a variable only so
// a test can prove the fallback path: a message id is correlation, not a
// secret, so falling back to the clock degrades uniqueness, never safety.
var randRead = rand.Read

// newMessageID mints the correlation id A2A 1.0 requires on every message.
func newMessageID() string {
	var buf [16]byte
	if _, err := randRead(buf[:]); err != nil {
		return fmt.Sprintf("agenthub-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf[:])
}

// textFromSendResult reads the agent's answer out of a message/send result, which
// is either a Task (artifacts and/or a status message) or a bare Message.
func textFromSendResult(raw json.RawMessage) (string, string, error) {
	var result struct {
		Status *struct {
			State   string `json:"state"`
			Message struct {
				Parts []sendPart `json:"parts"`
			} `json:"message"`
		} `json:"status"`
		Artifacts []struct {
			Parts []sendPart `json:"parts"`
		} `json:"artifacts"`
		Parts []sendPart `json:"parts"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", "", &httputil.Error{Code: CodeProviderMalformed}
	}
	state := "completed"
	if result.Status != nil && result.Status.State != "" {
		state = result.Status.State
	}
	var b strings.Builder
	appendParts(&b, result.Parts)
	for _, art := range result.Artifacts {
		appendParts(&b, art.Parts)
	}
	// A status message often repeats the answer the artifacts already carried,
	// either verbatim or with a suffix ("answer (done)"). Keep it as a fallback
	// when there is no artifact text, and keep a genuinely different status
	// note (e.g. "done"), but never append text that already overlaps the
	// answer in either direction — exact equality alone still duplicated an
	// answer whenever the peer decorated it. Suppress a wrapping note only when
	// removing the answer leaves decoration: a short answer must not swallow a
	// note that still carries information ("yes" vs "yes, 3 files uploaded").
	var status strings.Builder
	if result.Status != nil {
		appendParts(&status, result.Status.Message.Parts)
	}
	note := status.String()
	trimmedAnswer := strings.TrimSpace(b.String())
	if extension := statusNoteExtension(trimmedAnswer, note); extension != "" {
		b.WriteString(extension)
	}
	return b.String(), state, nil
}

// statusNoteExtension returns the part of a status note worth appending after
// the answer. With no answer the note is the only text. A note already
// contained in the answer adds nothing. A note that wraps the answer is
// reduced to the remainder after removing that overlap, so the answer is never
// repeated ("yes" + "yes, 3 files uploaded" -> "yes, 3 files uploaded"). The
// remainder is dropped only when it is pure status decoration or restates the
// answer itself.
func statusNoteExtension(answer, note string) string {
	trimmedNote := strings.TrimSpace(note)
	if trimmedNote == "" {
		return ""
	}
	if answer == "" {
		return note
	}
	if strings.Contains(answer, trimmedNote) {
		return ""
	}
	if !strings.Contains(trimmedNote, answer) {
		return note
	}
	remainder := strings.Replace(trimmedNote, answer, "", 1)
	if isStatusDecoration(remainder) {
		return ""
	}
	if marker := normalizeStatusMarker(remainder); marker != "" && marker == normalizeStatusMarker(answer) {
		return ""
	}
	return remainder
}

// statusTokens splits text into lower-cased runs of letters and digits, so
// decoration detection works on shape rather than on a closed set of whole
// remainders: "all done" and "finished successfully" each contribute status
// words, while "3 files uploaded" contributes content words and is kept.
func statusTokens(raw string) []string {
	var tokens []string
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			tokens = append(tokens, b.String())
			b.Reset()
		}
	}
	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
			continue
		}
		flush()
	}
	flush()
	return tokens
}

func normalizeStatusMarker(raw string) string {
	return strings.Join(statusTokens(raw), "")
}

var statusDecorationTokens = map[string]bool{
	"done": true, "complete": true, "completed": true, "finish": true, "finished": true,
	"ok": true, "okay": true, "success": true, "successful": true, "successfully": true,
	"succeed": true, "succeeded": true, "all": true, "fully": true, "now": true, "ready": true,
	"完成": true, "已完成": true, "全部完成": true, "成功": true, "已成功": true,
	"结束": true, "已结束": true,
}

func isStatusDecoration(raw string) bool {
	tokens := statusTokens(raw)
	if len(tokens) == 0 {
		// Punctuation and whitespace alone carry no information.
		return true
	}
	for _, token := range tokens {
		if !statusDecorationTokens[token] {
			return false
		}
	}
	return true
}

func appendParts(b *strings.Builder, parts []sendPart) {
	for _, p := range parts {
		if p.isAnswer() && strings.TrimSpace(p.Text) != "" {
			b.WriteString(p.Text)
		}
	}
}

// Health fetches the Agent Card the entry publishes. A card that cannot be
// fetched means the agent is not there, however healthy the record claims to be.
// An entry with no card is a non-A2A control: there is no A2A endpoint to call,
// so the answer is unknown rather than a value the connector made up from the
// endpoint column.
func (c *agentConnector) Health(ctx context.Context, e *registry.Entry) (registry.Health, error) {
	cardURL := httpEndpoint(c.cardURL)
	if cardURL == "" {
		return nothingMeasured, nil
	}
	health, err := probeHTTP(ctx, http.DefaultClient, http.MethodGet, cardURL, nil, nil)
	if err != nil {
		return "", err
	}
	if health != registry.HealthHealthy {
		return health, nil
	}
	// A 200 that is not a card is an agent that answered but cannot be used, so
	// it lands on degraded instead of being called healthy on a status code.
	ctx, cancel := boundedContext(ctx, c.timeout)
	defer cancel()
	if _, err := c.fetchCard(ctx); err != nil {
		return registry.HealthDegraded, nil
	}
	return registry.HealthHealthy, nil
}

// authorize attaches the credential when one is configured. Building the header
// here rather than in the caller is what keeps the secret out of every structure
// that gets logged or persisted.
func (c *agentConnector) authorize(req *http.Request) {
	if c.credentialEnv == "" {
		return
	}
	token := strings.TrimSpace(os.Getenv(c.credentialEnv))
	if token == "" {
		return
	}
	req.Header.Set("Authorization", "Bearer "+token)
}

// allowedTarget enforces the declared egress allowlist against the endpoint the
// card points at. The card comes from a remote party, so a card that names an
// internal address would otherwise turn message/send into an SSRF primitive.
func (c *agentConnector) allowedTarget(raw string) error {
	if len(c.egress) == 0 {
		// No allowlist declared: keep the pre-existing behaviour instead of
		// inventing a policy. An operator who wants egress control declares it.
		return nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" {
		return &httputil.Error{Code: sandbox.CodePolicyDenied}
	}
	host := strings.ToLower(parsed.Hostname())
	for _, allow := range c.egress {
		allow = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(allow, "*.")))
		if allow == "" {
			continue
		}
		if host == allow || strings.HasSuffix(host, "."+allow) {
			return nil
		}
	}
	return &httputil.Error{Code: sandbox.CodePolicyDenied}
}

// isHTTP is the adapter-local half of registry's URL check: the Agent Card's url
// comes from a remote party and is only trusted enough to be posted to when it
// names a scheme this client speaks.
func isHTTP(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// requiresApproval parks the task when the request asks for an explicit
// approval. The match is word level so an answer like "approved" resumes
// instead of re-triggering the same question.
func requiresApproval(prompt string) bool {
	lower := strings.ToLower(prompt)
	if strings.Contains(lower, "approval") {
		return true
	}
	for _, field := range strings.Fields(lower) {
		if field == "approve" || field == "confirm" || strings.HasPrefix(field, "confirm") {
			return true
		}
	}
	return false
}
