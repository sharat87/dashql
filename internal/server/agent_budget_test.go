package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
)

// TestAgentBudget pins the cap: every round is charged to the user, a free
// user whose spend has reached agentBudgetUSD gets no further LLM call, and
// a paid one does.
func TestAgentBudget(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	tg := &threadTarget{s: s, teamID: teamOf(uid), userID: uid}
	t.Setenv("DEEPINFRA_API_KEY", "test")
	t.Setenv("AGENT_MODEL", "test")
	hello := "hi"
	start := []ChatMessage{{Role: "user", Content: &hello}}

	asked := fakeUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, okStream)
	})
	if _, err := runAgentTurn(ctx, tg, start, nil, func(string) {}, func([]ChatMessage) error { return nil }); err != nil {
		t.Fatal(err)
	}
	spent, _, err := s.agentSpend(ctx, teamOf(uid))
	if err != nil {
		t.Fatal(err)
	}
	if spent != 0.0021 {
		t.Fatalf("spent %v after one call, want 0.0021", spent)
	}

	if _, err := s.db.Exec(ctx, `INSERT INTO agent_usage (team_id, model, prompt_tokens, completion_tokens, cost_usd) VALUES ($1, 'test', 0, 0, $2)`,
		teamOf(uid), agentBudgetUSD); err != nil {
		t.Fatal(err)
	}
	_, err = runAgentTurn(ctx, tg, start, nil, func(string) {}, func([]ChatMessage) error { return nil })
	if !errors.Is(err, errAgentBudget) {
		t.Fatalf("got %v, want errAgentBudget", err)
	}
	if asked.Load() != 1 {
		t.Fatalf("model asked %d times, want 1 (none past the budget)", asked.Load())
	}

	// The paid plan has no budget.
	if _, err := s.db.Exec(ctx, `UPDATE teams SET plan = 'paid' WHERE id = $1`, teamOf(uid)); err != nil {
		t.Fatal(err)
	}
	if _, err := runAgentTurn(ctx, tg, start, nil, func(string) {}, func([]ChatMessage) error { return nil }); err != nil {
		t.Fatalf("paid plan: %v", err)
	}
	if asked.Load() != 2 {
		t.Fatalf("model asked %d times, want 2 (the paid turn ran)", asked.Load())
	}
}
