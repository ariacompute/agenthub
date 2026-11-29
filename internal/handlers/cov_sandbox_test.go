package handlers

// The sandbox control plane under a store that fails one operation at a time.
// The handlers are still driven through a real Service and Manager: only the
// persistence port is replaced, which is exactly the seam the production wiring
// uses for PostgreSQL.

import (
	"context"
	"net/http"
	"testing"
	"time"

	"agenthub/internal/authz"
	"agenthub/internal/sandbox"
)

// sandboxServiceWithStore builds the facade over a supplied store. A nil queue
// keeps the service without the remote-node work queue, which is a supported
// (feature-off) shape the handlers report as 503.
func sandboxServiceWithStore(t *testing.T, store sandbox.Store, queue *sandbox.JobQueue) *sandbox.Service {
	t.Helper()
	registry := sandbox.NewRegistry(sandbox.RegistryOptions{Default: sandbox.ProviderMock, Clock: time.Now})
	if err := registry.Register(sandbox.NewMockProvider()); err != nil {
		t.Fatalf("register mock: %v", err)
	}
	bus := sandbox.NewBus(store, nil)
	manager := sandbox.NewManager(sandbox.ManagerOptions{
		Registry: registry,
		Store:    store,
		Bus:      bus,
		Clock:    time.Now,
		Defaults: sandbox.Defaults{
			Provider: sandbox.ProviderMock, Network: sandbox.NetworkNone,
			TimeoutMS: 1000, MaxOutputBytes: 4096, ArgsPolicy: sandbox.ArgsPassthrough,
		},
		IdleTTL: 10 * time.Minute, MaxTTL: time.Hour,
		MaxPerOwner: 4, MaxTotal: 16,
	})
	service := sandbox.NewService(sandbox.ServiceOptions{
		Manager:  manager,
		Registry: registry,
		Bus:      bus,
		Queue:    queue,
		Interval: time.Hour,
	})
	t.Cleanup(service.Stop)
	return service
}

// failingSandboxStore is a working store with per-method error switches.
type failingSandboxStore struct {
	sandbox.Store
	listNodesErr  error
	getNodeErr    error
	saveNodeErr   error
	deleteNodeErr error
	listLeasesErr error
	listExecsErr  error
	eventsErr     error
	saveJobErr    error
	saveLeaseErr  error
	// eventsSinceCalls receives one value per replay read, so a stream test can
	// publish only after the handler is past its replay and is about to listen.
	eventsSinceCalls chan struct{}
	// getNodeFailOn / getLeaseFailOn fail the nth* call from the moment the
	// counter was reset, which is how a handler is made to read a row once and
	// then lose the store on the read that follows.
	getNodeFailOn  int
	getNodeCalls   int
	getLeaseFailOn int
	getLeaseCalls  int
}

func (s *failingSandboxStore) ListNodes(ctx context.Context) ([]*sandbox.Node, error) {
	if s.listNodesErr != nil {
		return nil, s.listNodesErr
	}
	return s.Store.ListNodes(ctx)
}

func (s *failingSandboxStore) GetNode(ctx context.Context, id string) (*sandbox.Node, error) {
	s.getNodeCalls++
	if s.getNodeErr != nil {
		return nil, s.getNodeErr
	}
	if s.getNodeFailOn > 0 && s.getNodeCalls >= s.getNodeFailOn {
		return nil, errStoreDown
	}
	return s.Store.GetNode(ctx, id)
}

func (s *failingSandboxStore) GetLease(ctx context.Context, id string) (*sandbox.Lease, error) {
	s.getLeaseCalls++
	if s.getLeaseFailOn > 0 && s.getLeaseCalls >= s.getLeaseFailOn {
		return nil, errStoreDown
	}
	return s.Store.GetLease(ctx, id)
}

func (s *failingSandboxStore) SaveLease(ctx context.Context, l *sandbox.Lease) error {
	if s.saveLeaseErr != nil {
		return s.saveLeaseErr
	}
	return s.Store.SaveLease(ctx, l)
}

func (s *failingSandboxStore) SaveNode(ctx context.Context, n *sandbox.Node) error {
	if s.saveNodeErr != nil {
		return s.saveNodeErr
	}
	return s.Store.SaveNode(ctx, n)
}

func (s *failingSandboxStore) DeleteNode(ctx context.Context, id string) error {
	if s.deleteNodeErr != nil {
		return s.deleteNodeErr
	}
	return s.Store.DeleteNode(ctx, id)
}

func (s *failingSandboxStore) ListLeases(ctx context.Context, ownerID string) ([]*sandbox.Lease, error) {
	if s.listLeasesErr != nil {
		return nil, s.listLeasesErr
	}
	return s.Store.ListLeases(ctx, ownerID)
}

func (s *failingSandboxStore) ListExecs(ctx context.Context, leaseID string, limit int) ([]*sandbox.ExecRecord, error) {
	if s.listExecsErr != nil {
		return nil, s.listExecsErr
	}
	return s.Store.ListExecs(ctx, leaseID, limit)
}

func (s *failingSandboxStore) EventsSince(ctx context.Context, subject string, since uint64, limit int) ([]*sandbox.Event, error) {
	if s.eventsErr != nil {
		return nil, s.eventsErr
	}
	out, err := s.Store.EventsSince(ctx, subject, since, limit)
	if s.eventsSinceCalls != nil {
		select {
		case s.eventsSinceCalls <- struct{}{}:
		default:
		}
	}
	return out, err
}

func (s *failingSandboxStore) SaveJob(ctx context.Context, j *sandbox.Job) error {
	if s.saveJobErr != nil {
		return s.saveJobErr
	}
	return s.Store.SaveJob(ctx, j)
}

// deadlineSandboxStore makes every lease lookup look like an expired context, so
// the create handler's timeout branch is reached without waiting for a clock.
type deadlineSandboxStore struct{ sandbox.Store }

func (deadlineSandboxStore) CountLeases(context.Context, string) (int, error) {
	return 0, context.DeadlineExceeded
}

// TestSandboxReadsReportStoreFailures drives the list and per-lease reads whose
// store call fails after the lease itself was found.
func TestSandboxReadsReportStoreFailures(t *testing.T) {
	mem := sandbox.NewMemoryStore()
	store := &failingSandboxStore{Store: mem}
	d := testDeps(t, openConfig(""))
	d.Sandboxes = sandboxServiceWithStore(t, store, sandbox.NewJobQueue())

	store.listLeasesErr = errStoreDown
	rec := sandboxRecorder()
	d.handleListSandboxes(rec, sandboxRequest(http.MethodGet, "/api/sandboxes", "", &authz.Principal{UserID: "dev"}, ""))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("list: %d (%s)", rec.Code, rec.Body.String())
	}
	store.listLeasesErr = nil

	lease, err := d.Sandboxes.Acquire(context.Background(), sandbox.LeaseRequest{OwnerID: "dev", ResourceID: "a1", Scope: "s1"})
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	store.listExecsErr = errStoreDown
	req := sandboxRequest(http.MethodGet, "/api/sandboxes/"+lease.ID, "", &authz.Principal{UserID: "dev"}, lease.ID)
	rec = sandboxRecorder()
	d.handleGetSandbox(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("execs: %d (%s)", rec.Code, rec.Body.String())
	}
}
