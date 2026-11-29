package handlers

// The router control plane under a store that refuses one operation at a time,
// plus the two stream-only arms (a closed bus and a live frame that cannot be
// written). The service is real; only its persistence port is replaced.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"agenthub/internal/router"
)

// failingRouterStore is a working in-memory router store whose named calls can
// fail. getTicketFailOn counts calls from one, so a handler can fail after the
// service has already used the read it needs.
type failingRouterStore struct {
	*router.MemoryStore
	appendErr        error
	countTriggersErr error
	listTriggersErr  error
	getTriggerErr    error
	listTicketsErr   error
	getTicketErr     error
	getTicketFailOn  int
	getTicketCalls   int
	listSubsErr      error
	listPoliciesErr  error
	savePolicyErr    error
	eventsSinceErr   error
	appendFreshFalse bool
}

func newFailingRouterStore() *failingRouterStore {
	return &failingRouterStore{MemoryStore: router.NewMemoryStore()}
}

func (s *failingRouterStore) AppendTrigger(ctx context.Context, t *router.Trigger) (bool, error) {
	if s.appendErr != nil {
		return false, s.appendErr
	}
	if s.appendFreshFalse {
		return false, nil
	}
	return s.MemoryStore.AppendTrigger(ctx, t)
}

func (s *failingRouterStore) CountTriggers(ctx context.Context, disposition string) (int, error) {
	if s.countTriggersErr != nil {
		return 0, s.countTriggersErr
	}
	return s.MemoryStore.CountTriggers(ctx, disposition)
}

func (s *failingRouterStore) ListTriggers(ctx context.Context, q router.TriggerQuery) ([]*router.Trigger, error) {
	if s.listTriggersErr != nil {
		return nil, s.listTriggersErr
	}
	return s.MemoryStore.ListTriggers(ctx, q)
}

func (s *failingRouterStore) GetTrigger(ctx context.Context, id string) (*router.Trigger, error) {
	if s.getTriggerErr != nil {
		return nil, s.getTriggerErr
	}
	return s.MemoryStore.GetTrigger(ctx, id)
}

func (s *failingRouterStore) ListTickets(ctx context.Context, q router.TicketQuery) ([]*router.Ticket, error) {
	if s.listTicketsErr != nil {
		return nil, s.listTicketsErr
	}
	return s.MemoryStore.ListTickets(ctx, q)
}

func (s *failingRouterStore) GetTicket(ctx context.Context, id string) (*router.Ticket, error) {
	s.getTicketCalls++
	if s.getTicketErr != nil {
		return nil, s.getTicketErr
	}
	if s.getTicketFailOn > 0 && s.getTicketCalls >= s.getTicketFailOn {
		return nil, errStoreDown
	}
	return s.MemoryStore.GetTicket(ctx, id)
}

func (s *failingRouterStore) ListSubscribers(ctx context.Context, threadID string) ([]*router.Subscription, error) {
	if s.listSubsErr != nil {
		return nil, s.listSubsErr
	}
	return s.MemoryStore.ListSubscribers(ctx, threadID)
}

func (s *failingRouterStore) ListPolicies(ctx context.Context) ([]*router.Policy, error) {
	if s.listPoliciesErr != nil {
		return nil, s.listPoliciesErr
	}
	return s.MemoryStore.ListPolicies(ctx)
}

func (s *failingRouterStore) SavePolicy(ctx context.Context, p *router.Policy) error {
	if s.savePolicyErr != nil {
		return s.savePolicyErr
	}
	return s.MemoryStore.SavePolicy(ctx, p)
}

func (s *failingRouterStore) EventsSince(ctx context.Context, subject string, since uint64, limit int) ([]*router.Event, error) {
	if s.eventsSinceErr != nil {
		return nil, s.eventsSinceErr
	}
	return s.MemoryStore.EventsSince(ctx, subject, since, limit)
}

func routerDepsWithStore(t *testing.T, store router.Store) Deps {
	t.Helper()
	d := testDeps(t, openConfig(""))
	svc := router.NewService(router.ServiceOptions{Store: store, Interval: time.Hour, Resource: "agent-1"})
	t.Cleanup(svc.Stop)
	d.Router = svc
	return d
}

func TestWriteRouterErrMapsEverySentinel(t *testing.T) {
	cases := []struct {
		err  error
		code string
	}{
		{router.ErrThreadNotFound, "router_thread_not_found"},
		{router.ErrResourceUnset, "router_resource_unset"},
		{router.ErrPolicyInvalid, "router_policy_invalid"},
		{errors.New("boom"), "internal_error"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		writeRouterErr(rec, tc.err)
		if got := decodeErrorCode(t, rec); got != tc.code {
			t.Fatalf("%v: code = %q, want %q", tc.err, got, tc.code)
		}
	}
}

func TestRouterReadsReportStoreFailures(t *testing.T) {
	store := newFailingRouterStore()
	d := routerDepsWithStore(t, store)
	h := Register(d)

	store.countTriggersErr = errStoreDown
	if w := do(t, h, http.MethodGet, "/api/router/stats", "", nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("stats: %d (%s)", w.Code, w.Body.String())
	}
	store.countTriggersErr = nil

	store.listTriggersErr = errStoreDown
	if w := do(t, h, http.MethodGet, "/api/router/triggers", "", nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("triggers: %d (%s)", w.Code, w.Body.String())
	}
	store.listTriggersErr = nil

	store.listTicketsErr = errStoreDown
	if w := do(t, h, http.MethodGet, "/api/router/tickets", "", nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("tickets: %d (%s)", w.Code, w.Body.String())
	}
	store.listTicketsErr = nil

	store.getTriggerErr = errStoreDown
	if w := do(t, h, http.MethodGet, "/api/router/triggers/t-1", "", nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("get trigger: %d (%s)", w.Code, w.Body.String())
	}
	store.getTriggerErr = nil

	store.getTicketErr = errStoreDown
	if w := do(t, h, http.MethodGet, "/api/router/tickets/tk-1", "", nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("get ticket: %d (%s)", w.Code, w.Body.String())
	}
	store.getTicketErr = nil

	store.listPoliciesErr = errStoreDown
	if w := do(t, h, http.MethodGet, "/api/router/policies", "", nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("policies: %d (%s)", w.Code, w.Body.String())
	}
	store.listPoliciesErr = nil

	store.listSubsErr = errStoreDown
	if w := do(t, h, http.MethodDelete, "/api/router/threads/th-1/subscription", "", nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("drop thread: %d (%s)", w.Code, w.Body.String())
	}
	store.listSubsErr = nil
	// Nothing subscribed still succeeds: the call says "unsubscribe everything",
	// not "delete this thread".
	if w := do(t, h, http.MethodDelete, "/api/router/threads/th-1/subscription", "", nil); w.Code != http.StatusNoContent {
		t.Fatalf("drop thread ok: %d (%s)", w.Code, w.Body.String())
	}
}

func TestRouterInjectErrorsAndDuplicates(t *testing.T) {
	store := newFailingRouterStore()
	d := routerDepsWithStore(t, store)
	h := Register(d)

	if w := do(t, h, http.MethodPost, "/api/router/triggers", `{"source":`, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("decode: %d (%s)", w.Code, w.Body.String())
	}

	store.appendErr = errStoreDown
	if w := do(t, h, http.MethodPost, "/api/router/triggers", `{"source":"manual","body":"x"}`, nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("inject: %d (%s)", w.Code, w.Body.String())
	}
	store.appendErr = nil

	store.appendFreshFalse = true
	dup := do(t, h, http.MethodPost, "/api/router/triggers", `{"source":"manual","body":"x"}`, nil)
	if dup.Code != http.StatusOK {
		t.Fatalf("duplicate: %d (%s)", dup.Code, dup.Body.String())
	}
	if !strings.Contains(dup.Body.String(), `"duplicate":true`) {
		t.Fatalf("duplicate body = %s", dup.Body.String())
	}
}

func TestRouterTicketReadsAndCancelErrors(t *testing.T) {
	store := newFailingRouterStore()
	d := routerDepsWithStore(t, store)
	h := Register(d)

	// An existing trigger is served, which is the success half of the read.
	rec := do(t, h, http.MethodPost, "/api/router/triggers", `{"source":"manual","body":"x"}`, nil)
	var trig router.Trigger
	decodeJSON(t, rec, &trig)
	if w := do(t, h, http.MethodGet, "/api/router/triggers/"+trig.ID, "", nil); w.Code != http.StatusOK {
		t.Fatalf("get trigger: %d (%s)", w.Code, w.Body.String())
	}

	// Cancel succeeds through the service's two lookups, then the handler's own
	// read fails: the caller still learns the cancel happened through the error.
	if _, err := d.Router.Engine().EvaluateDue(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	list := d.Router.ListTickets
	tickets, err := list(context.Background(), router.TicketQuery{})
	if err != nil || len(tickets) == 0 {
		t.Fatalf("tickets = %v, err = %v", tickets, err)
	}
	store.getTicketFailOn = 3
	if w := do(t, h, http.MethodPost, "/api/router/tickets/"+tickets[0].ID+"/cancel", "", nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("cancel: %d (%s)", w.Code, w.Body.String())
	}
}

func TestRouterHandbackAndPolicyBodies(t *testing.T) {
	store := newFailingRouterStore()
	d := routerDepsWithStore(t, store)
	h := Register(d)

	if w := do(t, h, http.MethodPost, "/api/router/tickets/tk-1/handback", `{"triggerId":`, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("handback decode: %d (%s)", w.Code, w.Body.String())
	}
	if w := do(t, h, http.MethodPut, "/api/router/policies/manual", `{"mode":`, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("policy decode: %d (%s)", w.Code, w.Body.String())
	}
	// Empty mode defaults to candidate.
	if w := do(t, h, http.MethodPut, "/api/router/policies/manual", `{}`, nil); w.Code != http.StatusOK {
		t.Fatalf("policy default: %d (%s)", w.Code, w.Body.String())
	}
	store.savePolicyErr = errStoreDown
	if w := do(t, h, http.MethodPut, "/api/router/policies/manual", `{}`, nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("policy save: %d (%s)", w.Code, w.Body.String())
	}
}

// TestRouterHandlersReportFeatureUnavailable calls the arm of each handler that
// the route table reaches only when no service is wired in.
func TestRouterHandlersReportFeatureUnavailable(t *testing.T) {
	d := testDeps(t, openConfig(""))
	cases := []struct {
		method string
		path   string
		call   func(http.ResponseWriter, *http.Request)
	}{
		{http.MethodGet, "/api/router/triggers/t-1", d.handleGetRouterTrigger},
		{http.MethodGet, "/api/router/tickets/tk-1", d.handleGetRouterTicket},
		{http.MethodPost, "/api/router/tickets/tk-1/cancel", d.handleCancelRouterTicket},
		{http.MethodPost, "/api/router/tickets/tk-1/handback", d.handleHandbackRouterTrigger},
		{http.MethodDelete, "/api/router/threads/th-1", d.handleDropRouterSubscription},
		{http.MethodPut, "/api/router/policies/manual", d.handleSaveRouterPolicy},
		{http.MethodPost, "/api/schedules/s-1/run", d.handleRunSchedule},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		req.SetPathValue("id", "tk-1")
		req.SetPathValue("source", "manual")
		rec := httptest.NewRecorder()
		tc.call(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s = %d, want 503", tc.method, tc.path, rec.Code)
		}
	}
}

// TestRouterEventsStreamArms covers a writer without Flush, a failing replay
// read, a replay frame that cannot be written, a bus already closed and a live
// frame that cannot be written.
func TestRouterEventsStreamArms(t *testing.T) {
	store := newFailingRouterStore()
	d := routerDepsWithStore(t, store)

	// No flusher.
	rec := newPlainWriter()
	d.handleRouterEvents(rec, httptest.NewRequest(http.MethodGet, "/api/router/events", nil))
	if rec.code != http.StatusInternalServerError {
		t.Fatalf("no flush: %d, want 500", rec.code)
	}

	// Replay read failure: the handler gives up before writing one frame.
	store.eventsSinceErr = errStoreDown
	if writes, done := runRouterEvents(t, d, &failAfterWriter{hdr: http.Header{}}); !done || writes != 0 {
		t.Fatalf("replay error: writes = %d, done = %v", writes, done)
	}
	store.eventsSinceErr = nil

	// Two frames are replayed and the writer accepts only the first, so the
	// second write is what ends the stream.
	for i := 0; i < 2; i++ {
		ev := &router.Event{Kind: "test"}
		if err := store.MemoryStore.AppendEvent(context.Background(), ev); err != nil {
			t.Fatalf("append event: %v", err)
		}
	}
	if writes, done := runRouterEvents(t, d, &failAfterWriter{n: 1, hdr: http.Header{}}); !done || writes != 1 {
		t.Fatalf("replay write error: writes = %d, done = %v", writes, done)
	}

	// A bus that is already closed makes Subscribe return a closed channel.
	svc := router.NewService(router.ServiceOptions{Store: router.NewMemoryStore(), Interval: time.Hour, Resource: "agent-1"})
	svc.Bus().Close()
	d.Router = svc
	t.Cleanup(svc.Stop)
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.handleRouterEvents(newSyncRecorder(), httptest.NewRequest(http.MethodGet, "/api/router/events", nil))
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a closed bus must end the stream")
	}
}

// failAfterWriter is a streaming writer that accepts n writes and fails every
// later one, so a handler's n+1st frame is the one that breaks the stream. A
// stream handler runs in its own goroutine, so the count is read under the lock.
type failAfterWriter struct {
	mu     sync.Mutex
	n      int
	writes int
	hdr    http.Header
}

func (w *failAfterWriter) Header() http.Header { return w.hdr }
func (w *failAfterWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.writes >= w.n {
		return 0, errors.New("client went away")
	}
	w.writes++
	return len(p), nil
}
func (w *failAfterWriter) WriteHeader(int) {}
func (w *failAfterWriter) Flush()          {}
func (w *failAfterWriter) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writes
}

// runRouterEvents drives the stream in a goroutine and reports how many frames
// were written before it returned. done is false when the handler hangs.
func runRouterEvents(t *testing.T, d Deps, w *failAfterWriter) (writes int, done bool) {
	t.Helper()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		d.handleRouterEvents(w, httptest.NewRequest(http.MethodGet, "/api/router/events", nil))
	}()
	select {
	case <-finished:
		return w.count(), true
	case <-time.After(2 * time.Second):
		return w.count(), false
	}
}

// TestRouterEventsLiveArms covers the two loop branches the replay cannot reach:
// a frame older than the cursor is skipped, and a live frame that cannot be
// written ends the stream. The bus publishes the subscription count, so the
// frames are injected only once the handler is listening.
func TestRouterEventsLiveArms(t *testing.T) {
	store := newFailingRouterStore()
	d := routerDepsWithStore(t, store)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.handleRouterEvents(&failAfterWriter{hdr: http.Header{}},
			httptest.NewRequest(http.MethodGet, "/api/router/events?since=999999", nil).WithContext(ctx))
	}()
	waitUntil(t, "the router subscription", func() bool { return d.Router.Bus().SubscriberCount() > 0 })
	for i := 0; i < 10; i++ {
		trig := &router.Trigger{Source: "manual", SourceID: "dup-" + strconv.Itoa(i), Body: "x"}
		if _, _, err := d.Router.Inject(ctx, trig); err != nil {
			t.Fatalf("inject: %v", err)
		}
	}
	select {
	case <-done:
		t.Fatal("a duplicate frame must be skipped, not written")
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	<-done

	// The cursor is the current maximum, so the replay is empty and the frame
	// that breaks the stream is one the bus delivered.
	store2 := newFailingRouterStore()
	d2 := routerDepsWithStore(t, store2)
	seed := &router.Trigger{Source: "manual", SourceID: "seed", Body: "x"}
	if _, _, err := d2.Router.Inject(context.Background(), seed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	max, err := d2.Router.MaxSeq(context.Background())
	if err != nil {
		t.Fatalf("max seq: %v", err)
	}
	liveDone := make(chan struct{})
	go func() {
		defer close(liveDone)
		d2.handleRouterEvents(&failAfterWriter{hdr: http.Header{}},
			httptest.NewRequest(http.MethodGet, "/api/router/events?since="+strconv.FormatUint(max, 10), nil))
	}()
	waitUntil(t, "the router subscription", func() bool { return d2.Router.Bus().SubscriberCount() > 0 })
	live := &router.Trigger{Source: "manual", SourceID: "live", Body: "x"}
	if _, _, err := d2.Router.Inject(context.Background(), live); err != nil {
		t.Fatalf("inject: %v", err)
	}
	select {
	case <-liveDone:
	case <-time.After(2 * time.Second):
		t.Fatal("a live frame that cannot be written must end the stream")
	}
}
