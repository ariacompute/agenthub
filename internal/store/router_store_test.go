package store

import (
	"context"
	"testing"
	"time"

	"agenthub/internal/router"
)

// The router store is the two layer scheduler state: triggers in, decisions,
// tickets, assignments and a live stream out. Every hop is a row so "why did the
// router do that" stays answerable, and the memory implementation in
// internal/router is the behavioural twin these cases follow.

func TestRouterStoreTriggers(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewRouterStore(db)
	source := uniqueName("rtr-source")
	thread := uniqueID("thread")
	ticket := uniqueID("ticket")
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM router_triggers WHERE source = ?`, source).Error })

	first := &router.Trigger{
		ID:          uniqueID("trg"),
		Source:      source,
		SourceID:    "ext-1",
		ThreadID:    thread,
		ActorID:     "u-1",
		ActorName:   "Ada",
		ActorKind:   "user",
		Kind:        "message",
		Body:        "please run the report",
		Explicit:    true,
		Meta:        map[string]any{"channel": "slack"},
		DedupKey:    uniqueName("dedup"),
		Disposition: string(router.DispositionPending),
		TicketID:    ticket,
		DueAt:       time.Now().UTC().Add(-time.Minute),
		At:          time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	fresh, err := store.AppendTrigger(ctx, first)
	if err != nil {
		t.Fatalf("AppendTrigger: %v", err)
	}
	if !fresh {
		t.Fatal("AppendTrigger reported a first write as a duplicate")
	}
	// The same dedup key is a redelivered webhook: swallowed, not fatal.
	dup := *first
	dup.ID = uniqueID("trg")
	fresh, err = store.AppendTrigger(ctx, &dup)
	if err != nil {
		t.Fatalf("AppendTrigger(dup): %v", err)
	}
	if fresh {
		t.Fatal("AppendTrigger accepted a redelivery as fresh")
	}
	// The same primary key is also a no-op.
	sameID := *first
	sameID.DedupKey = ""
	fresh, err = store.AppendTrigger(ctx, &sameID)
	if err != nil {
		t.Fatalf("AppendTrigger(same id): %v", err)
	}
	if fresh {
		t.Fatal("AppendTrigger accepted a repeated id as fresh")
	}

	got, err := store.GetTrigger(ctx, first.ID)
	if err != nil {
		t.Fatalf("GetTrigger: %v", err)
	}
	if got == nil || got.ID != first.ID || got.Body != first.Body || !got.Explicit {
		t.Fatalf("GetTrigger = %+v", got)
	}
	if got.Meta["channel"] != "slack" {
		t.Fatalf("meta = %v", got.Meta)
	}
	if got.At.Location() != time.UTC {
		t.Fatalf("at = %v, want UTC", got.At)
	}
	if got, err := store.GetTrigger(ctx, uniqueID("trg-missing")); err != nil || got != nil {
		t.Fatalf("GetTrigger(missing) = %+v, %v", got, err)
	}

	// The listing honours each filter and clamps the limit.
	bySource, err := store.ListTriggers(ctx, router.TriggerQuery{Source: source, Limit: 1})
	if err != nil {
		t.Fatalf("ListTriggers(source): %v", err)
	}
	if len(bySource) != 1 {
		t.Fatalf("ListTriggers(source) = %d rows", len(bySource))
	}
	for _, q := range []router.TriggerQuery{
		{Source: source, Disposition: string(router.DispositionPending)},
		{Source: source, ThreadID: thread},
		{Source: source, TicketID: ticket},
		{Source: source, Limit: 1000},
		{Source: source},
	} {
		if rows, err := store.ListTriggers(ctx, q); err != nil || len(rows) == 0 {
			t.Fatalf("ListTriggers(%+v) = %d, %v", q, len(rows), err)
		}
	}
	if none, err := store.ListTriggers(ctx, router.TriggerQuery{Source: source, ThreadID: uniqueID("other")}); err != nil || len(none) != 0 {
		t.Fatalf("ListTriggers(other thread) = %d, %v", len(none), err)
	}

	if n, err := store.CountTriggers(ctx, string(router.DispositionPending)); err != nil || n < 1 {
		t.Fatalf("CountTriggers = %d, %v", n, err)
	}

	// Saving is an upsert: the verdict lands on the row.
	first.Disposition = string(router.DispositionRouted)
	first.DecisionID = uniqueID("dec")
	first.Handbacks = 1
	first.DueAt = first.DueAt.UTC()
	first.At = first.At.UTC()
	first.UpdatedAt = first.UpdatedAt.UTC()
	if err := store.SaveTrigger(ctx, first); err != nil {
		t.Fatalf("SaveTrigger: %v", err)
	}
	got, err = store.GetTrigger(ctx, first.ID)
	if err != nil {
		t.Fatalf("GetTrigger after save: %v", err)
	}
	if got.Disposition != string(router.DispositionRouted) || got.DecisionID != first.DecisionID || got.Handbacks != 1 {
		t.Fatalf("verdict = %+v", got)
	}
}

func TestRouterStoreClaimsDueTriggers(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewRouterStore(db)
	source := uniqueName("rtr-claim")
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM router_triggers WHERE source = ?`, source).Error })

	due := &router.Trigger{
		ID:          uniqueID("trg-due"),
		Source:      source,
		Kind:        "message",
		Disposition: string(router.DispositionPending),
		DueAt:       time.Now().UTC().Add(-time.Minute),
		At:          time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	later := *due
	later.ID = uniqueID("trg-later")
	later.DueAt = time.Now().UTC().Add(time.Hour)
	for _, trg := range []*router.Trigger{due, &later} {
		if _, err := store.AppendTrigger(ctx, trg); err != nil {
			t.Fatalf("AppendTrigger: %v", err)
		}
	}

	claimed, err := store.ClaimDueTriggers(ctx, time.Now().UTC(), 0)
	if err != nil {
		t.Fatalf("ClaimDueTriggers: %v", err)
	}
	found := false
	for _, trg := range claimed {
		if trg.ID == due.ID {
			found = true
		}
		if trg.ID == later.ID {
			t.Fatalf("claimed a trigger that is not due yet: %+v", trg)
		}
	}
	if !found {
		t.Fatalf("ClaimDueTriggers missed %s: %+v", due.ID, claimed)
	}
	// The claim pushes the due time past the window, so a second pass does not
	// take the same row twice.
	again, err := store.ClaimDueTriggers(ctx, time.Now().UTC(), 20)
	if err != nil {
		t.Fatalf("ClaimDueTriggers(again): %v", err)
	}
	for _, trg := range again {
		if trg.ID == due.ID {
			t.Fatalf("the same trigger was claimed twice: %+v", trg)
		}
	}
	// limit <= 0 falls back to the default window, and a limit of one bounds it.
	if _, err := store.ClaimDueTriggers(ctx, time.Now().UTC().Add(2*time.Hour), 1); err != nil {
		t.Fatalf("ClaimDueTriggers(limit=1): %v", err)
	}
}

func TestRouterStoreThreadsAndSubscriptions(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewRouterStore(db)
	thread := &router.Thread{
		ID:        uniqueID("rthread"),
		Source:    uniqueName("rtr-thread"),
		Title:     "incident 42",
		OpenedBy:  "u-1",
		UpdatedAt: time.Now().UTC(),
	}
	ticketID := uniqueID("rticket")
	otherTicket := uniqueID("rticket")
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM router_threads WHERE id = ?`, thread.ID).Error
		_ = db.Exec(`DELETE FROM router_subscriptions WHERE thread_id = ?`, thread.ID).Error
	})

	if err := store.SaveThread(ctx, thread); err != nil {
		t.Fatalf("SaveThread: %v", err)
	}
	got, err := store.GetThread(ctx, thread.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	if got == nil || got.Title != "incident 42" || got.OpenedBy != "u-1" || got.Closed {
		t.Fatalf("GetThread = %+v", got)
	}
	if got, err := store.GetThread(ctx, uniqueID("rthread-missing")); err != nil || got != nil {
		t.Fatalf("GetThread(missing) = %+v, %v", got, err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	for i, ticket := range []string{ticketID, otherTicket} {
		sub := &router.Subscription{
			ThreadID: thread.ID,
			TicketID: ticket,
			Own:      i == 0,
			Context:  i == 1,
			At:       now.Add(time.Duration(i) * time.Second),
		}
		if err := store.SaveSubscription(ctx, sub); err != nil {
			t.Fatalf("SaveSubscription: %v", err)
		}
	}

	byThread, err := store.ListSubscribers(ctx, thread.ID)
	if err != nil {
		t.Fatalf("ListSubscribers: %v", err)
	}
	if len(byThread) != 2 || byThread[0].TicketID != ticketID || !byThread[0].Own {
		t.Fatalf("ListSubscribers = %+v", byThread)
	}
	byTicket, err := store.ListSubscriptions(ctx, ticketID)
	if err != nil {
		t.Fatalf("ListSubscriptions: %v", err)
	}
	if len(byTicket) != 1 || byTicket[0].ThreadID != thread.ID || byTicket[0].At.Location() != time.UTC {
		t.Fatalf("ListSubscriptions = %+v", byTicket)
	}
	if n, err := store.CountSubscriptions(ctx); err != nil || n < 2 {
		t.Fatalf("CountSubscriptions = %d, %v", n, err)
	}

	if err := store.DropSubscription(ctx, thread.ID, ticketID); err != nil {
		t.Fatalf("DropSubscription: %v", err)
	}
	left, err := store.ListSubscribers(ctx, thread.ID)
	if err != nil {
		t.Fatalf("ListSubscribers after drop: %v", err)
	}
	if len(left) != 1 || left[0].TicketID != otherTicket {
		t.Fatalf("ListSubscribers after drop = %+v", left)
	}

	// A closed thread keeps its outcome and stops routing.
	thread.Closed = true
	thread.CloseOutcome = "resolved"
	thread.UpdatedAt = time.Now().UTC()
	if err := store.SaveThread(ctx, thread); err != nil {
		t.Fatalf("SaveThread(closed): %v", err)
	}
	got, err = store.GetThread(ctx, thread.ID)
	if err != nil {
		t.Fatalf("GetThread(closed): %v", err)
	}
	if !got.Closed || got.CloseOutcome != "resolved" {
		t.Fatalf("closed thread = %+v", got)
	}
}

func TestRouterStoreTicketsAndAssignments(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewRouterStore(db)
	now := time.Now().UTC().Truncate(time.Second)
	ticket := &router.Ticket{
		ID:              uniqueID("rticket"),
		Title:           "summarise the incident",
		Goal:            "write the summary",
		OwnerID:         "u-1",
		State:           router.TicketQueued,
		Resource:        "demo-agent",
		TaskID:          "task-1",
		OriginTriggerID: uniqueID("trg"),
		BatchID:         "batch-1",
		Focus:           "thread-1",
		Attempts:        1,
		NextTryAt:       now,
		LastError:       "",
		WaitsForPerson:  false,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM router_tickets WHERE id = ?`, ticket.ID).Error
		_ = db.Exec(`DELETE FROM router_assignments WHERE ticket_id = ?`, ticket.ID).Error
		_ = db.Exec(`DELETE FROM router_decisions WHERE ticket_id = ?`, ticket.ID).Error
	})

	if err := store.SaveTicket(ctx, ticket); err != nil {
		t.Fatalf("SaveTicket: %v", err)
	}
	got, err := store.GetTicket(ctx, ticket.ID)
	if err != nil {
		t.Fatalf("GetTicket: %v", err)
	}
	if got == nil || got.Title != ticket.Title || got.State != router.TicketQueued || got.Attempts != 1 {
		t.Fatalf("GetTicket = %+v", got)
	}
	if got.EndedAt != nil {
		t.Fatalf("open ticket has endedAt = %v", got.EndedAt)
	}
	if got, err := store.GetTicket(ctx, uniqueID("rticket-missing")); err != nil || got != nil {
		t.Fatalf("GetTicket(missing) = %+v, %v", got, err)
	}

	if rows, err := store.ListTickets(ctx, router.TicketQuery{State: router.TicketQueued}); err != nil || len(rows) == 0 {
		t.Fatalf("ListTickets(state) = %d, %v", len(rows), err)
	}
	if rows, err := store.ListTickets(ctx, router.TicketQuery{Open: true, Limit: 1}); err != nil || len(rows) != 1 {
		t.Fatalf("ListTickets(open, limit=1) = %d, %v", len(rows), err)
	}
	// Offset paging beyond the queue answers an empty page, not a nil.
	if rows, err := store.ListTickets(ctx, router.TicketQuery{State: router.TicketQueued, Offset: 100000}); err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("ListTickets(offset) = %#v, %v", rows, err)
	}
	if n, err := store.CountTickets(ctx, router.TicketQueued); err != nil || n < 1 {
		t.Fatalf("CountTickets = %d, %v", n, err)
	}

	started := now
	ended := now.Add(time.Minute)
	done := &router.Assignment{
		ID:        uniqueID("assign"),
		TicketID:  ticket.ID,
		State:     "done",
		TaskID:    "task-1",
		Note:      "wrote it",
		Error:     "",
		TriggerID: "trg-1",
		StartedAt: started,
		EndedAt:   &ended,
	}
	running := &router.Assignment{
		ID:        uniqueID("assign"),
		TicketID:  ticket.ID,
		State:     "started",
		TaskID:    "task-2",
		StartedAt: started.Add(2 * time.Minute),
	}
	for _, a := range []*router.Assignment{done, running} {
		if err := store.SaveAssignment(ctx, a); err != nil {
			t.Fatalf("SaveAssignment: %v", err)
		}
	}
	assignments, err := store.ListAssignments(ctx, ticket.ID, 0)
	if err != nil {
		t.Fatalf("ListAssignments: %v", err)
	}
	if len(assignments) != 2 {
		t.Fatalf("ListAssignments = %d rows", len(assignments))
	}
	// Newest first: the running attempt is the head of the rail.
	if assignments[0].ID != running.ID || assignments[0].EndedAt != nil {
		t.Fatalf("assignment head = %+v", assignments[0])
	}
	if assignments[1].EndedAt == nil || assignments[1].EndedAt.Location() != time.UTC {
		t.Fatalf("finished assignment = %+v", assignments[1])
	}
	if limited, err := store.ListAssignments(ctx, ticket.ID, 1); err != nil || len(limited) != 1 {
		t.Fatalf("ListAssignments(limit=1) = %d, %v", len(limited), err)
	}

	// Finishing the ticket writes ended_at and takes it out of the open queue.
	ticket.State = router.TicketDone
	ticket.EndedAt = &ended
	if err := store.SaveTicket(ctx, ticket); err != nil {
		t.Fatalf("SaveTicket(done): %v", err)
	}
	got, err = store.GetTicket(ctx, ticket.ID)
	if err != nil {
		t.Fatalf("GetTicket(done): %v", err)
	}
	if got.State != router.TicketDone || got.EndedAt == nil {
		t.Fatalf("finished ticket = %+v", got)
	}
}

func TestRouterStoreDecisionsAndPolicies(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewRouterStore(db)
	ticketID := uniqueID("rticket")
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM router_decisions WHERE ticket_id = ?`, ticketID).Error })

	at := time.Now().UTC()
	for i, kind := range []string{"route", "escalate"} {
		if err := store.AppendDecision(ctx, &router.Decision{
			ID:        uniqueID("dec"),
			TriggerID: uniqueID("trg"),
			BatchID:   "batch-1",
			Kind:      kind,
			TicketID:  ticketID,
			Resource:  "demo-agent",
			By:        "rule",
			Reason:    "keyword match",
			At:        at.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatalf("AppendDecision: %v", err)
		}
	}
	got, err := store.ListDecisions(ctx, router.TriggerQuery{TicketID: ticketID})
	if err != nil {
		t.Fatalf("ListDecisions: %v", err)
	}
	if len(got) != 2 || got[0].Kind != "escalate" || got[0].At.Location() != time.UTC {
		t.Fatalf("ListDecisions = %+v", got)
	}
	if all, err := store.ListDecisions(ctx, router.TriggerQuery{Limit: 1000}); err != nil || len(all) < 2 {
		t.Fatalf("ListDecisions(all) = %d, %v", len(all), err)
	}

	source := uniqueName("rtr-policy")
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM router_policies WHERE source = ?`, source).Error })
	if got, err := store.GetPolicy(ctx, source); err != nil || got != nil {
		t.Fatalf("GetPolicy(missing) = %+v, %v", got, err)
	}
	policy := &router.Policy{
		Source:     source,
		Mode:       "candidate",
		Allow:      []string{"u-1", "u-2"},
		Keywords:   []string{"incident", "outage"},
		QuietStart: 22,
		QuietEnd:   7,
		Resource:   "demo-agent",
		UpdatedAt:  time.Now().UTC(),
	}
	if err := store.SavePolicy(ctx, policy); err != nil {
		t.Fatalf("SavePolicy: %v", err)
	}
	pol, err := store.GetPolicy(ctx, source)
	if err != nil {
		t.Fatalf("GetPolicy: %v", err)
	}
	if pol == nil || pol.Mode != "candidate" || len(pol.Allow) != 2 || len(pol.Keywords) != 2 {
		t.Fatalf("GetPolicy = %+v", pol)
	}
	if pol.QuietStart != 22 || pol.QuietEnd != 7 || pol.Resource != "demo-agent" {
		t.Fatalf("policy window = %+v", pol)
	}
	// An empty allow / keyword set is stored as NULL and reads back as nil.
	policy.Allow = nil
	policy.Keywords = nil
	if err := store.SavePolicy(ctx, policy); err != nil {
		t.Fatalf("SavePolicy(empty): %v", err)
	}
	pol, err = store.GetPolicy(ctx, source)
	if err != nil {
		t.Fatalf("GetPolicy(empty): %v", err)
	}
	if pol.Allow != nil || pol.Keywords != nil {
		t.Fatalf("empty policy = %+v", pol)
	}
	if list, err := store.ListPolicies(ctx); err != nil || len(list) == 0 {
		t.Fatalf("ListPolicies = %d, %v", len(list), err)
	}
}

func TestRouterStoreEventStream(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewRouterStore(db)
	subject := uniqueName("rtr-subject")
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM router_events WHERE subject = ?`, subject).Error })

	for i := 0; i < 2; i++ {
		ev := &router.Event{
			Kind:    router.EventTriggerReceived,
			Subject: subject,
			At:      time.Now().UTC(),
			Payload: map[string]any{"i": float64(i)},
		}
		if err := store.AppendEvent(ctx, ev); err != nil {
			t.Fatalf("AppendEvent: %v", err)
		}
		if ev.Seq == 0 {
			t.Fatal("AppendEvent did not stamp the sequence onto the frame")
		}
	}
	// An event without a payload replays too.
	if err := store.AppendEvent(ctx, &router.Event{Kind: router.EventEvalStarted, Subject: subject, At: time.Now().UTC()}); err != nil {
		t.Fatalf("AppendEvent(no payload): %v", err)
	}

	got, err := store.EventsSince(ctx, subject, 0, 0)
	if err != nil {
		t.Fatalf("EventsSince: %v", err)
	}
	if len(got) != 3 || got[0].Payload["i"] != float64(0) {
		t.Fatalf("EventsSince = %+v", got)
	}
	if got[2].Payload != nil {
		t.Fatalf("payloadless frame = %#v", got[2])
	}
	if limited, err := store.EventsSince(ctx, subject, 0, 1); err != nil || len(limited) != 1 {
		t.Fatalf("EventsSince(limit=1) = %d, %v", len(limited), err)
	}
	// An empty subject is the console's whole-stream view.
	if all, err := store.EventsSince(ctx, "", got[0].Seq, 5); err != nil || len(all) == 0 {
		t.Fatalf("EventsSince(all) = %d, %v", len(all), err)
	}
	max, err := store.MaxSeq(ctx)
	if err != nil {
		t.Fatalf("MaxSeq: %v", err)
	}
	if max < got[2].Seq {
		t.Fatalf("MaxSeq = %d, want at least %d", max, got[2].Seq)
	}
}

// A payload written by an older build may not decode; the frame still replays
// with an empty payload instead of failing the stream.
func TestRouterStoreToleratesUndecodablePayloads(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewRouterStore(db)
	subject := uniqueName("rtr-bad")
	trgID := uniqueID("trg")
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM router_events WHERE subject = ?`, subject).Error
		_ = db.Exec(`DELETE FROM router_triggers WHERE id = ?`, trgID).Error
	})

	if err := db.Exec(
		`INSERT INTO router_events (kind, subject, at, payload) VALUES ('x', ?, now(), '[]'::jsonb)`,
		subject).Error; err != nil {
		t.Fatalf("insert event: %v", err)
	}
	frames, err := store.EventsSince(ctx, subject, 0, 10)
	if err != nil {
		t.Fatalf("EventsSince: %v", err)
	}
	if len(frames) != 1 || frames[0].Payload != nil {
		t.Fatalf("frame = %+v", frames)
	}

	if err := db.Exec(
		`INSERT INTO router_triggers (id, source, kind, meta, disposition, due_at, at, updated_at)
		 VALUES (?, 'raw', 'message', '[]'::jsonb, 'pending', now(), now(), now())`, trgID).Error; err != nil {
		t.Fatalf("insert trigger: %v", err)
	}
	trg, err := store.GetTrigger(ctx, trgID)
	if err != nil {
		t.Fatalf("GetTrigger: %v", err)
	}
	if trg.Meta != nil {
		t.Fatalf("meta = %#v, want nil", trg.Meta)
	}
}

// Prune deletes whole tables' worth of rows, so it runs on a schema of its own:
// on the shared database the same statement would take out rows other cases are
// using.
func TestRouterStorePrunesOldRows(t *testing.T) {
	db := freshSchemaDB(t)
	ctx := context.Background()
	store := NewRouterStore(db)
	old := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)

	trg := &router.Trigger{
		ID:          uniqueID("trg"),
		Source:      "prune",
		Kind:        "message",
		Disposition: string(router.DispositionRouted),
		DueAt:       old,
		At:          old,
		UpdatedAt:   old,
	}
	if _, err := store.AppendTrigger(ctx, trg); err != nil {
		t.Fatalf("AppendTrigger: %v", err)
	}
	if err := store.AppendDecision(ctx, &router.Decision{
		ID: uniqueID("dec"), TriggerID: trg.ID, Kind: "route", At: old,
	}); err != nil {
		t.Fatalf("AppendDecision: %v", err)
	}
	if err := store.AppendEvent(ctx, &router.Event{Kind: "x", Subject: "prune", At: old}); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	fresh := &router.Trigger{
		ID:          uniqueID("trg"),
		Source:      "prune",
		Kind:        "message",
		Disposition: string(router.DispositionPending),
		DueAt:       time.Now().UTC(),
		At:          time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	if _, err := store.AppendTrigger(ctx, fresh); err != nil {
		t.Fatalf("AppendTrigger(fresh): %v", err)
	}

	// limit <= 0 falls back to the batch default.
	n, err := store.Prune(ctx, time.Now().UTC().Add(-24*time.Hour), 0)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if n != 3 {
		t.Fatalf("Prune = %d rows, want the old trigger, decision and event", n)
	}
	if got, err := store.GetTrigger(ctx, trg.ID); err != nil || got != nil {
		t.Fatalf("old trigger survived: %+v, %v", got, err)
	}
	if got, err := store.GetTrigger(ctx, fresh.ID); err != nil || got == nil {
		t.Fatalf("fresh trigger was pruned: %+v, %v", got, err)
	}

	// MaxSeq on an empty table is zero, not an error.
	if err := db.Exec(`DELETE FROM router_events`).Error; err != nil {
		t.Fatalf("clear events: %v", err)
	}
	if max, err := store.MaxSeq(ctx); err != nil || max != 0 {
		t.Fatalf("MaxSeq(empty) = %d, %v", max, err)
	}
}

func TestJSONOrNilReportsAnUnencodableValue(t *testing.T) {
	if got := jsonOrNil(make(chan int)); got != nil {
		t.Fatalf("jsonOrNil(chan) = %s, want nil", got)
	}
}

func TestRouterStoreReportsDeadPool(t *testing.T) {
	broken := NewRouterStore(closedDB(t))
	ctx := context.Background()
	now := time.Now()
	trg := &router.Trigger{ID: "t", Source: "s", At: now, UpdatedAt: now, DueAt: now}

	if _, err := broken.AppendTrigger(ctx, trg); err == nil {
		t.Fatal("AppendTrigger on a closed pool succeeded")
	}
	if _, err := broken.ClaimDueTriggers(ctx, now, 1); err == nil {
		t.Fatal("ClaimDueTriggers on a closed pool succeeded")
	}
	if err := broken.SaveTrigger(ctx, trg); err == nil {
		t.Fatal("SaveTrigger on a closed pool succeeded")
	}
	if _, err := broken.GetTrigger(ctx, "t"); err == nil {
		t.Fatal("GetTrigger on a closed pool succeeded")
	}
	if _, err := broken.ListTriggers(ctx, router.TriggerQuery{}); err == nil {
		t.Fatal("ListTriggers on a closed pool succeeded")
	}
	if _, err := broken.CountTriggers(ctx, "pending"); err == nil {
		t.Fatal("CountTriggers on a closed pool succeeded")
	}
	if err := broken.SaveThread(ctx, &router.Thread{ID: "th", UpdatedAt: now}); err == nil {
		t.Fatal("SaveThread on a closed pool succeeded")
	}
	if _, err := broken.GetThread(ctx, "th"); err == nil {
		t.Fatal("GetThread on a closed pool succeeded")
	}
	if err := broken.SaveSubscription(ctx, &router.Subscription{ThreadID: "th", TicketID: "t", At: now}); err == nil {
		t.Fatal("SaveSubscription on a closed pool succeeded")
	}
	if err := broken.DropSubscription(ctx, "th", "t"); err == nil {
		t.Fatal("DropSubscription on a closed pool succeeded")
	}
	if _, err := broken.ListSubscribers(ctx, "th"); err == nil {
		t.Fatal("ListSubscribers on a closed pool succeeded")
	}
	if _, err := broken.ListSubscriptions(ctx, "t"); err == nil {
		t.Fatal("ListSubscriptions on a closed pool succeeded")
	}
	if _, err := broken.CountSubscriptions(ctx); err == nil {
		t.Fatal("CountSubscriptions on a closed pool succeeded")
	}
	if err := broken.SaveTicket(ctx, &router.Ticket{ID: "t", State: "queued", CreatedAt: now, UpdatedAt: now, NextTryAt: now}); err == nil {
		t.Fatal("SaveTicket on a closed pool succeeded")
	}
	if _, err := broken.GetTicket(ctx, "t"); err == nil {
		t.Fatal("GetTicket on a closed pool succeeded")
	}
	if _, err := broken.ListTickets(ctx, router.TicketQuery{}); err == nil {
		t.Fatal("ListTickets on a closed pool succeeded")
	}
	if _, err := broken.CountTickets(ctx, "queued"); err == nil {
		t.Fatal("CountTickets on a closed pool succeeded")
	}
	if err := broken.SaveAssignment(ctx, &router.Assignment{ID: "a", TicketID: "t", StartedAt: now}); err == nil {
		t.Fatal("SaveAssignment on a closed pool succeeded")
	}
	if _, err := broken.ListAssignments(ctx, "t", 1); err == nil {
		t.Fatal("ListAssignments on a closed pool succeeded")
	}
	if err := broken.AppendDecision(ctx, &router.Decision{ID: "d", TriggerID: "t", At: now}); err == nil {
		t.Fatal("AppendDecision on a closed pool succeeded")
	}
	if _, err := broken.ListDecisions(ctx, router.TriggerQuery{}); err == nil {
		t.Fatal("ListDecisions on a closed pool succeeded")
	}
	if _, err := broken.GetPolicy(ctx, "s"); err == nil {
		t.Fatal("GetPolicy on a closed pool succeeded")
	}
	if _, err := broken.ListPolicies(ctx); err == nil {
		t.Fatal("ListPolicies on a closed pool succeeded")
	}
	if err := broken.SavePolicy(ctx, &router.Policy{Source: "s", UpdatedAt: now}); err == nil {
		t.Fatal("SavePolicy on a closed pool succeeded")
	}
	if err := broken.AppendEvent(ctx, &router.Event{Kind: "x", At: now}); err == nil {
		t.Fatal("AppendEvent on a closed pool succeeded")
	}
	if _, err := broken.EventsSince(ctx, "s", 0, 1); err == nil {
		t.Fatal("EventsSince on a closed pool succeeded")
	}
	if _, err := broken.MaxSeq(ctx); err == nil {
		t.Fatal("MaxSeq on a closed pool succeeded")
	}
	if _, err := broken.Prune(ctx, now, 1); err == nil {
		t.Fatal("Prune on a closed pool succeeded")
	}
}
