package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
)

// TestAgentBudget pins the cap: every round is charged to the user, and a
// user whose spend has reached agentBudgetUSD gets no further LLM call.
func TestAgentBudget(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	tg := &threadTarget{s: s, userID: uid}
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
	spent, err := s.agentSpend(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	if spent != 0.0021 {
		t.Fatalf("spent %v after one call, want 0.0021", spent)
	}

	if _, err := s.db.Exec(ctx, `INSERT INTO agent_usage (user_id, model, prompt_tokens, completion_tokens, cost_usd) VALUES ($1, 'test', 0, 0, $2)`,
		uid, agentBudgetUSD); err != nil {
		t.Fatal(err)
	}
	_, err = runAgentTurn(ctx, tg, start, nil, func(string) {}, func([]ChatMessage) error { return nil })
	if !errors.Is(err, errAgentBudget) {
		t.Fatalf("got %v, want errAgentBudget", err)
	}
	if asked.Load() != 1 {
		t.Fatalf("model asked %d times, want 1 (none past the budget)", asked.Load())
	}
}
