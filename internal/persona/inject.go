// Package persona turns the knowledge a persona binds into prompt context for a
// delegated run.
//
// The corpus is scoped to the owner the run belongs to (the signed-in caller, the
// thread the channel feeds, or the ticket's actor). A run with no owner — an
// anonymous A2A peer, a system webhook — only sees the instance corpus
// (`owner_id = ""`), never another account's chunks. The read runs under the
// system identity inside the store; the exact owner predicate is what keeps that
// read from widening.
package persona

import (
	"context"
	"strings"
	"unicode/utf8"

	"agenthub/internal/identity"
	"agenthub/internal/knowledge"
	"agenthub/internal/registry"
)

// Budgets for injected context.
//
// The prompt travels inside a JSON-RPC message and, on the router path, inside a
// ticket brief. Without a ceiling one corpus could push either past the peer's
// body limit or push the person's instruction out of the brief. The numbers
// mirror the ability-distribution discipline (8 KiB per package, one file
// ceiling) so an operator has one rule to remember.
const (
	maxInjectTotalBytes = 8 << 10 // 8 KiB across every corpus in one prompt
	maxInjectChunkBytes = 2 << 10 // 2 KiB for one chunk
	truncatedMarker     = "\n… (truncated)"
	blockSeparator      = "\n- "
)

// MaxInjectChunkBytes is the per-chunk budget, exported so the ingestion
// surface can tell a writer whether its chunk will be clipped when injected.
const MaxInjectChunkBytes = maxInjectChunkBytes

// Injector prepends the chunks bound by each addressed agent's
// `persona.knowledge_ref`.
type Injector struct {
	reg   *registry.Registry
	store knowledge.Store
}

// New builds an injector over the live registry and the knowledge store. Either
// may be nil: an instance without a corpus injects nothing.
func New(reg *registry.Registry, store knowledge.Store) *Injector {
	return &Injector{reg: reg, store: store}
}

// Enrich returns prompt with the bound corpora prepended.
//
// A missing ref, a missing persona, an unreadable store or an empty corpus adds
// nothing and never blocks the send: context is an enhancement, not a
// precondition for delegation. resourceIDs may repeat the same corpus; it is
// read once.
func (i *Injector) Enrich(ctx context.Context, resourceIDs []string, prompt string) string {
	if i == nil || i.reg == nil || i.store == nil || len(resourceIDs) == 0 {
		return prompt
	}
	seen := make(map[string]bool, len(resourceIDs))
	owner := identity.Owner(ctx)
	var texts []string
	for _, id := range resourceIDs {
		entry, ok := i.reg.Get(id)
		if !ok || entry.Persona == nil {
			continue
		}
		ref := strings.TrimSpace(entry.Persona.KnowledgeRef)
		if ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		chunks, err := i.store.Corpus(ctx, ref, owner)
		if err != nil {
			continue
		}
		for _, chunk := range chunks {
			if chunk == nil {
				continue
			}
			if text := strings.TrimSpace(chunk.ChunkText); text != "" {
				texts = append(texts, text)
			}
		}
	}
	blocks, truncated := compose(texts)
	if len(blocks) == 0 {
		return prompt
	}
	body := strings.Join(blocks, blockSeparator)
	if truncated {
		body += truncatedMarker
	}
	return "Reference context:\n- " + body + "\n\n" + prompt
}

// compose clips the chunks to the budget and reports whether anything was
// dropped. Clipping never splits a multi-byte rune.
//
// A chunk over the per-chunk ceiling is clipped and the loop continues: the
// remainder of the total budget still belongs to the older chunks behind it, so
// one long chunk must not evict them. Only when the budget itself is spent are
// the remaining (oldest) chunks dropped.
func compose(texts []string) ([]string, bool) {
	budget := maxInjectTotalBytes
	blocks := make([]string, 0, len(texts))
	truncated := false
	for _, text := range texts {
		sep := 0
		if len(blocks) > 0 {
			sep = len(blockSeparator)
		}
		if budget <= sep {
			truncated = true
			break
		}
		available := budget - sep
		limit := maxInjectChunkBytes
		if limit > available {
			limit = available
		}
		clipped, cut := clipToRuneBoundary(text, limit)
		if cut {
			truncated = true
		}
		if clipped == "" {
			break
		}
		blocks = append(blocks, clipped)
		budget -= sep + len(clipped)
	}
	return blocks, truncated
}

// clipToRuneBoundary returns at most limit bytes of s, backing off to the start
// of the rune that crosses the limit. The second result reports a cut.
func clipToRuneBoundary(s string, limit int) (string, bool) {
	if limit <= 0 {
		return "", true
	}
	if len(s) <= limit {
		return s, false
	}
	i := limit
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	if i == 0 {
		return "", true
	}
	return s[:i], true
}
