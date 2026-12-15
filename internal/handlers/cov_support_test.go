package handlers

// Shared doubles for the remaining coverage work: a TaskRepository that can be
// made to fail one operation at a time, an EventRepository that replays prepared
// frames, and ResponseWriter variants that are either not a Flusher or fail
// every write. They are generic because the handlers under test are about what
// the HTTP layer answers when a dependency misbehaves, not about the dependency.

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"agenthub/internal/a2a"
	"agenthub/internal/adapter"
	"agenthub/internal/config"
	"agenthub/internal/hub"
	"agenthub/internal/registry"
)

// ---------------------------------------------------------------------------
// task repository
// ---------------------------------------------------------------------------

// fakeTaskRepo is a working in-memory TaskRepository with a per-operation error
// switch. A nil error keeps the operation working, so one case can break only
// the call it is about.
type fakeTaskRepo struct {
	tasks     map[string]*a2a.Task
	order     []string
	spans     map[string][]hub.Span
	pending   map[string]*hub.PendingInput
	push      map[string]*a2a.PushNotificationConfig
	listState []*a2a.Task

	createErr      error
	getErr         error
	listErr        error
	setStateErr    error
	addArtifactErr error
	appendErr      error
	addSpanErr     error
	spansErr       error
	clearErr       error
	pendingErr     error
	pushErr        error
}

func newFakeTaskRepo() *fakeTaskRepo {
	return &fakeTaskRepo{
		tasks:   map[string]*a2a.Task{},
		spans:   map[string][]hub.Span{},
		pending: map[string]*hub.PendingInput{},
		push:    map[string]*a2a.PushNotificationConfig{},
	}
}

func (r *fakeTaskRepo) put(t *a2a.Task) {
	if _, ok := r.tasks[t.ID]; !ok {
		r.order = append(r.order, t.ID)
	}
	r.tasks[t.ID] = t
}

func (r *fakeTaskRepo) Create(_ context.Context, t *a2a.Task) error {
	if r.createErr != nil {
		return r.createErr
	}
	cp := *t
	r.put(&cp)
	return nil
}

func (r *fakeTaskRepo) Get(_ context.Context, id string) (*a2a.Task, error) {
	if r.getErr != nil {
		return nil, r.getErr
	}
	t, ok := r.tasks[id]
	if !ok {
		return nil, hub.ErrTaskNotFound
	}
	cp := *t
	cp.Artifacts = append([]a2a.Artifact(nil), t.Artifacts...)
	cp.History = append([]a2a.Message(nil), t.History...)
	return &cp, nil
}

func (r *fakeTaskRepo) List(context.Context) ([]*a2a.Task, error) {
	if r.listErr != nil {
		return nil, r.listErr
	}
	out := make([]*a2a.Task, 0, len(r.order))
	for _, id := range r.order {
		cp := *r.tasks[id]
		out = append(out, &cp)
	}
	return out, nil
}

func (r *fakeTaskRepo) SetState(_ context.Context, id string, _, to a2a.TaskState, msg *a2a.Message) (*a2a.Task, error) {
	if r.setStateErr != nil {
		return nil, r.setStateErr
	}
	t, ok := r.tasks[id]
	if !ok {
		return nil, hub.ErrTaskNotFound
	}
	t.Status.State = to
	t.Status.Message = msg
	if to == a2a.TaskStateInputRequired {
		r.pending[id] = &hub.PendingInput{Prompt: "", AskedAt: a2a.Timestamp(time.Now())}
	} else {
		delete(r.pending, id)
	}
	cp := *t
	return &cp, nil
}

func (r *fakeTaskRepo) AddArtifact(_ context.Context, id string, art a2a.Artifact) (*a2a.Task, error) {
	if r.addArtifactErr != nil {
		return nil, r.addArtifactErr
	}
	t, ok := r.tasks[id]
	if !ok {
		return nil, hub.ErrTaskNotFound
	}
	t.Artifacts = append(t.Artifacts, art)
	cp := *t
	return &cp, nil
}

func (r *fakeTaskRepo) AppendHistory(_ context.Context, id string, msg a2a.Message) error {
	if r.appendErr != nil {
		return r.appendErr
	}
	if t, ok := r.tasks[id]; ok {
		t.History = append(t.History, msg)
	}
	return nil
}

func (r *fakeTaskRepo) AddSpan(_ context.Context, s hub.Span) error {
	if r.addSpanErr != nil {
		return r.addSpanErr
	}
	r.spans[s.TaskID] = append(r.spans[s.TaskID], s)
	return nil
}

func (r *fakeTaskRepo) Spans(_ context.Context, id string) ([]hub.Span, error) {
	if r.spansErr != nil {
		return nil, r.spansErr
	}
	return append([]hub.Span(nil), r.spans[id]...), nil
}

func (r *fakeTaskRepo) SetPending(_ context.Context, id string, p *hub.PendingInput) error {
	if r.pendingErr != nil {
		return r.pendingErr
	}
	if p == nil {
		delete(r.pending, id)
		return nil
	}
	r.pending[id] = p
	return nil
}

func (r *fakeTaskRepo) Pending(_ context.Context, id string) (*hub.PendingInput, error) {
	if r.pendingErr != nil {
		return nil, r.pendingErr
	}
	if p, ok := r.pending[id]; ok {
		cp := *p
		return &cp, nil
	}
	return nil, nil
}

func (r *fakeTaskRepo) SetPush(_ context.Context, id string, cfg *a2a.PushNotificationConfig) error {
	if r.pushErr != nil {
		return r.pushErr
	}
	if cfg == nil {
		delete(r.push, id)
		return nil
	}
	r.push[id] = cfg
	return nil
}

func (r *fakeTaskRepo) Push(_ context.Context, id string) (*a2a.PushNotificationConfig, error) {
	if r.pushErr != nil {
		return nil, r.pushErr
	}
	if cfg, ok := r.push[id]; ok {
		cp := *cfg
		return &cp, nil
	}
	return nil, nil
}

func (r *fakeTaskRepo) ClearTerminal(context.Context) (int, int, error) {
	if r.clearErr != nil {
		return 0, 0, r.clearErr
	}
	deleted, kept := 0, 0
	for id, t := range r.tasks {
		if t.Status.State.IsTerminal() {
			delete(r.tasks, id)
			deleted++
		} else {
			kept++
		}
	}
	return deleted, kept, nil
}

// ListState satisfies the optional taskStateLister capability.
func (r *fakeTaskRepo) ListState(context.Context, a2a.TaskState) ([]*a2a.Task, error) {
	if r.listErr != nil {
		return nil, r.listErr
	}
	if r.listState != nil {
		return r.listState, nil
	}
	return nil, nil
}

func (r *fakeTaskRepo) has(id string) bool {
	_, ok := r.tasks[id]
	return ok
}

// ---------------------------------------------------------------------------
// event repository
// ---------------------------------------------------------------------------

type fakeEventRepo struct {
	rows     []hub.Event
	maxSeq   uint64
	sinceErr error
	append   []hub.Event
}

func (e *fakeEventRepo) Append(_ context.Context, ev hub.Event) error {
	e.append = append(e.append, ev)
	return nil
}

func (e *fakeEventRepo) Since(_ context.Context, taskID string, after uint64, limit int) ([]hub.Event, error) {
	if e.sinceErr != nil {
		return nil, e.sinceErr
	}
	out := make([]hub.Event, 0, len(e.rows))
	for _, ev := range e.rows {
		if taskID != "" && ev.TaskID != taskID {
			continue
		}
		if ev.Seq <= after {
			continue
		}
		out = append(out, ev)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (e *fakeEventRepo) MaxSeq(context.Context) (uint64, error) { return e.maxSeq, nil }

// ---------------------------------------------------------------------------
// hub wiring
// ---------------------------------------------------------------------------

// depsWithRepo is testDeps with a hub backed by the given repositories.
func depsWithRepo(t *testing.T, cfg *config.Config, repo *fakeTaskRepo, events *fakeEventRepo) Deps {
	t.Helper()
	d := testDeps(t, cfg)
	persist := hub.Persistence{}
	if repo != nil {
		persist.Tasks = repo
	}
	if events != nil {
		persist.Events = events
	}
	h := hub.New(cfg, d.Reg, adapter.Options{
		CLITimeout:     cfg.CLITimeout,
		CLIAllowlist:   cfg.CLIAllowlist,
		MaxOutputBytes: cfg.MaxOutputBytes,
	}, &hub.MockNotifier{}, persist)
	t.Cleanup(h.Close)
	d.Hub = h
	return d
}

// ---------------------------------------------------------------------------
// failing registry store
// ---------------------------------------------------------------------------

// failingRegistryStore refuses every read the registry makes, which is how the
// handlers' "the catalogue is down" arms are reached.
type failingRegistryStore struct{ err error }

func (s failingRegistryStore) Upsert(context.Context, *registry.Entry) (*registry.Entry, error) {
	return nil, s.err
}
func (s failingRegistryStore) Get(context.Context, string) (*registry.Entry, error) {
	return nil, s.err
}
func (s failingRegistryStore) List(context.Context, registry.Filter) ([]*registry.Entry, error) {
	return nil, s.err
}
func (s failingRegistryStore) GetMany(context.Context, []string) (map[string]*registry.Entry, error) {
	return nil, s.err
}
func (s failingRegistryStore) UpsertWithModelCredential(context.Context, *registry.Entry, *registry.ModelCredentialChange) (*registry.Entry, error) {
	return nil, s.err
}
func (s failingRegistryStore) ModelAPIKeyCiphertext(context.Context, string) (string, error) {
	return "", s.err
}
func (s failingRegistryStore) Delete(context.Context, string) error { return s.err }
func (s failingRegistryStore) SetHealth(context.Context, string, registry.Health) error {
	return s.err
}
func (s failingRegistryStore) Counts(context.Context) (map[string]int, map[string]int, error) {
	return nil, nil, s.err
}
func (s failingRegistryStore) Size(context.Context) (int, error) { return 0, s.err }

// memRegistryStore is a working ResourceStore with per-method error switches.
// It lets a handler reach the read that succeeds and the write that fails,
// which a store that refuses everything cannot express.
type memRegistryStore struct {
	rows       map[string]*registry.Entry
	modelKeys  map[string]string
	upsertErr  error
	getErr     error
	listErr    error
	getManyErr error
	deleteErr  error
	healthErr  error
}

func newMemRegistryStore() *memRegistryStore {
	return &memRegistryStore{rows: map[string]*registry.Entry{}, modelKeys: map[string]string{}}
}

func (s *memRegistryStore) seed(e *registry.Entry) {
	cp := *e
	s.rows[e.ID] = &cp
}

func (s *memRegistryStore) Upsert(_ context.Context, e *registry.Entry) (*registry.Entry, error) {
	if s.upsertErr != nil {
		return nil, s.upsertErr
	}
	cp := *e
	s.rows[e.ID] = &cp
	return &cp, nil
}

func (s *memRegistryStore) UpsertWithModelCredential(_ context.Context, e *registry.Entry, change *registry.ModelCredentialChange) (*registry.Entry, error) {
	if s.upsertErr != nil {
		return nil, s.upsertErr
	}
	cp := *e
	if change != nil && change.Set {
		if change.Ciphertext == "" {
			delete(s.modelKeys, e.ID)
		} else {
			s.modelKeys[e.ID] = change.Ciphertext
		}
	}
	if cp.KindConfig != nil && cp.KindConfig.Model != nil {
		cp.KindConfig.Model.APIKeyConfigured = s.modelKeys[e.ID] != ""
	}
	s.rows[e.ID] = &cp
	return &cp, nil
}

func (s *memRegistryStore) ModelAPIKeyCiphertext(_ context.Context, id string) (string, error) {
	if _, ok := s.rows[id]; !ok {
		return "", registry.ErrNotFound
	}
	return s.modelKeys[id], nil
}

func (s *memRegistryStore) Get(_ context.Context, id string) (*registry.Entry, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	e, ok := s.rows[id]
	if !ok {
		return nil, registry.ErrNotFound
	}
	cp := *e
	return &cp, nil
}

func (s *memRegistryStore) List(context.Context, registry.Filter) ([]*registry.Entry, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	out := make([]*registry.Entry, 0, len(s.rows))
	for _, e := range s.rows {
		cp := *e
		out = append(out, &cp)
	}
	return out, nil
}

func (s *memRegistryStore) GetMany(_ context.Context, ids []string) (map[string]*registry.Entry, error) {
	if s.getManyErr != nil {
		return nil, s.getManyErr
	}
	out := map[string]*registry.Entry{}
	for _, id := range ids {
		if e, ok := s.rows[id]; ok {
			cp := *e
			out[id] = &cp
		}
	}
	return out, nil
}

func (s *memRegistryStore) Delete(_ context.Context, id string) error {
	if s.deleteErr != nil {
		return s.deleteErr
	}
	delete(s.rows, id)
	return nil
}

func (s *memRegistryStore) SetHealth(_ context.Context, id string, h registry.Health) error {
	if s.healthErr != nil {
		return s.healthErr
	}
	if e, ok := s.rows[id]; ok {
		e.Health = h
	}
	return nil
}

func (s *memRegistryStore) Counts(context.Context) (map[string]int, map[string]int, error) {
	byKind, byHealth := map[string]int{}, map[string]int{}
	for _, e := range s.rows {
		byKind[string(e.Kind)]++
		byHealth[string(e.Health)]++
	}
	return byKind, byHealth, nil
}

func (s *memRegistryStore) Size(context.Context) (int, error) { return len(s.rows), nil }

// failingNamespaceStore refuses every namespace write, which reaches the
// update/create namespace error arms.
type failingNamespaceStore struct{ err error }

func (s failingNamespaceStore) UpsertNamespace(context.Context, *registry.Namespace) (*registry.Namespace, error) {
	return nil, s.err
}
func (s failingNamespaceStore) GetNamespace(context.Context, string) (*registry.Namespace, error) {
	return nil, s.err
}
func (s failingNamespaceStore) ListNamespaces(context.Context) ([]*registry.Namespace, error) {
	return nil, s.err
}
func (s failingNamespaceStore) DeleteNamespace(context.Context, string) error { return s.err }

// ---------------------------------------------------------------------------
// response writers
// ---------------------------------------------------------------------------

// plainWriter is an http.ResponseWriter without Flush, i.e. what a buffering
// middleware looks like to httputil.Stream.
type plainWriter struct {
	hdr  http.Header
	body bytes.Buffer
	code int
}

func newPlainWriter() *plainWriter { return &plainWriter{hdr: http.Header{}} }

func (w *plainWriter) Header() http.Header { return w.hdr }
func (w *plainWriter) Write(p []byte) (int, error) {
	return w.body.Write(p)
}
func (w *plainWriter) WriteHeader(code int) { w.code = code }

// errWriter is a streaming writer (Flush exists, so Stream accepts it) whose
// writes always fail.
type errWriter struct {
	hdr  http.Header
	code int
}

func (w *errWriter) Header() http.Header       { return w.hdr }
func (w *errWriter) Write([]byte) (int, error) { return 0, errors.New("client went away") }
func (w *errWriter) WriteHeader(code int)      { w.code = code }
func (w *errWriter) Flush()                    {}

// syncRecorder is an httptest recorder safe to read while a handler runs in
// another goroutine.
type syncRecorder struct {
	mu  sync.Mutex
	rec *httptest.ResponseRecorder
}

func newSyncRecorder() *syncRecorder {
	return &syncRecorder{rec: httptest.NewRecorder()}
}

func (s *syncRecorder) Header() http.Header { return s.rec.Header() }

func (s *syncRecorder) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rec.Write(p)
}

func (s *syncRecorder) WriteHeader(code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rec.WriteHeader(code)
}

func (s *syncRecorder) Flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rec.Flush()
}

func (s *syncRecorder) body() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rec.Body.String()
}

// ---------------------------------------------------------------------------
// misc
// ---------------------------------------------------------------------------

// recorderRequest builds a request with a cancellable context and a path value,
// for the streaming handlers that only return when the client hangs up.
func recorderRequest(ctx context.Context, method, target string) *http.Request {
	return httptest.NewRequest(method, target, nil).WithContext(ctx)
}

// ---------------------------------------------------------------------------
// registry source store
// ---------------------------------------------------------------------------

// fakeSourceStore is a working in-memory SourceStore whose writes and reads can
// be failed one at a time, which is how the source handlers' error arms are
// reached without a database.
type fakeSourceStore struct {
	rows      map[string]*registry.RegistrySource
	upsertErr error
	getErr    error
	listErr   error
	deleteErr error
	markErr   error
}

func newFakeSourceStore() *fakeSourceStore {
	return &fakeSourceStore{rows: map[string]*registry.RegistrySource{}}
}

func (s *fakeSourceStore) UpsertSource(_ context.Context, src *registry.RegistrySource) (*registry.RegistrySource, error) {
	if s.upsertErr != nil {
		return nil, s.upsertErr
	}
	cp := *src
	s.rows[src.ID] = &cp
	return &cp, nil
}

func (s *fakeSourceStore) GetSource(_ context.Context, id string) (*registry.RegistrySource, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	src, ok := s.rows[id]
	if !ok {
		return nil, nil
	}
	cp := *src
	return &cp, nil
}

func (s *fakeSourceStore) ListSources(context.Context, string) ([]*registry.RegistrySource, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	out := make([]*registry.RegistrySource, 0, len(s.rows))
	for _, src := range s.rows {
		cp := *src
		out = append(out, &cp)
	}
	return out, nil
}

func (s *fakeSourceStore) DeleteSource(_ context.Context, id string) error {
	if s.deleteErr != nil {
		return s.deleteErr
	}
	delete(s.rows, id)
	return nil
}

func (s *fakeSourceStore) MarkSync(_ context.Context, _ string, _ registry.SyncResult) error {
	return s.markErr
}
