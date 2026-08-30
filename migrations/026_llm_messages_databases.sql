-- Agent chat transcripts for databases. llm_messages belonged to exactly one
-- of a dashboard, a script or an api (022); a database is the fourth owner.
-- Same shape and same replace-whole-transcript save (see getChat/putChat in
-- internal/server/agent.go).

ALTER TABLE llm_messages ADD COLUMN database_id bigint REFERENCES databases(id) ON DELETE CASCADE;

ALTER TABLE llm_messages DROP CONSTRAINT llm_messages_one_owner;
ALTER TABLE llm_messages ADD CONSTRAINT llm_messages_one_owner
    CHECK ((dashboard_id IS NOT NULL)::int
         + (script_id IS NOT NULL)::int
         + (api_id IS NOT NULL)::int
         + (database_id IS NOT NULL)::int = 1);

CREATE INDEX idx_llm_messages_database_id ON llm_messages(database_id);
