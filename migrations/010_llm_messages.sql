-- Per-message storage for the dashboard Agent chat. The previous design kept
-- the entire OpenAI-format transcript in a single jsonb column on dashboards
-- (added in 009); that made individual messages unqueryable and rewrote the
-- whole blob per save. This replaces it with one row per message: `seq` is the
-- message's position in the transcript, and the row-level pieces map onto the
-- OpenAI message shapes we replay to the LLM:
--   user:      role, content
--   assistant: role, content (NULL when it only emitted tool calls), tool_calls
--   tool:      role, content (the result), tool_call_id, name
-- The transcript is still rewritten as a whole on save (DELETE + INSERT in one
-- transaction — see internal/server/agent.go), so seq is always dense 0..n.
CREATE TABLE IF NOT EXISTS llm_messages (
    id bigserial PRIMARY KEY,
    dashboard_id bigint NOT NULL REFERENCES dashboards(id) ON DELETE CASCADE,
    seq integer NOT NULL,
    role text NOT NULL CHECK (role IN ('user', 'assistant', 'tool')),
    content text,
    tool_calls jsonb,
    tool_call_id text,
    name text,
    created_at timestamptz NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_llm_messages_dashboard_id ON llm_messages(dashboard_id);

-- Carry over any transcripts the jsonb column accumulated while it existed.
INSERT INTO llm_messages (dashboard_id, seq, role, content, tool_calls, tool_call_id, name)
SELECT d.id,
       (e.ord - 1)::integer,
       e.m ->> 'role',
       e.m ->> 'content',
       e.m -> 'tool_calls',
       e.m ->> 'tool_call_id',
       e.m ->> 'name'
FROM dashboards d
CROSS JOIN LATERAL jsonb_array_elements(d.chat) WITH ORDINALITY AS e(m, ord)
WHERE jsonb_typeof(d.chat) = 'array' AND d.chat <> '[]'::jsonb;

ALTER TABLE dashboards DROP COLUMN chat;
