package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"agenthub/internal/registry"
)

// The registry catalogue is two stores: namespaces (the curation policy) and
// sources (the upstream registries a sync pulls from). These cases pin the
// validation guards, the sync outcome bookkeeping and the defaults a row gets
// when the caller left a field empty.

func TestRegistryStoresRejectEmptyRecords(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()

	ns := NewNamespaceStore(db)
	if _, err := ns.UpsertNamespace(ctx, nil); err == nil {
		t.Fatal("UpsertNamespace(nil) succeeded")
	}
	if _, err := ns.UpsertNamespace(ctx, &registry.Namespace{Name: "no id"}); err == nil {
		t.Fatal("UpsertNamespace(no id) succeeded")
	}

	src := NewSourceStore(db)
	if _, err := src.UpsertSource(ctx, nil); err == nil {
		t.Fatal("UpsertSource(nil) succeeded")
	}
	if _, err := src.UpsertSource(ctx, &registry.RegistrySource{Name: "no id"}); err == nil {
		t.Fatal("UpsertSource(no id) succeeded")
	}
}

func TestSourceStoreDefaultsEmptyFields(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewSourceStore(db)
	src := &registry.RegistrySource{
		ID:      uniqueID("src"),
		Kind:    string(registry.KindMCP),
		Name:    uniqueName("source"),
		URL:     "https://registry.example/index.json",
		Enabled: true,
	}
	if err := db.Exec(`DELETE FROM registry_sources WHERE id = ?`, src.ID).Error; err != nil {
		t.Fatalf("prepare: %v", err)
	}
	created, err := store.UpsertSource(ctx, src)
	if err != nil {
		t.Fatalf("UpsertSource: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM registry_sources WHERE id = ?`, src.ID).Error })
	// An unset namespace is the default catalogue; an unset scheme is "none".
	if created.Namespace != registry.DefaultNamespace {
		t.Fatalf("namespace = %q, want %q", created.Namespace, registry.DefaultNamespace)
	}
	if created.AuthScheme != registry.AuthSchemeNone {
		t.Fatalf("auth scheme = %q, want %q", created.AuthScheme, registry.AuthSchemeNone)
	}
	if created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Fatalf("timestamps = %+v", created)
	}

	// Reading a row written before the defaults existed fills them the same way.
	if err := db.Exec(
		`INSERT INTO registry_sources (id, namespace, kind, name, url, auth_scheme) VALUES (?, '', 'mcp', 'legacy', 'https://x', '')`,
		uniqueID("src-raw")).Error; err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	var legacyID string
	if err := db.Raw(`SELECT id FROM registry_sources WHERE name = 'legacy' ORDER BY id DESC LIMIT 1`).Scan(&legacyID).Error; err != nil {
		t.Fatalf("read legacy id: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM registry_sources WHERE id = ?`, legacyID).Error })
	got, err := store.GetSource(ctx, legacyID)
	if err != nil {
		t.Fatalf("GetSource: %v", err)
	}
	if got.Namespace != registry.DefaultNamespace {
		t.Fatalf("legacy namespace = %q", got.Namespace)
	}
}

func TestSourceStoreMarkSync(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewSourceStore(db)
	src := &registry.RegistrySource{
		ID:         uniqueID("src"),
		Namespace:  registry.DefaultNamespace,
		Kind:       string(registry.KindMCP),
		Name:       uniqueName("sync"),
		URL:        "https://registry.example/index.json",
		AuthScheme: registry.AuthSchemeNone,
	}
	if _, err := store.UpsertSource(ctx, src); err != nil {
		t.Fatalf("UpsertSource: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM registry_sources WHERE id = ?`, src.ID).Error })

	// A run with no explicit timestamp still records when it happened.
	if err := store.MarkSync(ctx, src.ID, registry.SyncResult{Status: "ok", Imported: 3, Updated: 2}); err != nil {
		t.Fatalf("MarkSync: %v", err)
	}
	got, err := store.GetSource(ctx, src.ID)
	if err != nil {
		t.Fatalf("GetSource: %v", err)
	}
	if got.LastSyncStatus != "ok" || got.LastSyncCount != 5 {
		t.Fatalf("sync outcome = %+v", got)
	}
	if got.LastSyncAt.IsZero() {
		t.Fatal("MarkSync left last_sync_at zero")
	}

	// An explicit timestamp is honoured, to the second.
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	if err := store.MarkSync(ctx, src.ID, registry.SyncResult{Status: "failed", Error: "boom", At: at}); err != nil {
		t.Fatalf("MarkSync(explicit): %v", err)
	}
	got, err = store.GetSource(ctx, src.ID)
	if err != nil {
		t.Fatalf("GetSource: %v", err)
	}
	if got.LastSyncStatus != "failed" || got.LastSyncError != "boom" || !got.LastSyncAt.Equal(at) {
		t.Fatalf("sync outcome = %+v", got)
	}

	if err := store.MarkSync(ctx, uniqueID("src-missing"), registry.SyncResult{Status: "ok"}); !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("MarkSync(missing) = %v, want ErrNotFound", err)
	}
}

func TestRegistryStoreListFiltersAndMisses(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	src := NewSourceStore(db)
	ns := uniqueName("ns-src")
	first := &registry.RegistrySource{
		ID: uniqueID("src"), Namespace: ns, Kind: string(registry.KindMCP), Name: uniqueName("s1"),
		URL: "https://x/1", AuthScheme: registry.AuthSchemeNone,
	}
	second := &registry.RegistrySource{
		ID: uniqueID("src"), Namespace: ns, Kind: string(registry.KindAgent), Name: uniqueName("s2"),
		URL: "https://x/2", AuthScheme: registry.AuthSchemeNone,
	}
	for _, s := range []*registry.RegistrySource{first, second} {
		if _, err := src.UpsertSource(ctx, s); err != nil {
			t.Fatalf("UpsertSource: %v", err)
		}
	}
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM registry_sources WHERE namespace = ?`, ns).Error })

	list, err := src.ListSources(ctx, ns)
	if err != nil {
		t.Fatalf("ListSources: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("ListSources = %d rows, want 2", len(list))
	}
	if all, err := src.ListSources(ctx, ""); err != nil || len(all) < 2 {
		t.Fatalf("ListSources(all) = %d, %v", len(all), err)
	}
	if _, err := src.GetSource(ctx, uniqueID("src-missing")); !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("GetSource(missing) = %v, want ErrNotFound", err)
	}
	if err := src.DeleteSource(ctx, uniqueID("src-missing")); !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("DeleteSource(missing) = %v, want ErrNotFound", err)
	}
	if err := src.DeleteSource(ctx, first.ID); err != nil {
		t.Fatalf("DeleteSource: %v", err)
	}
	if err := src.DeleteSource(ctx, second.ID); err != nil {
		t.Fatalf("DeleteSource: %v", err)
	}

	if _, err := ns_storeGet(ctx, NewNamespaceStore(db), uniqueID("ns-missing")); !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("GetNamespace(missing) = %v, want ErrNotFound", err)
	}
}

// ns_storeGet keeps the namespace lookup on one line in the case above.
func ns_storeGet(ctx context.Context, s registry.NamespaceStore, id string) (*registry.Namespace, error) {
	return s.GetNamespace(ctx, id)
}

func TestRegistryStoresReportDeadPool(t *testing.T) {
	ctx := context.Background()
	ns := NewNamespaceStore(closedDB(t))
	if _, err := ns.UpsertNamespace(ctx, &registry.Namespace{ID: "n"}); err == nil {
		t.Fatal("UpsertNamespace on a closed pool succeeded")
	}
	if _, err := ns.GetNamespace(ctx, "n"); err == nil {
		t.Fatal("GetNamespace on a closed pool succeeded")
	}
	if _, err := ns.ListNamespaces(ctx); err == nil {
		t.Fatal("ListNamespaces on a closed pool succeeded")
	}
	if err := ns.DeleteNamespace(ctx, "n"); err == nil {
		t.Fatal("DeleteNamespace on a closed pool succeeded")
	}

	src := NewSourceStore(closedDB(t))
	if _, err := src.UpsertSource(ctx, &registry.RegistrySource{ID: "s"}); err == nil {
		t.Fatal("UpsertSource on a closed pool succeeded")
	}
	if _, err := src.GetSource(ctx, "s"); err == nil {
		t.Fatal("GetSource on a closed pool succeeded")
	}
	if _, err := src.ListSources(ctx, ""); err == nil {
		t.Fatal("ListSources on a closed pool succeeded")
	}
	if err := src.DeleteSource(ctx, "s"); err == nil {
		t.Fatal("DeleteSource on a closed pool succeeded")
	}
	if err := src.MarkSync(ctx, "s", registry.SyncResult{}); err == nil {
		t.Fatal("MarkSync on a closed pool succeeded")
	}
}
