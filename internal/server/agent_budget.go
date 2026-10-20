package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
)

// agentBudgetUSD is what one free user's agent may spend, in total, across
// every thread they ever had. It is a lifetime cap, not a monthly one: there
// is no billing, so nothing would pay for a budget that refills. An account
// whose users.plan is 'paid' has no cap (its spend is still recorded).
const agentBudgetUSD = 5.0

// errAgentBudget ends a turn, or refuses one, once the user's spend has
// reached agentBudgetUSD.
var errAgentBudget = fmt.Errorf("the agent's budget of $%.2f for this account is used up", agentBudgetUSD)

// agentSpend is what userID's agent has cost so far, in USD, and whether
// the account is on the paid plan, which has no budget.
func (s *Server) agentSpend(ctx context.Context, userID int64) (spent float64, paid bool, err error) {
	err = s.db.QueryRow(ctx, `
		SELECT COALESCE((SELECT SUM(cost_usd) FROM agent_usage WHERE user_id = u.id), 0)::float8,
		       u.plan = 'paid'
		FROM users u WHERE u.id = $1
	`, userID).Scan(&spent, &paid)
	return spent, paid, err
}

// checkAgentBudget fails with errAgentBudget once a free userID has spent
// the budget. It is checked before every LLM round, so one turn overshoots
// by at most the round in flight.
func (s *Server) checkAgentBudget(ctx context.Context, userID int64) error {
	spent, paid, err := s.agentSpend(ctx, userID)
	if err != nil {
		return err
	}
	if !paid && spent >= agentBudgetUSD {
		return errAgentBudget
	}
	return nil
}

// recordAgentUsage charges one LLM call to userID.
func (s *Server) recordAgentUsage(ctx context.Context, userID, threadID int64, u chatUsage) error {
	if u.CostUSD == nil {
		return errors.New("agent usage without a cost")
	}
	var thread *int64
	if threadID > 0 {
		thread = &threadID
	}
	_, err := s.db.Exec(ctx, `
		INSERT INTO agent_usage (user_id, thread_id, model, prompt_tokens, completion_tokens, cost_usd)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, userID, thread, os.Getenv("AGENT_MODEL"), u.PromptTokens, u.CompletionTokens, *u.CostUSD)
	return err
}

// agentUsage handles GET /api/agent/usage → {spentUsd, budgetUsd}, with
// budgetUsd null on the paid plan.
func (s *Server) agentUsage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	spent, paid, err := s.agentSpend(r.Context(), currentUser(r).ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	var budget any = agentBudgetUSD
	if paid {
		budget = nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"spentUsd": spent, "budgetUsd": budget})
}
