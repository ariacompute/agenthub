package store

import (
	"context"
	"testing"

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

	byAgent, err := store.List(ctx, knowledge.Query{AgentID: agent})
	if err != nil {
		t.Fatalf("List by agent: %v", err)
	}
	if len(byAgent) != 2 {
		t.Fatalf("List by agent = %d rows, want 2", len(byAgent))
	}
	// Newest first: the listing is the console's "recent context" view.
	if byAgent[0].ChunkText != "second" {
		t.Fatalf("List order = %+v", byAgent)
	}

	byOwner, err := store.List(ctx, knowledge.Query{OwnerID: owner})
	if err != nil {
		t.Fatalf("List by owner: %v", err)
	}
	if len(byOwner) != 2 {
		t.Fatalf("List by owner = %d rows, want 2", len(byOwner))
	}

	both, err := store.List(ctx, knowledge.Query{AgentID: agent, OwnerID: owner})
	if err != nil {
		t.Fatalf("List by agent and owner: %v", err)
	}
	if len(both) != 2 {
		t.Fatalf("List by agent and owner = %d rows, want 2", len(both))
	}

	if none, err := store.List(ctx, knowledge.Query{AgentID: agent, OwnerID: uniqueName("stranger")}); err != nil || len(none) != 0 {
		t.Fatalf("List for a stranger = %+v, %v", none, err)
	}

	// No filter is the platform owner's read: every chunk, not nil.
	all, err := store.List(ctx, knowledge.Query{})
	if err != nil {
		t.Fatalf("List all: %v", err)
	}
	if all == nil {
		t.Fatal("List all returned nil; the API renders []")
	}
}

func TestKnowledgeStoreReportsDeadPool(t *testing.T) {
	broken := NewKnowledgeStore(closedDB(t))
	ctx := context.Background()
	if _, err := broken.List(ctx, knowledge.Query{}); err == nil {
		t.Fatal("List on a closed pool succeeded")
	}
	if _, err := broken.Add(ctx, &knowledge.Knowledge{AgentID: "a", ChunkText: "x"}); err == nil {
		t.Fatal("Add on a closed pool succeeded")
	}
	if _, err := broken.Corpus(ctx, "a", "o"); err == nil {
		t.Fatal("Corpus on a closed pool succeeded")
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
