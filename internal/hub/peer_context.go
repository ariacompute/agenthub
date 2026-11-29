package hub

import (
	"context"
	"log/slog"
	"strings"
	"time"
)

const (
	// peerContextTTL is how long a remembered conversation survives without
	// being used. Ninety days is longer than any thread stays interesting and
	// shorter than "forever", which is what a table nobody prunes becomes.
	peerContextTTL = 90 * 24 * time.Hour
	// peerPruneInterval bounds how often the sweep runs. The sweep is triggered
	// by a write, so an idle instance never queries for it.
	peerPruneInterval = time.Hour
)

// peerScope reports whether a scope names a conversation worth remembering.
//
// "default" is the bucket every anonymous call shares: caching one context there
// would hand the next caller somebody else's conversation history, which is a
// privacy leak dressed up as a warm start.
func peerScope(scope string) bool {
	scope = strings.TrimSpace(scope)
	return scope != "" && scope != "default"
}

// peerContextFor returns the contextId this conversation already has with the
// resource, or "" when there is none to continue.
func (h *Hub) peerContextFor(ctx context.Context, resourceID, scope string) string {
	if h == nil || h.peerCtx == nil || !peerScope(scope) {
		return ""
	}
	contextID, err := h.peerCtx.Get(ctx, resourceID, scope)
	if err != nil {
		// A cache miss and a broken cache both mean "start a new context".
		slog.Debug("hub: read peer context", "resource", resourceID, "error", err)
		return ""
	}
	return contextID
}

// rememberPeerContext records the conversation the peer assigned, so the next
// turn continues it instead of paying a cold start for a new one.
func (h *Hub) rememberPeerContext(ctx context.Context, resourceID, scope, contextID string) {
	if h == nil || h.peerCtx == nil || !peerScope(scope) || strings.TrimSpace(contextID) == "" {
		return
	}
	if err := h.peerCtx.Upsert(ctx, resourceID, scope, contextID); err != nil {
		slog.Debug("hub: remember peer context", "resource", resourceID, "error", err)
		return
	}
	h.sweepPeerContexts()
}

// forgetPeerContext drops a conversation the peer can no longer serve. Keeping
// it would fail every later turn in that conversation with the same refusal.
func (h *Hub) forgetPeerContext(ctx context.Context, resourceID, scope string) {
	if h == nil || h.peerCtx == nil || !peerScope(scope) {
		return
	}
	if err := h.peerCtx.Delete(ctx, resourceID, scope); err != nil {
		slog.Debug("hub: forget peer context", "resource", resourceID, "error", err)
	}
}

// sweepPeerContexts enforces the retention cap at most once per interval. It
// runs off the request path: a housekeeping delete must not add latency to a
// person's turn.
func (h *Hub) sweepPeerContexts() {
	// The mutex makes the sweep single flight: concurrent writers that all
	// notice the interval has elapsed still produce one delete, and a writer
	// that loses the race must not move the timestamp it did not claim.
	now := time.Now().UnixNano()
	h.peerPruneMu.Lock()
	if now-h.peerPruneAt < int64(peerPruneInterval) {
		h.peerPruneMu.Unlock()
		return
	}
	h.peerPruneAt = now
	h.peerPruneMu.Unlock()
	h.pruneWG.Add(1)
	go func() {
		defer h.pruneWG.Done()
		ctx, cancel := context.WithTimeout(dbCtx(), peerCallTimeout)
		defer cancel()
		rows, err := h.peerCtx.Prune(ctx, peerContextTTL)
		if err != nil {
			slog.Debug("hub: prune peer contexts", "error", err)
			return
		}
		if rows > 0 {
			slog.Info("hub: pruned peer contexts", "rows", rows)
		}
	}()
}
