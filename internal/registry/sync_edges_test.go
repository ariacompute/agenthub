package registry

// Synchronisation is the half of the catalogue that nobody hands to the server:
// it reads an upstream, merges records through the same Upsert path as a human
// save, and records what happened. These cases drive the offline and the failure
// arms of that pipeline; the catalogue shapes themselves are covered in
// sync_http_test.go.

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"agenthub/internal/httputil"
)

// cannedClient is an upstream catalogue in a struct. The fixture client cannot
// express an error, a nil record or a list above the cap, and an httptest server
// would only add a socket to the same assertions.
type cannedClient struct {
	records []*Entry
	err     error
}

func (c cannedClient) Fetch(context.Context, RegistrySource) ([]*Entry, error) {
	return c.records, c.err
}

// withUpstreamClient swaps the live client factory for the duration of a test.
func withUpstreamClient(t *testing.T, c Client) {
	t.Helper()
	old := fetchClient
	fetchClient = func() Client { return c }
	t.Cleanup(func() { fetchClient = old })
}

func syncSource(t *testing.T, svc *SourceService, name string) *RegistrySource {
	t.Helper()
	src, err := svc.UpsertSource(&RegistrySource{
		Namespace: DefaultNamespace, Kind: SourceKindMCP, Name: name,
		URL: "https://registry.test/servers", Enabled: true,
	})
	if err != nil {
		t.Fatalf("upsert source: %v", err)
	}
	return src
}

// ---------------------------------------------------------------------------
// sources
// ---------------------------------------------------------------------------

func TestUpsertSourceRejectsNilAndABadNamespace(t *testing.T) {
	svc := NewSourceService(New(), nil)
	if _, err := svc.UpsertSource(nil); httputil.AsError(err).Code != CodeInvalidSource {
		t.Fatalf("code = %q, want %q", httputil.AsError(err).Code, CodeInvalidSource)
	}
	// The namespace is validated by ValidateSource itself, which is the only
	// place that has to know the rule.
	_, err := svc.UpsertSource(&RegistrySource{
		Kind: SourceKindMCP, Name: "x", URL: "https://registry.test/x", Namespace: "BAD!",
	})
	if httputil.AsError(err).Code != CodeInvalidNamespace {
		t.Fatalf("code = %q, want %q", httputil.AsError(err).Code, CodeInvalidNamespace)
	}
}

func TestUpsertSourceKeepsCreatedAt(t *testing.T) {
	svc := NewSourceService(New(), nil)
	first := syncSource(t, svc, "upstream")
	second, err := svc.UpsertSource(&RegistrySource{
		ID: first.ID, Namespace: DefaultNamespace, Kind: SourceKindMCP, Name: "renamed",
		URL: first.URL, Enabled: true,
	})
	if err != nil {
		t.Fatalf("re-upsert: %v", err)
	}
	if !second.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("createdAt = %v, want %v", second.CreatedAt, first.CreatedAt)
	}
	if second.Name != "renamed" {
		t.Fatalf("name = %q, want the new label", second.Name)
	}
}

func TestListSourcesInMemorySortsAndFilters(t *testing.T) {
	svc := NewSourceService(New(), nil)
	beta := syncSource(t, svc, "beta")
	if _, err := svc.UpsertSource(&RegistrySource{
		Namespace: "team-a", Kind: SourceKindSkill, Name: "alpha",
		URL: "https://registry.test/skills", Enabled: true,
	}); err != nil {
		t.Fatalf("second source: %v", err)
	}

	all := svc.ListSources("")
	if len(all) != 2 || all[0].ID > all[1].ID {
		t.Fatalf("sources = %+v, want both sorted by id", all)
	}
	only := svc.ListSources("team-a")
	if len(only) != 1 || only[0].Namespace != "team-a" {
		t.Fatalf("namespace filter = %+v, want the team-a source", only)
	}
	if _, ok := svc.GetSource(beta.ID); !ok {
		t.Fatal("the in-memory source must be readable")
	}
}

func TestDeleteSourceInMemory(t *testing.T) {
	svc := NewSourceService(New(), nil)
	if err := svc.DeleteSource("missing"); httputil.AsError(err).Code != CodeNotFound {
		t.Fatalf("code = %q, want not_found", httputil.AsError(err).Code)
	}
	src := syncSource(t, svc, "upstream")
	if err := svc.DeleteSource(src.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, ok := svc.GetSource(src.ID); ok {
		t.Fatal("a deleted source must be gone")
	}
}

// ---------------------------------------------------------------------------
// sync
// ---------------------------------------------------------------------------

func TestSyncRefusesASecondRunOfTheSameSource(t *testing.T) {
	svc := NewSourceService(New(), nil)
	src := syncSource(t, svc, "upstream")
	if !svc.begin(src.ID) {
		t.Fatal("the first claim must succeed")
	}
	defer svc.end(src.ID)
	if _, err := svc.Sync(context.Background(), src.ID); httputil.AsError(err).Code != CodeSyncInFlight {
		t.Fatalf("code = %q, want %q", httputil.AsError(err).Code, CodeSyncInFlight)
	}
	// begin is the single-flight gate itself; a held claim must refuse a second.
	if svc.begin(src.ID) {
		t.Fatal("a held claim must refuse another")
	}
}

func TestSyncAllRecordsAnInFlightFailure(t *testing.T) {
	svc := NewSourceService(New(), nil)
	src := syncSource(t, svc, "upstream")
	if !svc.begin(src.ID) {
		t.Fatal("claim")
	}
	defer svc.end(src.ID)
	got := svc.SyncAll(context.Background(), "")
	res, ok := got[src.ID]
	if !ok || res.Status != SyncStatusFailed || res.Error != string(CodeSyncInFlight) {
		t.Fatalf("result = %+v, want a failed in-flight run", res)
	}
}

func TestSyncReportsAnUpstreamFailure(t *testing.T) {
	withUpstreamClient(t, cannedClient{err: errors.New("socket closed")})
	svc := NewSourceService(New(), nil)
	src := syncSource(t, svc, "upstream")
	res, err := svc.Sync(context.Background(), src.ID)
	if err == nil {
		t.Fatal("a failed fetch must be returned")
	}
	if res.Status != SyncStatusFailed || res.Error != string(httputil.CodeInternal) {
		t.Fatalf("result = %+v, want the machine code only", res)
	}
	// The outcome lands on the source so the console can show it.
	stored, _ := svc.GetSource(src.ID)
	if stored.LastSyncStatus != SyncStatusFailed {
		t.Fatalf("last status = %q, want failed", stored.LastSyncStatus)
	}
}

func TestSyncSkipsRecordsItCannotUse(t *testing.T) {
	withUpstreamClient(t, cannedClient{records: []*Entry{
		nil,
		{Name: "   "},
		{Name: "usable", Version: "1.0.0"},
	}})
	svc := NewSourceService(New(), nil)
	src := syncSource(t, svc, "upstream")
	res, err := svc.Sync(context.Background(), src.ID)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if res.Total != 3 || res.Skipped != 2 || res.Imported != 1 {
		t.Fatalf("result = %+v, want 3 total, 2 skipped, 1 imported", res)
	}
}

func TestSyncTruncatesAnUpstreamAboveTheCap(t *testing.T) {
	records := make([]*Entry, 0, MaxSyncRecords+1)
	for i := 0; i <= MaxSyncRecords; i++ {
		// Unique names, or the dedup key would skip most of them and the totals
		// would stop saying anything about the cap.
		records = append(records, &Entry{Name: fmt.Sprintf("record-%04d", i), Version: "1.0.0"})
	}
	withUpstreamClient(t, cannedClient{records: records})
	svc := NewSourceService(New(), nil)
	src := syncSource(t, svc, "upstream")
	res, err := svc.Sync(context.Background(), src.ID)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if res.Total != MaxSyncRecords {
		t.Fatalf("total = %d, want the cap %d", res.Total, MaxSyncRecords)
	}
	if res.Imported != MaxSyncRecords {
		t.Fatalf("imported = %d, want every record under the cap stored", res.Imported)
	}
}

// nilAnsweringSourceStore answers "no error, no row": what a hand written store
// can do, and what GetSource must not turn into a found-but-nil result.
type nilAnsweringSourceStore struct{ *memSourceStore }

func (nilAnsweringSourceStore) GetSource(context.Context, string) (*RegistrySource, error) {
	return nil, nil
}

func TestGetSourceTreatsANilRowAsNotFound(t *testing.T) {
	svc := NewSourceService(New(), nilAnsweringSourceStore{newMemSourceStore()})
	if got, ok := svc.GetSource("src-anything"); ok || got != nil {
		t.Fatalf("GetSource = (%v, %v), want (nil, false)", got, ok)
	}
	// Sync is the caller that dereferences the row: it must see a coded
	// not-found rather than a panic on src.Enabled.
	if _, err := svc.Sync(context.Background(), "src-anything"); code(t, err) != CodeNotFound {
		t.Fatalf("Sync err = %v, want %s", err, CodeNotFound)
	}
}

// legacySourceStore answers with a row written before namespaces existed.
type legacySourceStore struct{ *memSourceStore }

func (legacySourceStore) GetSource(context.Context, string) (*RegistrySource, error) {
	return &RegistrySource{ID: "src-legacy", Kind: SourceKindMCP, Name: "legacy", Enabled: true}, nil
}

func TestSyncFilesALegacySourceUnderTheDefaultNamespace(t *testing.T) {
	withUpstreamClient(t, cannedClient{records: []*Entry{{Name: "legacy-mcp", Version: "1.0.0"}}})
	reg := New()
	svc := NewSourceService(reg, legacySourceStore{newMemSourceStore()})
	res, err := svc.Sync(context.Background(), "src-legacy")
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if res.Imported != 1 {
		t.Fatalf("result = %+v, want one import", res)
	}
	saved, ok := reg.FindByKey(DefaultNamespace, "legacy-mcp", "1.0.0")
	if !ok || saved == nil {
		t.Fatal("a legacy source must file its records under the default namespace")
	}
}

// markFailingStore refuses the outcome write and counts the attempt.
type markFailingStore struct {
	*memSourceStore
	err   error
	calls int
}

func (s *markFailingStore) MarkSync(context.Context, string, SyncResult) error {
	s.calls++
	return s.err
}

func TestMarkWithoutASourceIsANoOp(t *testing.T) {
	svc := NewSourceService(New(), nil)
	svc.mark(context.Background(), nil, SyncResult{Status: SyncStatusOK})
}

func TestMarkReportsAFailedOutcomeWrite(t *testing.T) {
	store := &markFailingStore{memSourceStore: newMemSourceStore(), err: errors.New("boom")}
	svc := NewSourceService(New(), store)
	src := &RegistrySource{ID: "src-1", Kind: SourceKindMCP, Name: "upstream", Namespace: DefaultNamespace}
	svc.mark(context.Background(), src, SyncResult{Status: SyncStatusOK, Imported: 2})
	if store.calls != 1 {
		t.Fatalf("mark calls = %d, want the write attempted once", store.calls)
	}
	// The in-memory copy still carries the outcome: an operator watching the
	// source list should see the run even if the row could not be updated.
	if src.LastSyncCount != 2 || src.LastSyncStatus != SyncStatusOK {
		t.Fatalf("source = %+v, want the outcome applied locally", src)
	}
}

// ---------------------------------------------------------------------------
// the two clients
// ---------------------------------------------------------------------------

func TestFixtureClientHasNoCatalogueForAnUnknownKind(t *testing.T) {
	if records, err := (FixtureClient{}).Fetch(context.Background(), RegistrySource{Kind: "other"}); err != nil || records != nil {
		t.Fatalf("fetch = %v / %v, want an empty answer", records, err)
	}
}

func TestFixtureClientHonoursACancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (FixtureClient{}).Fetch(ctx, RegistrySource{Kind: SourceKindMCP}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the cancellation", err)
	}
}
