package store

import (
	"context"
	"testing"
	"time"

	"agenthub/internal/knowledge"
)

// The knowledge store keeps one chunk per row and filters on the two keys the
// retrieval path queries: the agent it belongs to and the account that added it.

func TestKnowledgeStoreRoundTrip(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewKnowledgeStore(db)
	agent := uniqueName("knw-agent")
	owner := uniqueName("knw-owner")
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM knowledge WHERE agent_id = ?`, agent).Error })

	added, err := store.Add(ctx, &knowledge.Knowledge{
		AgentID:   agent,
		OwnerID:   owner,
		ChunkText: "leave policy: 20 days",
		SourceRef: "handbook#4",
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if added.ID == "" || added.ChunkText != "leave policy: 20 days" || added.SourceRef != "handbook#4" {
		t.Fatalf("Add = %+v", added)
	}
	if added.CreatedAt == "" {
		t.Fatal("Add returned no createdAt")
	}
	if _, err := store.Add(ctx, &knowledge.Knowledge{AgentID: agent, OwnerID: owner, ChunkText: "second"}); err != nil {
		t.Fatalf("Add second: %v", err)
	}

	byAgent, agentTotal, err := store.List(ctx, knowledge.Query{AgentID: agent})
	if err != nil {
		t.Fatalf("List by agent: %v", err)
	}
	if len(byAgent) != 2 || agentTotal != 2 {
		t.Fatalf("List by agent = %d rows of %d, want 2 of 2", len(byAgent), agentTotal)
	}
	// Newest first: the listing is the console's "recent context" view.
	if byAgent[0].ChunkText != "second" {
		t.Fatalf("List order = %+v", byAgent)
	}

	byOwner, ownerTotal, err := store.List(ctx, knowledge.Query{OwnerID: owner})
	if err != nil {
		t.Fatalf("List by owner: %v", err)
	}
	if len(byOwner) != 2 || ownerTotal != 2 {
		t.Fatalf("List by owner = %d rows of %d, want 2 of 2", len(byOwner), ownerTotal)
	}

	both, bothTotal, err := store.List(ctx, knowledge.Query{AgentID: agent, OwnerID: owner})
	if err != nil {
		t.Fatalf("List by agent and owner: %v", err)
	}
	if len(both) != 2 || bothTotal != 2 {
		t.Fatalf("List by agent and owner = %d rows of %d, want 2 of 2", len(both), bothTotal)
	}

	if none, noneTotal, err := store.List(ctx, knowledge.Query{AgentID: agent, OwnerID: uniqueName("stranger")}); err != nil || len(none) != 0 || noneTotal != 0 {
		t.Fatalf("List for a stranger = %+v of %d, %v", none, noneTotal, err)
	}

	// No filter is the platform owner's read: every chunk, not nil.
	all, allTotal, err := store.List(ctx, knowledge.Query{})
	if err != nil {
		t.Fatalf("List all: %v", err)
	}
	if all == nil {
		t.Fatal("List all returned nil; the API renders []")
	}
	if allTotal < 2 {
		t.Fatalf("List all counted %d, want at least the two rows just written", allTotal)
	}
}

func TestKnowledgeStoreReportsDeadPool(t *testing.T) {
	broken := NewKnowledgeStore(closedDB(t))
	ctx := context.Background()
	if _, _, err := broken.List(ctx, knowledge.Query{}); err == nil {
		t.Fatal("List on a closed pool succeeded")
	}
	if _, err := broken.Add(ctx, &knowledge.Knowledge{AgentID: "a", ChunkText: "x"}); err == nil {
		t.Fatal("Add on a closed pool succeeded")
	}
	if _, err := broken.Corpus(ctx, "a", "o"); err == nil {
		t.Fatal("Corpus on a closed pool succeeded")
	}
	if _, err := broken.CorpusStats(ctx, "a", "o", "id"); err == nil {
		t.Fatal("CorpusStats on a closed pool succeeded")
	}
	if _, err := broken.Delete(ctx, "id", "o"); err == nil {
		t.Fatal("Delete on a closed pool succeeded")
	}
}

// Corpus narrows its query to the exact agent and owner; a database that
// refuses that read must surface the error rather than returning an empty
// corpus, which the injector would silently treat as "nothing to add".
func TestKnowledgeStoreCorpusReportsAQueryFault(t *testing.T) {
	db := openGovernanceDB(t)
	store := NewKnowledgeStore(db)
	expectStatementFault(t, db, "query", 1, func() error {
		_, err := store.Corpus(context.Background(), uniqueName("knw-fault"), "")
		return err
	})
}

// Corpus belongs to the agent's owner. It must never fall back to "every
// owner's chunks" when the corpus owner is empty, and Delete must not remove a
// row the caller does not own.
func TestKnowledgeStoreCorpusAndDeleteAreOwnerExact(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewKnowledgeStore(db)
	agent := uniqueName("knw-corpus")
	owner := uniqueName("knw-owner")
	stranger := uniqueName("knw-stranger")
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM knowledge WHERE agent_id = ?`, agent).Error })

	mine, err := store.Add(ctx, &knowledge.Knowledge{AgentID: agent, OwnerID: owner, ChunkText: "mine"})
	if err != nil {
		t.Fatalf("Add mine: %v", err)
	}
	instance, err := store.Add(ctx, &knowledge.Knowledge{AgentID: agent, OwnerID: "", ChunkText: "instance"})
	if err != nil {
		t.Fatalf("Add instance: %v", err)
	}
	theirs, err := store.Add(ctx, &knowledge.Knowledge{AgentID: agent, OwnerID: stranger, ChunkText: "theirs"})
	if err != nil {
		t.Fatalf("Add theirs: %v", err)
	}

	got, err := store.Corpus(ctx, agent, owner)
	if err != nil {
		t.Fatalf("Corpus owner: %v", err)
	}
	if len(got) != 1 || got[0].ID != mine.ID {
		t.Fatalf("Corpus owner = %+v, want only %s", got, mine.ID)
	}

	empty, err := store.Corpus(ctx, agent, "")
	if err != nil {
		t.Fatalf("Corpus instance: %v", err)
	}
	if len(empty) != 1 || empty[0].ID != instance.ID {
		t.Fatalf("Corpus instance = %+v, want only %s (never the other owners)", empty, instance.ID)
	}

	if removed, err := store.Delete(ctx, theirs.ID, owner); err != nil || removed {
		t.Fatalf("Delete another owner's row = %v, %v; want false, nil", removed, err)
	}
	if removed, err := store.Delete(ctx, mine.ID, owner); err != nil || !removed {
		t.Fatalf("Delete own row = %v, %v; want true, nil", removed, err)
	}
	if again, err := store.Delete(ctx, mine.ID, owner); err != nil || again {
		t.Fatalf("Delete a missing row = %v, %v; want false, nil", again, err)
	}
}

// The injector consumes a corpus newest first and the ingest answer reports the
// position that order gives a chunk, so the store is the single definition of
// the order: an exhausted budget drops the rows at the end of this list.
func TestKnowledgeStoreCorpusIsNewestFirst(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewKnowledgeStore(db)
	agent := uniqueName("knw-order")
	owner := uniqueName("knw-owner")
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM knowledge WHERE agent_id = ?`, agent).Error })

	for _, text := range []string{"oldest", "middle", "newest"} {
		if _, err := store.Add(ctx, &knowledge.Knowledge{AgentID: agent, OwnerID: owner, ChunkText: text}); err != nil {
			t.Fatalf("Add %s: %v", text, err)
		}
	}
	got, err := store.Corpus(ctx, agent, owner)
	if err != nil {
		t.Fatalf("Corpus: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("Corpus = %d rows, want 3", len(got))
	}
	for i, want := range []string{"newest", "middle", "oldest"} {
		if got[i].ChunkText != want {
			t.Fatalf("Corpus[%d] = %q, want %q (order %+v)", i, got[i].ChunkText, want, got)
		}
	}
}

// CorpusStats is what the ingest answer reads instead of the corpus. It must
// report the size and rank of the same corpus Corpus returns — including the
// owner predicate — and keep the count while reporting position 0 for a chunk
// the corpus no longer holds (the row was deleted between the write and the
// read). Otherwise the two fields would describe two different orders.
func TestKnowledgeStoreCorpusStatsMirrorTheCorpusOrder(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewKnowledgeStore(db)
	agent := uniqueName("knw-stats")
	owner := uniqueName("knw-owner")
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM knowledge WHERE agent_id = ?`, agent).Error })

	for _, text := range []string{"oldest", "middle", "newest"} {
		if _, err := store.Add(ctx, &knowledge.Knowledge{AgentID: agent, OwnerID: owner, ChunkText: text}); err != nil {
			t.Fatalf("Add %s: %v", text, err)
		}
	}
	// Another account's chunk belongs to the same agent but not to this corpus.
	if _, err := store.Add(ctx, &knowledge.Knowledge{AgentID: agent, OwnerID: uniqueName("knw-stranger"), ChunkText: "theirs"}); err != nil {
		t.Fatalf("Add stranger: %v", err)
	}

	corpus, err := store.Corpus(ctx, agent, owner)
	if err != nil {
		t.Fatalf("Corpus: %v", err)
	}
	if len(corpus) != 3 {
		t.Fatalf("Corpus = %d rows, want 3 (never the other owner)", len(corpus))
	}
	for i, chunk := range corpus {
		stats, err := store.CorpusStats(ctx, agent, owner, chunk.ID)
		if err != nil {
			t.Fatalf("CorpusStats(%s): %v", chunk.ID, err)
		}
		if stats.Chunks != len(corpus) || stats.Position != i+1 {
			t.Fatalf("CorpusStats(%s) = %d/%d, want %d/%d (same order as Corpus)",
				chunk.ID, stats.Chunks, stats.Position, len(corpus), i+1)
		}
	}

	lost, err := store.CorpusStats(ctx, agent, owner, "knw-missing-"+uniqueID("x"))
	if err != nil {
		t.Fatalf("CorpusStats missing: %v", err)
	}
	if lost.Chunks != 3 || lost.Position != 0 {
		t.Fatalf("missing chunk: chunks/position = %d/%d, want 3/0 (counted corpus, no place)",
			lost.Chunks, lost.Position)
	}
}

// A chunk id from another corpus has no position in this one. The id lookup
// carries the same agent + owner predicate as the ranked rows, so a foreign id
// reads as "not in this corpus" (Position 0) instead of borrowing a rank from
// the rows it would otherwise join to — the corpus count still describes this
// corpus. Both ways of being foreign matter: another account's chunk under the
// same agent, and the same account's chunk under another agent.
func TestKnowledgeStoreCorpusStatsIgnoreForeignChunks(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewKnowledgeStore(db)
	agent := uniqueName("knw-stats-foreign")
	owner := uniqueName("knw-owner")
	otherAgent := uniqueName("knw-stats-elsewhere")
	otherOwner := uniqueName("knw-stranger")
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM knowledge WHERE agent_id IN (?, ?)`, agent, otherAgent).Error
	})

	var mine []*knowledge.Knowledge
	for _, text := range []string{"oldest", "middle", "newest"} {
		chunk, err := store.Add(ctx, &knowledge.Knowledge{AgentID: agent, OwnerID: owner, ChunkText: text})
		if err != nil {
			t.Fatalf("Add %s: %v", text, err)
		}
		mine = append(mine, chunk)
	}
	foreignOwnerChunk, err := store.Add(ctx, &knowledge.Knowledge{
		AgentID: agent, OwnerID: otherOwner, ChunkText: "another account's chunk",
	})
	if err != nil {
		t.Fatalf("Add other owner: %v", err)
	}
	foreignAgentChunk, err := store.Add(ctx, &knowledge.Knowledge{
		AgentID: otherAgent, OwnerID: owner, ChunkText: "another agent's chunk",
	})
	if err != nil {
		t.Fatalf("Add other agent: %v", err)
	}

	for _, foreign := range []*knowledge.Knowledge{foreignOwnerChunk, foreignAgentChunk} {
		stats, err := store.CorpusStats(ctx, agent, owner, foreign.ID)
		if err != nil {
			t.Fatalf("CorpusStats(%s): %v", foreign.ID, err)
		}
		if stats.Chunks != 3 || stats.Position != 0 {
			t.Fatalf("foreign chunk %s: chunks/position = %d/%d, want 3/0 (not in this corpus)",
				foreign.ID, stats.Chunks, stats.Position)
		}
	}

	// The control group: a chunk that really is in the corpus still ranks.
	own, err := store.CorpusStats(ctx, agent, owner, mine[2].ID)
	if err != nil {
		t.Fatalf("CorpusStats(%s): %v", mine[2].ID, err)
	}
	if own.Chunks != 3 || own.Position != 1 {
		t.Fatalf("own chunk: chunks/position = %d/%d, want 3/1", own.Chunks, own.Position)
	}
}

// Two chunks written inside one transaction share created_at (the transaction
// timestamp), so the corpus order — and the position the ingest answer reports —
// only stays deterministic because id breaks the tie. This pins that tiebreak
// on both reads, since Corpus and CorpusStats must not disagree about it.
func TestKnowledgeStoreCorpusStatsBreakTimestampTiesById(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewKnowledgeStore(db)
	agent := uniqueName("knw-tie")
	owner := uniqueName("knw-owner")
	prefix := "knw-" + uniqueID("t") + "-"
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM knowledge WHERE agent_id = ?`, agent).Error })

	stamp := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, suffix := range []string{"a", "b"} {
		if err := db.Exec(
			`INSERT INTO knowledge (id, agent_id, owner_id, chunk_text, source_ref, created_at) VALUES (?, ?, ?, ?, '', ?)`,
			prefix+suffix, agent, owner, suffix, stamp).Error; err != nil {
			t.Fatalf("insert %s: %v", suffix, err)
		}
	}

	corpus, err := store.Corpus(ctx, agent, owner)
	if err != nil {
		t.Fatalf("Corpus: %v", err)
	}
	if len(corpus) != 2 || corpus[0].ID != prefix+"b" || corpus[1].ID != prefix+"a" {
		t.Fatalf("Corpus = %+v, want b then a (id DESC breaks the timestamp tie)", corpus)
	}
	for i, id := range []string{prefix + "b", prefix + "a"} {
		stats, err := store.CorpusStats(ctx, agent, owner, id)
		if err != nil {
			t.Fatalf("CorpusStats(%s): %v", id, err)
		}
		if stats.Chunks != 2 || stats.Position != i+1 {
			t.Fatalf("CorpusStats(%s) = %d/%d, want 2/%d (id DESC tiebreak)", id, stats.Chunks, stats.Position, i+1)
		}
	}
}

// A listing that fails either statement must surface as an error, not as a page
// of the wrong size or a total guessed from a half-read set: the count and the
// window describe the same filtered set and have to answer together.
func TestKnowledgeStoreListReportsQueryFaults(t *testing.T) {
	db := openGovernanceDB(t)
	store := NewKnowledgeStore(db)
	agent := uniqueName("knw-page-fault")
	expectStatementFault(t, db, "query", 1, func() error {
		_, _, err := store.List(context.Background(), knowledge.Query{AgentID: agent})
		return err
	})
	expectStatementFault(t, db, "query", 2, func() error {
		_, _, err := store.List(context.Background(), knowledge.Query{AgentID: agent})
		return err
	})
}

// A corpus read that fails halfway through the answer must surface as an error,
// not as a corpus of the wrong size or a position guessed from a partial scan.
func TestKnowledgeStoreCorpusStatsReportsQueryFaults(t *testing.T) {
	db := openGovernanceDB(t)
	store := NewKnowledgeStore(db)
	agent := uniqueName("knw-stats-fault")
	expectStatementFault(t, db, "query", 1, func() error {
		_, err := store.CorpusStats(context.Background(), agent, "", "knw-none")
		return err
	})
	expectStatementFault(t, db, "row", 1, func() error {
		_, err := store.CorpusStats(context.Background(), agent, "", "knw-none")
		return err
	})
}

// The listing is paged in SQL: one query counts the filtered set, the other
// reads only the window. This pins what a caller depends on — a page is a page
// of the newest-first order (no repeats, no gaps), the total describes the set
// and not the page, an offset past the end is an empty page with that honest
// total, and the id tiebreak keeps a page boundary stable inside one timestamp.
func TestKnowledgeStoreListPagesWithATotal(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewKnowledgeStore(db)
	agent := uniqueName("knw-page")
	owner := uniqueName("knw-owner")
	prefix := "knw-" + uniqueID("p") + "-"
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM knowledge WHERE agent_id = ?`, agent).Error })

	stamp := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	insert := func(id, text string, at time.Time) {
		t.Helper()
		if err := db.Exec(
			`INSERT INTO knowledge (id, agent_id, owner_id, chunk_text, source_ref, created_at) VALUES (?, ?, ?, ?, '', ?)`,
			id, agent, owner, text, at).Error; err != nil {
			t.Fatalf("insert %s: %v", text, err)
		}
	}
	for i, text := range []string{"a", "b", "c", "d", "e"} {
		insert(prefix+text, text, stamp.Add(time.Duration(i)*time.Second))
	}
	// Another account's chunk belongs to the same agent but not to this listing.
	if err := db.Exec(
		`INSERT INTO knowledge (id, agent_id, owner_id, chunk_text, source_ref, created_at) VALUES (?, ?, ?, 'theirs', '', ?)`,
		prefix+"theirs", agent, uniqueName("knw-stranger"), stamp.Add(6*time.Second)).Error; err != nil {
		t.Fatalf("insert stranger: %v", err)
	}

	texts := func(chunks []*knowledge.Knowledge) []string {
		out := make([]string, 0, len(chunks))
		for _, k := range chunks {
			out = append(out, k.ChunkText)
		}
		return out
	}

	first, total, err := store.List(ctx, knowledge.Query{AgentID: agent, OwnerID: owner, Limit: 2})
	if err != nil {
		t.Fatalf("List page one: %v", err)
	}
	if total != 5 || len(first) != 2 || texts(first)[0] != "e" || texts(first)[1] != "d" {
		t.Fatalf("page one = %v of %d, want [e d] of 5", texts(first), total)
	}

	second, total, err := store.List(ctx, knowledge.Query{AgentID: agent, OwnerID: owner, Limit: 2, Offset: 2})
	if err != nil {
		t.Fatalf("List page two: %v", err)
	}
	if total != 5 || texts(second)[0] != "c" || texts(second)[1] != "b" {
		t.Fatalf("page two = %v of %d, want [c b] of 5", texts(second), total)
	}
	for _, got := range second {
		for _, prev := range first {
			if got.ID == prev.ID {
				t.Fatalf("page two repeats %s from page one", got.ID)
			}
		}
	}

	tail, total, err := store.List(ctx, knowledge.Query{AgentID: agent, OwnerID: owner, Limit: 2, Offset: 4})
	if err != nil {
		t.Fatalf("List tail: %v", err)
	}
	if total != 5 || len(tail) != 1 || tail[0].ChunkText != "a" {
		t.Fatalf("tail = %v of %d, want the short [a] of 5", texts(tail), total)
	}

	beyond, total, err := store.List(ctx, knowledge.Query{AgentID: agent, OwnerID: owner, Limit: 2, Offset: 99})
	if err != nil {
		t.Fatalf("List past the end: %v", err)
	}
	if total != 5 || beyond == nil || len(beyond) != 0 {
		t.Fatalf("past the end = %v of %d, want [] of 5", texts(beyond), total)
	}

	// No limit is the pre-paging answer: every row of the set, still counted.
	all, total, err := store.List(ctx, knowledge.Query{AgentID: agent, OwnerID: owner})
	if err != nil {
		t.Fatalf("List all: %v", err)
	}
	if total != 5 || len(all) != 5 {
		t.Fatalf("unpaged = %v of %d, want 5 of 5", texts(all), total)
	}

	// Two rows written inside one transaction share created_at; id DESC decides,
	// and a page boundary must fall on the same side of the tie every time.
	insert(prefix+"x", "x", stamp.Add(10*time.Second))
	insert(prefix+"y", "y", stamp.Add(10*time.Second))
	tie, total, err := store.List(ctx, knowledge.Query{AgentID: agent, OwnerID: owner, Limit: 2})
	if err != nil {
		t.Fatalf("List tie: %v", err)
	}
	if total != 7 || texts(tie)[0] != "y" || texts(tie)[1] != "x" {
		t.Fatalf("tie page = %v of %d, want [y x] of 7 (id DESC)", texts(tie), total)
	}
	across, total, err := store.List(ctx, knowledge.Query{AgentID: agent, OwnerID: owner, Limit: 1, Offset: 1})
	if err != nil {
		t.Fatalf("List across the tie: %v", err)
	}
	if total != 7 || len(across) != 1 || across[0].ChunkText != "x" {
		t.Fatalf("across the tie = %v of %d, want [x] of 7", texts(across), total)
	}
}
