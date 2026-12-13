-- 037_audit_log_task_id.sql
--
-- One AI call reaches an A2A task, and the operations service joins the Agent's
-- session events to it by that task id. It has to live on the audit row of the
-- call itself, so the join is to a single record rather than a heuristic on
-- timestamps.
--
-- A new file, never an edit to 025: migrations are replayed in full at each
-- startup and files that already ran everywhere must not change. Both
-- statements are idempotent for the same reason.
--
-- The append-only trigger installed by 025 refuses UPDATE, DELETE and TRUNCATE;
-- ADD COLUMN is DDL and is unaffected. RLS is a table level policy, so the new
-- column is covered without a policy change. Rows written before this column
-- existed keep the empty default, and the chain digest deliberately leaves an
-- empty task id out (see audit.Canonical), so their hashes still recompute.
ALTER TABLE audit_log ADD COLUMN IF NOT EXISTS task_id TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_audit_log_task ON audit_log (task_id, ts DESC);
