package router

// The beat is three cooperating pieces: the cron source that turns due schedules
// into triggers, the pass loop that evaluates and dispatches, and the service
// facade the HTTP layer holds. Each of them degrades instead of stopping when one
// collaborator fails, which is the half these cases exercise.

import (
	"context"
	"errors"
	"testing"
	"time"

	"agenthub/internal/a2a"
	"agenthub/internal/schedules"
)

// errorSchedules is fakeSchedules with an injectable read and write failure: the
// scanner has to survive both, because a schedule table that cannot be read is a
// bad beat, not a dead process.
type errorSchedules struct {
	*fakeSchedules
	listErr   error
	updateErr error
}

func (s *errorSchedules) List(ctx context.Context, ownerID string) ([]*schedules.Schedule, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.fakeSchedules.List(ctx, ownerID)
}

func (s *errorSchedules) Update(ctx context.Context, sc *schedules.Schedule, ownerID string) (*schedules.Schedule, error) {
	if s.updateErr != nil {
		return nil, s.updateErr
	}
	return s.fakeSchedules.Update(ctx, sc, ownerID)
}

func dueSchedule(id, expr string) *schedules.Schedule {
	return &schedules.Schedule{
		ID: id, Goal: "daily digest", Trigger: string(schedules.TriggerCron),
		CronExpr: expr, Enabled: true, OwnerID: "u-1",
	}
}

// ---------------------------------------------------------------------------
// cron source
// ---------------------------------------------------------------------------

func TestCronSourceRespectsItsScanInterval(t *testing.T) {
	e, _, c := newTestEngine(t)
	store := &fakeSchedules{rows: []*schedules.Schedule{dueSchedule("sched-1", "0 * * * *")}}
	src := NewCronSource(store, e)
	src.Interval = time.Minute

	if fired, err := src.Scan(context.Background(), c.now()); fired != 1 || err != nil {
		t.Fatalf("first scan = %d / %v, want one firing", fired, err)
	}
	// Inside the interval the table is not even read, so a due row is left for
	// the next crank rather than fired twice.
	fired, err := src.Scan(context.Background(), c.now().Add(time.Second))
	if fired != 0 || err != nil {
		t.Fatalf("second scan = %d / %v, want a throttled no-op", fired, err)
	}
}

func TestCronSourceReportsAListFailure(t *testing.T) {
	e, _, c := newTestEngine(t)
	src := NewCronSource(&errorSchedules{fakeSchedules: &fakeSchedules{}, listErr: errStoreDown}, e)
	src.Interval = 0
	if fired, err := src.Scan(context.Background(), c.now()); fired != 0 || !errors.Is(err, errStoreDown) {
		t.Fatalf("scan = %d / %v, want the store failure", fired, err)
	}
}

func TestCronSourceReportsAFailedInvalidMark(t *testing.T) {
	e, _, c := newTestEngine(t)
	store := &errorSchedules{
		fakeSchedules: &fakeSchedules{rows: []*schedules.Schedule{dueSchedule("sched-bad", "not a cron")}},
		updateErr:     errStoreDown,
	}
	src := NewCronSource(store, e)
	src.Interval = 0
	// The row stays enabled and the scan keeps going: a broken expression is the
	// operator's to fix, not a reason to stop firing everything else.
	fired, err := src.Scan(context.Background(), c.now())
	if fired != 0 || err != nil {
		t.Fatalf("scan = %d / %v, want no firing and no error", fired, err)
	}
	if store.rows[0].LastStatus != "" {
		t.Fatalf("status = %q, the failed write must not be pretended", store.rows[0].LastStatus)
	}
}

func TestCronSourceSkipsATriggerTheEngineRefuses(t *testing.T) {
	e, st, c := newErrorEngine(t)
	store := &fakeSchedules{rows: []*schedules.Schedule{dueSchedule("sched-1", "0 * * * *")}}
	src := NewCronSource(store, e)
	src.Interval = 0
	st.only("AppendTrigger")
	if fired, err := src.Scan(context.Background(), c.now()); fired != 0 || err != nil {
		t.Fatalf("scan = %d / %v, want the refusal swallowed", fired, err)
	}
}

func TestCronSourceDoesNotFireTheSameMinuteTwice(t *testing.T) {
	e, _, c := newTestEngine(t)
	store := &fakeSchedules{rows: []*schedules.Schedule{dueSchedule("sched-1", "0 * * * *")}}
	src := NewCronSource(store, e)
	src.Interval = 0

	if fired, err := src.Scan(context.Background(), c.now()); fired != 1 || err != nil {
		t.Fatalf("first scan = %d / %v, want one firing", fired, err)
	}
	// The stored next run is cleared so the row is due again, but the minute
	// dedup key is the same: a restart inside one minute must not duplicate.
	store.rows[0].NextRun = ""
	if fired, err := src.Scan(context.Background(), c.now().Add(30*time.Second)); fired != 0 || err != nil {
		t.Fatalf("second scan = %d / %v, want the dedup to hold", fired, err)
	}
}

func TestCronSourceReportsAFailedAdvance(t *testing.T) {
	e, _, c := newTestEngine(t)
	store := &errorSchedules{fakeSchedules: &fakeSchedules{rows: []*schedules.Schedule{dueSchedule("sched-1", "0 * * * *")}}}
	src := NewCronSource(store, e)
	src.Interval = 0
	if fired, err := src.Scan(context.Background(), c.now()); fired != 1 || err != nil {
		t.Fatalf("scan = %d / %v, want the firing counted", fired, err)
	}
	store.updateErr = errStoreDown
	store.rows[0].NextRun = ""
	// The trigger was already handed to the engine before the row update runs,
	// so the firing counts even though its next run could not be stored.
	if fired, err := src.Scan(context.Background(), c.now().Add(time.Hour)); fired != 1 || err != nil {
		t.Fatalf("scan with a failing advance = %d / %v", fired, err)
	}
}

// ---------------------------------------------------------------------------
// passes
// ---------------------------------------------------------------------------

func TestPassRecordsACronScanFailure(t *testing.T) {
	e, _, c := newTestEngine(t)
	src := NewCronSource(&errorSchedules{fakeSchedules: &fakeSchedules{}, listErr: errStoreDown}, e)
	p := NewPasses(PassOptions{Engine: e, Schedules: src, Clock: c.now})
	p.pass(context.Background())
	passes, _, _, lastErr := p.Snapshot()
	// The scan failure is recorded on its own beat counter, then the evaluation
	// that follows overwrites the error slot with its own clean result.
	if passes != 2 || lastErr != "" {
		t.Fatalf("stats = %d / %q, want the pass to continue after the scan failure", passes, lastErr)
	}
	triggers, _ := e.ListTriggers(context.Background(), TriggerQuery{Limit: 10})
	if len(triggers) != 0 {
		t.Fatalf("triggers = %d, an unreadable schedule table must fire nothing", len(triggers))
	}
}

func TestPassRecordsAnEvaluationFailure(t *testing.T) {
	e, st, c := newErrorEngine(t)
	st.only("ClaimDueTriggers")
	p := NewPasses(PassOptions{Engine: e, Clock: c.now})
	p.pass(context.Background())
	passes, _, _, lastErr := p.Snapshot()
	if passes != 1 || lastErr != errStoreDown.Error() {
		t.Fatalf("stats = %d / %q, want the evaluation failure recorded", passes, lastErr)
	}
}

func TestPassSurvivesAFailedRetentionSweep(t *testing.T) {
	e, st, c := newErrorEngine(t)
	st.only("Prune")
	p := NewPasses(PassOptions{Engine: e, Clock: c.now, PruneEvery: time.Minute, TriggerTTL: time.Hour})
	p.pass(context.Background())
	if p.lastPrune.IsZero() {
		t.Fatal("the sweep must advance its own schedule even when the delete fails")
	}
}

func TestDispatchStopsWhenNoTicketCanBeClaimed(t *testing.T) {
	e, st, c := newErrorEngine(t)
	st.only("ListTickets")
	exec := &stubExec{}
	p := NewPasses(PassOptions{Engine: e, Clock: c.now, Executor: exec, MaxParallel: 1})
	p.dispatch(context.Background(), c.now())
	if exec.callCount() != 0 {
		t.Fatalf("launches = %d, want none when the ticket list cannot be read", exec.callCount())
	}
}

// emptyExecutor is a Worker layer that answers nothing at all — the shape a
// mis-wired adapter has, which must still leave a recorded failure rather than a
// ticket stuck in running.
type emptyExecutor struct{}

func (emptyExecutor) Launch(context.Context, *Ticket, *Assignment) (*AssignmentResult, error) {
	return nil, nil
}
func (emptyExecutor) Input(context.Context, *Ticket, string) (*AssignmentResult, error) {
	return nil, nil
}
func (emptyExecutor) Cancel(context.Context, *Ticket) error { return nil }

// silentErrorExecutor fails without describing the failure on the result.
type silentErrorExecutor struct{ err error }

func (s silentErrorExecutor) Launch(context.Context, *Ticket, *Assignment) (*AssignmentResult, error) {
	return &AssignmentResult{State: AssignmentFailed}, s.err
}
func (s silentErrorExecutor) Input(context.Context, *Ticket, string) (*AssignmentResult, error) {
	return nil, s.err
}
func (s silentErrorExecutor) Cancel(context.Context, *Ticket) error { return s.err }

// runLaunch invokes one launch synchronously, with the counters the beat would
// have set. launch is a goroutine body; the tests that pin its failure arms call
// it directly so the outcome is observable instead of raced.
func runLaunch(p *Passes, tk *Ticket, a *Assignment) {
	p.inflight.Add(1)
	p.wg.Add(1)
	p.launch(context.Background(), tk, a)
	p.wg.Wait()
}

func TestLaunchRecordsAnEmptyExecutorAnswer(t *testing.T) {
	e, store, c := newTestEngine(t)
	tk := openTicket(t, store, "tkt-empty", TicketQueued)
	p := NewPasses(PassOptions{Engine: e, Clock: c.now, Executor: emptyExecutor{}})
	runLaunch(p, tk, &Assignment{ID: "asg-1", TicketID: tk.ID})

	saved, err := store.GetTicket(context.Background(), tk.ID)
	if err != nil || saved == nil {
		t.Fatalf("reload ticket: %v", err)
	}
	if saved.LastError != "executor returned nothing" {
		t.Fatalf("last error = %q, want the empty answer recorded", saved.LastError)
	}
}

func TestLaunchRecordsAnExecutorErrorThatTheResultOmits(t *testing.T) {
	e, store, c := newTestEngine(t)
	tk := openTicket(t, store, "tkt-err", TicketQueued)
	p := NewPasses(PassOptions{Engine: e, Clock: c.now, Executor: silentErrorExecutor{err: errors.New("adapter down")}})
	runLaunch(p, tk, &Assignment{ID: "asg-1", TicketID: tk.ID})

	saved, err := store.GetTicket(context.Background(), tk.ID)
	if err != nil || saved == nil {
		t.Fatalf("reload ticket: %v", err)
	}
	if saved.LastError != "adapter down" {
		t.Fatalf("last error = %q, want the executor error carried over", saved.LastError)
	}
}

func TestLaunchReportsAFailedRecord(t *testing.T) {
	e, st, c := newErrorEngine(t)
	tk := openTicket(t, st.MemoryStore, "tkt-1", TicketQueued)
	st.only("SaveAssignment")
	p := NewPasses(PassOptions{Engine: e, Clock: c.now, Executor: &stubExec{}})
	runLaunch(p, tk, &Assignment{ID: "asg-1", TicketID: tk.ID})

	saved, err := st.MemoryStore.GetTicket(context.Background(), tk.ID)
	if err != nil || saved == nil {
		t.Fatalf("reload ticket: %v", err)
	}
	// The record failed before the ticket was moved, so it stays queued for the
	// next beat instead of being left in running forever.
	if saved.State != TicketQueued {
		t.Fatalf("state = %q, want it still queued", saved.State)
	}
}

func TestDrainBoundsAWedgedWorker(t *testing.T) {
	p := NewPasses(PassOptions{})
	p.stopGrace = 20 * time.Millisecond
	p.wg.Add(1) // a worker that never finishes
	started := time.Now()
	p.drain()
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("drain took %v, want it bounded by the grace period", elapsed)
	}
	p.wg.Done()
}

// ---------------------------------------------------------------------------
// service
// ---------------------------------------------------------------------------

func TestNewServiceDefaultsTheClock(t *testing.T) {
	svc := NewService(ServiceOptions{Store: NewMemoryStore()})
	t.Cleanup(svc.Stop)
	if got := svc.Engine().now(); time.Since(got) > time.Minute {
		t.Fatalf("engine clock = %v, want the wall clock", got)
	}
}

// serviceOver builds the facade over an arbitrary store, which is what the
// failure cases below need: newTestService only accepts the memory store.
func serviceOver(t *testing.T, store Store, runner TaskRunner) *Service {
	t.Helper()
	svc := NewService(ServiceOptions{
		Store: store, Runner: runner, Clock: testInstant,
		Resource: "res-agent", RetryBase: time.Millisecond,
	})
	t.Cleanup(svc.Stop)
	return svc
}

func TestServiceStatsReportsAStoreFailure(t *testing.T) {
	st := newFailingStore()
	st.only("CountTriggers")
	svc := serviceOver(t, st, &stubRunner{})
	if _, err := svc.Stats(context.Background()); !errors.Is(err, errStoreDown) {
		t.Fatalf("stats err = %v, want %v", err, errStoreDown)
	}
}

func TestServiceInjectReportsAStoreFailure(t *testing.T) {
	st := newFailingStore()
	st.only("AppendTrigger")
	svc := serviceOver(t, st, &stubRunner{})
	trig, fresh, err := svc.Inject(context.Background(), cronTrigger(&clock{at: testInstant()}, "lost"))
	if trig != nil || fresh || !errors.Is(err, errStoreDown) {
		t.Fatalf("inject = %v / %v / %v, want the store failure", trig, fresh, err)
	}
}

func TestServiceRunScheduleReportsAnIntakeFailure(t *testing.T) {
	st := newFailingStore()
	st.only("AppendTrigger")
	schedulesStore := &stubSchedules{items: map[string]*schedules.Schedule{
		"sched-1": {ID: "sched-1", Goal: "run me", OwnerID: "u-1"},
	}}
	svc := NewService(ServiceOptions{
		Store: st, Runner: &stubRunner{}, Clock: testInstant,
		Resource: "res-agent", Schedules: schedulesStore,
	})
	t.Cleanup(svc.Stop)
	if _, err := svc.RunSchedule(context.Background(), "sched-1", "u-1"); !errors.Is(err, errStoreDown) {
		t.Fatalf("run schedule err = %v, want %v", err, errStoreDown)
	}
}

func TestServiceCancelTicketReportsAReadFailure(t *testing.T) {
	st := newFailingStore()
	st.only("GetTicket")
	svc := serviceOver(t, st, &stubRunner{})
	if err := svc.CancelTicket(context.Background(), "tkt-1"); !errors.Is(err, errStoreDown) {
		t.Fatalf("cancel err = %v, want %v", err, errStoreDown)
	}
}

func TestServiceCancelTicketSurvivesATaskCancelFailure(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	tk := openTicket(t, store, "tkt-1", TicketQueued)
	tk.TaskID = "task-1"
	if err := store.SaveTicket(ctx, tk); err != nil {
		t.Fatalf("save ticket: %v", err)
	}
	svc := serviceOver(t, store, &stubRunner{task: taskIn(a2a.TaskStateCompleted), err: errors.New("hub down")})
	if err := svc.CancelTicket(ctx, "tkt-1"); err != nil {
		t.Fatalf("cancel: %v, want the failed task cancel swallowed", err)
	}
	saved, err := store.GetTicket(ctx, tk.ID)
	if err != nil || saved == nil {
		t.Fatalf("reload ticket: %v", err)
	}
	if saved.State != TicketCanceled {
		t.Fatalf("state = %q, want the ticket closed locally", saved.State)
	}
}
