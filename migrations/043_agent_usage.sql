-- What every agent LLM call cost, charged to the user whose turn made it.
-- The per-user budget (agentBudgetUSD, agent_budget.go) is the sum of
-- cost_usd, which is DeepInfra's own estimated_cost for the call. A row per
-- call rather than a running total on users, so the spend can be explained
-- call by call. thread_id goes NULL when the thread is deleted: deleting a
-- conversation does not refund it.
CREATE TABLE agent_usage (
    id bigserial PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    thread_id bigint REFERENCES agent_threads(id) ON DELETE SET NULL,
    model text NOT NULL,
    prompt_tokens bigint NOT NULL,
    completion_tokens bigint NOT NULL,
    cost_usd numeric(12, 6) NOT NULL,
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_agent_usage_user_id ON agent_usage(user_id);

CREATE TRIGGER agent_usage_updated_at
BEFORE UPDATE ON agent_usage
FOR EACH ROW EXECUTE FUNCTION update_updated_at();
