-- Agent chat transcripts for scripts. llm_messages was dashboard-only (one
-- NOT NULL dashboard_id); a row now belongs to exactly one of a dashboard or
-- a script. Same shape and same replace-whole-transcript save otherwise (see
-- getChat/putChat in internal/server/agent.go).

ALTER TABLE llm_messages ALTER COLUMN dashboard_id DROP NOT NULL;
ALTER TABLE llm_messages ADD COLUMN script_id bigint REFERENCES scripts(id) ON DELETE CASCADE;
ALTER TABLE llm_messages ADD CONSTRAINT llm_messages_one_owner
    CHECK ((dashboard_id IS NULL) <> (script_id IS NULL));

CREATE INDEX idx_llm_messages_script_id ON llm_messages(script_id);
