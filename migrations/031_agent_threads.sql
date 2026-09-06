-- Threads for the global agent: one conversation with the assistant that
-- works across the whole workspace (dashboards, scripts, APIs, databases),
-- as opposed to the per-entity transcripts that hang off a row. A thread
-- belongs to a user and is titled from its first message; its messages live
-- in llm_messages like every other transcript, with thread_id as the fifth
-- (and mutually exclusive) owner column.

CREATE TABLE agent_threads (
    id bigserial PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_agent_threads_user_id ON agent_threads(user_id, updated_at DESC);

CREATE TRIGGER agent_threads_updated_at
BEFORE UPDATE ON agent_threads
FOR EACH ROW EXECUTE FUNCTION update_updated_at();

ALTER TABLE llm_messages ADD COLUMN thread_id bigint REFERENCES agent_threads(id) ON DELETE CASCADE;

ALTER TABLE llm_messages DROP CONSTRAINT llm_messages_one_owner;
ALTER TABLE llm_messages ADD CONSTRAINT llm_messages_one_owner
    CHECK ((dashboard_id IS NOT NULL)::int
         + (script_id IS NOT NULL)::int
         + (api_id IS NOT NULL)::int
         + (database_id IS NOT NULL)::int
         + (thread_id IS NOT NULL)::int = 1);

CREATE INDEX idx_llm_messages_thread_id ON llm_messages(thread_id);
