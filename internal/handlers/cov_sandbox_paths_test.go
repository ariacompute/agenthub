package handlers

// The execution-node endpoints and the sandbox event stream under a store that
// refuses one call at a time, plus the stream arms that only a live bus and a
// writer that stops accepting bytes can reach.

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"agenthub/internal/authz"
	"agenthub/internal/sandbox"
)

func TestSandboxNodeStoreFailures(t *testing.T) {
	mem := sandbox.NewMemoryStore()
	store := &failingSandboxStore{Store: mem}
	queue := sandbox.NewJobQueue()
	cfg := openConfig("")
	// Larger than one second on purpose: it is what makes the wait=1 request
	// below take the "shorter than the budget" branch instead of the ceiling.
	cfg.SandboxNodePollTimeout = 5 * time.Second
	d := testDeps(t, cfg)
	d.Sandboxes = sandboxServiceWithStore(t, store, queue)
	p := &authz.Principal{UserID: "dev"}

	store.listNodesErr = errStoreDown
	rec := sandboxRecorder()
	d.handleListSandboxNodes(rec, sandboxRequest(http.MethodGet, "/api/sandbox-nodes", "", p, ""))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("list nodes: %d (%s)", rec.Code, rec.Body.String())
	}
	store.listNodesErr = nil

	// The write refused at enrollment.
	store.saveNodeErr = errStoreDown
	rec = sandboxRecorder()
	d.handleRegisterSandboxNode(rec, sandboxRequest(http.MethodPost, "/api/sandbox-nodes", `{"id":"node-1"}`, p, ""))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("register save: %d (%s)", rec.Code, rec.Body.String())
	}
	store.saveNodeErr = nil

	// Enrollment wrote the node, then lost the store on the read-back. The first
	// ownership read fails too, which the handler tolerates by design.
	store.getNodeErr = errStoreDown
	rec = sandboxRecorder()
	d.handleRegisterSandboxNode(rec, sandboxRequest(http.MethodPost, "/api/sandbox-nodes", `{"id":"node-1"}`, p, ""))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("register read-back: %d (%s)", rec.Code, rec.Body.String())
	}
	store.getNodeErr = nil

	// A clean enrollment so the paths below have a node to resolve.
	rec = sandboxRecorder()
	d.handleRegisterSandboxNode(rec, sandboxRequest(http.MethodPost, "/api/sandbox-nodes", `{"id":"node-1"}`, p, ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("register: %d (%s)", rec.Code, rec.Body.String())
	}

	store.deleteNodeErr = errStoreDown
	rec = sandboxRecorder()
	d.handleRemoveSandboxNode(rec, sandboxRequest(http.MethodDelete, "/api/sandbox-nodes/node-1", "", p, "node-1"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("remove: %d (%s)", rec.Code, rec.Body.String())
	}
	store.deleteNodeErr = nil

	// The heartbeat read the node, then failed to record the touch.
	store.saveNodeErr = errStoreDown
	rec = sandboxRecorder()
	d.handleNodeHeartbeat(rec, sandboxRequest(http.MethodPost, "/api/sandbox-nodes/node-1/heartbeat", "", p, "node-1"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("heartbeat touch: %d (%s)", rec.Code, rec.Body.String())
	}
	store.saveNodeErr = nil

	// The touch landed, the read-back that renders the answer did not.
	store.getNodeCalls = 0
	store.getNodeFailOn = 3 // resolve, touch, read-back
	rec = sandboxRecorder()
	d.handleNodeHeartbeat(rec, sandboxRequest(http.MethodPost, "/api/sandbox-nodes/node-1/heartbeat", "", p, "node-1"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("heartbeat read-back: %d (%s)", rec.Code, rec.Body.String())
	}
	store.getNodeFailOn = 0

	// Polling records the heartbeat; that write fails.
	store.saveNodeErr = errStoreDown
	rec = sandboxRecorder()
	d.handleClaimNodeJob(rec, sandboxRequest(http.MethodGet, "/api/sandbox-nodes/node-1/jobs?wait=0", "", p, "node-1"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("claim touch: %d (%s)", rec.Code, rec.Body.String())
	}
	store.saveNodeErr = nil

	// One second, and the queue has work: the wait is clamped to that second and
	// the job is handed out at once.
	queue.Enqueue(&sandbox.Job{ID: "job-wait", Provider: "remote", Op: sandbox.JobExec})
	rec = sandboxRecorder()
	d.handleClaimNodeJob(rec, sandboxRequest(http.MethodGet, "/api/sandbox-nodes/node-1/jobs?wait=1", "", p, "node-1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("claim wait: %d (%s)", rec.Code, rec.Body.String())
	}
	var claimed sandbox.Job
	decodeJSON(t, rec, &claimed)
	if claimed.ID != "job-wait" {
		t.Fatalf("claimed = %+v", claimed)
	}

	// The node hung up during the poll: there is nobody to answer, so no status
	// is written at all (the recorder keeps its default 200 and an empty body).
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec = sandboxRecorder()
	hungUp := sandboxRequest(http.MethodGet, "/api/sandbox-nodes/node-1/jobs?wait=0", "", p, "node-1").WithContext(ctx)
	d.handleClaimNodeJob(rec, withPrincipal(hungUp, p))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("hung-up claim: %d (%q)", rec.Code, rec.Body.String())
	}

	// The report is accepted even when the audit row cannot be written: a
	// storage hiccup must not ask the node to run the job again.
	queue.Enqueue(&sandbox.Job{ID: "job-audit", Provider: "remote", Op: sandbox.JobExec})
	store.saveJobErr = errStoreDown
	rec = sandboxRecorder()
	// The helper sets both path values to its last argument, so the job id is
	// overridden here: the node is node-1, the job is job-audit.
	report := sandboxRequest(http.MethodPost, "/api/sandbox-nodes/node-1/jobs/job-audit",
		`{"exitCode":0,"stdout":"hi"}`, p, "node-1")
	report.SetPathValue("job", "job-audit")
	d.handleReportNodeJob(rec, report)
	if rec.Code != http.StatusOK {
		t.Fatalf("report: %d (%s)", rec.Code, rec.Body.String())
	}
	var ok struct {
		OK bool `json:"ok"`
	}
	decodeJSON(t, rec, &ok)
	if !ok.OK {
		t.Fatalf("report = %s", rec.Body.String())
	}
}

// TestSandboxNodeQueueUnavailable covers the two endpoints that need the remote
// job queue when the instance has none.
func TestSandboxNodeQueueUnavailable(t *testing.T) {
	mem := sandbox.NewMemoryStore()
	if err := mem.SaveNode(context.Background(), &sandbox.Node{
		ID: "node-1", OwnerID: "dev", Status: sandbox.NodeOnline, Capabilities: []string{"remote"},
	}); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	d := testDeps(t, openConfig(""))
	d.Sandboxes = sandboxServiceWithStore(t, mem, nil)
	p := &authz.Principal{UserID: "dev"}

	rec := sandboxRecorder()
	d.handleClaimNodeJob(rec, sandboxRequest(http.MethodGet, "/api/sandbox-nodes/node-1/jobs", "", p, "node-1"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("claim: %d (%s)", rec.Code, rec.Body.String())
	}
	rec = sandboxRecorder()
	report := sandboxRequest(http.MethodPost, "/api/sandbox-nodes/node-1/jobs/job-1", `{}`, p, "node-1")
	report.SetPathValue("job", "job-1")
	d.handleReportNodeJob(rec, report)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("report: %d (%s)", rec.Code, rec.Body.String())
	}
}

// TestSandboxLeaseWriteFailures covers the renew and terminate arms that fail
// after the lease itself was found.
func TestSandboxLeaseWriteFailures(t *testing.T) {
	store := &failingSandboxStore{Store: sandbox.NewMemoryStore()}
	d := testDeps(t, openConfig(""))
	d.Sandboxes = sandboxServiceWithStore(t, store, sandbox.NewJobQueue())
	p := &authz.Principal{UserID: "dev"}
	lease, err := d.Sandboxes.Acquire(context.Background(), sandbox.LeaseRequest{OwnerID: "dev", ResourceID: "a1", Scope: "s1"})
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}

	store.saveLeaseErr = errStoreDown
	rec := sandboxRecorder()
	d.handleRenewSandbox(rec, sandboxRequest(http.MethodPost, "/api/sandboxes/"+lease.ID+"/renew", "", p, lease.ID))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("renew: %d (%s)", rec.Code, rec.Body.String())
	}
	store.saveLeaseErr = nil

	// The ownership read works; the read inside terminate does not.
	store.getLeaseCalls = 0
	store.getLeaseFailOn = 2
	rec = sandboxRecorder()
	d.handleTerminateSandbox(rec, sandboxRequest(http.MethodDelete, "/api/sandboxes/"+lease.ID, "", p, lease.ID))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("terminate: %d (%s)", rec.Code, rec.Body.String())
	}
}

// TestSandboxEventsStreamArms covers the stream's writes and its two loop
// branches: a duplicate frame is skipped, a live frame that cannot be written
// ends the stream, and a bus already closed ends it too.
func TestSandboxEventsStreamArms(t *testing.T) {
	store := &failingSandboxStore{Store: sandbox.NewMemoryStore()}
	d := testDeps(t, openConfig(""))
	svc := sandboxServiceWithStore(t, store, sandbox.NewJobQueue())
	d.Sandboxes = svc
	p := &authz.Principal{UserID: "dev"}

	// No flusher.
	plain := newPlainWriter()
	d.handleSandboxEvents(plain, sandboxRequest(http.MethodGet, "/api/sandboxes/events", "", p, ""))
	if plain.code != http.StatusInternalServerError {
		t.Fatalf("no flush: %d, want 500", plain.code)
	}

	// Replay read failure (the 200 is already committed, so the body carries it).
	store.eventsErr = errStoreDown
	rec := sandboxRecorder()
	d.handleSandboxEvents(rec, sandboxRequest(http.MethodGet, "/api/sandboxes/events", "", p, ""))
	if code := errorCode(t, rec); code == "" {
		t.Fatalf("replay read failure body = %q", rec.Body.String())
	}
	store.eventsErr = nil

	// A lease exists and its frames were persisted: the replay write fails.
	lease, err := svc.Acquire(context.Background(), sandbox.LeaseRequest{OwnerID: "dev", ResourceID: "a1", Scope: "s1"})
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if writes, done := runSandboxEvents(t, d, "", &failAfterWriter{hdr: http.Header{}}); !done {
		t.Fatalf("replay write: stream did not end (writes = %d)", writes)
	}

	// Every frame published from here is older than the cursor, so the stream
	// must skip it: a write would fail and end the run.
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		defer close(done)
		req := sandboxRequest(http.MethodGet, "/api/sandboxes/events?since=999999", "", p, "").WithContext(ctx)
		d.handleSandboxEvents(&failAfterWriter{hdr: http.Header{}}, withPrincipal(req, p))
	}()
	for i := 0; i < 50; i++ {
		if _, err := svc.Renew(context.Background(), lease.ID); err != nil {
			t.Fatalf("renew: %v", err)
		}
		select {
		case <-done:
			t.Fatal("a duplicate frame must be skipped, not written")
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	<-done

	// A closed bus closes the subscription channel, which ends the stream.
	svc2 := sandboxServiceWithStore(t, sandbox.NewMemoryStore(), sandbox.NewJobQueue())
	svc2.Stop()
	d.Sandboxes = svc2
	if _, done := runSandboxEvents(t, d, "", &failAfterWriter{hdr: http.Header{}}); !done {
		t.Fatal("a closed bus must end the stream")
	}

	// A live frame that cannot be written ends the stream.
	store2 := &failingSandboxStore{Store: sandbox.NewMemoryStore()}
	d2 := testDeps(t, openConfig(""))
	svc3 := sandboxServiceWithStore(t, store2, sandbox.NewJobQueue())
	d2.Sandboxes = svc3
	lease2, err := svc3.Acquire(context.Background(), sandbox.LeaseRequest{OwnerID: "dev", ResourceID: "a1", Scope: "s1"})
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	_, max, err := svc3.EventsSince(context.Background(), "dev", 0, 200)
	if err != nil {
		t.Fatalf("events since: %v", err)
	}
	// The cursor is the current maximum, so the replay is empty and only a live
	// frame can be written. The writer takes one frame and fails the next: whether
	// the first publish is replayed or followed live, the frame that breaks the
	// stream is one the broker delivered.
	liveDone := make(chan struct{})
	go func() {
		defer close(liveDone)
		d2.handleSandboxEvents(&failAfterWriter{n: 1, hdr: http.Header{}},
			sandboxRequest(http.MethodGet, "/api/sandboxes/events?since="+strconv.FormatUint(max, 10), "", p, ""))
	}()
	published := false
	for i := 0; i < 500 && !published; i++ {
		if _, err := svc3.Renew(context.Background(), lease2.ID); err != nil {
			t.Fatalf("renew: %v", err)
		}
		select {
		case <-liveDone:
			published = true
		case <-time.After(time.Millisecond):
		}
	}
	if !published {
		t.Fatal("a live frame that cannot be written must end the stream")
	}

	// A live frame that is written advances the cursor, so the stream stays open:
	// the client going away is what ends it.
	store3 := &failingSandboxStore{Store: sandbox.NewMemoryStore()}
	d3 := testDeps(t, openConfig(""))
	svc4 := sandboxServiceWithStore(t, store3, sandbox.NewJobQueue())
	d3.Sandboxes = svc4
	lease3, err := svc4.Acquire(context.Background(), sandbox.LeaseRequest{OwnerID: "dev", ResourceID: "a1", Scope: "s1"})
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	_, max3, err := svc4.EventsSince(context.Background(), "dev", 0, 200)
	if err != nil {
		t.Fatalf("events since: %v", err)
	}
	store3.eventsSinceCalls = make(chan struct{}, 4)
	w3 := &countingWriter{limit: 10, hdr: http.Header{}}
	ctx3, cancel3 := context.WithCancel(context.Background())
	done3 := make(chan struct{})
	go func() {
		defer close(done3)
		req := sandboxRequest(http.MethodGet, "/api/sandboxes/events?since="+strconv.FormatUint(max3, 10), "", p, "").WithContext(ctx3)
		d3.handleSandboxEvents(w3, withPrincipal(req, p))
	}()
	select {
	case <-store3.eventsSinceCalls:
	case <-time.After(2 * time.Second):
		t.Fatal("the stream must read its replay first")
	}
	for i := 0; i < 500 && w3.count() == 0; i++ {
		if _, err := svc4.Renew(context.Background(), lease3.ID); err != nil {
			t.Fatalf("renew: %v", err)
		}
		time.Sleep(time.Millisecond)
	}
	if w3.count() == 0 {
		t.Fatal("a live frame must be written")
	}
	cancel3()
	select {
	case <-done3:
	case <-time.After(2 * time.Second):
		t.Fatal("the cancelled stream must return")
	}
	if w3.count() != 1 {
		t.Fatalf("writes = %d, want 1", w3.count())
	}
}

// countingWriter accepts up to limit frames (0 means no limit) and counts them,
// which is how a test waits for a live frame without sleeping on a guess.
type countingWriter struct {
	mu     sync.Mutex
	limit  int
	writes int
	hdr    http.Header
}

func (w *countingWriter) Header() http.Header { return w.hdr }
func (w *countingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.limit > 0 && w.writes >= w.limit {
		return 0, errors.New("client went away")
	}
	w.writes++
	return len(p), nil
}
func (w *countingWriter) WriteHeader(int) {}
func (w *countingWriter) Flush()          {}
func (w *countingWriter) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writes
}

// runSandboxEvents drives the stream in a goroutine and reports how many frames
// were written before it returned.
func runSandboxEvents(t *testing.T, d Deps, since string, w *failAfterWriter) (writes int, done bool) {
	t.Helper()
	target := "/api/sandboxes/events"
	if since != "" {
		target += "?since=" + since
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		d.handleSandboxEvents(w, sandboxRequest(http.MethodGet, target, "", &authz.Principal{UserID: "dev"}, ""))
	}()
	select {
	case <-finished:
		return w.count(), true
	case <-time.After(2 * time.Second):
		return w.count(), false
	}
}
