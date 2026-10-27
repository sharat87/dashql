package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestSignupCreatesPersonalTeam: signing up makes the account's personal
// team with the account as its one editor, on the free plan, and that team
// is the one the account's requests act for. Resend is unset, so the
// verification mail fails after the account exists (as signup documents).
// DB-backed.
func TestSignupCreatesPersonalTeam(t *testing.T) {
	s, _ := newTestAgentServer(t)
	ctx := context.Background()
	t.Setenv("RESEND_API_KEY", "")
	email := fmt.Sprintf("signup-%d-%d@example.com", time.Now().UnixNano(), atomic.AddInt64(&testUserSeq, 1))
	rec := httptest.NewRecorder()
	s.signup(rec, httptest.NewRequest(http.MethodPost, "/api/auth/signup",
		strings.NewReader(`{"email":"`+email+`","password":"secret"}`)))
	var uid int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM users WHERE email = $1`, email).Scan(&uid); err != nil {
		t.Fatalf("signup made no user (%d %s): %v", rec.Code, rec.Body.String(), err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid) })

	var teamID int64
	var name, plan, role string
	if err := s.db.QueryRow(ctx, `
		SELECT t.id, t.name, t.plan, m.role FROM teams t JOIN team_members m ON m.team_id = t.id
		WHERE t.personal_user_id = $1 AND m.user_id = $1`, uid).Scan(&teamID, &name, &plan, &role); err != nil {
		t.Fatalf("personal team: %v", err)
	}
	if name != email || plan != "free" || role != "editor" {
		t.Fatalf("personal team = %q %q, member role %q", name, plan, role)
	}
	var members int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM team_members WHERE team_id = $1`, teamID).Scan(&members); err != nil || members != 1 {
		t.Fatalf("members = %d (%v), want 1", members, err)
	}
	if got, err := s.resolveTeam(httptest.NewRequest(http.MethodGet, "/", nil), uid); err != nil || got != teamID {
		t.Fatalf("resolveTeam = %d (%v), want %d", got, err, teamID)
	}
}

// TestTranscriptRecordsSender: a user message keeps who sent it through a
// save and a load (llm_messages.user_id); the other messages carry no one,
// and the sender never reaches what is sent to the model. DB-backed.
func TestTranscriptRecordsSender(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	var id int64
	if err := s.db.QueryRow(ctx, `INSERT INTO agent_threads (team_id, user_id, title) VALUES ($1, $2, 'T') RETURNING id`,
		teamOf(uid), uid).Scan(&id); err != nil {
		t.Fatal(err)
	}
	hi, ok := "hi", "ok"
	if err := s.saveChat(ctx, id, []ChatMessage{
		{Role: "user", Content: &hi, UserID: uid},
		{Role: "assistant", Content: &ok},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.loadChat(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].UserID != uid || got[1].UserID != 0 {
		t.Fatalf("loaded = %+v", got)
	}
	if b, _ := json.Marshal(got[0]); strings.Contains(string(b), fmt.Sprint(uid)) {
		t.Fatalf("the sender leaks into the message JSON: %s", b)
	}
}
