package store

import (
	"context"
	"testing"
	"time"

	"agenthub/internal/sandbox"
)

// The sandbox store is the persistence half of the execution plane: leases are
// found by their reuse key, the sweep reads only ready leases past their
// deadline, and every receipt keeps digests rather than output. The behaviour has
// to match sandbox.MemoryStore, which is what the unit tests run on.

func newTestLease(owner, resource, scope, state string, expires time.Time) *sandbox.Lease {
	now := time.Now().UTC().Truncate(time.Second)
	return &sandbox.Lease{
		ID:          uniqueID("lease"),
		OwnerID:     owner,
		ResourceID:  resource,
		Scope:       scope,
		Provider:    "docker",
		Runtime:     "python:3.12",
		NodeID:      "node-1",
		State:       state,
		Ref:         "container-1",
		Profile:     sandbox.Profile{},
		Execs:       1,
		LastExit:    2,
		LastCommand: "python -V",
		CreatedAt:   now,
		RenewedAt:   now,
		ExpiresAt:   expires,
	}
}

func TestSandboxStoreLeasesRoundTrip(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewSandboxStore(db)
	owner := uniqueName("sbx-owner")
	resource := uniqueName("sbx-agent")
	lease := newTestLease(owner, resource, "ticket-1", sandbox.StateReady, time.Now().UTC().Add(time.Hour))
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM sandbox_leases WHERE owner_id = ?`, owner).Error
		_ = db.Exec(`DELETE FROM sandbox_execs WHERE owner_id = ?`, owner).Error
	})

	if err := store.SaveLease(ctx, lease); err != nil {
		t.Fatalf("SaveLease: %v", err)
	}
	got, err := store.GetLease(ctx, lease.ID)
	if err != nil {
		t.Fatalf("GetLease: %v", err)
	}
	if got == nil || got.ID != lease.ID || got.OwnerID != owner || got.State != sandbox.StateReady {
		t.Fatalf("GetLease = %+v", got)
	}
	if got.Execs != 1 || got.LastExit != 2 || got.LastCommand != "python -V" {
		t.Fatalf("lease counters = %+v", got)
	}
	if got.CreatedAt.IsZero() || got.ExpiresAt.IsZero() {
		t.Fatalf("lease timestamps = %+v", got)
	}

	if got, err := store.GetLease(ctx, uniqueID("lease-missing")); err != nil || got != nil {
		t.Fatalf("GetLease(missing) = %+v, %v", got, err)
	}

	found, err := store.FindLease(ctx, owner, resource, "ticket-1", "docker")
	if err != nil {
		t.Fatalf("FindLease: %v", err)
	}
	if found == nil || found.ID != lease.ID {
		t.Fatalf("FindLease = %+v", found)
	}
	// A stopped lease is not reusable: the lookup only sees starting/ready.
	if got, err := store.FindLease(ctx, owner, resource, "ticket-1", "other-provider"); err != nil || got != nil {
		t.Fatalf("FindLease(other provider) = %+v, %v", got, err)
	}

	list, err := store.ListLeases(ctx, owner)
	if err != nil {
		t.Fatalf("ListLeases: %v", err)
	}
	if len(list) != 1 || list[0].ID != lease.ID {
		t.Fatalf("ListLeases = %+v", list)
	}
	if all, err := store.ListLeases(ctx, ""); err != nil || len(all) == 0 {
		t.Fatalf("ListLeases(every owner) = %d, %v", len(all), err)
	}

	n, err := store.CountLeases(ctx, owner)
	if err != nil {
		t.Fatalf("CountLeases: %v", err)
	}
	if n != 1 {
		t.Fatalf("CountLeases = %d, want 1", n)
	}
	if all, err := store.CountLeases(ctx, ""); err != nil || all < 1 {
		t.Fatalf("CountLeases(all) = %d, %v", all, err)
	}

	// A stopped lease does not count as active.
	stopped := newTestLease(owner, resource, "ticket-2", sandbox.StateTerminated, time.Now().UTC().Add(time.Hour))
	if err := store.SaveLease(ctx, stopped); err != nil {
		t.Fatalf("SaveLease stopped: %v", err)
	}
	if n, err := store.CountLeases(ctx, owner); err != nil || n != 1 {
		t.Fatalf("CountLeases after a stopped lease = %d, %v", n, err)
	}

	if err := store.DeleteLease(ctx, stopped.ID); err != nil {
		t.Fatalf("DeleteLease: %v", err)
	}
	if got, err := store.GetLease(ctx, stopped.ID); err != nil || got != nil {
		t.Fatalf("GetLease(deleted) = %+v, %v", got, err)
	}

	// Saving an existing lease updates it in place.
	lease.State = sandbox.StateTerminated
	lease.Execs = 7
	if err := store.SaveLease(ctx, lease); err != nil {
		t.Fatalf("SaveLease(update): %v", err)
	}
	got, err = store.GetLease(ctx, lease.ID)
	if err != nil {
		t.Fatalf("GetLease after update: %v", err)
	}
	if got.State != sandbox.StateTerminated || got.Execs != 7 {
		t.Fatalf("updated lease = %+v", got)
	}
}

func TestSandboxStoreSweepsExpiredLeases(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewSandboxStore(db)
	owner := uniqueName("sbx-sweep")
	resource := uniqueName("sbx-sweep-agent")
	now := time.Now().UTC().Truncate(time.Second)

	expired := newTestLease(owner, resource, "old", sandbox.StateReady, now.Add(-time.Hour))
	future := newTestLease(owner, resource, "new", sandbox.StateReady, now.Add(time.Hour))
	starting := newTestLease(owner, resource, "starting", sandbox.StateStarting, now.Add(-time.Hour))
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM sandbox_leases WHERE owner_id = ?`, owner).Error })
	for _, l := range []*sandbox.Lease{expired, future, starting} {
		if err := store.SaveLease(ctx, l); err != nil {
			t.Fatalf("SaveLease: %v", err)
		}
	}

	got, err := store.ExpiredLeases(ctx, now, 0)
	if err != nil {
		t.Fatalf("ExpiredLeases: %v", err)
	}
	seen := map[string]bool{}
	for _, l := range got {
		seen[l.ID] = true
	}
	if !seen[expired.ID] {
		t.Fatalf("sweep missed the expired lease: %+v", got)
	}
	if seen[future.ID] || seen[starting.ID] {
		t.Fatalf("sweep picked up a live lease: %+v", got)
	}

	limited, err := store.ExpiredLeases(ctx, now, 1)
	if err != nil {
		t.Fatalf("ExpiredLeases(limit=1): %v", err)
	}
	if len(limited) != 1 {
		t.Fatalf("ExpiredLeases(limit=1) = %d rows", len(limited))
	}
}

func TestSandboxStoreExecReceipts(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewSandboxStore(db)
	owner := uniqueName("sbx-exec")
	leaseID := uniqueID("lease")
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM sandbox_execs WHERE lease_id = ?`, leaseID).Error })

	base := time.Now().UTC().Truncate(time.Second)
	for i := 0; i < 2; i++ {
		rec := &sandbox.ExecRecord{
			ID:           uniqueID("exec"),
			LeaseID:      leaseID,
			OwnerID:      owner,
			Provider:     "docker",
			Command:      "echo hi",
			ExitCode:     i,
			DurationMS:   int64(10 * (i + 1)),
			Truncated:    i == 1,
			StdoutSHA256: "abc",
			StderrSHA256: "def",
			DryRun:       false,
			At:           base.Add(time.Duration(i) * time.Second),
		}
		if err := store.AppendExec(ctx, rec); err != nil {
			t.Fatalf("AppendExec: %v", err)
		}
	}

	got, err := store.ListExecs(ctx, leaseID, 0)
	if err != nil {
		t.Fatalf("ListExecs: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("ListExecs = %d rows", len(got))
	}
	// Newest first, so the console's receipt rail reads top down.
	if got[0].ExitCode != 1 || !got[0].Truncated || got[0].DurationMS != 20 {
		t.Fatalf("ListExecs order = %+v", got)
	}
	if got[0].At.Location() != time.UTC {
		t.Fatalf("receipt timestamp = %v, want UTC", got[0].At)
	}
	if limited, err := store.ListExecs(ctx, leaseID, 1); err != nil || len(limited) != 1 {
		t.Fatalf("ListExecs(limit=1) = %+v, %v", limited, err)
	}

	n, err := store.CountExecsSince(ctx, base.Add(-time.Minute))
	if err != nil {
		t.Fatalf("CountExecsSince: %v", err)
	}
	if n != 2 {
		t.Fatalf("CountExecsSince = %d, want 2", n)
	}
	if n, err := store.CountExecsSince(ctx, base.Add(time.Hour)); err != nil || n != 0 {
		t.Fatalf("CountExecsSince(future) = %d, %v", n, err)
	}
}

func TestSandboxStoreNodesAndJobs(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewSandboxStore(db)
	owner := uniqueName("sbx-node")
	now := time.Now().UTC().Truncate(time.Second)
	node := &sandbox.Node{
		ID:           uniqueID("node"),
		OwnerID:      owner,
		Name:         uniqueName("node"),
		APIKeyID:     "key-1",
		Capabilities: []string{"docker", "exec"},
		Status:       sandbox.NodeOnline,
		LastSeenAt:   now,
		CreatedAt:    now,
	}
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM sandbox_nodes WHERE id = ?`, node.ID).Error
		_ = db.Exec(`DELETE FROM sandbox_jobs WHERE node_id = ?`, node.ID).Error
	})

	if err := store.SaveNode(ctx, node); err != nil {
		t.Fatalf("SaveNode: %v", err)
	}
	got, err := store.GetNode(ctx, node.ID)
	if err != nil {
		t.Fatalf("GetNode: %v", err)
	}
	if got == nil || got.ID != node.ID || got.Name != node.Name || got.Status != sandbox.NodeOnline {
		t.Fatalf("GetNode = %+v", got)
	}
	if len(got.Capabilities) != 2 || got.Capabilities[0] != "docker" {
		t.Fatalf("capabilities = %v", got.Capabilities)
	}
	if got, err := store.GetNode(ctx, uniqueID("node-missing")); err != nil || got != nil {
		t.Fatalf("GetNode(missing) = %+v, %v", got, err)
	}

	nodes, err := store.ListNodes(ctx)
	if err != nil {
		t.Fatalf("ListNodes: %v", err)
	}
	found := false
	for _, n := range nodes {
		if n.ID == node.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("ListNodes did not include %s", node.ID)
	}

	finished := now.Add(time.Second)
	job := &sandbox.Job{
		ID:         uniqueID("job"),
		NodeID:     node.ID,
		LeaseID:    "lease-1",
		Provider:   "docker",
		Op:         sandbox.JobExec,
		State:      sandbox.JobDone,
		Request:    sandbox.ExecRequest{Command: "echo hi"},
		Result:     sandbox.ExecResult{ExitCode: 0},
		Error:      "",
		CreatedAt:  now,
		FinishedAt: &finished,
	}
	if err := store.SaveJob(ctx, job); err != nil {
		t.Fatalf("SaveJob: %v", err)
	}
	var command string
	if err := db.Raw(`SELECT command FROM sandbox_jobs WHERE id = ?`, job.ID).Scan(&command).Error; err != nil {
		t.Fatalf("read job: %v", err)
	}
	if command != "echo hi" {
		t.Fatalf("job command = %q", command)
	}

	if err := store.DeleteNode(ctx, node.ID); err != nil {
		t.Fatalf("DeleteNode: %v", err)
	}
	if got, err := store.GetNode(ctx, node.ID); err != nil || got != nil {
		t.Fatalf("GetNode(deleted) = %+v, %v", got, err)
	}
}

func TestSandboxStoreEventStream(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewSandboxStore(db)
	subject := uniqueName("sbx-subject")
	other := uniqueName("sbx-other")
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM sandbox_events WHERE subject IN (?, ?)`, subject, other).Error
	})

	for i := 0; i < 2; i++ {
		ev := &sandbox.Event{
			Kind:    sandbox.EventLeaseCreated,
			Subject: subject,
			LeaseID: "lease-1",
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
	// A frame without a payload is stored with a NULL column and replays too.
	if err := store.AppendEvent(ctx, &sandbox.Event{Kind: sandbox.EventExec, Subject: subject, At: time.Now().UTC()}); err != nil {
		t.Fatalf("AppendEvent(no payload): %v", err)
	}
	if err := store.AppendEvent(ctx, &sandbox.Event{Kind: sandbox.EventExec, Subject: other, At: time.Now().UTC()}); err != nil {
		t.Fatalf("AppendEvent(other): %v", err)
	}

	got, err := store.EventsSince(ctx, subject, 0, 0)
	if err != nil {
		t.Fatalf("EventsSince: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("EventsSince = %d frames", len(got))
	}
	if got[0].Payload.(map[string]any)["i"] != float64(0) {
		t.Fatalf("payload = %#v", got[0].Payload)
	}
	if got[2].Payload != nil {
		t.Fatalf("payloadless frame = %#v", got[2])
	}
	if after, err := store.EventsSince(ctx, subject, got[0].Seq, 10); err != nil || len(after) != 2 {
		t.Fatalf("EventsSince(after) = %d, %v", len(after), err)
	}
	if limited, err := store.EventsSince(ctx, subject, 0, 1); err != nil || len(limited) != 1 {
		t.Fatalf("EventsSince(limit=1) = %d, %v", len(limited), err)
	}

	max, err := store.MaxSeq(ctx)
	if err != nil {
		t.Fatalf("MaxSeq: %v", err)
	}
	if max < got[2].Seq {
		t.Fatalf("MaxSeq = %d, want at least %d", max, got[2].Seq)
	}
}

// Payload is a free-form column: an older build may have written an array where
// the console now expects an object, and the frame must still replay instead of
// failing the whole stream.
func TestSandboxStoreReplaysUnstructuredPayload(t *testing.T) {
	db := openGovernanceDB(t)
	store := NewSandboxStore(db)
	subject := uniqueName("sbx-bad")
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM sandbox_events WHERE subject = ?`, subject).Error })

	if err := db.Exec(
		`INSERT INTO sandbox_events (subject, kind, payload, at) VALUES (?, 'exec', '[]'::jsonb, now())`,
		subject).Error; err != nil {
		t.Fatalf("insert: %v", err)
	}
	got, err := store.EventsSince(context.Background(), subject, 0, 10)
	if err != nil {
		t.Fatalf("EventsSince: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("frame = %+v", got)
	}
	if _, ok := got[0].Payload.([]any); !ok {
		t.Fatalf("payload = %#v, want the stored array", got[0].Payload)
	}
}

func TestSandboxStoreMappersTolerateNil(t *testing.T) {
	if got := toDomainLease(nil); got != nil {
		t.Fatalf("toDomainLease(nil) = %+v", got)
	}
}

func TestSandboxStoreReportsDeadPool(t *testing.T) {
	broken := NewSandboxStore(closedDB(t))
	ctx := context.Background()
	lease := newTestLease("o", "r", "s", sandbox.StateReady, time.Now())
	if err := broken.SaveLease(ctx, lease); err == nil {
		t.Fatal("SaveLease on a closed pool succeeded")
	}
	if _, err := broken.GetLease(ctx, "l"); err == nil {
		t.Fatal("GetLease on a closed pool succeeded")
	}
	if _, err := broken.FindLease(ctx, "o", "r", "s", "p"); err == nil {
		t.Fatal("FindLease on a closed pool succeeded")
	}
	if _, err := broken.ListLeases(ctx, "o"); err == nil {
		t.Fatal("ListLeases on a closed pool succeeded")
	}
	if err := broken.DeleteLease(ctx, "l"); err == nil {
		t.Fatal("DeleteLease on a closed pool succeeded")
	}
	if _, err := broken.ExpiredLeases(ctx, time.Now(), 1); err == nil {
		t.Fatal("ExpiredLeases on a closed pool succeeded")
	}
	if _, err := broken.CountLeases(ctx, "o"); err == nil {
		t.Fatal("CountLeases on a closed pool succeeded")
	}
	if err := broken.AppendExec(ctx, &sandbox.ExecRecord{ID: "e", LeaseID: "l"}); err == nil {
		t.Fatal("AppendExec on a closed pool succeeded")
	}
	if _, err := broken.ListExecs(ctx, "l", 1); err == nil {
		t.Fatal("ListExecs on a closed pool succeeded")
	}
	if _, err := broken.CountExecsSince(ctx, time.Now()); err == nil {
		t.Fatal("CountExecsSince on a closed pool succeeded")
	}
	if err := broken.SaveNode(ctx, &sandbox.Node{ID: "n"}); err == nil {
		t.Fatal("SaveNode on a closed pool succeeded")
	}
	if _, err := broken.GetNode(ctx, "n"); err == nil {
		t.Fatal("GetNode on a closed pool succeeded")
	}
	if _, err := broken.ListNodes(ctx); err == nil {
		t.Fatal("ListNodes on a closed pool succeeded")
	}
	if err := broken.DeleteNode(ctx, "n"); err == nil {
		t.Fatal("DeleteNode on a closed pool succeeded")
	}
	if err := broken.SaveJob(ctx, &sandbox.Job{ID: "j"}); err == nil {
		t.Fatal("SaveJob on a closed pool succeeded")
	}
	if err := broken.AppendEvent(ctx, &sandbox.Event{Subject: "s"}); err == nil {
		t.Fatal("AppendEvent on a closed pool succeeded")
	}
	if _, err := broken.EventsSince(ctx, "s", 0, 1); err == nil {
		t.Fatal("EventsSince on a closed pool succeeded")
	}
	if _, err := broken.MaxSeq(ctx); err == nil {
		t.Fatal("MaxSeq on a closed pool succeeded")
	}
}
