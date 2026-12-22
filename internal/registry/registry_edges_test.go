package registry

// The control plane reads and writes through this package, so every store call
// it makes has an answer for "the database refused". These cases pin those
// answers, plus the small pure rules (display names, id generation, the free
// text match) that the happy-path suites reach only by accident.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"agenthub/internal/httputil"
)

// occupiedStore answers every id as already taken, which is the only way to
// exhaust freshID's retry loop.
type occupiedStore struct{ *memResourceStore }

func (occupiedStore) Get(context.Context, string) (*Entry, error) {
	return &Entry{ID: "occupied"}, nil
}

func TestEffectiveDisplayName(t *testing.T) {
	var missing *Entry
	if got := missing.EffectiveDisplayName(); got != "" {
		t.Fatalf("nil entry display name = %q, want empty", got)
	}
	if got := (&Entry{Name: "name"}).EffectiveDisplayName(); got != "name" {
		t.Fatalf("fallback display name = %q, want the name", got)
	}
	if got := (&Entry{Name: "name", DisplayName: "  Shown  "}).EffectiveDisplayName(); got != "Shown" {
		t.Fatalf("display name = %q, want the trimmed label", got)
	}
}

func TestEffectiveModelProviderModeOnANilRegistry(t *testing.T) {
	var reg *Registry
	if got := reg.effectiveModelProviderMode(); got != DefaultModelProviderMode {
		t.Fatalf("mode = %q, want the default", got)
	}
}

func TestUpsertRejectsAnInvalidNamespace(t *testing.T) {
	reg := New()
	_, err := reg.Upsert(&Entry{Kind: KindModel, Name: "x", Namespace: "Bad Name"})
	if got := httputil.AsError(err).Code; got != CodeInvalidNamespace {
		t.Fatalf("code = %q, want %q", got, CodeInvalidNamespace)
	}
}

func TestUpsertRefusesAnUnknownStatus(t *testing.T) {
	reg := New()
	_, err := reg.Upsert(&Entry{Kind: KindModel, Name: "x", Status: Status("bogus")})
	if got := httputil.AsError(err).Code; got != CodeInvalidStatusTransition {
		t.Fatalf("code = %q, want invalid_status_transition", got)
	}
}

// Curation is a state machine: saving a record may move it along an edge of the
// table, and may not skip one.
func TestUpsertFollowsTheCurationStateMachine(t *testing.T) {
	reg := New()
	first, err := reg.Upsert(&Entry{Kind: KindModel, Name: "curated", Status: StatusDraft})
	if err != nil {
		t.Fatalf("draft: %v", err)
	}
	next, err := reg.Upsert(&Entry{ID: first.ID, Kind: KindModel, Name: "curated", Status: StatusPending})
	if err != nil {
		t.Fatalf("draft -> pending: %v", err)
	}
	if next.Status != StatusPending {
		t.Fatalf("status = %q, want pending", next.Status)
	}
	// approved -> draft has no edge: withdrawing publication is a curator's act
	// through the approval endpoint, not a side effect of a save.
	if _, err := reg.Upsert(&Entry{ID: first.ID, Kind: KindModel, Name: "curated", Status: StatusApproved}); err != nil {
		t.Fatalf("pending -> approved: %v", err)
	}
	_, err = reg.Upsert(&Entry{ID: first.ID, Kind: KindModel, Name: "curated", Status: StatusDraft})
	if got := httputil.AsError(err).Code; got != CodeInvalidStatusTransition {
		t.Fatalf("approved -> draft code = %q, want invalid_status_transition", got)
	}
}

// A save that names a status for an id nobody knows starts the record in that
// state: there is no previous state to transition from.
func TestUpsertAcceptsAStatusForAnUnknownID(t *testing.T) {
	reg := New()
	got, err := reg.Upsert(&Entry{ID: "caller-chosen", Kind: KindModel, Name: "x", Status: StatusDraft})
	if err != nil || got.Status != StatusDraft {
		t.Fatalf("upsert = %+v / %v, want the requested draft", got, err)
	}
}

// In store mode the previous state has to be read from the database, not from
// the local map.
func TestUpsertReadsTheCurrentStatusFromTheStore(t *testing.T) {
	store := newMemResourceStore()
	reg := NewWithStore(store)
	ctx := context.Background()
	if _, err := store.Upsert(ctx, &Entry{ID: "e-1", Kind: KindModel, Name: "stored", Status: StatusApproved}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	got, err := reg.Upsert(&Entry{ID: "e-1", Kind: KindModel, Name: "stored", Status: StatusDeprecated})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if got.Status != StatusDeprecated {
		t.Fatalf("status = %q, want the legal approved -> deprecated edge", got.Status)
	}
	// A transition the table does not have is refused even though the store has
	// the row.
	if _, err := reg.Upsert(&Entry{ID: "e-1", Kind: KindModel, Name: "stored", Status: StatusDraft}); err == nil {
		t.Fatal("deprecated -> draft must be refused")
	}
}

// A store that cannot answer "what state is this row in?" is treated as "no
// row": the save proceeds and the store's own uniqueness guard decides. Turning
// a transient read error into a status conflict would blame the caller's body.
func TestUpsertTreatsAnUnreadableCurrentStatusAsNew(t *testing.T) {
	store := newMemResourceStore()
	reg := NewWithStore(store)
	store.fail("get", errors.New("read down"))
	got, err := reg.Upsert(&Entry{ID: "e-1", Kind: KindModel, Name: "x", Status: StatusApproved})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if got.Status != StatusApproved {
		t.Fatalf("status = %q, want the requested state", got.Status)
	}
}

func TestCheckUniqueReportsAListFailure(t *testing.T) {
	store := newMemResourceStore()
	reg := NewWithStore(store)
	store.fail("list", errors.New("boom"))
	_, err := reg.Upsert(&Entry{Kind: KindModel, Name: "x"})
	if got := httputil.AsError(err).Code; got != httputil.CodeInternal {
		t.Fatalf("code = %q, want internal", got)
	}
}

func TestCheckUniqueSkipsTheRecordBeingSaved(t *testing.T) {
	store := newMemResourceStore()
	reg := NewWithStore(store)
	first, err := reg.Upsert(&Entry{Kind: KindModel, Name: "same", Version: "1"})
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	// The list now contains the record itself; a second save of the same id must
	// not collide with it.
	if _, err := reg.Upsert(&Entry{ID: first.ID, Kind: KindModel, Name: "same", Version: "1"}); err != nil {
		t.Fatalf("resave: %v", err)
	}
}

func TestFindByKeyReportsAListFailure(t *testing.T) {
	store := newMemResourceStore()
	reg := NewWithStore(store)
	store.fail("list", errors.New("boom"))
	if e, ok := reg.FindByKey(DefaultNamespace, "x", ""); ok || e != nil {
		t.Fatalf("find = %+v / %v, want a miss when the list fails", e, ok)
	}
}

func TestSetStatusReportsAWriteFailure(t *testing.T) {
	store := newMemResourceStore()
	reg := NewWithStore(store)
	seeded, err := reg.Upsert(&Entry{Kind: KindModel, Name: "x", Status: StatusDraft})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	store.fail("upsert", errors.New("boom"))
	if _, err := reg.SetStatus(seeded.ID, StatusPending); err == nil {
		t.Fatal("a failed write must not report success")
	}
}

func TestFreshIDFallsBackWhenEveryCandidateIsTaken(t *testing.T) {
	reg := NewWithStore(occupiedStore{newMemResourceStore()})
	if id := reg.freshID("mcp"); !strings.HasPrefix(id, "mcp-") {
		t.Fatalf("id = %q, want a prefixed id", id)
	}
}

func TestRegisterReportsAStoreReadFailure(t *testing.T) {
	store := newMemResourceStore()
	reg := NewWithStore(store)
	store.fail("get", errors.New("boom"))
	_, err := reg.Register(&Entry{ID: "chosen", Kind: KindModel, Name: "x"})
	if got := httputil.AsError(err).Code; got != httputil.CodeInternal {
		t.Fatalf("code = %q, want internal", got)
	}
}

func TestGetOverAStore(t *testing.T) {
	store := newMemResourceStore()
	reg := NewWithStore(store)
	saved, err := reg.Upsert(&Entry{Kind: KindModel, Name: "x"})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	got, ok := reg.Get(saved.ID)
	if !ok || got == nil || got.ID != saved.ID {
		t.Fatalf("get = %+v / %v, want the stored entry", got, ok)
	}
	store.fail("get", errors.New("boom"))
	if _, ok := reg.Get(saved.ID); ok {
		t.Fatal("a failed read must not report an entry")
	}
}

func TestGetInMemoryCopiesTheEntry(t *testing.T) {
	reg := New()
	saved, err := reg.Upsert(&Entry{Kind: KindModel, Name: "x"})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	got, ok := reg.Get(saved.ID)
	if !ok || got == nil {
		t.Fatalf("get = %+v / %v", got, ok)
	}
	got.Name = "mutated"
	if again, _ := reg.Get(saved.ID); again.Name == "mutated" {
		t.Fatal("Get must hand out a copy, not the stored record")
	}
}

func TestGetManyBranches(t *testing.T) {
	if got := New().GetMany(nil); len(got) != 0 {
		t.Fatalf("empty request = %+v, want an empty map", got)
	}

	store := newMemResourceStore()
	reg := NewWithStore(store)
	saved, err := reg.Upsert(&Entry{Kind: KindModel, Name: "x"})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	got := reg.GetMany([]string{saved.ID, "missing"})
	if len(got) != 1 || got[saved.ID] == nil {
		t.Fatalf("batch = %+v, want only the known id", got)
	}
	store.fail("get_many", errors.New("boom"))
	if got := reg.GetMany([]string{saved.ID}); len(got) != 0 {
		t.Fatalf("failed batch = %+v, want an empty map", got)
	}
}

func TestListFilteredRejectsAnUnknownStatus(t *testing.T) {
	if got := New().ListFiltered(Filter{Status: "bogus"}); got != nil {
		t.Fatalf("list = %+v, want nil for an unknown status", got)
	}
}

func TestStoreErrKeepsAnAPIFacingError(t *testing.T) {
	store := newMemResourceStore()
	reg := NewWithStore(store)
	store.fail("upsert", &httputil.Error{Code: CodeDuplicate})
	_, err := reg.Upsert(&Entry{Kind: KindModel, Name: "x"})
	if got := httputil.AsError(err).Code; got != CodeDuplicate {
		t.Fatalf("code = %q, want the store's own code passed through", got)
	}
}

func TestListMatchesTags(t *testing.T) {
	reg := New()
	if _, err := reg.Upsert(&Entry{Kind: KindModel, Name: "plain", Tags: []string{"ops", "nightly"}}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if got := reg.List("", "nightly"); len(got) != 1 {
		t.Fatalf("tag search = %+v, want the tagged record", got)
	}
}

func TestListMatchesDisplayName(t *testing.T) {
	reg := New()
	if _, err := reg.Upsert(&Entry{
		Kind: KindAgent, Name: "aria-agent-cloud", DisplayName: "Canonical Agent Cloud",
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if _, err := reg.Upsert(&Entry{Kind: KindModel, Name: "plain"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	for _, q := range []string{"Canonical Agent Cloud", "canonical", "AGENT CLOUD"} {
		got := reg.ListFiltered(Filter{Query: q})
		if len(got) != 1 || got[0].Name != "aria-agent-cloud" {
			t.Fatalf("display-name search %q = %+v, want only aria-agent-cloud", q, got)
		}
	}
	if got := reg.List("", "aria-agent-cloud"); len(got) != 1 {
		t.Fatalf("raw-name search = %+v, want the same record", got)
	}
}

// withFixedFirstDraw makes the first 8-byte draw all zeros and every later one
// distinct, so a colliding id is forced once and then resolves.
func withFixedFirstDraw(t *testing.T) {
	t.Helper()
	old := randRead
	draws := 0
	randRead = func(p []byte) (int, error) {
		draws++
		for i := range p {
			if draws == 1 {
				p[i] = 0
			} else {
				p[i] = byte(draws)
			}
		}
		return len(p), nil
	}
	t.Cleanup(func() { randRead = old })
}

func TestUpsertRegeneratesACollidingID(t *testing.T) {
	withFixedFirstDraw(t)
	reg := New()
	taken := "model-" + strings.Repeat("00", 8)
	reg.entries[taken] = &Entry{ID: taken, Kind: KindModel, Name: "already-there"}

	got, err := reg.Upsert(&Entry{Kind: KindModel, Name: "fresh"})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if got.ID == taken || got.ID == "" {
		t.Fatalf("id = %q, want a second draw that is not the taken id", got.ID)
	}
}

func TestNewIDWithoutEntropyAndWithoutPrefix(t *testing.T) {
	if got := NewID(""); len(got) != 16 || strings.Contains(got, "-") {
		t.Fatalf("bare id = %q, want 16 hex characters", got)
	}

	old := randRead
	randRead = func([]byte) (int, error) { return 0, errors.New("rng unavailable") }
	t.Cleanup(func() { randRead = old })
	if got := NewID("tkt"); !strings.HasPrefix(got, "tkt-") || len(got) <= len("tkt-") {
		t.Fatalf("fallback id = %q, want a prefixed timestamp", got)
	}
}
