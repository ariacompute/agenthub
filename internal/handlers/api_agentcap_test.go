package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"agenthub/internal/audit"
	"agenthub/internal/computers"
	"agenthub/internal/knowledge"
	"agenthub/internal/persona"
	"agenthub/internal/schedules"
)

// In-memory implementations of the agent-capability Store ports. The store/
// package only ships the GORM (PostgreSQL) implementation, which is DB-gated;
// these let the HTTP layer be exercised without a database.

type memComputers struct {
	mu    sync.Mutex
	items []*computers.Computer
}

func (m *memComputers) List(_ context.Context, ownerID string) ([]*computers.Computer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*computers.Computer, 0, len(m.items))
	for _, c := range m.items {
		if ownerID != "" && c.OwnerID != ownerID {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

func (m *memComputers) Get(_ context.Context, id, ownerID string) (*computers.Computer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.items {
		if c.ID == id && c.OwnerID == ownerID {
			return c, nil
		}
	}
	return nil, nil
}

func (m *memComputers) Create(_ context.Context, c *computers.Computer) (*computers.Computer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c.ID == "" {
		c.ID = "comp-" + strconv.Itoa(len(m.items)+1)
	}
	m.items = append(m.items, c)
	return c, nil
}

func (m *memComputers) Update(_ context.Context, c *computers.Computer, ownerID string) (*computers.Computer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, existing := range m.items {
		if existing.ID == c.ID && existing.OwnerID == ownerID {
			m.items[i] = c
			return c, nil
		}
	}
	return nil, nil
}

func (m *memComputers) Delete(_ context.Context, id, ownerID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := m.items[:0]
	for _, existing := range m.items {
		if existing.ID != id || existing.OwnerID != ownerID {
			kept = append(kept, existing)
		}
	}
	m.items = kept
	return nil
}

type memSchedules struct {
	mu    sync.Mutex
	items []*schedules.Schedule
}

func (m *memSchedules) List(_ context.Context, ownerID string) ([]*schedules.Schedule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*schedules.Schedule, 0, len(m.items))
	for _, s := range m.items {
		if ownerID != "" && s.OwnerID != ownerID {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

func (m *memSchedules) Get(_ context.Context, id, ownerID string) (*schedules.Schedule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.items {
		if s.ID == id && s.OwnerID == ownerID {
			return s, nil
		}
	}
	return nil, nil
}

func (m *memSchedules) Create(_ context.Context, s *schedules.Schedule) (*schedules.Schedule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.ID == "" {
		s.ID = "sched-" + strconv.Itoa(len(m.items)+1)
	}
	m.items = append(m.items, s)
	return s, nil
}

func (m *memSchedules) Update(_ context.Context, s *schedules.Schedule, ownerID string) (*schedules.Schedule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, x := range m.items {
		if x.ID == s.ID && x.OwnerID == ownerID {
			m.items[i] = s
			return s, nil
		}
	}
	return s, nil
}

func (m *memSchedules) Delete(_ context.Context, id, ownerID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, x := range m.items {
		if x.ID == id && x.OwnerID == ownerID {
			m.items = append(m.items[:i], m.items[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

type memKnowledge struct {
	mu    sync.Mutex
	items []*knowledge.Knowledge
}

// List mirrors the store's paged read: the same exact-owner match, the same
// newest-first order, and a total that describes the filtered set rather than
// the window. Pagination is clamped the same way (an offset past the end is an
// empty page; limit 0 is the whole list).
func (m *memKnowledge) List(_ context.Context, q knowledge.Query) ([]*knowledge.Knowledge, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	matched := make([]*knowledge.Knowledge, 0, len(m.items))
	for i := len(m.items) - 1; i >= 0; i-- {
		k := m.items[i]
		if q.AgentID != "" && k.AgentID != q.AgentID {
			continue
		}
		if q.OwnerID != "" && k.OwnerID != q.OwnerID {
			continue
		}
		matched = append(matched, k)
	}
	total := len(matched)
	if q.Offset > 0 {
		if q.Offset >= len(matched) {
			matched = nil
		} else {
			matched = matched[q.Offset:]
		}
	}
	if q.Limit > 0 && len(matched) > q.Limit {
		matched = matched[:q.Limit]
	}
	return matched, total, nil
}

func (m *memKnowledge) Add(_ context.Context, k *knowledge.Knowledge) (*knowledge.Knowledge, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if k.ID == "" {
		k.ID = "kn-" + strconv.Itoa(len(m.items)+1)
	}
	if k.CreatedAt == "" {
		k.CreatedAt = "2026-01-01T00:00:00Z"
	}
	m.items = append(m.items, k)
	return k, nil
}

// Corpus mirrors the store's exact-owner read: an empty owner matches the
// instance corpus only, never "every owner". It also mirrors the store's
// newest-first order, which is what the injector and InjectionPosition describe.
func (m *memKnowledge) Corpus(_ context.Context, agentID, ownerID string) ([]*knowledge.Knowledge, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*knowledge.Knowledge, 0, len(m.items))
	for i := len(m.items) - 1; i >= 0; i-- {
		k := m.items[i]
		if k.AgentID != agentID || k.OwnerID != ownerID {
			continue
		}
		out = append(out, k)
	}
	return out, nil
}

// CorpusStats mirrors the store's aggregate read: the same exact-owner match and
// the same newest-first rank, without needing the chunk text. A chunk the corpus
// does not hold keeps the count and reports position 0.
func (m *memKnowledge) CorpusStats(_ context.Context, agentID, ownerID, chunkID string) (knowledge.CorpusStats, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var stats knowledge.CorpusStats
	for i := len(m.items) - 1; i >= 0; i-- {
		k := m.items[i]
		if k.AgentID != agentID || k.OwnerID != ownerID {
			continue
		}
		stats.Chunks++
		if k.ID == chunkID {
			stats.Position = stats.Chunks
		}
	}
	return stats, nil
}

func (m *memKnowledge) Delete(_ context.Context, id, ownerID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, k := range m.items {
		if k.ID == id && k.OwnerID == ownerID {
			m.items = append(m.items[:i], m.items[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

func agentcapHandler(t *testing.T, c computers.Store, s schedules.Store, k knowledge.Store) http.Handler {
	t.Helper()
	d := testDeps(t, openConfig(""))
	d.Computers = c
	d.Schedules = s
	d.Knowledge = k
	return Register(d)
}

type capErrBody struct {
	Code string `json:"code"`
}

func TestComputersEndpoints(t *testing.T) {
	h := agentcapHandler(t, &memComputers{}, &memSchedules{}, &memKnowledge{})

	wList := do(t, h, http.MethodGet, "/api/computers", "", nil)
	if wList.Code != http.StatusOK {
		t.Fatalf("list empty: status = %d", wList.Code)
	}

	// An unknown kind falls back to browser; a valid kind is preserved.
	wBad := do(t, h, http.MethodPost, "/api/computers", `{"kind":"nonsense","agentId":"a1"}`, nil)
	if wBad.Code != http.StatusCreated {
		t.Fatalf("create bad kind: status = %d (%s)", wBad.Code, wBad.Body.String())
	}
	var created computers.Computer
	decodeJSON(t, wBad, &created)
	if created.Kind != computers.KindBrowser {
		t.Fatalf("kind = %q, want browser fallback", created.Kind)
	}

	wScreen := do(t, h, http.MethodPost, "/api/computers", `{"kind":"screen","agentId":"a1"}`, nil)
	if wScreen.Code != http.StatusCreated {
		t.Fatalf("create screen: status = %d (%s)", wScreen.Code, wScreen.Body.String())
	}
	var screen computers.Computer
	decodeJSON(t, wScreen, &screen)
	if screen.Kind != computers.KindScreen || screen.ID == "" {
		t.Fatalf("created = %+v", screen)
	}

	wGet := do(t, h, http.MethodGet, "/api/computers/"+screen.ID, "", nil)
	if wGet.Code != http.StatusOK {
		t.Fatalf("get: status = %d", wGet.Code)
	}

	// A missing id is a 404 with the computer_not_found machine code.
	wMiss := do(t, h, http.MethodGet, "/api/computers/missing", "", nil)
	if wMiss.Code != http.StatusNotFound {
		t.Fatalf("get missing: status = %d, want 404", wMiss.Code)
	}
	var eb capErrBody
	decodeJSON(t, wMiss, &eb)
	if eb.Code != "computer_not_found" {
		t.Fatalf("code = %q, want computer_not_found", eb.Code)
	}

	wList2 := do(t, h, http.MethodGet, "/api/computers", "", nil)
	if wList2.Code != http.StatusOK {
		t.Fatalf("list after create: status = %d", wList2.Code)
	}
	var listing []*computers.Computer
	decodeJSON(t, wList2, &listing)
	if len(listing) != 2 {
		t.Fatalf("listing = %d, want 2", len(listing))
	}
}

func TestComputersFeatureDisabled(t *testing.T) {
	// No Computers store wired in: the endpoint reports the feature as unavailable
	// with a 503 and the single feature_unavailable code.
	h := agentcapHandler(t, nil, nil, nil)
	w := do(t, h, http.MethodGet, "/api/computers", "", nil)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
	var eb capErrBody
	decodeJSON(t, w, &eb)
	if eb.Code != "feature_unavailable" {
		t.Fatalf("code = %q, want feature_unavailable", eb.Code)
	}
}

func TestSchedulesEndpoints(t *testing.T) {
	h := agentcapHandler(t, &memComputers{}, &memSchedules{}, &memKnowledge{})

	// An empty goal is a validation error, not a 500.
	w := do(t, h, http.MethodPost, "/api/schedules", `{"goal":""}`, nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("empty goal: status = %d (%s)", w.Code, w.Body.String())
	}
	var eb capErrBody
	decodeJSON(t, w, &eb)
	if eb.Code != "schedule_invalid" {
		t.Fatalf("code = %q, want schedule_invalid", eb.Code)
	}

	w = do(t, h, http.MethodPost, "/api/schedules",
		`{"goal":"daily digest","trigger":"cron","cronExpr":"0 9 * * *","enabled":true}`, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: status = %d (%s)", w.Code, w.Body.String())
	}
	var sched schedules.Schedule
	decodeJSON(t, w, &sched)
	if sched.ID == "" || sched.Goal != "daily digest" || !sched.Enabled {
		t.Fatalf("created = %+v", sched)
	}
	if sched.Trigger != "cron" {
		t.Fatalf("trigger = %q, want cron", sched.Trigger)
	}

	if w := do(t, h, http.MethodGet, "/api/schedules/"+sched.ID, "", nil); w.Code != http.StatusOK {
		t.Fatalf("get: status = %d", w.Code)
	}
	if w := do(t, h, http.MethodGet, "/api/schedules/missing", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("get missing: status = %d, want 404", w.Code)
	}

	// Toggle enabled off.
	w = do(t, h, http.MethodPut, "/api/schedules/"+sched.ID,
		`{"goal":"daily digest","enabled":false}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("update: status = %d (%s)", w.Code, w.Body.String())
	}
	var updated schedules.Schedule
	decodeJSON(t, w, &updated)
	if updated.Enabled {
		t.Fatalf("enabled = %v, want false", updated.Enabled)
	}

	// Deleting is a 404 for an id the caller cannot see, as reading it is; the
	// row it matched is gone afterwards, which is what 204 confirms.
	if w := do(t, h, http.MethodDelete, "/api/schedules/"+sched.ID, "", nil); w.Code != http.StatusNoContent {
		t.Fatalf("delete: status = %d, want 204", w.Code)
	}
	if w := do(t, h, http.MethodDelete, "/api/schedules/does-not-exist", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("delete missing: status = %d, want 404", w.Code)
	}
}

func TestSchedulesFeatureDisabled(t *testing.T) {
	// No Schedules store wired in: the endpoint reports the feature as unavailable
	// with a 503 and the single feature_unavailable code.
	h := agentcapHandler(t, nil, nil, nil)
	w := do(t, h, http.MethodGet, "/api/schedules", "", nil)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
	var eb capErrBody
	decodeJSON(t, w, &eb)
	if eb.Code != "feature_unavailable" {
		t.Fatalf("code = %q, want feature_unavailable", eb.Code)
	}
}

func TestKnowledgeEndpoints(t *testing.T) {
	store := &memKnowledge{}
	store.Add(context.Background(), &knowledge.Knowledge{AgentID: "a1", ChunkText: "fact one", SourceRef: "s1"})
	store.Add(context.Background(), &knowledge.Knowledge{AgentID: "a2", ChunkText: "fact two", SourceRef: "s2"})
	h := agentcapHandler(t, &memComputers{}, &memSchedules{}, store)

	w := do(t, h, http.MethodGet, "/api/knowledge", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("list all: status = %d", w.Code)
	}
	var all knowledgeListResponse
	decodeJSON(t, w, &all)
	if len(all.Chunks) != 2 || all.Total != 2 || all.Limit != 0 || all.Offset != 0 {
		t.Fatalf("all = %+v, want 2 chunks of 2 with no window", all)
	}

	w = do(t, h, http.MethodGet, "/api/knowledge?agentId=a1", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("list filtered: status = %d", w.Code)
	}
	var filtered knowledgeListResponse
	decodeJSON(t, w, &filtered)
	if len(filtered.Chunks) != 1 || filtered.Chunks[0].AgentID != "a1" || filtered.Total != 1 {
		t.Fatalf("filtered = %+v", filtered)
	}
}

// The listing grew a page boundary. These cases pin what a caller depends on: a
// page is a page of the newest-first corpus (never a window that repeats or
// skips a row across pages), the total describes the filtered set rather than the
// page, and an impossible window is refused instead of silently clamped.
func TestKnowledgeListingPagesThroughTheCorpus(t *testing.T) {
	store := &memKnowledge{}
	for _, text := range []string{"oldest", "second", "middle", "fourth", "newest"} {
		if _, err := store.Add(context.Background(), &knowledge.Knowledge{AgentID: "kb-page", ChunkText: text}); err != nil {
			t.Fatalf("seed %s: %v", text, err)
		}
	}
	h := agentcapHandler(t, &memComputers{}, &memSchedules{}, store)

	page := func(query string) knowledgeListResponse {
		t.Helper()
		w := do(t, h, http.MethodGet, "/api/knowledge"+query, "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s: status = %d (%s)", query, w.Code, w.Body.String())
		}
		var body knowledgeListResponse
		decodeJSON(t, w, &body)
		return body
	}

	first := page("?agentId=kb-page&limit=2")
	if len(first.Chunks) != 2 || first.Total != 5 || first.Limit != 2 || first.Offset != 0 {
		t.Fatalf("first page = %+v, want 2 chunks of 5 (limit 2, offset 0)", first)
	}
	if first.Chunks[0].ChunkText != "newest" || first.Chunks[1].ChunkText != "fourth" {
		t.Fatalf("first page = %v, want newest first", chunkTexts(first.Chunks))
	}

	second := page("?agentId=kb-page&limit=2&offset=2")
	if len(second.Chunks) != 2 || second.Total != 5 || second.Offset != 2 {
		t.Fatalf("second page = %+v, want 2 chunks of 5 at offset 2", second)
	}
	for _, got := range second.Chunks {
		for _, prev := range first.Chunks {
			if got.ID == prev.ID {
				t.Fatalf("page two repeats %s from page one", got.ID)
			}
		}
	}

	last := page("?agentId=kb-page&limit=2&offset=4")
	if len(last.Chunks) != 1 || last.Total != 5 || last.Chunks[0].ChunkText != "oldest" {
		t.Fatalf("last page = %+v, want the short tail and an unchanged total", last)
	}

	// An offset past the end is an empty page with an honest total, not an error:
	// the caller's own counter is what says to go back. The list stays [] on the
	// wire, never null.
	beyond := page("?agentId=kb-page&limit=2&offset=99")
	if len(beyond.Chunks) != 0 || beyond.Total != 5 {
		t.Fatalf("past the end = %d chunks of %d", len(beyond.Chunks), beyond.Total)
	}
	raw := do(t, h, http.MethodGet, "/api/knowledge?agentId=kb-page&limit=2&offset=99", "", nil)
	if !strings.Contains(raw.Body.String(), `"chunks":[]`) {
		t.Fatalf("an empty page must carry [], got %s", raw.Body.String())
	}

	// No limit means everything, which is what every caller before paging asked
	// for: an existing client keeps working, it just reads the chunks key.
	unpaged := page("?agentId=kb-page")
	if len(unpaged.Chunks) != 5 || unpaged.Total != 5 || unpaged.Limit != 0 {
		t.Fatalf("unpaged = %+v, want 5 chunks of 5", unpaged)
	}
}

func TestKnowledgeListingRefusesAnImpossiblePage(t *testing.T) {
	h := agentcapHandler(t, &memComputers{}, &memSchedules{}, &memKnowledge{})
	for _, q := range []string{"limit=abc", "limit=-1", "limit=201", "offset=-1", "offset=half"} {
		w := do(t, h, http.MethodGet, "/api/knowledge?"+q, "", nil)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("?%s = %d, want 400 (%s)", q, w.Code, w.Body.String())
		}
		var eb capErrBody
		decodeJSON(t, w, &eb)
		if eb.Code != "bad_request" {
			t.Fatalf("?%s code = %q, want bad_request", q, eb.Code)
		}
	}
}

func chunkTexts(chunks []*knowledge.Knowledge) []string {
	out := make([]string, 0, len(chunks))
	for _, k := range chunks {
		out = append(out, k.ChunkText)
	}
	return out
}

func TestKnowledgeFeatureDisabled(t *testing.T) {
	h := agentcapHandler(t, nil, nil, nil)
	w := do(t, h, http.MethodGet, "/api/knowledge", "", nil)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
	var eb capErrBody
	decodeJSON(t, w, &eb)
	if eb.Code != "feature_unavailable" {
		t.Fatalf("code = %q, want feature_unavailable", eb.Code)
	}
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/knowledge", `{"agentId":"a1","chunkText":"x"}`},
		{http.MethodDelete, "/api/knowledge/kn-1", ""},
	} {
		w := do(t, h, tc.method, tc.path, tc.body, nil)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s: status = %d, want 503", tc.method, tc.path, w.Code)
		}
	}
}

// F14.4: the table used to be read-only, so a persona's knowledge_ref always
// resolved to an empty corpus. Ingest, list and delete now share one owner.
func TestKnowledgeIngestListDelete(t *testing.T) {
	store := &memKnowledge{}
	h := agentcapHandler(t, &memComputers{}, &memSchedules{}, store)

	w := do(t, h, http.MethodPost, "/api/knowledge",
		`{"agentId":" kb-1 ","chunkText":"  the handbook  ","sourceRef":" handbook#4 "}`, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: status = %d (%s)", w.Code, w.Body.String())
	}
	var created knowledge.Knowledge
	decodeJSON(t, w, &created)
	if created.ID == "" || created.AgentID != "kb-1" || created.ChunkText != "the handbook" ||
		created.SourceRef != "handbook#4" {
		t.Fatalf("created = %+v, want trimmed fields and an id", created)
	}
	// The default test caller is the platform owner, whose row scope is the
	// instance corpus (owner_id = ''): that is the corpus its own runs inject.
	if created.OwnerID != "" {
		t.Fatalf("owner = %q, want the instance corpus for the platform owner", created.OwnerID)
	}
	if created.CreatedAt == "" {
		t.Fatal("created has no createdAt")
	}

	w = do(t, h, http.MethodGet, "/api/knowledge?agentId=kb-1", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("list: status = %d", w.Code)
	}
	var listed knowledgeListResponse
	decodeJSON(t, w, &listed)
	if len(listed.Chunks) != 1 || listed.Chunks[0].ID != created.ID || listed.Total != 1 {
		t.Fatalf("listed = %+v, want the chunk just created", listed)
	}

	w = do(t, h, http.MethodDelete, "/api/knowledge/"+created.ID, "", nil)
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete: status = %d (%s)", w.Code, w.Body.String())
	}
	w = do(t, h, http.MethodDelete, "/api/knowledge/"+created.ID, "", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("second delete: status = %d, want 404", w.Code)
	}
	var eb capErrBody
	decodeJSON(t, w, &eb)
	if eb.Code != "knowledge_not_found" {
		t.Fatalf("code = %q, want knowledge_not_found", eb.Code)
	}
}

// The write side tells a caller when a chunk is too large to enter a prompt in
// one piece: the injector clips at 2 KiB per chunk, and without this flag a
// writer would only discover that from the delegated run's prompt. It also says
// where the chunk sits in the corpus, because the injector reads newest first
// and an exhausted budget drops the oldest chunks.
func TestKnowledgeIngestFlagsAChunkOverTheInjectionBudget(t *testing.T) {
	h := agentcapHandler(t, &memComputers{}, &memSchedules{}, &memKnowledge{})

	short := do(t, h, http.MethodPost, "/api/knowledge",
		`{"agentId":"kb-1","chunkText":"short"}`, nil)
	if short.Code != http.StatusCreated {
		t.Fatalf("short create: status = %d (%s)", short.Code, short.Body.String())
	}
	var shortBody struct {
		knowledge.Knowledge
		InjectionTruncated bool `json:"injectionTruncated"`
		CorpusChunks       int  `json:"corpusChunks"`
		InjectionPosition  int  `json:"injectionPosition"`
	}
	decodeJSON(t, short, &shortBody)
	if shortBody.InjectionTruncated {
		t.Fatal("a chunk within the per-chunk budget was flagged as truncated")
	}
	if shortBody.ID == "" || shortBody.ChunkText != "short" {
		t.Fatalf("short body = %+v", shortBody)
	}
	if shortBody.CorpusChunks != 1 || shortBody.InjectionPosition != 1 {
		t.Fatalf("first chunk: corpusChunks/injectionPosition = %d/%d, want 1/1",
			shortBody.CorpusChunks, shortBody.InjectionPosition)
	}

	long := do(t, h, http.MethodPost, "/api/knowledge",
		`{"agentId":"kb-1","chunkText":"`+strings.Repeat("x", persona.MaxInjectChunkBytes+1)+`"}`, nil)
	if long.Code != http.StatusCreated {
		t.Fatalf("long create: status = %d (%s)", long.Code, long.Body.String())
	}
	var longBody struct {
		knowledge.Knowledge
		InjectionTruncated bool `json:"injectionTruncated"`
		CorpusChunks       int  `json:"corpusChunks"`
		InjectionPosition  int  `json:"injectionPosition"`
	}
	decodeJSON(t, long, &longBody)
	if !longBody.InjectionTruncated {
		t.Fatal("a chunk over the per-chunk budget was not flagged")
	}
	if len(longBody.ChunkText) != persona.MaxInjectChunkBytes+1 {
		t.Fatalf("long chunk length = %d, want %d", len(longBody.ChunkText), persona.MaxInjectChunkBytes+1)
	}
	// Newest first: the chunk just written is injected first, and the corpus now
	// holds both rows.
	if longBody.CorpusChunks != 2 || longBody.InjectionPosition != 1 {
		t.Fatalf("second chunk: corpusChunks/injectionPosition = %d/%d, want 2/1",
			longBody.CorpusChunks, longBody.InjectionPosition)
	}
}

// corpusBlindKnowledge stores a chunk but cannot read the corpus back.
type corpusBlindKnowledge struct{ *memKnowledge }

func (corpusBlindKnowledge) CorpusStats(context.Context, string, string, string) (knowledge.CorpusStats, error) {
	return knowledge.CorpusStats{}, errStoreDown
}

func TestKnowledgeIngestSurvivesAnUnreadableCorpus(t *testing.T) {
	h := agentcapHandler(t, &memComputers{}, &memSchedules{}, &corpusBlindKnowledge{&memKnowledge{}})
	w := do(t, h, http.MethodPost, "/api/knowledge", `{"agentId":"kb-1","chunkText":"kept"}`, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: status = %d (%s)", w.Code, w.Body.String())
	}
	var body struct {
		knowledge.Knowledge
		CorpusChunks      int `json:"corpusChunks"`
		InjectionPosition int `json:"injectionPosition"`
	}
	decodeJSON(t, w, &body)
	if body.ID == "" || body.CorpusChunks != 0 || body.InjectionPosition != 0 {
		t.Fatalf("body = %+v, want the chunk stored with both corpus fields 0", body)
	}
}

// corpusLostKnowledge counts a corpus but cannot find the chunk that was just
// written: the row was deleted between the write and the count. The count is
// still real, so it stays; the position is not, so it reports 0 instead of
// claiming a place the injector would never give this chunk.
type corpusLostKnowledge struct{ *memKnowledge }

func (corpusLostKnowledge) CorpusStats(context.Context, string, string, string) (knowledge.CorpusStats, error) {
	return knowledge.CorpusStats{Chunks: 3}, nil
}

func TestKnowledgeIngestReportsACountedCorpusWithoutAPosition(t *testing.T) {
	h := agentcapHandler(t, &memComputers{}, &memSchedules{}, &corpusLostKnowledge{&memKnowledge{}})
	w := do(t, h, http.MethodPost, "/api/knowledge", `{"agentId":"kb-1","chunkText":"gone"}`, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: status = %d (%s)", w.Code, w.Body.String())
	}
	var body struct {
		knowledge.Knowledge
		CorpusChunks      int `json:"corpusChunks"`
		InjectionPosition int `json:"injectionPosition"`
	}
	decodeJSON(t, w, &body)
	if body.CorpusChunks != 3 || body.InjectionPosition != 0 {
		t.Fatalf("corpusChunks/injectionPosition = %d/%d, want 3/0 (a counted corpus, no place)",
			body.CorpusChunks, body.InjectionPosition)
	}
}

func TestKnowledgeIngestRefusesInvalidChunks(t *testing.T) {
	h := agentcapHandler(t, &memComputers{}, &memSchedules{}, &memKnowledge{})
	body := func(v map[string]any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return string(raw)
	}
	cases := []struct {
		name string
		body string
	}{
		{"missing agent id", body(map[string]any{"chunkText": "x"})},
		{"blank agent id", body(map[string]any{"agentId": "  ", "chunkText": "x"})},
		{"agent id too long", body(map[string]any{"agentId": strings.Repeat("a", knowledgeMaxAgentID+1), "chunkText": "x"})},
		{"missing chunk", body(map[string]any{"agentId": "kb-1"})},
		{"blank chunk", body(map[string]any{"agentId": "kb-1", "chunkText": "   "})},
		{"chunk too large", body(map[string]any{"agentId": "kb-1", "chunkText": strings.Repeat("x", knowledgeMaxChunkBytes+1)})},
		{"source ref too long", body(map[string]any{"agentId": "kb-1", "chunkText": "x", "sourceRef": strings.Repeat("s", knowledgeMaxSourceRef+1)})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := do(t, h, http.MethodPost, "/api/knowledge", tc.body, nil)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d (%s), want 400", w.Code, w.Body.String())
			}
			var eb capErrBody
			decodeJSON(t, w, &eb)
			if eb.Code != "knowledge_invalid" {
				t.Fatalf("code = %q, want knowledge_invalid", eb.Code)
			}
		})
	}
}

// A chunk owned by somebody else is not deletable through a guessed id, and the
// answer does not reveal that it exists.
func TestKnowledgeDeleteIsOwnerScoped(t *testing.T) {
	store := &memKnowledge{items: []*knowledge.Knowledge{
		{ID: "kn-other", AgentID: "kb-1", OwnerID: "someone-else", ChunkText: "not yours"},
	}}
	h := agentcapHandler(t, &memComputers{}, &memSchedules{}, store)
	w := do(t, h, http.MethodDelete, "/api/knowledge/kn-other", "", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", w.Code)
	}
	if len(store.items) != 1 {
		t.Fatalf("the chunk was deleted: %+v", store.items)
	}
}

// The ingest and delete handlers annotate the request trace with the chunk they
// touched; without it an audit row for a knowledge change names no resource.
func TestKnowledgeCreateAndDeleteNoteTheAuditResource(t *testing.T) {
	d := testDeps(t, openConfig(""))
	d.Knowledge = &memKnowledge{}

	req := httptest.NewRequest(http.MethodPost, "/api/knowledge",
		strings.NewReader(`{"agentId":"kb-1","chunkText":"the fact"}`))
	ctx, tr := audit.StartTrace(req.Context(), audit.Event{})
	rec := httptest.NewRecorder()
	d.handleCreateKnowledge(rec, req.WithContext(ctx))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: status = %d (%s)", rec.Code, rec.Body.String())
	}
	var created knowledge.Knowledge
	decodeJSON(t, rec, &created)
	if ev := tr.Snapshot(); ev.ResourceID != created.ID || ev.ResourceKind != "knowledge" {
		t.Fatalf("create trace resource = %q/%q, want %q/knowledge",
			ev.ResourceID, ev.ResourceKind, created.ID)
	}

	req = httptest.NewRequest(http.MethodDelete, "/api/knowledge/"+created.ID, nil)
	req.SetPathValue("id", created.ID)
	ctx, tr = audit.StartTrace(req.Context(), audit.Event{})
	rec = httptest.NewRecorder()
	d.handleDeleteKnowledge(rec, req.WithContext(ctx))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete: status = %d (%s)", rec.Code, rec.Body.String())
	}
	if ev := tr.Snapshot(); ev.ResourceID != created.ID || ev.ResourceKind != "knowledge" {
		t.Fatalf("delete trace resource = %q/%q, want %q/knowledge",
			ev.ResourceID, ev.ResourceKind, created.ID)
	}
}

// A body that is not JSON is the caller's error, not a 500: it must be refused
// before the store sees an empty chunk.
func TestKnowledgeIngestRefusesABodyThatIsNotJSON(t *testing.T) {
	d := testDeps(t, openConfig(""))
	d.Knowledge = &memKnowledge{}
	req := httptest.NewRequest(http.MethodPost, "/api/knowledge",
		strings.NewReader(`{"agentId":`))
	rec := httptest.NewRecorder()
	d.handleCreateKnowledge(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d (%s), want 400", rec.Code, rec.Body.String())
	}
	var eb capErrBody
	decodeJSON(t, rec, &eb)
	if eb.Code == "" {
		t.Fatalf("a 400 must carry a machine code, body = %s", rec.Body.String())
	}
}
