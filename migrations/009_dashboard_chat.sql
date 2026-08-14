-- Holds the OpenAI-format agent transcript (user/assistant/tool messages) for
-- the per-dashboard chat assistant, e.g.
-- [{"role":"user","content":"..."},{"role":"assistant","tool_calls":[...]},...].
-- The system prompt is rebuilt per request from the live form state plus the
-- selected database's schema, so it is never stored here — only the
-- client-side transcript and tool results are persisted.
ALTER TABLE dashboards ADD COLUMN chat jsonb NOT NULL DEFAULT '[]'::jsonb;
