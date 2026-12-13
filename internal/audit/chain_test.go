package audit

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func sampleEvent(id string) Event {
	return Event{
		EventID:   id,
		Time:      time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC),
		RequestID: "req-" + id,
		Source:    SourceAPI,
		ActorKind: ActorUser,
		ActorID:   "u-1",
		Method:    "POST",
		Path:      "/api/tasks",
		Action:    "POST /api/tasks",
		Status:    200,
		ReadOnly:  false,
		LatencyMS: 12,
		UserAgent: "test",
		Metadata:  map[string]any{"count": 1, "note": "x"},
	}
}

// TestHashIsStableAcrossCalls pins the property the verifier depends on: the
// same content always hashes the same way, regardless of how the map was built.
func TestHashIsStableAcrossCalls(t *testing.T) {
	e := sampleEvent("e1")
	first := Hash("", e)
	second := Hash("", e)
	if first != second {
		t.Fatalf("hash is not stable: %q vs %q", first, second)
	}
	if len(first) != 64 {
		t.Fatalf("hash length = %d, want a hex sha256", len(first))
	}
	// The previous link is part of the input, so a different prefix must give a
	// different digest; otherwise reordering rows would go unnoticed.
	if Hash("other", e) == first {
		t.Fatal("prev_hash must change the digest")
	}
}

// TestHashCoversEveryField walks each field and asserts a change breaks the
// digest. A field left out of Canonical is a field an attacker can edit without
// breaking the chain.
func TestHashCoversEveryField(t *testing.T) {
	base := sampleEvent("e1")
	seed := Hash("", base)
	mutations := map[string]func(*Event){
		"eventId":  func(e *Event) { e.EventID = "e2" },
		"time":     func(e *Event) { e.Time = e.Time.Add(time.Second) },
		"request":  func(e *Event) { e.RequestID = "other" },
		"source":   func(e *Event) { e.Source = SourceA2A },
		"actor":    func(e *Event) { e.ActorID = "u-2" },
		"label":    func(e *Event) { e.ActorLabel = "x" },
		"owner":    func(e *Event) { e.OwnerID = "o" },
		"ip":       func(e *Event) { e.IP = "10.0.0.9" },
		"method":   func(e *Event) { e.Method = "DELETE" },
		"path":     func(e *Event) { e.Path = "/api/other" },
		"action":   func(e *Event) { e.Action = "DELETE /api/tasks" },
		"resource": func(e *Event) { e.ResourceID = "res-1" },
		"kind":     func(e *Event) { e.ResourceKind = "agent" },
		"status":   func(e *Event) { e.Status = 500 },
		"code":     func(e *Event) { e.ErrorCode = "forbidden" },
		"readOnly": func(e *Event) { e.ReadOnly = true },
		"latency":  func(e *Event) { e.LatencyMS = 99 },
		"ua":       func(e *Event) { e.UserAgent = "other" },
		"metadata": func(e *Event) { e.Metadata = map[string]any{"count": 2} },
		// A stored document that is not a map is covered too: a row read back
		// from an array in the column must hash as itself.
		"metadataRaw": func(e *Event) { e.Metadata, e.MetadataRaw = nil, json.RawMessage(`["x"]`) },
		// The task id is inside the digest only when there is one, so a row
		// that carries it cannot have the column edited without breaking its
		// link (see TestCanonicalKeepsRowsWithoutATaskOnTheOldDigest).
		"taskId": func(e *Event) { e.TaskID = "task-0123456789abcdef" },
	}
	for name, mutate := range mutations {
		ev := sampleEvent("e1")
		mutate(&ev)
		if got := Hash("", ev); got == seed {
			t.Fatalf("%s is not covered by the chain digest", name)
		}
	}
}

// TestCanonicalKeepsRowsWithoutATaskOnTheOldDigest: the task_id column arrived
// after rows were already written. An empty id must leave the canonical form
// byte for byte as it was, or every historical row stops recomputing and
// /api/audit/verify reports months of healthy history as tampered.
func TestCanonicalKeepsRowsWithoutATaskOnTheOldDigest(t *testing.T) {
	legacy := sampleEvent("e1")
	canonical := string(Canonical(legacy))
	// One separator per field: the twenty the digest has always covered.
	if got := strings.Count(canonical, fieldSeparator); got != 20 {
		t.Fatalf("field count = %d, want the 20 fields rows were hashed with: %q", got, canonical)
	}

	stamped := legacy
	stamped.TaskID = "task-0123456789abcdef"
	withTask := string(Canonical(stamped))
	if got := strings.Count(withTask, fieldSeparator); got != 21 {
		t.Fatalf("field count with a task id = %d, want 21: %q", got, withTask)
	}
	if !strings.HasSuffix(withTask, stamped.TaskID+fieldSeparator) {
		t.Fatalf("the task id must be the last field of the digest: %q", withTask)
	}
	if Hash("", stamped) == Hash("", legacy) {
		t.Fatal("a task id must change the digest, or the column is tamperable")
	}
}

// TestCanonicalDocumentKeepsAnArrayInTheDigest: the metadata column is jsonb,
// which promises valid JSON and nothing more. A row whose document is an array
// is still a row of the chain, so the document the writer hashed has to be the
// document the verifier hashes.
func TestCanonicalDocumentKeepsAnArrayInTheDigest(t *testing.T) {
	bare := sampleEvent("e1")
	bare.Metadata = nil

	stored := bare
	stored.MetadataRaw = json.RawMessage(`["legacy"]`)
	if Hash("", stored) == Hash("", bare) {
		t.Fatal("an array in the metadata column must change the digest")
	}

	// jsonb decides the spelling of what it hands back (spacing, key order),
	// so the digest is taken over the re-encoded document: two spellings of
	// the same array must not look like two different rows.
	spaced := bare
	spaced.MetadataRaw = json.RawMessage(" [ \"legacy\" ] ")
	if Hash("", spaced) != Hash("", stored) {
		t.Fatal("whitespace in the stored document must not change the digest")
	}
}

// TestCanonicalDocumentMatchesTheMapForm is the round trip the verifier lives
// on: a row written from a map and the same row read back (now a document, not
// a map) must hash identically.
func TestCanonicalDocumentMatchesTheMapForm(t *testing.T) {
	fromMap := sampleEvent("e1")
	fromMap.Metadata = map[string]any{"a": 1, "b": "x"}

	fromStored := sampleEvent("e1")
	fromStored.Metadata = nil
	// Reordered and spaced the way PostgreSQL may hand it back.
	fromStored.MetadataRaw = json.RawMessage(`{ "b": "x", "a": 1 }`)

	if Hash("", fromMap) != Hash("", fromStored) {
		t.Fatal("a row must hash the same before and after a database round trip")
	}
}

// TestCanonicalDocumentTreatsJSONNullAsAbsent: the column stores JSON null as
// SQL NULL (model.NewJSONField), so the digest has to give both the same weight
// or every row with a literal null would read as tampered.
func TestCanonicalDocumentTreatsJSONNullAsAbsent(t *testing.T) {
	absent := sampleEvent("e1")
	absent.Metadata = nil

	nulled := absent
	nulled.MetadataRaw = json.RawMessage(`null`)
	if Hash("", nulled) != Hash("", absent) {
		t.Fatal("a JSON null document must hash like no metadata at all")
	}
}

// TestCanonicalDocumentIgnoresAnUndecodableDocument: the stored text is
// expected to be valid JSON, but a caller can hand in anything. It contributes
// nothing rather than panicking, which is the same blind spot an unencodable
// map already has.
func TestCanonicalDocumentIgnoresAnUndecodableDocument(t *testing.T) {
	absent := sampleEvent("e1")
	absent.Metadata = nil

	broken := absent
	broken.MetadataRaw = json.RawMessage(`{`)
	if Hash("", broken) != Hash("", absent) {
		t.Fatal("an undecodable document must contribute nothing to the digest")
	}
}

// TestVerifySegmentAcceptsAnIntactChain is the happy path.
func TestVerifySegmentAcceptsAnIntactChain(t *testing.T) {
	rows := chainOf(t, 3)
	prev, broken := VerifySegment("", rows)
	if broken != nil {
		t.Fatalf("intact chain reported broken: %+v", broken)
	}
	if prev != rows[len(rows)-1].Hash {
		t.Fatal("the returned seed must be the last link")
	}
}

// TestVerifySegmentDetectsAnEdit is the tamper case: one field changed in the
// middle breaks that row and every later link.
func TestVerifySegmentDetectsAnEdit(t *testing.T) {
	rows := chainOf(t, 3)
	rows[1].Status = 500
	if _, broken := VerifySegment("", rows); broken == nil {
		t.Fatal("an edited row must break the chain")
	}
}

// TestVerifySegmentDetectsARemovedRow is the deletion case: the successor's
// prev_hash no longer matches, even though each remaining row is internally
// consistent.
func TestVerifySegmentDetectsARemovedRow(t *testing.T) {
	rows := chainOf(t, 4)
	rows = append(rows[:1], rows[2:]...)
	if _, broken := VerifySegment("", rows); broken == nil {
		t.Fatal("a removed row must break the chain")
	}
}

// TestVerifySegmentAcceptsANonObjectMetadataRow: the digest covers whatever the
// column stores, so a row that was written and read back without a map is not a
// break. A ledger that has been alive long enough to collect such a row must
// still verify.
func TestVerifySegmentAcceptsANonObjectMetadataRow(t *testing.T) {
	rows := chainOf(t, 3)
	// The row as the store hands it back: no map, the array it stores.
	rows[1].Metadata = nil
	rows[1].MetadataRaw = json.RawMessage(`[]`)
	// Re-link from there on, the way the writer would have linked a batch that
	// carried this document to begin with.
	seed := rows[0].Hash
	for i := 1; i < len(rows); i++ {
		rows[i].PrevHash = seed
		rows[i].Hash = Hash(seed, rows[i])
		seed = rows[i].Hash
	}
	if _, broken := VerifySegment("", rows); broken != nil {
		t.Fatalf("a non-object metadata row broke the chain: %+v", broken)
	}
}

// TestVerifySegmentDetectsATaskIdEdit: the task id is part of the digest when
// present. Editing only that column — the one the operations service joins on
// — must break the link, or the chain would not protect the correlation.
func TestVerifySegmentDetectsATaskIdEdit(t *testing.T) {
	rows := chainOf(t, 3)
	for i := range rows {
		rows[i].TaskID = "task-" + rows[i].EventID
	}
	// Re-link the stamped batch the way the store would have written it.
	var seed string
	for i := range rows {
		rows[i].PrevHash = seed
		rows[i].Hash = Hash(seed, rows[i])
		seed = rows[i].Hash
	}
	if _, broken := VerifySegment("", rows); broken != nil {
		t.Fatalf("a chain of rows with task ids does not verify: %+v", broken)
	}

	rows[1].TaskID = "task-tampered"
	if _, broken := VerifySegment("", rows); broken == nil {
		t.Fatal("editing a task id must break the chain")
	}
}

func chainOf(t *testing.T, n int) []Event {
	t.Helper()
	out := make([]Event, 0, n)
	prev := ""
	for i := 0; i < n; i++ {
		ev := sampleEvent(string(rune('a' + i)))
		ev.PrevHash = prev
		ev.Hash = Hash(prev, ev)
		prev = ev.Hash
		out = append(out, ev)
	}
	return out
}

// TestStampLinksTheBatchAndReturnsItsTail pins the one implementation of the
// link rule. The store calls it under the advisory lock; an in-memory store calls
// it directly, so both must produce a chain the verifier accepts.
func TestStampLinksTheBatchAndReturnsItsTail(t *testing.T) {
	// PostgreSQL keeps microseconds, so a nanosecond value hashed here and read
	// back from the row would make Verify call the first row tampered.
	nanos := time.Date(2026, 11, 13, 8, 45, 24, 123456789, time.UTC)
	events := []Event{
		{EventID: "e1", Time: nanos},
		{EventID: "e2", Time: nanos.Add(time.Second)},
	}

	tail := Stamp("seed", events)

	if events[0].PrevHash != "seed" {
		t.Fatalf("first prev_hash = %q, want the inherited tail", events[0].PrevHash)
	}
	if events[1].PrevHash != events[0].Hash {
		t.Fatalf("second prev_hash = %q, want the first row's hash %q", events[1].PrevHash, events[0].Hash)
	}
	if tail != events[1].Hash {
		t.Fatalf("Stamp returned %q, want the last row's hash %q", tail, events[1].Hash)
	}
	if !events[0].Time.Equal(nanos.Truncate(time.Microsecond)) {
		t.Fatalf("time = %v, want the microsecond-truncated value", events[0].Time)
	}
	if events[0].Hash != Hash("seed", events[0]) {
		t.Fatal("the hash must cover the truncated time and the inherited tail")
	}
	prev, broken := VerifySegment("seed", events)
	if broken != nil {
		t.Fatalf("a stamped batch must verify: %+v", broken)
	}
	if prev != tail {
		t.Fatalf("VerifySegment ended at %q, want the Stamp tail %q", prev, tail)
	}

	// An empty batch is a no-op that still reports the tail it was given: the
	// caller may be flushing a timer with nothing queued.
	if got := Stamp("unchanged", nil); got != "unchanged" {
		t.Fatalf("Stamp(prev, nil) = %q, want the inherited tail", got)
	}
}
