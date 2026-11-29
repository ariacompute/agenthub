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
}
