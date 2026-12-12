// Package knowledge defines the domain types and persistence port for the chunks an
// agent may retrieve as context (mock RAG).
//
// The port (Store) is defined here, in the domain package, and implemented in
// internal/store.
package knowledge

import "context"

// Knowledge is one retrieved-or-stored chunk an agent may use as context.
type Knowledge struct {
	ID      string `json:"id"`
	AgentID string `json:"agentId"`
	// OwnerID is the account the chunk belongs to. Empty means the instance
	// wrote it; such a chunk is visible only to the platform owner.
	OwnerID   string `json:"ownerId,omitempty"`
	ChunkText string `json:"chunkText"`
	SourceRef string `json:"sourceRef"`
	CreatedAt string `json:"createdAt"`
}

// Query narrows a listing.
//
// OwnerID is the caller's account. An empty owner means "no restriction", which
// is what the platform owner and an administrator get; every other caller must
// pass its own id, because a chunk is only ever visible to the account that
// stored it. Filtering by AgentID alone was the original leak: it let any
// resources:read holder read every account's retrieval corpus.
//
// Limit and Offset window the result. Limit 0 means "the whole list", which is
// what every caller asked for before the listing was paged, so an old client
// keeps working; the handler bounds a real page and rejects an impossible one.
type Query struct {
	AgentID string
	OwnerID string
	Limit   int
	Offset  int
}

// CorpusStats is the corpus-level answer an ingest reports: how many chunks the
// corpus holds and where the written chunk sits in the newest-first injection
// order. Position is 1-based (1 = newest, injected first) and is 0 when the
// corpus does not contain that chunk — it was deleted between the write and the
// read, or never existed. Chunks stays the corpus count in that case, so a
// caller can tell "readable corpus, chunk gone" (Chunks > 0, Position = 0) apart
// from "corpus not readable at all" (both 0, an error on the read).
type CorpusStats struct {
	Chunks   int
	Position int
}

// Store persists knowledge chunks. Implemented in internal/store.
type Store interface {
	// List returns one page of the filtered listing and the size of the whole
	// filtered set. The order is newest first with the id as a tiebreak — the
	// injection order — so a page boundary is stable and "next" neither repeats
	// nor skips a row. The total describes the set, not the page: it is what
	// lets a caller render "1–25 of 137" and stop asking.
	List(ctx context.Context, q Query) ([]*Knowledge, int, error)
	Add(ctx context.Context, k *Knowledge) (*Knowledge, error)
	// Delete removes one chunk owned by ownerID and reports whether a row was
	// removed. A chunk the caller does not own is not deleted and not revealed.
	Delete(ctx context.Context, id, ownerID string) (bool, error)
	// Corpus returns the chunks bound to one persona corpus.
	//
	// It is scoped to ownerID exactly — including the empty, instance-owned
	// corpus — never "all owners when the owner is empty". Implementations read
	// under the system identity so the corpus of the run's owner is reachable
	// regardless of the caller that delegated it; the exact agent_id + owner_id
	// predicate keeps that read from widening into another account's rows.
	Corpus(ctx context.Context, agentID, ownerID string) ([]*Knowledge, error)
	// CorpusStats reports the size of the same corpus and one chunk's position
	// in it, without loading the chunk text. It uses the same agent + owner
	// predicate and the same newest-first order as Corpus, so the position it
	// reports is the one the injector would consume; the ingest path uses it
	// instead of reading the whole corpus to count rows.
	CorpusStats(ctx context.Context, agentID, ownerID, chunkID string) (CorpusStats, error)
}
