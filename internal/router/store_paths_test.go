package router

// The in-memory port, the hub executor and the engine's closing rules. These are
// the parts a database-backed instance exercises only under load: a pruned row
// that still sits in the order list, a worker that answers nothing, a close that
// cannot write the ticket it just ended.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"agenthub/internal/a2a"
)

// ---------------------------------------------------------------------------
// memory store
// ---------------------------------------------------------------------------

func TestMemoryStoreClaimStopsAtTheLimit(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	now := testInstant()
	for _, id := range []string{"trg-1", "trg-2"} {
		tk := &Trigger{ID: id, Source: string(SourceManual), Disposition: string(DispositionPending), DueAt: now, UpdatedAt: now}
		if _, err := store.AppendTrigger(ctx, tk); err != nil {
			t.Fatalf("append %s: %v", id, err)
		}
	}
	got, err := store.ClaimDueTriggers(ctx, now, 1)
	if err != nil || len(got) != 1 {
		t.Fatalf("claim = %d / %v, want exactly the limit", len(got), err)
	}
	// The second row is untouched, so the next pass still sees it as due.
	rest, _ := store.ClaimDueTriggers(ctx, now, 10)
	if len(rest) != 1 || rest[0].ID != "trg-2" {
		t.Fatalf("second claim = %+v, want the remaining trigger", rest)
	}
}

func TestMemoryStoreSkipsAnOrderEntryWithoutARow(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	now := testInstant()
	tk := &Trigger{ID: "trg-gone", Source: string(SourceManual), UpdatedAt: now}
	if _, err := store.AppendTrigger(ctx, tk); err != nil {
		t.Fatalf("append: %v", err)
	}
	// A row can disappear (retention, an operator's delete) while the insertion
	// order still names it; listings have to tolerate that, not panic on a nil.
	delete(store.triggers, tk.ID)

	out, err := store.ListTriggers(ctx, TriggerQuery{Limit: 10})
	if err != nil || len(out) != 0 {
		t.Fatalf("list = %+v / %v, want nothing for a dangling order entry", out, err)
	}
	if removed, err := store.Prune(ctx, now.Add(time.Hour), 10); err != nil || removed != 0 {
		t.Fatalf("prune = %d / %v, want the dangling entry skipped", removed, err)
	}
}

func TestMemoryStoreCountsSubscriptions(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	if err := store.SaveSubscription(ctx, &Subscription{ThreadID: "th-1", TicketID: "tkt-1", At: testInstant()}); err != nil {
		t.Fatalf("save subscription: %v", err)
	}
	if n, err := store.CountSubscriptions(ctx); err != nil || n != 1 {
		t.Fatalf("count = %d / %v, want 1", n, err)
	}
}

func TestMemoryStorePruneKeepsFreshHistory(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	old := testInstant().Add(-2 * time.Hour)
	fresh := testInstant()
	for _, at := range []time.Time{old, fresh} {
		if err := store.AppendDecision(ctx, &Decision{ID: newID("dec"), Kind: string(DecisionIgnore), At: at}); err != nil {
			t.Fatalf("append decision: %v", err)
		}
	}
	removed, err := store.Prune(ctx, testInstant().Add(-time.Hour), 10)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want only the old decision", removed)
	}
	left, err := store.ListDecisions(ctx, TriggerQuery{Limit: 10})
	if err != nil || len(left) != 1 || !left[0].At.Equal(fresh) {
		t.Fatalf("decisions = %+v / %v, want the fresh one kept", left, err)
	}
}

// ---------------------------------------------------------------------------
// hub executor
// ---------------------------------------------------------------------------

// ownedStub is stubRunner plus the optional SendAs method, which is what makes
// the executor attribute the run to the ticket's actor.
type ownedStub struct {
	*stubRunner
	ownerIDs []string
}

func (r *ownedStub) SendAs(ctx context.Context, ownerID string, p a2a.MessageSendParams) (*a2a.Task, error) {
	r.ownerIDs = append(r.ownerIDs, ownerID)
	return r.stubRunner.Send(ctx, p)
}

func TestLaunchAttributesTheRunToTheTicketActor(t *testing.T) {
	runner := &ownedStub{stubRunner: &stubRunner{task: taskIn(a2a.TaskStateCompleted)}}
	x := NewHubExecutor(runner, NewMemoryStore(), nil, nil)
	tk := &Ticket{ID: "tkt-1", Goal: "do it", Resource: "res-1", OwnerID: "u-1", CreatedAt: testInstant()}

	res, err := x.Launch(context.Background(), tk, nil)
	if err != nil || res.State != AssignmentReported {
		t.Fatalf("launch = %+v / %v", res, err)
	}
	if len(runner.ownerIDs) != 1 || runner.ownerIDs[0] != "u-1" {
		t.Fatalf("owners = %v, want the ticket actor", runner.ownerIDs)
	}
	if len(runner.sent) != 1 {
		t.Fatalf("sends = %d, want the one attributed send", len(runner.sent))
	}
}

func TestLaunchReportsAMissingTask(t *testing.T) {
	x := NewHubExecutor(&stubRunner{}, NewMemoryStore(), nil, nil)
	tk := &Ticket{ID: "tkt-1", Goal: "do it", Resource: "res-1", CreatedAt: testInstant()}
	res, err := x.Launch(context.Background(), tk, nil)
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	if res.State != AssignmentFailed || res.Error != "no_task" {
		t.Fatalf("result = %+v, want the explicit no_task failure", res)
	}
}

func TestLaunchSurvivesAFailedThreadLink(t *testing.T) {
	x := NewHubExecutor(&stubRunner{task: taskIn(a2a.TaskStateCompleted)}, NewMemoryStore(), nil,
		func(context.Context, string, string, string) error { return errors.New("thread gone") })
	tk := &Ticket{ID: "tkt-1", Goal: "do it", Resource: "res-1", Focus: "th-1", CreatedAt: testInstant()}
	res, err := x.Launch(context.Background(), tk, nil)
	if err != nil || res.State != AssignmentReported {
		t.Fatalf("launch = %+v / %v, a missing link must not fail the run", res, err)
	}
}

func TestResultCarriesTheStatusMessage(t *testing.T) {
	text := func(state a2a.TaskState, body string) *a2a.Task {
		msg := a2a.NewMessage(a2a.RoleAgent, a2a.NewTextPart(body))
		return &a2a.Task{ID: "task-1", Status: a2a.TaskStatus{State: state, Message: &msg}}
	}

	waiting := resultOf(text(a2a.TaskStateInputRequired, "approve the deploy?"), nil)
	if waiting.State != AssignmentWaiting || !waiting.WaitsForPerson || waiting.Note != "approve the deploy?" {
		t.Fatalf("waiting result = %+v, want the parked question as the note", waiting)
	}

	failed := resultOf(text(a2a.TaskStateFailed, "provider refused"), nil)
	if failed.State != AssignmentFailed || failed.Error != "provider refused" {
		t.Fatalf("failed result = %+v, want the status text as the error", failed)
	}

	// A run handed back while still submitted is reported, not lost: losing it
	// would leave the ticket running with no assignment behind it.
	submitted := resultOf(taskIn(a2a.TaskStateSubmitted), nil)
	if submitted.State != AssignmentReported {
		t.Fatalf("submitted result = %+v, want reported", submitted)
	}
}

// ---------------------------------------------------------------------------
// engine closing rules
// ---------------------------------------------------------------------------

func TestCloseThreadReportsAThreadReadFailure(t *testing.T) {
	e, st, _ := newErrorEngine(t)
	st.only("GetThread")
	if err := e.CloseThread(context.Background(), "th-1", "done"); !errors.Is(err, errStoreDown) {
		t.Fatalf("close err = %v, want %v", err, errStoreDown)
	}
}

func TestCloseThreadReportsAFailedTicketEnd(t *testing.T) {
	e, st, _ := newErrorEngine(t)
	ctx := context.Background()
	now := e.now()
	tk := &Ticket{ID: "tkt-1", State: TicketQueued, Resource: "res-agent", CreatedAt: now, UpdatedAt: now, NextTryAt: now}
	if err := st.MemoryStore.SaveTicket(ctx, tk); err != nil {
		t.Fatalf("save ticket: %v", err)
	}
	if err := st.MemoryStore.SaveSubscription(ctx, &Subscription{ThreadID: "th-1", TicketID: tk.ID, At: now}); err != nil {
		t.Fatalf("save subscription: %v", err)
	}
	if err := st.MemoryStore.SaveThread(ctx, &Thread{ID: "th-1", UpdatedAt: now}); err != nil {
		t.Fatalf("save thread: %v", err)
	}
	st.only("SaveTicket")
	if err := e.CloseThread(ctx, "th-1", "done"); !errors.Is(err, errStoreDown) {
		t.Fatalf("close err = %v, want %v", err, errStoreDown)
	}
}

func TestCancelTicketReportsAFailedWrite(t *testing.T) {
	e, st, _ := newErrorEngine(t)
	openTicket(t, st.MemoryStore, "tkt-1", TicketQueued)
	st.only("SaveTicket")
	if err := e.CancelTicket(context.Background(), "tkt-1"); !errors.Is(err, errStoreDown) {
		t.Fatalf("cancel err = %v, want %v", err, errStoreDown)
	}
}

func TestEndTicketLeavesAnUnroutedFollowUpAlone(t *testing.T) {
	e, store, c := newTestEngine(t)
	ctx := context.Background()
	tk := openTicket(t, store, "tkt-1", TicketRunning)
	trig := &Trigger{
		ID: "trg-1", Source: string(SourceThread), TicketID: tk.ID,
		Disposition: string(DispositionPending), At: c.now(), UpdatedAt: c.now(),
	}
	if _, err := store.AppendTrigger(ctx, trig); err != nil {
		t.Fatalf("append trigger: %v", err)
	}
	if err := e.endTicket(ctx, tk, TicketDone); err != nil {
		t.Fatalf("end ticket: %v", err)
	}
	saved, err := store.GetTrigger(ctx, trig.ID)
	if err != nil || saved == nil {
		t.Fatalf("reload trigger: %v", err)
	}
	// It was never routed, so it never belonged to this ticket and must not be
	// requeued with a cleared ticket id.
	if saved.Disposition != string(DispositionPending) || saved.TicketID != tk.ID {
		t.Fatalf("trigger = %+v, want it left untouched", saved)
	}
}

func TestEndTicketRequeuesALateFollowUp(t *testing.T) {
	e, store, c := newTestEngine(t)
	ctx := context.Background()
	tk := openTicket(t, store, "tkt-1", TicketRunning)
	eventCh, cancel := e.Bus().Subscribe("", 8)
	defer cancel()
	trig := &Trigger{
		ID: "trg-late", Source: string(SourceThread), TicketID: tk.ID,
		Disposition: string(DispositionRouted), At: c.now().Add(time.Minute), UpdatedAt: c.now(),
	}
	if _, err := store.AppendTrigger(ctx, trig); err != nil {
		t.Fatalf("append trigger: %v", err)
	}
	if err := e.endTicket(ctx, tk, TicketDone); err != nil {
		t.Fatalf("end ticket: %v", err)
	}
	saved, err := store.GetTrigger(ctx, trig.ID)
	if err != nil || saved == nil {
		t.Fatalf("reload trigger: %v", err)
	}
	if saved.Disposition != string(DispositionPending) || saved.TicketID != "" {
		t.Fatalf("trigger = %+v, want it returned to the queue", saved)
	}
	// The console learns about the requeue from the same stream every other
	// transition uses.
	for {
		select {
		case ev := <-eventCh:
			if ev.Kind == EventTriggerRequeued && ev.Subject == trig.ID {
				return
			}
		default:
			t.Fatal("no requeue event published")
		}
	}
}

func TestFollowsDoneIgnoresFollowedThreadsWhenOneIsOwned(t *testing.T) {
	e, store, c := newTestEngine(t)
	ctx := context.Background()
	if err := store.SaveThread(ctx, &Thread{ID: "th-own", Closed: true, UpdatedAt: c.now()}); err != nil {
		t.Fatalf("save own thread: %v", err)
	}
	if err := store.SaveThread(ctx, &Thread{ID: "th-follow", UpdatedAt: c.now()}); err != nil {
		t.Fatalf("save followed thread: %v", err)
	}
	for _, sub := range []*Subscription{
		{ThreadID: "th-own", TicketID: "tkt-1", Own: true, At: c.now()},
		{ThreadID: "th-follow", TicketID: "tkt-1", At: c.now()},
	} {
		if err := store.SaveSubscription(ctx, sub); err != nil {
			t.Fatalf("save subscription: %v", err)
		}
	}
	// The ticket opened th-own; th-follow is only context, so it finishes when
	// the thread it owns is closed even though the followed one is still open.
	if !e.followsDone(ctx, "tkt-1") {
		t.Fatal("a ticket that owns a closed thread must be done")
	}
}

func TestGetTicketReportsAReadFailure(t *testing.T) {
	e, st, _ := newErrorEngine(t)
	st.only("GetTicket")
	if _, err := e.GetTicket(context.Background(), "tkt-1"); !errors.Is(err, errStoreDown) {
		t.Fatalf("detail err = %v, want %v", err, errStoreDown)
	}
}

func TestNewIDFallsBackWithoutEntropy(t *testing.T) {
	old := randRead
	randRead = func([]byte) (int, error) { return 0, errors.New("rng unavailable") }
	t.Cleanup(func() { randRead = old })

	id := newID("tkt")
	if !strings.HasPrefix(id, "tkt-") || len(id) <= len("tkt-") {
		t.Fatalf("newID = %q, want a prefixed timestamp fallback", id)
	}
}
