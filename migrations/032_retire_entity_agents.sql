-- The per-entity agents (dashboard, script, API, database) are retired in
-- favour of the global agent (031): a thread may now carry a *focus* — the
-- entity whose page it was opened from — which is what the edit pages'
-- agent pane uses. Their transcripts go with them: llm_messages belongs to
-- a thread and nothing else.

ALTER TABLE agent_threads ADD COLUMN focus_kind text
    CHECK (focus_kind IN ('dashboard', 'script', 'api', 'database'));
ALTER TABLE agent_threads ADD COLUMN focus_id bigint;
-- A focus is a soft reference: the entity may be deleted and the thread
-- keeps its history (the agent is told the focus is gone). focus_id 0 marks
-- a thread opened from a create page, set once the agent creates the row.
ALTER TABLE agent_threads ADD CONSTRAINT agent_threads_focus
    CHECK ((focus_kind IS NULL) = (focus_id IS NULL));
CREATE INDEX idx_agent_threads_focus ON agent_threads(user_id, focus_kind, focus_id);

DELETE FROM llm_messages WHERE thread_id IS NULL;
ALTER TABLE llm_messages DROP CONSTRAINT llm_messages_one_owner;
ALTER TABLE llm_messages DROP COLUMN dashboard_id;
ALTER TABLE llm_messages DROP COLUMN script_id;
ALTER TABLE llm_messages DROP COLUMN api_id;
ALTER TABLE llm_messages DROP COLUMN database_id;
ALTER TABLE llm_messages ALTER COLUMN thread_id SET NOT NULL;
