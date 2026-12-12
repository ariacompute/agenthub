package handlers

import (
	"net/http"
	"strings"

	"agenthub/internal/audit"
	"agenthub/internal/httputil"
	"agenthub/internal/identity"
	"agenthub/internal/knowledge"
	"agenthub/internal/persona"
)

// Limits on an ingested chunk. A chunk is prompt context, not a document store:
// the injector budgets 2 KiB per chunk, and accepting megabytes here would only
// make the store pay for rows that can never fit a prompt.
const (
	knowledgeMaxAgentID    = 64
	knowledgeMaxSourceRef  = 256
	knowledgeMaxChunkBytes = 16 << 10
)

type knowledgeCreateBody struct {
	AgentID   string `json:"agentId"`
	ChunkText string `json:"chunkText"`
	SourceRef string `json:"sourceRef"`
}

// knowledgeCreateResponse is the ingestion answer. InjectionTruncated says this
// chunk alone exceeds the per-chunk prompt budget, so a delegated run will see
// only its first 2 KiB. It does not account for the 8 KiB total budget across a
// whole corpus: several individually-short chunks can still be clipped together.
//
// CorpusChunks and InjectionPosition are the corpus-level answer that flag is
// missing. The injector reads a corpus newest first, so a chunk ingested later
// is considered earlier and the oldest chunks are what an exhausted budget
// drops. InjectionPosition is this chunk's 1-based place in that order (1 =
// newest); CorpusChunks is how many chunks the writer's own runs would read.
// Neither promises the chunk reaches a prompt — sizes still decide that — but a
// writer whose position sits past a full budget now has a signal instead of
// silence. Both stay 0 when the corpus cannot be read: the write already
// happened and context never turns a successful ingest into a failure. A corpus
// that reads fine but no longer contains this chunk (it was deleted in between)
// reports CorpusChunks > 0 with InjectionPosition 0: the count is real, the
// place is not.
type knowledgeCreateResponse struct {
	*knowledge.Knowledge
	InjectionTruncated bool `json:"injectionTruncated"`
	CorpusChunks       int  `json:"corpusChunks"`
	InjectionPosition  int  `json:"injectionPosition"`
}

// knowledgeListResponse is the listing answer. It is an object, not the bare
// array the endpoint used to return, because pagination needs a total: without
// one a caller cannot tell "the last page" from "there is more". The keys follow
// /api/resources: chunks is the window, total is the whole filtered set, and
// limit/offset are echoed as parsed (limit 0 = the whole list).
type knowledgeListResponse struct {
	Chunks []*knowledge.Knowledge `json:"chunks"`
	Total  int                    `json:"total"`
	Limit  int                    `json:"limit"`
	Offset int                    `json:"offset"`
}

// handleListKnowledge is the mock RAG retrieval: it returns stored chunks for an
// agent, one page at a time. A real implementation would embed the query and
// rank by similarity.
//
// The owner dimension is mandatory: knowing an agent id is not a licence to read
// everybody's retrieval corpus, which is what filtering by agent alone allowed.
// The platform owner and an administrator (identity without an owner scope) keep
// the cross-account view.
//
// The page is bounded and the count describes the filtered set rather than the
// page; an offset past the end is an empty page, not an error, because the total
// already tells the caller to go back.
func (d Deps) handleListKnowledge(w http.ResponseWriter, r *http.Request) {
	if d.Knowledge == nil {
		httputil.WriteError(w, http.StatusServiceUnavailable, httputil.CodeFeatureUnavailable)
		return
	}
	limit, offset, ok := pageWindow(w, r.URL.Query())
	if !ok {
		return
	}
	chunks, total, err := d.Knowledge.List(r.Context(), knowledge.Query{
		AgentID: r.URL.Query().Get("agentId"),
		OwnerID: identity.Owner(r.Context()),
		Limit:   limit,
		Offset:  offset,
	})
	if err != nil {
		httputil.WriteErr(w, err)
		return
	}
	if chunks == nil {
		// The wire carries [] rather than null: the console maps over it.
		chunks = []*knowledge.Knowledge{}
	}
	httputil.WriteJSON(w, http.StatusOK, knowledgeListResponse{
		Chunks: chunks,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	})
}

// handleCreateKnowledge is the ingestion surface F14.4 was missing: without it
// `knowledge` could only be filled by hand-written SQL, so every persona's
// knowledge_ref resolved to an empty corpus.
//
// The chunk is owned by the caller's row scope: the same `identity.Owner` the
// list endpoint filters on and the injector reads back. For the platform owner
// that scope is the instance corpus (`owner_id = ""`), not a personal bucket the
// owner's own runs could never see.
func (d Deps) handleCreateKnowledge(w http.ResponseWriter, r *http.Request) {
	if d.Knowledge == nil {
		httputil.WriteError(w, http.StatusServiceUnavailable, httputil.CodeFeatureUnavailable)
		return
	}
	var body knowledgeCreateBody
	if err := httputil.Decode(w, r, &body, 1<<20); err != nil {
		httputil.WriteErr(w, err)
		return
	}
	body.AgentID = strings.TrimSpace(body.AgentID)
	body.ChunkText = strings.TrimSpace(body.ChunkText)
	body.SourceRef = strings.TrimSpace(body.SourceRef)
	if body.AgentID == "" || len(body.AgentID) > knowledgeMaxAgentID ||
		body.ChunkText == "" || len(body.ChunkText) > knowledgeMaxChunkBytes ||
		len(body.SourceRef) > knowledgeMaxSourceRef {
		httputil.WriteError(w, http.StatusBadRequest, httputil.CodeKnowledgeInvalid)
		return
	}

	created, err := d.Knowledge.Add(r.Context(), &knowledge.Knowledge{
		AgentID:   body.AgentID,
		OwnerID:   identity.Owner(r.Context()),
		ChunkText: body.ChunkText,
		SourceRef: body.SourceRef,
	})
	if err != nil {
		httputil.WriteErr(w, err)
		return
	}
	if tr := audit.FromContext(r.Context()); tr != nil {
		tr.NoteResource(created.ID, "knowledge")
	}
	response := knowledgeCreateResponse{
		Knowledge:          created,
		InjectionTruncated: len(created.ChunkText) > persona.MaxInjectChunkBytes,
	}
	// The counts are read with the same (agent, owner) scope the injector uses,
	// in the same newest-first order, but as aggregates: reading the corpus back
	// would move every chunk's text on a write whose answer is two integers, and
	// an instance corpus is shared by every writer.
	if stats, err := d.Knowledge.CorpusStats(r.Context(), created.AgentID, identity.Owner(r.Context()), created.ID); err == nil {
		response.CorpusChunks = stats.Chunks
		response.InjectionPosition = stats.Position
	}
	httputil.WriteJSON(w, http.StatusCreated, response)
}

// handleDeleteKnowledge removes one chunk. A row the caller cannot see answers
// 404 exactly as a missing one does, so the answer cannot be used to ask whether
// somebody else's chunk exists. The owner is read with `identity.Owner`, the
// same scope the create wrote, so the platform owner manages the instance corpus
// it can actually see.
func (d Deps) handleDeleteKnowledge(w http.ResponseWriter, r *http.Request) {
	if d.Knowledge == nil {
		httputil.WriteError(w, http.StatusServiceUnavailable, httputil.CodeFeatureUnavailable)
		return
	}
	id := r.PathValue("id")
	removed, err := d.Knowledge.Delete(r.Context(), id, identity.Owner(r.Context()))
	if err != nil {
		httputil.WriteErr(w, err)
		return
	}
	if !removed {
		httputil.WriteError(w, http.StatusNotFound, httputil.CodeKnowledgeNotFound)
		return
	}
	if tr := audit.FromContext(r.Context()); tr != nil {
		tr.NoteResource(id, "knowledge")
	}
	w.WriteHeader(http.StatusNoContent)
}
