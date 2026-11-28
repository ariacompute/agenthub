-- A2A peer contexts: which conversation a remote agent already runs for us.
--
-- A2A hands out a contextId per conversation. Sending one back continues the
-- same conversation; sending nothing starts a new one. Starting a new one is not
-- free: on a sandboxed harness it pays a container spawn plus an initialise
-- handshake before the first token, and it loses the history the person expects
-- the agent to remember. So the address is remembered per (owner, resource,
-- scope) and reused on the next turn of the same conversation.
--
-- scope is the caller's own conversation key (a thread id, a router ticket).
-- The empty scope is never stored: anonymous work has no conversation to
-- continue, and sharing one context across unrelated callers would leak one
-- person's history into another's turn.
--
-- Rows are a cache, not a record: losing one costs a cold start, nothing more.
-- updated_at is what the lazy sweep uses to drop conversations nobody touched in
-- months.
CREATE TABLE IF NOT EXISTS a2a_peer_contexts (
  owner_id    TEXT NOT NULL DEFAULT '',
  resource_id TEXT NOT NULL,
  scope       TEXT NOT NULL,
  context_id  TEXT NOT NULL,
  updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (owner_id, resource_id, scope)
);

CREATE INDEX IF NOT EXISTS idx_a2a_peer_contexts_updated_at ON a2a_peer_contexts (updated_at);

ALTER TABLE a2a_peer_contexts ENABLE ROW LEVEL SECURITY;
ALTER TABLE a2a_peer_contexts FORCE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS a2a_peer_contexts_owner_access ON a2a_peer_contexts;
CREATE POLICY a2a_peer_contexts_owner_access ON a2a_peer_contexts
  USING (agenthub_row_visible(owner_id))
  WITH CHECK (agenthub_row_visible(owner_id));
