-- Agent chat transcripts for APIs. llm_messages already belonged to exactly
-- one of a dashboard or a script (015); an api is the third owner. Same shape
-- and same replace-whole-transcript save (see getChat/putChat in
-- internal/server/agent.go).

ALTER TABLE llm_messages ADD COLUMN api_id bigint REFERENCES apis(id) ON DELETE CASCADE;

ALTER TABLE llm_messages DROP CONSTRAINT llm_messages_one_owner;
ALTER TABLE llm_messages ADD CONSTRAINT llm_messages_one_owner
    CHECK ((dashboard_id IS NOT NULL)::int
         + (script_id IS NOT NULL)::int
         + (api_id IS NOT NULL)::int = 1);

CREATE INDEX idx_llm_messages_api_id ON llm_messages(api_id);
