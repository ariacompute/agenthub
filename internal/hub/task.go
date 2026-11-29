// Package hub orchestrates A2A tasks: it owns the task state machine, the
// artifacts a run accumulates, the span timeline and the event fan-out, and it
// dispatches work to the adapter that matches the selected resource.
package hub

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"agenthub/internal/a2a"
	"agenthub/internal/adapter"
	"agenthub/internal/httputil"
	"agenthub/internal/identity"
	"agenthub/internal/registry"
)

// Machine readable error codes produced by the hub.
const (
	CodeTaskNotFound           = httputil.Code("task_not_found")
	CodeInvalidStateTransition = httputil.Code("invalid_state_transition")
	CodeNoResource             = httputil.Code("no_resource_available")
	CodeTaskNotResumable       = httputil.Code("task_not_resumable")
	CodeInvalidFlow            = httputil.Code("invalid_flow")
	// CodeRestoring is answered while a checkpoint is being restored: the
	// database is mid-rewrite, so no new task may start.
	CodeRestoring = httputil.Code("restore_in_progress")
)

// PendingInput records why a task was parked in input-required.
//
// Peer, when set, says the question lives on a remote A2A agent's task: the
// answer has to be delivered there (tasks/resume), not fed back into a local
// flow. It is nil for a question this instance asked itself.
type PendingInput struct {
	Prompt  string            `json:"prompt"`
	AskedAt string            `json:"askedAt"`
	Peer    *adapter.PeerTask `json:"peer,omitempty"`
}

type taskRecord struct {
	task    *a2a.Task
	spans   []Span
	push    *a2a.PushNotificationConfig
	pending *PendingInput
	// ownerID mirrors tasks.owner_id in the in-memory implementation so both
	// storage modes answer the same question: who may see this task.
	ownerID string
}

// TaskStore owns every task known to agenthub.
//
// It keeps the in-memory implementation used by the tests and, when a
// TaskRepository is attached, delegates every read and write to it so tasks
// survive a restart. The public surface is identical in both modes.
type TaskStore struct {
	mu    sync.RWMutex
	tasks map[string]*taskRecord
	repo  TaskRepository
}

// NewTaskStore builds an empty, in-memory store.
func NewTaskStore() *TaskStore {
	return &TaskStore{tasks: map[string]*taskRecord{}}
}

// NewTaskStoreWithRepository builds a store that persists through repo.
func NewTaskStoreWithRepository(repo TaskRepository) *TaskStore {
	return &TaskStore{tasks: map[string]*taskRecord{}, repo: repo}
}

// Create registers a submitted task for the inbound message.
//
// The owner comes from ctx: the request identity for a task a person started, an
// empty owner for an anonymous A2A peer or a scheduler run. Persisting it is what
// lets List and Get answer "yours" instead of "everything".
func (s *TaskStore) Create(ctx context.Context, resourceID string, msg a2a.Message) *a2a.Task {
	task := a2a.NewTask(registry.NewID("task"), msg, resourceID)
	owner := identity.Owner(ctx)
	if s.repo != nil {
		if err := s.repo.Create(ctx, task); err != nil {
			// The task is still returned so the caller can report a coherent
			// failure; the next transition surfaces the missing row.
			slog.Error("hub: persist task", "task", task.ID, "error", err)
		}
	}
	cp := *task
	cp.Artifacts = nil
	cp.History = append([]a2a.Message{}, task.History...)
	if s.repo != nil {
		return &cp
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks[task.ID] = &taskRecord{task: task, ownerID: owner}
	return &cp
}

// Get returns a copy of a task the caller may see, or nil when unknown or owned
// by somebody else. The two cases are deliberately indistinguishable: a distinct
// "forbidden" answer would turn the endpoint into an id oracle.
func (s *TaskStore) Get(ctx context.Context, id string) *a2a.Task {
	if s.repo != nil {
		task, err := s.repo.Get(ctx, id)
		if err != nil {
			if !errors.Is(err, ErrTaskNotFound) {
				slog.Error("hub: load task", "task", id, "error", err)
			}
			return nil
		}
		return task
	}
	owner := identity.Owner(ctx)
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.tasks[id]
	if !ok || !ownedBy(rec.ownerID, owner) {
		return nil
	}
	return cloneTask(rec.task)
}

// List returns the tasks the caller may see, newest first.
func (s *TaskStore) List(ctx context.Context) []*a2a.Task {
	if s.repo != nil {
		tasks, err := s.repo.List(ctx)
		if err != nil {
			slog.Error("hub: list tasks", "error", err)
			return nil
		}
		return tasks
	}
	owner := identity.Owner(ctx)
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*a2a.Task, 0, len(s.tasks))
	for _, rec := range s.tasks {
		if !ownedBy(rec.ownerID, owner) {
			continue
		}
		out = append(out, cloneTask(rec.task))
	}
	return out
}

// taskStateLister is an optional repository capability: read only the tasks in
// one lifecycle state.
//
// It is optional on purpose. The connector approval queue is the only caller and
// it must not force every TaskRepository implementation (including the test
// doubles) to grow a method; a repository without it still answers correctly,
// just less cheaply.
type taskStateLister interface {
	ListState(ctx context.Context, state a2a.TaskState) ([]*a2a.Task, error)
}

// ListState returns the tasks the caller may see in one state, newest first.
func (s *TaskStore) ListState(ctx context.Context, state a2a.TaskState) []*a2a.Task {
	if s.repo != nil {
		if lister, ok := s.repo.(taskStateLister); ok {
			tasks, err := lister.ListState(ctx, state)
			if err != nil {
				slog.Error("hub: list tasks in state", "state", state, "error", err)
				return nil
			}
			return tasks
		}
	}
	out := make([]*a2a.Task, 0, 4)
	for _, task := range s.List(ctx) {
		if task.Status.State == state {
			out = append(out, task)
		}
	}
	return out
}

// ownedBy reports whether a row owned by rowOwner is visible to a caller whose
// owner scope is scope. An empty scope means "no owner restriction" (system or
// bypass); an empty row owner is an instance owned row and stays hidden from
// everybody else.
func ownedBy(rowOwner, scope string) bool {
	if scope == "" {
		return true
	}
	return rowOwner != "" && rowOwner == scope
}

// SetState advances the lifecycle, rejecting illegal transitions.
func (s *TaskStore) SetState(id string, state a2a.TaskState, msg *a2a.Message) (*a2a.Task, error) {
	if s.repo != nil {
		return s.setStatePersisted(id, state, msg)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.tasks[id]
	if !ok {
		return nil, &httputil.Error{Code: CodeTaskNotFound}
	}
	if !CanTransition(rec.task.Status.State, state) {
		return nil, &httputil.Error{Code: CodeInvalidStateTransition}
	}
	rec.task.Status = a2a.TaskStatus{State: state, Message: msg, Timestamp: a2a.Timestamp(time.Now())}
	if state == a2a.TaskStateInputRequired {
		rec.pending = &PendingInput{Prompt: "", AskedAt: a2a.Timestamp(time.Now())}
	} else {
		rec.pending = nil
	}
	return cloneTask(rec.task), nil
}

// setStatePersisted validates the transition in Go (the contract and the error
// code stay in one place) and then applies a conditional update so two writers
// can never lose each other's update.
func (s *TaskStore) setStatePersisted(id string, state a2a.TaskState, msg *a2a.Message) (*a2a.Task, error) {
	current, err := s.repo.Get(dbCtx(), id)
	if err != nil {
		return nil, taskErr("set_state", err)
	}
	if !CanTransition(current.Status.State, state) {
		return nil, &httputil.Error{Code: CodeInvalidStateTransition}
	}
	updated, err := s.repo.SetState(dbCtx(), id, current.Status.State, state, msg)
	if err != nil {
		return nil, taskErr("set_state", err)
	}
	// Parking and unparking is best effort: a missing question must never
	// abort a transition the A2A contract already accepted.
	if state == a2a.TaskStateInputRequired {
		if err := s.repo.SetPending(dbCtx(), id, &PendingInput{Prompt: "", AskedAt: a2a.Timestamp(time.Now())}); err != nil {
			slog.Warn("hub: store pending question", "task", id, "error", err)
		}
	} else if err := s.repo.SetPending(dbCtx(), id, nil); err != nil {
		slog.Warn("hub: clear pending question", "task", id, "error", err)
	}
	return updated, nil
}

// AddArtifact appends (or extends) an artifact on a task.
func (s *TaskStore) AddArtifact(id string, art a2a.Artifact) (*a2a.Task, error) {
	if s.repo != nil {
		updated, err := s.repo.AddArtifact(dbCtx(), id, art)
		if err != nil {
			return nil, taskErr("add_artifact", err)
		}
		return updated, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.tasks[id]
	if !ok {
		return nil, &httputil.Error{Code: CodeTaskNotFound}
	}
	rec.task.Artifacts = append(rec.task.Artifacts, art)
	return cloneTask(rec.task), nil
}

// AppendHistory records a message on the task history.
func (s *TaskStore) AppendHistory(id string, msg a2a.Message) error {
	if s.repo != nil {
		return taskErr("append_history", s.repo.AppendHistory(dbCtx(), id, msg))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.tasks[id]
	if !ok {
		return &httputil.Error{Code: CodeTaskNotFound}
	}
	rec.task.History = append(rec.task.History, msg)
	return nil
}

// SetPending stores the question a parked task is waiting for, together with
// the remote task that asked it (nil when this instance asked).
func (s *TaskStore) SetPending(id, prompt string, peer *adapter.PeerTask) error {
	askedAt := a2a.Timestamp(time.Now())
	if s.repo != nil {
		return taskErr("set_pending", s.repo.SetPending(dbCtx(), id, &PendingInput{
			Prompt:  prompt,
			AskedAt: askedAt,
			Peer:    peer,
		}))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.tasks[id]
	if !ok {
		return &httputil.Error{Code: CodeTaskNotFound}
	}
	rec.pending = &PendingInput{Prompt: prompt, AskedAt: askedAt, Peer: clonePeer(peer)}
	return nil
}

// Pending returns the parked question, if any.
func (s *TaskStore) Pending(id string) *PendingInput {
	if s.repo != nil {
		p, err := s.repo.Pending(dbCtx(), id)
		if err != nil {
			slog.Error("hub: load pending question", "task", id, "error", err)
			return nil
		}
		return p
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.tasks[id]
	if !ok || rec.pending == nil {
		return nil
	}
	cp := *rec.pending
	cp.Peer = clonePeer(rec.pending.Peer)
	return &cp
}

// SetPush stores the push notification config for a task.
func (s *TaskStore) SetPush(id string, cfg *a2a.PushNotificationConfig) error {
	if s.repo != nil {
		return taskErr("set_push", s.repo.SetPush(dbCtx(), id, cfg))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.tasks[id]
	if !ok {
		return &httputil.Error{Code: CodeTaskNotFound}
	}
	rec.push = cfg
	return nil
}

// Push returns the registered push notification config, if any.
func (s *TaskStore) Push(id string) *a2a.PushNotificationConfig {
	if s.repo != nil {
		cfg, err := s.repo.Push(dbCtx(), id)
		if err != nil {
			slog.Error("hub: load push config", "task", id, "error", err)
			return nil
		}
		return cfg
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.tasks[id]
	if !ok || rec.push == nil {
		return nil
	}
	cp := *rec.push
	return &cp
}

// Spans returns the recorded span timeline of a task.
func (s *TaskStore) Spans(ctx context.Context, id string) []Span {
	if s.repo != nil {
		spans, err := s.repo.Spans(ctx, id)
		if err != nil {
			slog.Error("hub: load spans", "task", id, "error", err)
			return nil
		}
		return spans
	}
	owner := identity.Owner(ctx)
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.tasks[id]
	if !ok || !ownedBy(rec.ownerID, owner) {
		return nil
	}
	out := make([]Span, len(rec.spans))
	copy(out, rec.spans)
	return out
}

// ClearTerminal removes the caller's finished task records — what the console
// shows as history — and reports how many live runs it left alone.
//
// A task that is submitted, working or parked in input-required is not history
// yet: deleting it would strand the adapter goroutine that is still writing to
// it and the approval somebody is expected to answer, so "clear all" keeps it.
// The owner scope comes from ctx, so this can never reach another account's
// runs; rows with no owner (an anonymous A2A peer, a scheduler run) stay put for
// a signed in caller as well. For that reason ctx here is the *request's*, not
// the system identity the state machine writes with: a system identity would see
// every account's rows and delete them.
func (s *TaskStore) ClearTerminal(ctx context.Context) (int, int, error) {
	if s.repo != nil {
		deleted, kept, err := s.repo.ClearTerminal(ctx)
		if err != nil {
			return 0, 0, taskErr("clear_terminal", err)
		}
		return deleted, kept, nil
	}
	owner := identity.Owner(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	deleted, kept := 0, 0
	for id, rec := range s.tasks {
		if !ownedBy(rec.ownerID, owner) {
			continue
		}
		if rec.task.Status.State.IsTerminal() {
			delete(s.tasks, id)
			deleted++
			continue
		}
		kept++
	}
	return deleted, kept, nil
}

// CanTransition reports whether the A2A lifecycle allows from -> to.
func CanTransition(from, to a2a.TaskState) bool {
	if from == to {
		return false
	}
	if !from.Valid() || !to.Valid() {
		return false
	}
	if from.IsTerminal() {
		return false
	}
	switch from {
	case a2a.TaskStateSubmitted:
		return to == a2a.TaskStateWorking || to == a2a.TaskStateFailed || to == a2a.TaskStateCanceled
	case a2a.TaskStateWorking:
		return to == a2a.TaskStateInputRequired || to.IsTerminal()
	case a2a.TaskStateInputRequired:
		return to == a2a.TaskStateWorking || to == a2a.TaskStateFailed || to == a2a.TaskStateCanceled
	}
	// Only "unknown" is left: valid and not terminal, but it starts no run.
	return false
}

// ErrNoResource is returned when the registry cannot satisfy a request.
var ErrNoResource = errors.New(string(CodeNoResource))

// nowUTC is the single clock helper used for event timestamps.
func nowUTC() time.Time { return time.Now().UTC() }

// dbCtx is the context every internal persistence call uses. Task state must be
// written even when the caller hangs up, so persistence is deliberately detached
// from the request context — and it carries the system identity, because a
// detached write has no caller to attribute it to. Reads that answer a client
// use the request context instead, so row level security applies to them.
func dbCtx() context.Context { return identity.System() }

// taskErr normalises a repository failure: driver text never reaches the
// caller, only a machine readable code.
func taskErr(op string, err error) error {
	if err == nil {
		return nil
	}
	var he *httputil.Error
	if errors.As(err, &he) {
		return err
	}
	switch {
	case errors.Is(err, ErrTaskNotFound):
		return &httputil.Error{Code: CodeTaskNotFound}
	case errors.Is(err, ErrStateConflict):
		return &httputil.Error{Code: CodeInvalidStateTransition}
	default:
		slog.Error("hub: persistence failure", "op", op, "error", err)
		return &httputil.Error{Code: httputil.CodeInternal}
	}
}

func cloneTask(t *a2a.Task) *a2a.Task {
	if t == nil {
		return nil
	}
	cp := *t
	cp.Artifacts = append([]a2a.Artifact(nil), t.Artifacts...)
	cp.History = append([]a2a.Message(nil), t.History...)
	return &cp
}

// clonePeer copies a remote task address: the store hands out copies, so a
// caller mutating what it read can never rewrite the record behind it.
func clonePeer(p *adapter.PeerTask) *adapter.PeerTask {
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}
