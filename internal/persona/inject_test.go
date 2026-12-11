package persona

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"agenthub/internal/identity"
	"agenthub/internal/knowledge"
	"agenthub/internal/registry"
)

// corpusStore is the smallest knowledge.Store the injector uses. It records the
// (agent, owner) pairs so a test can assert the corpus is read for the run's
// owner and only once per ref.
type corpusStore struct {
	chunks map[string][]*knowledge.Knowledge
	err    error
	calls  []string
}

func corpusKey(agentID, ownerID string) string { return agentID + "|" + ownerID }

func (s *corpusStore) List(context.Context, knowledge.Query) ([]*knowledge.Knowledge, error) {
	return nil, errors.New("not used")
}

func (s *corpusStore) Add(context.Context, *knowledge.Knowledge) (*knowledge.Knowledge, error) {
	return nil, errors.New("not used")
}

func (s *corpusStore) Delete(context.Context, string, string) (bool, error) {
	return false, errors.New("not used")
}

func (s *corpusStore) Corpus(_ context.Context, agentID, ownerID string) ([]*knowledge.Knowledge, error) {
	s.calls = append(s.calls, corpusKey(agentID, ownerID))
	if s.err != nil {
		return nil, s.err
	}
	return s.chunks[corpusKey(agentID, ownerID)], nil
}

func agentWithCorpus(t *testing.T, id, ref string) *registry.Entry {
	t.Helper()
	e := &registry.Entry{
		ID: id, Kind: registry.KindAgent, Name: id, Visibility: registry.VisibilityPublic,
	}
	if ref != "" {
		e.Persona = &registry.Persona{KnowledgeRef: ref}
	}
	return e
}

func newRegistry(t *testing.T, entries ...*registry.Entry) *registry.Registry {
	t.Helper()
	reg := registry.New()
	for _, e := range entries {
		if _, err := reg.Upsert(e); err != nil {
			t.Fatalf("seed %q: %v", e.ID, err)
		}
	}
	return reg
}

func TestEnrichLeavesThePromptAloneWithoutContext(t *testing.T) {
	reg := newRegistry(t,
		agentWithCorpus(t, "no-persona", ""),
		agentWithCorpus(t, "empty-ref", "   "),
		&registry.Entry{ID: "nil-persona", Kind: registry.KindAgent, Name: "nil-persona",
			Visibility: registry.VisibilityPublic},
	)
	store := &corpusStore{chunks: map[string][]*knowledge.Knowledge{
		corpusKey("empty-ref", ""): {{ChunkText: "unreachable"}},
	}}
	injector := New(reg, store)

	cases := []struct {
		name string
		ids  []string
	}{
		{"no ids", nil},
		{"unknown id", []string{"missing"}},
		{"persona nil", []string{"nil-persona"}},
		{"empty ref", []string{"empty-ref"}},
		{"no persona block", []string{"no-persona"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := injector.Enrich(context.Background(), tc.ids, "hello"); got != "hello" {
				t.Fatalf("Enrich = %q, want the prompt unchanged", got)
			}
		})
	}
	if len(store.calls) != 0 {
		t.Fatalf("Corpus called %v; an empty ref must not read anything", store.calls)
	}
}

func TestEnrichNeedsABackend(t *testing.T) {
	if got := New(nil, &corpusStore{}).Enrich(context.Background(), []string{"a"}, "p"); got != "p" {
		t.Fatalf("nil registry = %q", got)
	}
	reg := newRegistry(t, agentWithCorpus(t, "a", "kb"))
	if got := New(reg, nil).Enrich(context.Background(), []string{"a"}, "p"); got != "p" {
		t.Fatalf("nil store = %q", got)
	}
	var nilInjector *Injector
	if got := nilInjector.Enrich(context.Background(), []string{"a"}, "p"); got != "p" {
		t.Fatalf("nil injector = %q", got)
	}
}

func TestEnrichSkipsBlankChunksAndSurvivesAFailedRead(t *testing.T) {
	reg := newRegistry(t, agentWithCorpus(t, "a", "kb"))
	broken := &corpusStore{err: errors.New("store down")}
	if got := New(reg, broken).Enrich(context.Background(), []string{"a"}, "p"); got != "p" {
		t.Fatalf("a failed corpus read changed the prompt: %q", got)
	}

	store := &corpusStore{chunks: map[string][]*knowledge.Knowledge{
		corpusKey("kb", ""): {
			nil,
			{ChunkText: "   "},
			{ChunkText: "  the handbook says X  "},
		},
	}}
	got := New(reg, store).Enrich(context.Background(), []string{"a"}, "hello")
	want := "Reference context:\n- the handbook says X\n\nhello"
	if got != want {
		t.Fatalf("Enrich = %q, want %q", got, want)
	}
}

func TestEnrichReadsEachCorpusOnceForTheRunsOwner(t *testing.T) {
	reg := newRegistry(t,
		agentWithCorpus(t, "a", "kb"),
		agentWithCorpus(t, "b", "kb"),
		agentWithCorpus(t, "c", "other"),
	)
	store := &corpusStore{chunks: map[string][]*knowledge.Knowledge{
		corpusKey("kb", "dev"):    {{ChunkText: "shared"}},
		corpusKey("other", "dev"): {{ChunkText: "other"}},
	}}
	ctx := identity.With(context.Background(), identity.Identity{OwnerID: "dev"})
	got := New(reg, store).Enrich(ctx, []string{"a", "b", "c"}, "p")
	want := "Reference context:\n- shared\n- other\n\np"
	if got != want {
		t.Fatalf("Enrich = %q, want %q", got, want)
	}
	if len(store.calls) != 2 {
		t.Fatalf("Corpus calls = %v, want one per distinct ref", store.calls)
	}
	for _, call := range store.calls {
		if !strings.HasSuffix(call, "|dev") {
			t.Fatalf("Corpus call %q did not use the run owner", call)
		}
	}
}

func TestEnrichUsesTheInstanceCorpusWhenTheRunHasNoOwner(t *testing.T) {
	reg := newRegistry(t, agentWithCorpus(t, "a", "kb"))
	store := &corpusStore{chunks: map[string][]*knowledge.Knowledge{
		corpusKey("kb", ""): {{ChunkText: "instance only"}},
	}}
	got := New(reg, store).Enrich(context.Background(), []string{"a"}, "p")
	if !strings.Contains(got, "instance only") {
		t.Fatalf("Enrich = %q, want the instance corpus", got)
	}
	if len(store.calls) != 1 || store.calls[0] != corpusKey("kb", "") {
		t.Fatalf("Corpus calls = %v, want the empty owner exactly", store.calls)
	}
}

func TestEnrichClipsOneChunkAndSaysSo(t *testing.T) {
	reg := newRegistry(t, agentWithCorpus(t, "a", "kb"))
	store := &corpusStore{chunks: map[string][]*knowledge.Knowledge{
		corpusKey("kb", ""): {{ChunkText: strings.Repeat("x", maxInjectChunkBytes+500)}},
	}}
	got := New(reg, store).Enrich(context.Background(), []string{"a"}, "p")
	if !strings.Contains(got, truncatedMarker) {
		t.Fatalf("Enrich = %q, want the truncation marker", got)
	}
	body := strings.TrimSuffix(strings.TrimPrefix(got, "Reference context:\n- "), truncatedMarker+"\n\np")
	if len(body) != maxInjectChunkBytes {
		t.Fatalf("clipped %d bytes, want %d", len(body), maxInjectChunkBytes)
	}
}

func TestEnrichClipsTheTotalBudget(t *testing.T) {
	reg := newRegistry(t, agentWithCorpus(t, "a", "kb"))
	chunk := strings.Repeat("y", maxInjectChunkBytes)
	store := &corpusStore{chunks: map[string][]*knowledge.Knowledge{
		corpusKey("kb", ""): {{ChunkText: chunk}, {ChunkText: chunk}, {ChunkText: chunk},
			{ChunkText: chunk}, {ChunkText: chunk}},
	}}
	got := New(reg, store).Enrich(context.Background(), []string{"a"}, "p")
	if !strings.Contains(got, truncatedMarker) {
		t.Fatalf("Enrich = %q, want the truncation marker", got)
	}
	body := strings.TrimPrefix(got, "Reference context:\n- ")
	body = strings.TrimSuffix(body, truncatedMarker+"\n\np")
	if len(body) > maxInjectTotalBytes {
		t.Fatalf("context = %d bytes, want <= %d", len(body), maxInjectTotalBytes)
	}
}

func TestEnrichNeverSplitsARune(t *testing.T) {
	reg := newRegistry(t, agentWithCorpus(t, "a", "kb"))
	// 3 bytes per rune: 2048 is not a rune boundary.
	text := strings.Repeat("知", maxInjectChunkBytes)
	store := &corpusStore{chunks: map[string][]*knowledge.Knowledge{
		corpusKey("kb", ""): {{ChunkText: text}},
	}}
	got := New(reg, store).Enrich(context.Background(), []string{"a"}, "p")
	body := strings.TrimPrefix(got, "Reference context:\n- ")
	body = strings.TrimSuffix(body, truncatedMarker+"\n\np")
	if !utf8.ValidString(body) {
		t.Fatalf("clipped context is not valid UTF-8: %q", body)
	}
	if len(body) > maxInjectChunkBytes {
		t.Fatalf("clipped %d bytes, want <= %d", len(body), maxInjectChunkBytes)
	}
}

func TestComposeStopsWhenTheBudgetCannotHoldASeparatorOrARune(t *testing.T) {
	full := strings.Repeat("a", maxInjectChunkBytes)
	almost := strings.Repeat("b", maxInjectChunkBytes-9)

	// 2048 + 3+2048 + 3+2048 + 3+2039 fills the budget exactly, and the next
	// chunk cannot even pay for its separator.
	blocks, truncated := compose([]string{full, full, full, almost, "x"})
	if !truncated || len(blocks) != 4 {
		t.Fatalf("compose = %d blocks, truncated=%v; want 4, true", len(blocks), truncated)
	}
	if got := len(strings.Join(blocks, blockSeparator)); got != maxInjectTotalBytes {
		t.Fatalf("composed %d bytes, want %d", got, maxInjectTotalBytes)
	}

	// Four bytes left after the separator leaves room for less than one rune.
	blocks, truncated = compose([]string{full, full, full, strings.Repeat("c", maxInjectChunkBytes-13), "知"})
	if !truncated || len(blocks) != 4 {
		t.Fatalf("compose = %d blocks, truncated=%v; want 4, true", len(blocks), truncated)
	}
}

func TestClipToRuneBoundary(t *testing.T) {
	cases := []struct {
		name  string
		in    string
		limit int
		want  string
		cut   bool
	}{
		{"fits exactly", "abc", 3, "abc", false},
		{"shorter", "abc", 9, "abc", false},
		{"no room", "abc", 0, "", true},
		{"ascii cut", "abcdef", 4, "abcd", true},
		{"rune cut", "a知", 2, "a", true},
		{"one rune too wide", "知", 2, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, cut := clipToRuneBoundary(tc.in, tc.limit)
			if got != tc.want || cut != tc.cut {
				t.Fatalf("clipToRuneBoundary(%q, %d) = %q, %v; want %q, %v",
					tc.in, tc.limit, got, cut, tc.want, tc.cut)
			}
		})
	}
}
