package registry

// Namespaces are the catalogue's split by team or stage: a record lands in one,
// and the namespace decides whether it is published on arrival. A zero-value
// Registry is a legal value of an exported type, so the map guards and the
// guaranteed default are part of the contract rather than incidentals.

import (
	"context"
	"errors"
	"testing"

	"agenthub/internal/httputil"
)

// deleteFailingNamespaces refuses the delete while keeping every other method of
// the memory store, which is the one arm the plain fake cannot reach.
type deleteFailingNamespaces struct {
	*memNamespaceStore
	err error
}

func (s deleteFailingNamespaces) DeleteNamespace(context.Context, string) error { return s.err }

func TestZeroValueRegistryAcceptsNamespaces(t *testing.T) {
	reg := &Registry{}
	first, err := reg.UpsertNamespace(&Namespace{ID: "Team-A"})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if first.ID != "team-a" || first.Name != "team-a" {
		t.Fatalf("namespace = %+v, want a lowercased id and a name defaulted to it", first)
	}
	// A later save keeps the creation time: the console shows when the catalogue
	// was opened, not when its description last changed.
	created := first.CreatedAt
	updated, err := reg.UpsertNamespace(&Namespace{ID: "team-a", Name: "Team A"})
	if err != nil {
		t.Fatalf("re-upsert: %v", err)
	}
	if !updated.CreatedAt.Equal(created) {
		t.Fatalf("createdAt = %v, want the original %v", updated.CreatedAt, created)
	}
	if updated.Name != "Team A" {
		t.Fatalf("name = %q, want the new label", updated.Name)
	}
}

func TestZeroValueRegistryListsTheDefaultNamespace(t *testing.T) {
	reg := &Registry{}
	got := reg.ListNamespaces()
	if len(got) != 1 || got[0].ID != DefaultNamespace {
		t.Fatalf("namespaces = %+v, want the guaranteed default", got)
	}
}

func TestDeleteNamespaceReportsAStoreFailure(t *testing.T) {
	ns := deleteFailingNamespaces{memNamespaceStore: newMemNamespaceStore(), err: errors.New("boom")}
	reg := NewWithStores(nil, ns)
	if _, err := reg.UpsertNamespace(&Namespace{ID: "team-a"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	err := reg.DeleteNamespace("team-a")
	if got := httputil.AsError(err).Code; got != httputil.CodeInternal {
		t.Fatalf("code = %q, want internal", got)
	}
	if _, ok := reg.GetNamespace("team-a"); !ok {
		t.Fatal("a refused delete must leave the namespace in place")
	}
}

// An unparseable namespace is treated as the permissive default rather than as
// an error: it can only ever come from a client that never created one.
func TestAutoApproveIsPermissiveForAnInvalidID(t *testing.T) {
	if !New().AutoApprove("NOT A SLUG") {
		t.Fatal("an invalid namespace id must behave like the default namespace")
	}
}

func TestEnsureNamespaceIgnoresAnInvalidID(t *testing.T) {
	reg := New()
	before := len(reg.ListNamespaces())
	reg.EnsureNamespace("NOT A SLUG")
	if after := len(reg.ListNamespaces()); after != before {
		t.Fatalf("namespaces = %d, want %d: an invalid id creates nothing", after, before)
	}
}

func TestLoadNamespacesWithoutAStoreSeedsTheDefault(t *testing.T) {
	reg := New()
	if err := reg.LoadNamespaces(context.Background()); err != nil {
		t.Fatalf("load: %v", err)
	}
	if _, ok := reg.GetNamespace(DefaultNamespace); !ok {
		t.Fatal("the default namespace must exist after a load")
	}
}

func TestLoadNamespacesPrimesAZeroValueRegistry(t *testing.T) {
	reg := &Registry{}
	ns := newMemNamespaceStore()
	if _, err := ns.UpsertNamespace(context.Background(), &Namespace{ID: "team-a", Name: "Team A"}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	reg.WithNamespaceStore(ns)
	if err := reg.LoadNamespaces(context.Background()); err != nil {
		t.Fatalf("load: %v", err)
	}
	if _, ok := reg.GetNamespace("team-a"); !ok {
		t.Fatal("the stored namespace must be primed into the in-memory view")
	}
	if _, ok := reg.GetNamespace(DefaultNamespace); !ok {
		t.Fatal("the default namespace is ensured after the load")
	}
}
