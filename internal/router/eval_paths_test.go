package router

// The evaluation layer has two halves: the program rules that settle what they
// can, and the semantic assessor that is consulted for the rest. These cases
// cover the arms the happy-path suites do not: a store that fails mid-apply, an
// attach verdict whose owner disappeared, a model answer that names an item that
// is not in the batch, and a prompt that no longer fits its budget.

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// assess
// ---------------------------------------------------------------------------

func TestAssessorWithoutABatchDoesNotCallTheModel(t *testing.T) {
	gen := &stubGen{out: "[]"}
	a := NewLLMAssessor(gen)
	out, err := a.Assess(context.Background(), nil)
	if err != nil || len(out) != 0 {
		t.Fatalf("assess = %+v / %v, want an empty answer", out, err)
	}
	if gen.calls != 0 {
		t.Fatalf("model calls = %d, an empty batch must not cost a prompt", gen.calls)
	}
}

func TestAssessorDropsItemsOutsideTheBatch(t *testing.T) {
	// A model that numbers from zero, or answers for a trigger that was trimmed
	// out of the prompt, must not shift the verdicts of the items that are there.
	gen := &stubGen{out: `[{"i":0,"decision":"accept"},{"i":9,"decision":"accept"}]`}
	a := NewLLMAssessor(gen)
	out, err := a.Assess(context.Background(), []*Trigger{{ID: "t-1"}})
	if err != nil {
		t.Fatalf("assess: %v", err)
	}
	if len(out) != 1 || out[0].Kind != "" {
		t.Fatalf("assess = %+v, want the in-range item left untouched", out)
	}
}

func TestAssessorPromptSpillsWhenTheBatchDoesNotFit(t *testing.T) {
	gen := &stubGen{out: "[]"}
	a := NewLLMAssessor(gen).(*LLMAssessor)
	// Smaller than the static instructions alone: the very first item has to be
	// dropped, and the prompt still has to be a valid, non-empty request.
	a.promptLimit = 200
	batch := []*Trigger{{ID: "t-1", Body: "one"}, {ID: "t-2", Body: "two"}}
	prompt := a.buildPrompt(batch)
	if strings.Contains(prompt, "t-1") && strings.Contains(prompt, "BODY<<<one>>>") {
		t.Fatalf("prompt = %q, want the items spilled", prompt)
	}
	if !strings.HasPrefix(prompt, "You are the router") {
		t.Fatalf("prompt = %q, want the fixed instructions kept", prompt)
	}
}

func TestParseAssessmentWithoutJSON(t *testing.T) {
	if _, err := parseAssessment("   "); err == nil {
		t.Fatal("an empty answer must be an error, not an empty verdict list")
	}
}

// ---------------------------------------------------------------------------
// eval: rule decisions
// ---------------------------------------------------------------------------

// A non-explicit message that carries one of the source's keywords is still
// work; the keyword is what the operator uses instead of an @mention.
func TestRuleDecisionAcceptsAPolicyKeyword(t *testing.T) {
	e, store, _ := newTestEngine(t)
	store.SeedPolicy(&Policy{
		Source:   string(SourceThread),
		Mode:     PolicyCandidate,
		Keywords: []string{"deploy"},
	})
	trig := &Trigger{ID: "t-1", Source: string(SourceThread), ActorKind: ActorHuman, Body: "please DEPLOY the fix"}
	d := e.ruleDecision(context.Background(), trig)
	if d.Kind != string(DecisionAccept) || d.Reason != "keyword" {
		t.Fatalf("decision = %+v, want a keyword accept", d)
	}
}

// A thread lookup that fails leaves the trigger unanswered at the rule layer
// rather than attaching it to a guessed owner.
func TestOwnerOfIsNilWhenTheSubscriberListFails(t *testing.T) {
	e, st, _ := newErrorEngine(t)
	st.only("ListSubscribers")
	if tk := e.ownerOf(context.Background(), "th-1"); tk != nil {
		t.Fatalf("owner = %+v, want nil when the subscriber list cannot be read", tk)
	}
}

// ---------------------------------------------------------------------------
// eval: apply
// ---------------------------------------------------------------------------

func TestEvaluateDueReportsAClaimFailure(t *testing.T) {
	e, st, c := newErrorEngine(t)
	st.only("ClaimDueTriggers")
	if n, err := e.EvaluateDue(context.Background(), c.now()); n != 0 || !errors.Is(err, errStoreDown) {
		t.Fatalf("evaluate = %d / %v, want the store failure", n, err)
	}
}

// One trigger whose write fails must not stop the rest of the batch: the beat
// applies what it can and reports how many landed.
func TestEvaluateDueSkipsATriggerItCannotWrite(t *testing.T) {
	e, st, c := newErrorEngine(t)
	ctx := context.Background()
	for _, body := range []string{"first", "second"} {
		trig := cronTrigger(c, body)
		// One clock instant would otherwise collapse both onto the same
		// default dedup key.
		trig.DedupKey = "batch-" + body
		if _, _, err := e.Intake(ctx, trig); err != nil {
			t.Fatalf("intake %s: %v", body, err)
		}
	}
	st.only("SaveTrigger")
	applied, err := e.EvaluateDue(ctx, c.now())
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	if applied != 0 {
		t.Fatalf("applied = %d, want none when every write fails", applied)
	}
	// The tickets were still opened before the failing trigger write, which is
	// what lets a later pass pick the work up instead of losing it.
	tickets, _ := e.ListTickets(ctx, TicketQuery{Limit: 10})
	if len(tickets) != 2 {
		t.Fatalf("tickets = %d, want 2", len(tickets))
	}
}

func TestApplyReportsACreateFailure(t *testing.T) {
	e, st, c := newErrorEngine(t)
	ctx := context.Background()
	trig, _, err := e.Intake(ctx, cronTrigger(c, "open a ticket"))
	if err != nil || trig == nil {
		t.Fatalf("intake: %v", err)
	}
	st.only("SaveTicket")
	if err := e.apply(ctx, trig, Decision{Kind: string(DecisionAccept)}, "batch", c.now()); !errors.Is(err, errStoreDown) {
		t.Fatalf("apply err = %v, want the store failure", err)
	}
}

func TestApplyAttachReportsAReadFailure(t *testing.T) {
	e, st, c := newErrorEngine(t)
	ctx := context.Background()
	trig, _, err := e.Intake(ctx, cronTrigger(c, "attach"))
	if err != nil || trig == nil {
		t.Fatalf("intake: %v", err)
	}
	st.only("GetTicket")
	d := Decision{Kind: string(DecisionAttach), TicketID: "tkt-owner"}
	if err := e.apply(ctx, trig, d, "batch", c.now()); !errors.Is(err, errStoreDown) {
		t.Fatalf("apply err = %v, want the store failure", err)
	}
}

func TestApplyAttachReportsAFailedRebuild(t *testing.T) {
	e, st, c := newErrorEngine(t)
	ctx := context.Background()
	openTicket(t, st.MemoryStore, "tkt-closed", TicketDone)
	trig, _, err := e.Intake(ctx, cronTrigger(c, "late follow up"))
	if err != nil || trig == nil {
		t.Fatalf("intake: %v", err)
	}
	// The owner is gone, so the verdict becomes a create — and that create is
	// what fails here.
	st.only("SaveTicket")
	d := Decision{Kind: string(DecisionAttach), TicketID: "tkt-closed"}
	if err := e.apply(ctx, trig, d, "batch", c.now()); !errors.Is(err, errStoreDown) {
		t.Fatalf("apply err = %v, want the store failure", err)
	}
}

func TestApplyAttachReportsAFailedThreadBinding(t *testing.T) {
	e, st, c := newErrorEngine(t)
	ctx := context.Background()
	owner := openTicket(t, st.MemoryStore, "tkt-owner", TicketQueued)
	trig, _, err := e.Intake(ctx, cronTrigger(c, "reply"))
	if err != nil || trig == nil {
		t.Fatalf("intake: %v", err)
	}
	trig.ThreadID = "th-attach"
	st.only("SaveSubscription")
	d := Decision{Kind: string(DecisionAttach), TicketID: owner.ID}
	if err := e.apply(ctx, trig, d, "batch", c.now()); !errors.Is(err, errStoreDown) {
		t.Fatalf("apply err = %v, want the store failure", err)
	}
}

// A human message attached to its owning ticket wakes that ticket, so the next
// assignment happens on the next beat rather than when the last one finished.
func TestApplyAttachWakesTheOwnerForAHumanMessage(t *testing.T) {
	e, store, c := newTestEngine(t)
	ctx := context.Background()
	owner := openTicket(t, store, "tkt-owner", TicketQueued)
	trig, _, err := e.Intake(ctx, &Trigger{
		Source: string(SourceThread), ActorKind: ActorHuman, ActorID: "u-1",
		ThreadID: "th-human", Body: "one more thing", Explicit: true,
	})
	if err != nil || trig == nil {
		t.Fatalf("intake: %v", err)
	}
	d := Decision{Kind: string(DecisionAttach), TicketID: owner.ID}
	if err := e.apply(ctx, trig, d, "batch", c.now()); err != nil {
		t.Fatalf("apply: %v", err)
	}
	tk, err := store.GetTicket(ctx, owner.ID)
	if err != nil || tk == nil {
		t.Fatalf("reload owner: %v", err)
	}
	if tk.WaitsForPerson {
		t.Fatal("a human message must clear the parked flag")
	}
	if tk.LastError != "" || !tk.NextTryAt.Equal(c.now()) {
		t.Fatalf("ticket = %+v, want it queued at the beat instant", tk)
	}
}

func TestApplyReportsATriggerWriteFailure(t *testing.T) {
	e, st, c := newErrorEngine(t)
	ctx := context.Background()
	trig, _, err := e.Intake(ctx, cronTrigger(c, "nothing"))
	if err != nil || trig == nil {
		t.Fatalf("intake: %v", err)
	}
	st.only("SaveTrigger")
	if err := e.apply(ctx, trig, Decision{Kind: string(DecisionIgnore)}, "batch", c.now()); !errors.Is(err, errStoreDown) {
		t.Fatalf("apply err = %v, want the store failure", err)
	}
}

func TestApplyReportsADecisionWriteFailure(t *testing.T) {
	e, st, c := newErrorEngine(t)
	ctx := context.Background()
	trig, _, err := e.Intake(ctx, cronTrigger(c, "nothing"))
	if err != nil || trig == nil {
		t.Fatalf("intake: %v", err)
	}
	st.only("AppendDecision")
	if err := e.apply(ctx, trig, Decision{Kind: string(DecisionIgnore)}, "batch", c.now()); !errors.Is(err, errStoreDown) {
		t.Fatalf("apply err = %v, want the store failure", err)
	}
}

func TestCreateTicketReportsAFailedThreadBinding(t *testing.T) {
	e, st, c := newErrorEngine(t)
	ctx := context.Background()
	trig, _, err := e.Intake(ctx, cronTrigger(c, "open and subscribe"))
	if err != nil || trig == nil {
		t.Fatalf("intake: %v", err)
	}
	trig.ThreadID = "th-new"
	st.only("SaveThread")
	if err := e.apply(ctx, trig, Decision{Kind: string(DecisionAccept)}, "batch", c.now()); !errors.Is(err, errStoreDown) {
		t.Fatalf("apply err = %v, want the store failure", err)
	}
}

// ---------------------------------------------------------------------------
// query normalisation
// ---------------------------------------------------------------------------

func TestQueriesClampTheirLimit(t *testing.T) {
	tq := TriggerQuery{Limit: 5000}
	tq.Normalize()
	if tq.Limit != 200 {
		t.Fatalf("trigger limit = %d, want the 200 cap", tq.Limit)
	}
	q := TicketQuery{Limit: 5000}
	q.Normalize()
	if q.Limit != 200 {
		t.Fatalf("ticket limit = %d, want the 200 cap", q.Limit)
	}
}
