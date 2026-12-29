package hub

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"agenthub/internal/a2a"
	"agenthub/internal/adapter"
	"agenthub/internal/config"
	"agenthub/internal/httputil"
	"agenthub/internal/identity"
	"agenthub/internal/registry"
)

const (
	// pushWriteTimeout bounds one push record round trip.
	pushWriteTimeout = 5 * time.Second
	// peerCallTimeout bounds one best-effort call to a remote task (cancel).
	// The connector has its own, much longer, bound for a turn; ending a task
	// must not make a person wait for that one.
	peerCallTimeout = 10 * time.Second
	// codeInvalidParams is the peer refusing the answer itself: a free text
	// where it wanted a decision. The one refusal that must leave the task
	// parked, because the answer is still missing.
	codeInvalidParams = httputil.Code("invalid_params")
)

// pushPruneInterval is how often the retention cap is enforced. A variable so a
// test need not wait ten minutes; production never reassigns it.
var pushPruneInterval = 10 * time.Minute

// Emit delivers one streaming frame to a subscriber.
type Emit func(event string, payload any) error

// PushRecord is one callback captured by the mock notifier.
type PushRecord struct {
	TaskID string                     `json:"taskId"`
	URL    string                     `json:"url"`
	State  a2a.TaskState              `json:"state"`
	Config a2a.PushNotificationConfig `json:"config"`
}

// PushNotifier delivers the terminal callback registered for a task.
type PushNotifier interface {
	Notify(ctx context.Context, cfg a2a.PushNotificationConfig, taskID string, state a2a.TaskState) error
	// Reset clears any delivery/audit state held in memory. It is used after a
	// database restore so a recovered task history starts clean.
	Reset()
}

// MockNotifier records callbacks: it never performs network I/O, so push
// notification behaviour stays assertable in tests. It is also the notifier the
// server keeps until AGENTHUB_PUSH_SECRET is set; with one, main swaps in
// HTTPNotifier (notifier.go) for the signed, SSRF-guarded POST to cfg.URL.
//
// When Repo is set the callback is persisted as well, so the history of a task
// survives a restart; a failing write only degrades to the in-memory record and
// must never influence the terminal state of a task.
type MockNotifier struct {
	mu      sync.Mutex
	records []PushRecord
	// Repo is the optional push callback store.
	Repo PushRepository
}

// Notify records one callback.
func (n *MockNotifier) Notify(ctx context.Context, cfg a2a.PushNotificationConfig, taskID string, state a2a.TaskState) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rec := PushRecord{TaskID: taskID, URL: cfg.URL, State: state, Config: cfg}
	if n.Repo != nil {
		wctx, cancel := context.WithTimeout(dbCtx(), pushWriteTimeout)
		err := n.Repo.Append(wctx, rec)
		cancel()
		if err == nil {
			slog.Info("hub: push notification recorded", "task", taskID, "state", state)
			return nil
		}
		slog.Warn("hub: persist push record failed, falling back to memory", "task", taskID, "error", err)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.records = append(n.records, rec)
	slog.Info("hub: push notification recorded", "task", taskID, "state", state)
	return nil
}

// Records returns every recorded callback, oldest first. With a repository
// attached the history is read back from the database so callbacks recorded
// before a restart are still visible.
func (n *MockNotifier) Records() []PushRecord {
	if n.Repo != nil {
		rctx, cancel := context.WithTimeout(dbCtx(), pushWriteTimeout)
		got, err := n.Repo.List(rctx, "", 0)
		cancel()
		if err == nil {
			return got
		}
		slog.Warn("hub: read push records failed, falling back to memory", "error", err)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]PushRecord, len(n.records))
	copy(out, n.records)
	return out
}

// Hub is the orchestration entry point used by the HTTP layer.
type Hub struct {
	cfg    *config.Config
	reg    *registry.Registry
	store  *TaskStore
	broker *Broker
	opts   adapter.Options
	pusher PushNotifier

	pushRepo  PushRepository
	eventRepo EventRepository
	// peerCtx remembers which conversation a remote agent already runs for a
	// caller; nil disables reuse, which is what the unit tests use.
	peerCtx PeerContextRepository
	// peerPruneMu guards peerPruneAt, the unix-nano time of the last context
	// sweep. A mutex rather than a compare-and-swap because the single-flight
	// decision is "has the interval elapsed", and a loser of the lock must not
	// move the timestamp it did not claim.
	peerPruneMu sync.Mutex
	peerPruneAt int64
	stopPrune   chan struct{}
	pruneWG     sync.WaitGroup
	closeOnce   sync.Once

	// The quiesce gate: qMu guards draining and active, qCond wakes a drain
	// waiting for the last running task. See quiesce.go.
	qMu      sync.Mutex
	qCond    *sync.Cond
	draining bool
	active   int
}

// New wires the hub together. persist may be zero valued: every nil repository
// falls back to the in-memory behaviour.
func New(cfg *config.Config, reg *registry.Registry, opts adapter.Options, pusher PushNotifier, persist Persistence) *Hub {
	store := NewTaskStore()
	if persist.Tasks != nil {
		store = NewTaskStoreWithRepository(persist.Tasks)
	}
	broker := NewBroker()
	if persist.Events != nil {
		if err := broker.Start(persist.Events, cfg.EventBuffer); err != nil {
			slog.Error("hub: event persistence disabled", "error", err)
		}
	}
	h := &Hub{
		cfg:       cfg,
		reg:       reg,
		store:     store,
		broker:    broker,
		opts:      opts,
		pusher:    pusher,
		pushRepo:  persist.Pushes,
		eventRepo: persist.Events,
		peerCtx:   persist.PeerContext,
		stopPrune: make(chan struct{}),
	}
	h.qCond = sync.NewCond(&h.qMu)
	h.startPushPrune()
	return h
}

// Close releases the background workers: it drains the event writer and stops
// the push retention ticker.
func (h *Hub) Close() {
	h.closeOnce.Do(func() {
		close(h.stopPrune)
		h.pruneWG.Wait()
		h.broker.Close()
	})
}

// startPushPrune keeps the callback audit trail bounded: without a cap a
// long-lived instance would grow push_records without limit.
func (h *Hub) startPushPrune() {
	if h.pushRepo == nil || h.cfg.PushRecordLimit <= 0 {
		return
	}
	keep := h.cfg.PushRecordLimit
	h.pruneWG.Add(1)
	go func() {
		defer h.pruneWG.Done()
		ticker := time.NewTicker(pushPruneInterval)
		defer ticker.Stop()
		for {
			select {
			case <-h.stopPrune:
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(dbCtx(), pushWriteTimeout)
				err := h.pushRepo.Prune(ctx, keep)
				cancel()
				if err != nil {
					slog.Warn("hub: prune push records failed", "keep", keep, "error", err)
				}
			}
		}
	}()
}

// runner builds a per-request flow runner: the hub itself stays immutable so
// concurrent requests never share mutable state.
func (h *Hub) runner(emit Emit, origin Origin) *Runner {
	return NewRunner(h.store, h.broker, h.invoker(emit, origin), h.cfg.MaxParallel)
}

// Registry exposes the catalogue for the control plane.
func (h *Hub) Registry() *registry.Registry { return h.reg }

// Store exposes the task store for the control plane.
func (h *Hub) Store() *TaskStore { return h.store }

// Broker exposes the event fan-out for SSE endpoints.
func (h *Hub) Broker() *Broker { return h.broker }

// Events replays the persisted frames of a task newer than since, oldest first.
// Without an event repository it returns nil: the caller then falls back to
// replaying the task state only.
func (h *Hub) Events(ctx context.Context, taskID string, since uint64, limit int) []Event {
	if h.eventRepo == nil {
		return nil
	}
	events, err := h.eventRepo.Since(ctx, taskID, since, limit)
	if err != nil {
		slog.Error("hub: replay events", "task", taskID, "since", since, "error", err)
		return nil
	}
	return events
}

// Origin is who the work is attributed to and which scope its execution
// environment is reused within.
//
// It exists because of a specific wiring mistake: the router launches hub tasks
// on behalf of an actor, and without an owner every such task fell into the
// anonymous path, which never reuses a sandbox lease. One container per step is
// both slow and expensive, and it looks like a leak rather than a design choice.
type Origin struct {
	OwnerID string
	Scope   string
	// Conversation is the key the peer's contextId is remembered under (a thread
	// id, a router ticket). It is deliberately separate from Scope: Scope also
	// decides whether an anonymous call may reuse a sandbox lease, and Send
	// leaves that empty while still naming the conversation it belongs to.
	Conversation string
}

// Send runs a task to completion (or to input-required) and returns it.
func (h *Hub) Send(ctx context.Context, params a2a.MessageSendParams) (*a2a.Task, error) {
	return h.run(ctx, params, nil, Origin{})
}

// SendAs runs a task attributed to an owner, reusing its execution environment
// within the scope the message carries (the router's ticket, else the context).
func (h *Hub) SendAs(ctx context.Context, ownerID string, params a2a.MessageSendParams) (*a2a.Task, error) {
	return h.run(ctx, params, nil, Origin{OwnerID: ownerID, Scope: scopeOf(params)})
}

// Stream runs a task while pushing every frame to emit.
func (h *Hub) Stream(ctx context.Context, params a2a.MessageSendParams, emit Emit) (*a2a.Task, error) {
	return h.run(ctx, params, emit, Origin{})
}

// StreamAs is Stream with an owner, for the same reason SendAs exists.
func (h *Hub) StreamAs(ctx context.Context, ownerID string, params a2a.MessageSendParams, emit Emit) (*a2a.Task, error) {
	return h.run(ctx, params, emit, Origin{OwnerID: ownerID, Scope: scopeOf(params)})
}

// scopeOf mirrors sandbox.ScopeFor without importing the sandbox package here:
// the hub must keep working when no execution control plane is wired in.
func scopeOf(params a2a.MessageSendParams) string {
	if v, ok := params.Message.Metadata["ticket"].(string); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	if strings.TrimSpace(params.Message.ContextID) != "" {
		return strings.TrimSpace(params.Message.ContextID)
	}
	return "default"
}

// Get returns a task the caller may see, optionally trimming its history. A task
// owned by somebody else is reported as not found: the A2A contract has no
// "forbidden" state for this method and an id oracle is worse than a 404.
func (h *Hub) Get(ctx context.Context, id string, historyLength *int) (*a2a.Task, error) {
	task := h.store.Get(ctx, id)
	if task == nil {
		return nil, a2a.NewError(a2a.CodeTaskNotFound, a2a.MsgTaskNotFound)
	}
	if historyLength != nil && *historyLength >= 0 && len(task.History) > *historyLength {
		task.History = task.History[len(task.History)-*historyLength:]
	}
	return task, nil
}

// Cancel parks a task in canceled.
//
// A task parked on a remote agent has a task over there too, and flipping only
// the local row leaves it running: with a sandboxed runtime that holds its
// container and its pool slot until the peer's own timeout. Ending it is best
// effort — the caller's cancel is honoured locally whether or not the peer
// answers, because "the task is not running here any more" is what they asked
// for and is true either way.
func (h *Hub) Cancel(ctx context.Context, id string) (*a2a.Task, error) {
	task := h.store.Get(ctx, id)
	if task == nil {
		return nil, a2a.NewError(a2a.CodeTaskNotFound, a2a.MsgTaskNotFound)
	}
	if task.Status.State.IsTerminal() {
		return nil, a2a.NewError(a2a.CodeTaskNotCancelable, a2a.MsgTaskNotCancelable)
	}
	if peer := h.pendingPeer(id); peer != nil {
		if client, ok := h.peerClient(peer.ResourceID); ok {
			h.cancelPeer(client, *peer)
		}
	}
	updated, err := h.store.SetState(id, a2a.TaskStateCanceled, nil)
	if err != nil {
		return nil, transitionError(err)
	}
	h.publishStatus(updated, nil, true)
	h.notifyPush(updated)
	return updated, nil
}

// Resume continues a task parked in input-required with the caller's answer.
func (h *Hub) Resume(ctx context.Context, params a2a.TaskResumeParams) (*a2a.Task, error) {
	// Resuming runs a flow, so it is work like any other: refused while a
	// restore is rewriting the database underneath it.
	if !h.enterTask() {
		return nil, ErrRestoring
	}
	defer h.leaveTask()
	task := h.store.Get(ctx, params.ID)
	if task == nil {
		return nil, a2a.NewError(a2a.CodeTaskNotFound, a2a.MsgTaskNotFound)
	}
	if task.Status.State != a2a.TaskStateInputRequired {
		return nil, a2a.NewError(a2a.CodeTaskNotResumable, a2a.MsgTaskNotResumable)
	}
	answer := params.Message
	if answer.Role == "" {
		answer.Role = a2a.RoleUser
	}
	if strings.TrimSpace(answer.Text()) == "" && !hasFilePart(answer.Parts) {
		answer.Parts = []a2a.Part{a2a.NewTextPart("approved")}
	}
	// A question a remote agent asked is answered on that agent's task. This
	// runs before the local state moves on purpose: an answer the peer refuses
	// must leave the task resumable and the history untouched, so the person
	// can answer it again instead of the task being stuck in working.
	if peer := h.pendingPeer(params.ID); peer != nil {
		done, resumed, err := h.resumePeer(ctx, params.ID, answer, *peer)
		if err != nil || done {
			return resumed, err
		}
		// The peer no longer has that task (restarted, or its park expired).
		// Falling through re-runs the flow, which is what this endpoint did
		// before it knew about peers — the answer becomes the new prompt.
	}
	if err := h.store.AppendHistory(params.ID, answer); err != nil {
		return nil, a2a.NewError(a2a.CodeTaskNotFound, a2a.MsgTaskNotFound)
	}
	updated, err := h.store.SetState(params.ID, a2a.TaskStateWorking, nil)
	if err != nil {
		return nil, transitionError(err)
	}
	h.publishStatus(updated, nil, false)

	// Resuming feeds the caller's answer back into the flow as the new input.
	prompt := answer.Text()
	steps := DefaultSteps(task.ResourceID)
	// A resumed task has no caller identity to inherit, but its own id is a stable
	// scope: the steps of one task keep sharing the environment they created.
	res, err := h.runner(nil, Origin{Scope: params.ID}).Run(ctx, params.ID, steps, FlowContext{
		Text: prompt, Scope: params.ID,
	})
	if err != nil {
		return h.fail(params.ID, err, nil)
	}
	if res.RequiresInput {
		return h.park(params.ID, res.Prompt, res.Peer, nil)
	}
	return h.complete(ctx, params.ID, res, nil)
}

// pendingPeer returns the remote task a parked task is waiting on, or nil when
// the question was asked locally (or the peer never named its task, in which
// case there is nothing to answer and the local path has to run).
func (h *Hub) pendingPeer(taskID string) *adapter.PeerTask {
	pending := h.store.Pending(taskID)
	if pending == nil || pending.Peer == nil || strings.TrimSpace(pending.Peer.TaskID) == "" {
		return nil
	}
	return pending.Peer
}

// peerClient resolves the connector that opened a remote task.
func (h *Hub) peerClient(resourceID string) (adapter.PeerClient, bool) {
	entry, ok := h.reg.Get(resourceID)
	if !ok {
		return nil, false
	}
	conn, err := adapter.For(entry, h.opts)
	if err != nil {
		// A store-backed registry hands back rows it did not validate itself: a
		// record written by an older release, or edited by hand, can name a kind
		// no connector answers for. That is "no peer here", not a crash.
		return nil, false
	}
	client, ok := conn.(adapter.PeerClient)
	return client, ok
}

// resumePeer answers the remote task a delegated run parked on and follows it
// to its end.
//
// done reports whether this call answered for the resume. done=false means the
// peer no longer owns a resumable task, so the caller falls back to re-running
// the flow locally.
func (h *Hub) resumePeer(ctx context.Context, taskID string, answer a2a.Message, peer adapter.PeerTask) (done bool, task *a2a.Task, err error) {
	client, ok := h.peerClient(peer.ResourceID)
	if !ok {
		// The resource was removed or replaced by another kind since the park.
		// There is no task to answer, so the local path answers instead.
		return false, nil, nil
	}
	res, err := client.ResumePeer(ctx, peer, answer.Text())
	if err != nil {
		code := httputil.AsError(err).Code
		switch {
		case code == codeInvalidParams:
			// The peer refused this answer, not the call: the task stays
			// parked and the history stays clean so it can be answered again.
			return true, nil, err
		case peerGone(code):
			// A task the peer no longer has. End it in case it still exists
			// (a park that is not resumable may still be working), then let
			// the caller send the prompt as a new turn.
			h.cancelPeer(client, peer)
			return false, nil, nil
		}
		// Anything else is an outcome nobody knows: the peer may have taken
		// the answer and then failed to settle. Record what the person said
		// and report the failure, rather than asking for the same answer twice.
		if herr := h.store.AppendHistory(taskID, answer); herr != nil {
			return true, nil, a2a.NewError(a2a.CodeTaskNotFound, a2a.MsgTaskNotFound)
		}
		task, ferr := h.fail(taskID, err, nil)
		return true, task, ferr
	}
	if err := h.store.AppendHistory(taskID, answer); err != nil {
		return true, nil, a2a.NewError(a2a.CodeTaskNotFound, a2a.MsgTaskNotFound)
	}
	updated, err := h.store.SetState(taskID, a2a.TaskStateWorking, nil)
	if err != nil {
		return true, nil, transitionError(err)
	}
	h.publishStatus(updated, nil, false)
	if res.RequiresInput {
		// The peer parked again (a second approval): the new park carries the
		// new address, so the next answer reaches the new task.
		task, err := h.park(taskID, res.Prompt, res.Peer, nil)
		return true, task, err
	}
	// The answer's own artifacts land on the task exactly as an invocation's
	// would: the resumed turn is the one that produced them.
	for _, art := range res.Artifacts {
		if _, err := h.store.AddArtifact(taskID, art); err != nil {
			return true, nil, err
		}
		h.publishArtifact(taskID, art, nil)
	}
	task, err = h.complete(ctx, taskID, RunResult{Text: res.Text}, nil)
	return true, task, err
}

// peerGone reports whether an error means the peer has no such task any more.
// Those are the cases where re-sending the prompt is better than telling the
// person their answer was lost: the peer cannot be answered, but a new turn
// still can.
func peerGone(code httputil.Code) bool {
	switch string(code) {
	case "task_not_found", "task_not_resumable", "method_not_found", "resource_not_found":
		return true
	default:
		return false
	}
}

// cancelPeer ends a remote task, best effort. A peer that cannot be reached has
// nothing left to cancel, and the caller's cancel is local anyway.
func (h *Hub) cancelPeer(client adapter.PeerClient, peer adapter.PeerTask) {
	ctx, cancel := context.WithTimeout(dbCtx(), peerCallTimeout)
	defer cancel()
	if err := client.CancelPeer(ctx, peer); err != nil {
		slog.Warn("hub: cancel remote peer task", "task", peer.TaskID, "error", err)
	}
}

// ParkConnector creates a task for an external connector action that needs a human
// approval (the "ask first" policy). The task parks in input-required with a pending
// prompt of "approved"; the console surfaces it as an HITL card and resuming with an
// approval runs the action once. The connector adapter returns a result rather than
// asking again, so resuming never re-parks — there is no secondary-park loop.
// ListTasksInState is the narrow read behind the connector approval queue: which
// tasks are parked, without reading the whole table. Ownership is applied by the
// task store, so a caller only ever sees their own queue.
func (h *Hub) ListTasksInState(ctx context.Context, state a2a.TaskState) []*a2a.Task {
	return h.store.ListState(ctx, state)
}

// ParkConnector parks a connector action for approval.
//
// The action and its arguments are recorded on the parked message: without them
// the queue could say "somebody wants to run something" and nothing else, and an
// approver would be agreeing to a request they cannot read. The text keeps the
// "connector:<action>" shape the adapter already understands.
func (h *Hub) ParkConnector(ctx context.Context, resourceID, action string, args map[string]any) (*a2a.Task, error) {
	if !h.enterTask() {
		return nil, ErrRestoring
	}
	defer h.leaveTask()
	entry, ok := h.reg.Get(resourceID)
	if !ok {
		return nil, a2a.NewError(a2a.CodeTaskNotFound, a2a.MsgTaskNotFound)
	}
	msg := a2a.NewMessage(a2a.RoleUser, a2a.NewTextPart("connector:"+action))
	msg.Metadata = map[string]any{
		// The marker is what the approval queue keys on. It is set here, by the
		// hub, and never by a caller: a client that could set it could put an
		// unrelated task into somebody's approval queue.
		"connectorApproval": true,
		"resourceId":        resourceID,
		"connectorAction":   action,
	}
	if owner := identity.Owner(ctx); owner != "" {
		msg.Metadata["requestedBy"] = owner
	}
	if len(args) > 0 {
		msg.Metadata["args"] = args
	}
	task := h.store.Create(ctx, entry.ID, msg)
	// A freshly created task is `submitted`; the lifecycle only allows
	// submitted -> working -> input-required, so advance through working first.
	task, err := h.store.SetState(task.ID, a2a.TaskStateWorking, nil)
	if err != nil {
		return nil, transitionError(err)
	}
	question := a2a.NewMessage(a2a.RoleAgent, a2a.NewTextPart("Approval required to run connector action "+action))
	updated, err := h.store.SetState(task.ID, a2a.TaskStateInputRequired, &question)
	if err != nil {
		return nil, transitionError(err)
	}
	if err := h.store.SetPending(task.ID, "approved", nil); err != nil {
		return nil, transitionError(err)
	}
	h.publishStatus(updated, nil, true)
	h.notifyPush(updated)
	return h.store.Get(ctx, task.ID), nil
}

// SetPush registers the push notification callback for a task.
func (h *Hub) SetPush(ctx context.Context, params a2a.TaskPushNotificationConfigParams) (*a2a.PushNotificationConfig, error) {
	if !h.cfg.PushEnabled {
		return nil, a2a.NewError(a2a.CodePushNotificationNotSupported, a2a.MsgPushNotificationNotSupported)
	}
	cfg := params.Config()
	if cfg == nil || strings.TrimSpace(cfg.URL) == "" {
		return nil, a2a.NewError(a2a.CodeInvalidParams, a2a.MsgInvalidParams)
	}
	// Overwriting another account's callback would turn the hub into an egress
	// primitive aimed at whatever URL the caller names, so the task has to be
	// visible to the caller first. An unknown task is reported as not found.
	taskID := params.ResolveTaskID()
	if h.store.Get(ctx, taskID) == nil {
		return nil, a2a.NewError(a2a.CodeTaskNotFound, a2a.MsgTaskNotFound)
	}
	if err := h.store.SetPush(taskID, cfg); err != nil {
		return nil, a2a.NewError(a2a.CodeTaskNotFound, a2a.MsgTaskNotFound)
	}
	cp := *cfg
	return &cp, nil
}

// GetPush returns the registered callback for a task.
func (h *Hub) GetPush(ctx context.Context, taskID string) (*a2a.PushNotificationConfig, error) {
	if h.store.Get(ctx, taskID) == nil {
		return nil, a2a.NewError(a2a.CodeTaskNotFound, a2a.MsgTaskNotFound)
	}
	cfg := h.store.Push(taskID)
	if cfg == nil {
		return nil, a2a.NewError(a2a.CodeTaskNotFound, a2a.MsgTaskNotFound)
	}
	cp := *cfg
	return &cp, nil
}

// run is the shared implementation of message/send and message/stream.
func (h *Hub) run(ctx context.Context, params a2a.MessageSendParams, emit Emit, origin Origin) (*a2a.Task, error) {
	// The gate is checked before anything is created: a restore must not find a
	// half-created task in a table it is about to truncate.
	if !h.enterTask() {
		return nil, ErrRestoring
	}
	defer h.leaveTask()
	if len(params.Message.Parts) == 0 {
		return nil, a2a.NewError(a2a.CodeInvalidParams, a2a.MsgInvalidParams)
	}
	entry, err := h.selectResource(params)
	if err != nil {
		return nil, err
	}
	if params.Configuration != nil && params.Configuration.PushNotification != nil {
		if !h.cfg.PushEnabled {
			return nil, a2a.NewError(a2a.CodePushNotificationNotSupported, a2a.MsgPushNotificationNotSupported)
		}
	}
	// The conversation the run belongs to, whether or not the caller may reuse a
	// sandbox lease: a thread message names its thread in the message contextId.
	if strings.TrimSpace(origin.Conversation) == "" {
		origin.Conversation = scopeOf(params)
	}

	msg := params.Message
	if msg.Role == "" {
		msg.Role = a2a.RoleUser
	}
	task := h.store.Create(ctx, entry.ID, msg)

	working, err := h.store.SetState(task.ID, a2a.TaskStateWorking, nil)
	if err != nil {
		return nil, transitionError(err)
	}
	h.publishStatus(working, emit, false)

	steps, err := h.flowFor(params, entry.ID)
	if err != nil {
		return h.fail(task.ID, err, emit)
	}
	res, err := h.runner(emit, origin).Run(ctx, task.ID, steps, FlowContext{
		Text: msg.Text(), Kind: string(entry.Kind), OwnerID: origin.OwnerID, Scope: origin.Scope,
	})
	if err != nil {
		return h.fail(task.ID, err, emit)
	}
	if res.RequiresInput {
		return h.park(task.ID, res.Prompt, res.Peer, emit)
	}
	return h.complete(ctx, task.ID, res, emit)
}

func hasFilePart(parts []a2a.Part) bool {
	for _, part := range parts {
		if part.Type == a2a.PartTypeFile {
			return true
		}
	}
	return false
}

func (h *Hub) complete(ctx context.Context, taskID string, res RunResult, emit Emit) (*a2a.Task, error) {
	reply := a2a.NewMessage(a2a.RoleAgent, a2a.NewTextPart(res.Text))
	updated, err := h.store.SetState(taskID, a2a.TaskStateCompleted, &reply)
	if err != nil {
		return nil, transitionError(err)
	}
	if err := h.store.AppendHistory(taskID, reply); err != nil {
		return nil, a2a.NewError(a2a.CodeTaskNotFound, a2a.MsgTaskNotFound)
	}
	h.publishMessage(taskID, reply, emit)
	h.publishStatus(updated, emit, true)
	h.notifyPush(updated)
	return h.store.Get(dbCtx(), taskID), nil
}

// park records that the run is waiting for an answer. peer, when set, is the
// remote task that asked: it is stored with the question so the answer reaches
// that task instead of starting a new turn.
func (h *Hub) park(taskID, prompt string, peer *adapter.PeerTask, emit Emit) (*a2a.Task, error) {
	question := a2a.NewMessage(a2a.RoleAgent, a2a.NewTextPart(prompt))
	updated, err := h.store.SetState(taskID, a2a.TaskStateInputRequired, &question)
	if err != nil {
		return nil, transitionError(err)
	}
	if err := h.store.SetPending(taskID, prompt, peer); err != nil {
		return nil, a2a.NewError(a2a.CodeTaskNotFound, a2a.MsgTaskNotFound)
	}
	h.publishMessage(taskID, question, emit)
	h.publishStatus(updated, emit, true)
	h.notifyPush(updated)
	return h.store.Get(dbCtx(), taskID), nil
}

func (h *Hub) fail(taskID string, cause error, emit Emit) (*a2a.Task, error) {
	code := string(httputil.AsError(cause).Code)
	// A data-only failure message is invisible to every consumer that renders an
	// answer as text (the thread SSE stream, the read-path reply filler and the
	// console). Keep the machine code for dashboards, but give the failure a
	// readable text part and record it in the history so a delegated run never
	// ends as an empty reply bubble.
	reply := a2a.NewMessage(a2a.RoleAgent,
		a2a.NewTextPart("Agent run failed: "+code),
		a2a.NewDataPart(map[string]any{"code": code}))
	updated, err := h.store.SetState(taskID, a2a.TaskStateFailed, &reply)
	if err != nil {
		// A task that cannot transition already reached a terminal state; the
		// original failure is the one worth reporting.
		return h.store.Get(dbCtx(), taskID), adapterError(cause)
	}
	_ = h.store.AppendHistory(taskID, reply)
	h.publishMessage(taskID, reply, emit)
	h.publishStatus(updated, emit, true)
	h.notifyPush(updated)
	return h.store.Get(dbCtx(), taskID), adapterError(cause)
}

func (h *Hub) invoker(emit Emit, origin Origin) Invoker {
	return func(ctx context.Context, taskID string, selector string, prompt string) (Outcome, error) {
		entry, err := h.selectBy(selector)
		if err != nil {
			return Outcome{}, err
		}
		conn, err := adapter.For(entry, h.opts)
		if err != nil {
			// Same legacy-row case as peerClient: report the unusable record
			// instead of calling a nil connector.
			return Outcome{}, err
		}
		req := adapter.InvokeRequest{
			ResourceID: entry.ID,
			Entry:      *entry,
			Prompt:     prompt,
			Metadata:   entry.Metadata,
			OwnerID:    origin.OwnerID,
			Scope:      origin.Scope,
			// The handler resolved this after authorizing the call, so the
			// connector can attach it without deciding anything itself.
			Distribution: distributionFrom(ctx),
		}
		if attachments := AttachmentsFrom(ctx); len(attachments) > 0 {
			parts := make([]a2a.Part, 0, len(attachments))
			for _, attachment := range attachments {
				parts = append(parts, a2a.NewFilePart(attachment.Name, attachment.MimeType, attachment.Data))
			}
			req.Parts = parts
		}
		if call := mcpCallFrom(ctx); call != nil {
			req.Tool = call.Tool
			req.ToolArgs = call.Args
		}
		// Continuing the conversation the peer already runs for this scope saves
		// a cold start and keeps the history the person expects. Only a real
		// conversation key is reused: the anonymous bucket would hand one
		// caller another's context.
		scope := origin.Conversation
		if scope == "" {
			scope = origin.Scope
		}
		contextID := h.peerContextFor(ctx, entry.ID, scope)
		req.PeerContext = contextID
		if emit != nil {
			// message/stream asked for frames, so hand the connector a sink.
			// Chunks are published but not persisted: the aggregate artifact
			// Invoke returns is the one that lands in the task record, which
			// keeps a reconnecting subscriber from replaying every token.
			req.Stream = func(art a2a.Artifact) error {
				h.publishArtifact(taskID, art, emit)
				return nil
			}
		}
		res, err := conn.Invoke(ctx, req)
		if err != nil && contextID != "" && httputil.AsError(err).Code == httputil.Code("invalid_state_transition") {
			// Another task still owns that context (the peer's -32005). The
			// address is unusable for now, so forget it and run this turn in a
			// fresh context: a cold start is better than every later turn in
			// the conversation failing the same way.
			h.forgetPeerContext(ctx, entry.ID, scope)
			contextID = ""
			req.PeerContext = ""
			res, err = conn.Invoke(ctx, req)
		}
		if err != nil {
			// A call that did not come back is the strongest evidence there is:
			// the card stopped showing "unknown" because something was measured,
			// not because a record claimed to be fine.
			h.recordHealth(entry.ID, healthFromInvoke(err))
			return Outcome{}, err
		}
		h.recordHealth(entry.ID, registry.HealthHealthy)
		// The peer answers with the context it used even when the turn had to
		// start a new one, so this write is also what repairs a mapping that was
		// stale or missing.
		h.rememberPeerContext(ctx, entry.ID, scope, res.PeerContext)
		for _, art := range res.Artifacts {
			if _, err := h.store.AddArtifact(taskID, art); err != nil {
				return Outcome{}, err
			}
			h.publishArtifact(taskID, art, emit)
		}
		return Outcome{
			ResourceID:    entry.ID,
			Kind:          string(entry.Kind),
			Label:         entry.Name,
			Text:          res.Text,
			Artifacts:     res.Artifacts,
			RequiresInput: res.RequiresInput,
			Prompt:        res.Prompt,
			Peer:          res.Peer,
		}, nil
	}
}

// recordHealth stores what the last call proved about a resource. An empty
// health means the outcome said nothing about reachability, so the previous
// value stands: a rejected CLI command or a malformed prompt is not evidence
// that the resource is down, and overwriting "healthy" with it would be a guess.
func (h *Hub) recordHealth(id string, observed registry.Health) {
	if h == nil || h.reg == nil || observed == "" {
		return
	}
	if err := h.reg.SetHealth(id, observed); err != nil {
		// A resource can vanish between the call and the write; that says
		// nothing about the task, so it must never fail one.
		slog.Debug("hub: health not recorded", "id", id, "error", err)
	}
}

// healthFromInvoke translates an invocation failure into an observation:
// unreachable or timed out is unhealthy, while a resource that answered but
// could not be used (bad credentials, a malformed reply) is degraded. Anything
// else — an invalid prompt, a command the allowlist refused — leaves the record
// alone.
func healthFromInvoke(err error) registry.Health {
	switch httputil.AsError(err).Code {
	case adapter.CodeResourceUnreachable, adapter.CodeAdapterTimeout:
		return registry.HealthUnhealthy
	case adapter.CodeProviderMalformed, adapter.CodeProviderUnauthorized,
		adapter.CodeA2ARemoteError, adapter.CodeA2AInsufficientScope:
		return registry.HealthDegraded
	}
	return ""
}

func (h *Hub) flowFor(params a2a.MessageSendParams, resourceID string) ([]Step, error) {
	if params.Metadata != nil {
		if raw, ok := params.Metadata["flow"]; ok {
			steps, err := ParseSteps(raw)
			if err != nil {
				return nil, err
			}
			if len(steps) > 0 {
				return steps, nil
			}
		}
	}
	return DefaultSteps(resourceID), nil
}

// ResolveResource answers "which record would this message run on?" without
// running anything.
//
// It exists so the A2A entry point can authorize the resource a request will
// actually reach. The alternative — only checking an explicitly named
// resourceId — left the unnamed path guarded by nothing, and that is precisely
// how an anonymous caller used to land on a restricted agent through the hub's
// kind fallback.
func (h *Hub) ResolveResource(params a2a.MessageSendParams) (*registry.Entry, error) {
	return h.selectResource(params)
}

func (h *Hub) selectResource(params a2a.MessageSendParams) (*registry.Entry, error) {
	selector := metadataSelector(params.Metadata)
	if selector == "" {
		// A2A callers and thread delegation may name the target on the message
		// itself. The params map is canonical; the message map is the fallback, so
		// a resourceId written there is honoured instead of silently falling back
		// to the first agent (which is what made every @mention run the wrong one).
		selector = metadataSelector(params.Message.Metadata)
	}
	entry, err := h.selectBy(selector)
	if err != nil {
		var kindHint string
		if params.Metadata != nil {
			if v, ok := params.Metadata["kind"].(string); ok {
				kindHint = v
			}
		}
		if kindHint != "" {
			if byKind, kerr := h.selectBy(kindHint); kerr == nil {
				return byKind, nil
			}
		}
		return nil, err
	}
	return entry, nil
}

// metadataSelector reads the resource selector keys from one metadata map. A nil
// map is safe to index and yields "", which lets the caller try the next map.
func metadataSelector(meta map[string]any) string {
	for _, key := range []string{"resourceId", "resource_id", "resource"} {
		if v, ok := meta[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// selectBy resolves a selector: resource id, exact name, kind name, or empty
// (an agent first, otherwise the lexicographically first entry).
func (h *Hub) selectBy(selector string) (*registry.Entry, error) {
	selector = strings.TrimSpace(selector)
	if h.reg == nil {
		return nil, a2a.NewError(a2a.CodeResourceNotFound, a2a.MsgResourceNotFound)
	}
	// A task may only address an approved record: a draft that is still being
	// curated, or one a curator deprecated, is not reachable through A2A even
	// for a caller who can see it in the control plane.
	entries := registry.Discoverable(h.reg.Snapshot())
	if len(entries) == 0 {
		return nil, a2a.NewError(a2a.CodeResourceNotFound, a2a.MsgResourceNotFound)
	}
	if selector != "" {
		for _, e := range entries {
			if strings.EqualFold(e.ID, selector) {
				return e, nil
			}
		}
		for _, e := range entries {
			if strings.EqualFold(e.Name, selector) {
				return e, nil
			}
		}
		for _, e := range entries {
			if strings.EqualFold(string(e.Kind), selector) {
				return e, nil
			}
		}
		return nil, a2a.NewError(a2a.CodeResourceNotFound, a2a.MsgResourceNotFound)
	}
	for _, e := range entries {
		if e.Kind == registry.KindAgent {
			return e, nil
		}
	}
	return entries[0], nil
}

func (h *Hub) publishStatus(task *a2a.Task, emit Emit, final bool) {
	if task == nil {
		return
	}
	frame := a2a.TaskStatusUpdateEvent{
		Kind:      a2a.KindStatusUpdate,
		TaskID:    task.ID,
		ContextID: task.ContextID,
		Status:    task.Status,
		Final:     final,
	}
	h.broker.Publish(Event{TaskID: task.ID, Kind: EventKindStatus, At: task.Status.Timestamp, Status: &frame})
	if emit != nil {
		if err := emit(a2a.EventTaskStatus, frame); err != nil {
			slog.Debug("hub: emit status frame failed", "error", err)
		}
	}
}

func (h *Hub) publishArtifact(taskID string, art a2a.Artifact, emit Emit) {
	task := h.store.Get(dbCtx(), taskID)
	frame := a2a.TaskArtifactUpdateEvent{
		Kind:      a2a.KindArtifactUpdate,
		TaskID:    taskID,
		Artifact:  art,
		LastChunk: art.LastChunk,
	}
	if task != nil {
		frame.ContextID = task.ContextID
	}
	h.broker.Publish(Event{TaskID: taskID, Kind: EventKindArtifact, At: a2a.Timestamp(nowUTC()), Artifact: &frame})
	if emit != nil {
		if err := emit(a2a.EventTaskArtifact, frame); err != nil {
			slog.Debug("hub: emit artifact frame failed", "error", err)
		}
	}
}

func (h *Hub) publishMessage(taskID string, msg a2a.Message, emit Emit) {
	h.broker.Publish(Event{TaskID: taskID, Kind: EventKindMessage, At: a2a.Timestamp(nowUTC()), Message: &msg})
	if emit != nil {
		if err := emit(a2a.EventTaskMessage, msg); err != nil {
			slog.Debug("hub: emit message frame failed", "error", err)
		}
	}
}

func (h *Hub) notifyPush(task *a2a.Task) {
	if task == nil || !h.cfg.PushEnabled || h.pusher == nil {
		return
	}
	cfg := h.store.Push(task.ID)
	if cfg == nil {
		return
	}
	if err := h.pusher.Notify(context.Background(), *cfg, task.ID, task.Status.State); err != nil {
		slog.Warn("hub: push notification failed", "task", task.ID, "error", err)
	}
}

func lastUserText(task *a2a.Task) string {
	for i := len(task.History) - 1; i >= 0; i-- {
		if task.History[i].Role == a2a.RoleUser {
			return task.History[i].Text()
		}
	}
	return ""
}

func adapterError(err error) error {
	if errors.As(err, new(*a2a.Error)) {
		return err
	}
	local := httputil.AsError(err).Code
	// Both halves travel: the numeric code is what a JSON-RPC client branches
	// on, and the message keeps the local machine code the console localises.
	// A refusal that has a precise A2A number (nothing parked, context busy) must
	// not be reported as "unreachable" — the peer is demonstrably reachable.
	rpc := a2a.NewError(a2aCodeFor(local), string(local))
	rpc.Data = map[string]string{"code": string(local)}
	return rpc
}

// a2aCodeFor picks the JSON-RPC number that matches a local code. Anything
// without a precise equivalent keeps the previous unreachable answer.
func a2aCodeFor(code httputil.Code) int {
	switch code {
	case httputil.Code("task_not_found"):
		return a2a.CodeTaskNotFound
	case httputil.Code("task_not_cancelable"):
		return a2a.CodeTaskNotCancelable
	case httputil.Code("task_not_resumable"):
		return a2a.CodeTaskNotResumable
	case httputil.Code("invalid_state_transition"):
		return a2a.CodeInvalidStateTransition
	case httputil.Code("resource_not_found"):
		return a2a.CodeResourceNotFound
	case httputil.Code("invalid_params"):
		return a2a.CodeInvalidParams
	case httputil.Code("method_not_found"):
		return a2a.CodeMethodNotFound
	case httputil.Code("unauthenticated"):
		return a2a.CodeUnauthenticated
	case httputil.Code("push_notification_not_supported"):
		return a2a.CodePushNotificationNotSupported
	default:
		return a2a.CodeResourceUnreachable
	}
}

func transitionError(err error) *a2a.Error {
	if isNotFound(err) {
		return a2a.NewError(a2a.CodeTaskNotFound, a2a.MsgTaskNotFound)
	}
	return a2a.NewError(a2a.CodeInvalidStateTransition, a2a.MsgInvalidStateTransition)
}

func isNotFound(err error) bool {
	var e *httputil.Error
	if errors.As(err, &e) {
		return e.Code == CodeTaskNotFound
	}
	return false
}
