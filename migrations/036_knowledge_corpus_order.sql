-- The ingest answer reports how many chunks a corpus holds and where the written
-- chunk sits in it, so the write path needs the corpus counted and ranked, not
-- read back. Both statements filter on agent_id + owner_id and order by
-- created_at DESC, id DESC (the injection order); one composite index in that
-- order serves the count and the rank scan.
CREATE INDEX IF NOT EXISTS idx_knowledge_corpus_order
    ON knowledge (agent_id, owner_id, created_at DESC, id DESC);
