-- What an account is on. 'free' is held to the agent budget
-- (agentBudgetUSD, agent_budget.go); 'paid' is not. There is no billing:
-- the owner sets 'paid' by hand.
ALTER TABLE users ADD COLUMN plan text NOT NULL DEFAULT 'free' CHECK (plan IN ('free', 'paid'));
