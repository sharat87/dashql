package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"dashql/migrations"
)

// --- test setup ------------------------------------------------------------

// newTestAgentServer connects to the config DB (DB_URL), ensures migrations are
// applied, and returns a Server backed by it. Skips when DB_URL is unset so the
// package still builds/tests without a database.
func newTestAgentServer(t *testing.T) *Server {
	t.Helper()
	url := os.Getenv("DB_URL")
	if url == "" {
		t.Skip("DB_URL not set; skipping DB-backed test")
	}
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatalf("connect to DB: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := migrations.Run(pool); err != nil {
		t.Fatalf("run migrations: %v", err)
	}
	return New(pool)
}

// insertTestDatabase inserts a throwaway configured database row and returns
// its id (dashboards require a NOT NULL database_id reference). The row is
// deleted on test cleanup.
func insertTestDatabase(t *testing.T, s *Server) int64 {
	t.Helper()
	var id int64
	err := s.db.QueryRow(context.Background(), `
		INSERT INTO databases (title, host, port, database, "user")
		VALUES ('Agent test DB', 'localhost', 5432, 'dashql', 'postgres')
		RETURNING id
	`).Scan(&id)
	if err != nil {
		t.Fatalf("insert database: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DELETE FROM databases WHERE id = $1`, id)
	})
	return id
}

// insertTestDashboard inserts a dashboard with an optional stored chat JSON.
// The row is deleted on test cleanup. The dashboards table has no ON DELETE
// CASCADE to its database, so this must run before the database's cleanup —
// registering it here (after insertTestDatabase) does exactly that, since
// t.Cleanup runs LIFO.
func insertTestDashboard(t *testing.T, s *Server, dbID int64, chatJSON string) int64 {
	t.Helper()
	var id int64
	err := s.db.QueryRow(context.Background(), `
		INSERT INTO dashboards (title, description, sql, params, database_id, chat)
		VALUES ('Agent test', '', 'SELECT 1', '[]'::jsonb, $1, $2::jsonb)
		RETURNING id
	`, dbID, chatJSON).Scan(&id)
	if err != nil {
		t.Fatalf("insert dashboard: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DELETE FROM dashboards WHERE id = $1`, id)
	})
	return id
}

// --- POST /api/agent/chat validation ---------------------------------------

func TestAgentChatValidation(t *testing.T) {
	s := newTestAgentServer(t)

	cases := []struct {
		name    string
		payload string
	}{
		{"empty messages", `{"messages":[],"form":{"title":"t","databaseId":0}}`},
		{"bad role", `{"messages":[{"role":"wizard","content":"hi"}],"form":{"title":"t","databaseId":0}}`},
		{"user no content", `{"messages":[{"role":"user"}],"form":{"title":"t","databaseId":0}}`},
		{"assistant empty", `{"messages":[{"role":"assistant"}],"form":{"title":"t","databaseId":0}}`},
		{"tool missing id", `{"messages":[{"role":"tool","content":"x"}],"form":{"title":"t","databaseId":0}}`},
		{"missing form", `{"messages":[{"role":"user","content":"hi"}]}`},
		{"malformed json", `{not json`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/agent/chat", strings.NewReader(tc.payload))
			s.agentChat(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("code = %d, want 400; body=%s", rec.Code, rec.Body.String())
			}
			var out struct {
				Error string `json:"error"`
			}
			if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			if out.Error == "" {
				t.Fatalf("expected an error message")
			}
		})
	}
}

func TestAgentChatFormWithoutDatabaseIsValid(t *testing.T) {
	// DEEPINFRA_API_KEY is unset in tests, so a well-formed request that passes
	// validation must reach the key check (500) — proving it was not tripped up
	// by the missing/zero databaseId (which is valid), and no network call was
	// attempted.
	s := newTestAgentServer(t)
	t.Setenv("DEEPINFRA_API_KEY", "")
	rec := httptest.NewRecorder()
	payload := `{"messages":[{"role":"user","content":"hi"}],"form":{"title":"t"}}`
	req := httptest.NewRequest(http.MethodPost, "/api/agent/chat", strings.NewReader(payload))
	s.agentChat(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500 (reached key check, not 400); body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "DEEPINFRA_API_KEY") {
		t.Fatalf("body should mention missing key, got %s", rec.Body.String())
	}
}

// --- GET/PUT chat roundtrip ------------------------------------------------

func TestChatRoundtrip(t *testing.T) {
	s := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s)
	id := insertTestDashboard(t, s, dbID, `[]`)

	transcript := `[
		{"role":"user","content":"add a level param"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"set_sql","arguments":"{\"sql\":\"SELECT * FROM t WHERE level=$level\"}"}}]},
		{"role":"tool","tool_call_id":"call_1","name":"set_sql","content":"ok"}
	]`

	chatPath := "/api/dashboards/" + strconv.FormatInt(id, 10) + "/chat"

	rec := httptest.NewRecorder()
	preq := httptest.NewRequest(http.MethodPut, chatPath, strings.NewReader(`{"messages":`+transcript+`}`))
	s.putDashboardChat(rec, preq)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	grec := httptest.NewRecorder()
	greq := httptest.NewRequest(http.MethodGet, chatPath, nil)
	s.getDashboardChat(grec, greq)
	if grec.Code != http.StatusOK {
		t.Fatalf("GET code = %d, want 200; body=%s", grec.Code, grec.Body.String())
	}
	var got struct {
		Messages []ChatMessage `json:"messages"`
	}
	if err := json.Unmarshal(grec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode GET body: %v", err)
	}
	var want []ChatMessage
	if err := json.Unmarshal([]byte(transcript), &want); err != nil {
		t.Fatalf("decode want: %v", err)
	}
	gotB, _ := json.Marshal(got.Messages)
	wantB, _ := json.Marshal(want)
	if string(gotB) != string(wantB) {
		t.Errorf("transcript not echoed exactly:\n got  %s\n want %s", gotB, wantB)
	}

	// A dashboard with no transcript returns [] (not null).
	empty := insertTestDashboard(t, s, dbID, `[]`)
	erec := httptest.NewRecorder()
	ereq := httptest.NewRequest(http.MethodGet, "/api/dashboards/"+strconv.FormatInt(empty, 10)+"/chat", nil)
	s.getDashboardChat(erec, ereq)
	if erec.Code != http.StatusOK {
		t.Fatalf("GET empty code = %d", erec.Code)
	}
	var e struct {
		Messages []ChatMessage `json:"messages"`
	}
	if err := json.Unmarshal(erec.Body.Bytes(), &e); err != nil {
		t.Fatalf("decode empty: %v", err)
	}
	if e.Messages == nil || len(e.Messages) != 0 {
		t.Errorf("empty transcript should be [], got %#v", e.Messages)
	}
}

func TestChatPutMissingDashboard(t *testing.T) {
	s := newTestAgentServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/dashboards/99999999/chat",
		strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`))
	s.putDashboardChat(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("code = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
}

func TestChatGetMissingDashboard(t *testing.T) {
	s := newTestAgentServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/dashboards/99999999/chat", nil)
	s.getDashboardChat(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("code = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
}

// --- chat column isolation -------------------------------------------------

// TestChatNotClobberedByUpdate verifies updateDashboard leaves the stored chat
// column untouched: an edit to the dashboard's form must not wipe its history.
func TestChatNotClobberedByUpdate(t *testing.T) {
	s := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s)
	transcript := `[{"role":"user","content":"original transcript"}]`
	id := insertTestDashboard(t, s, dbID, transcript)

	rec := httptest.NewRecorder()
	body := fmt.Sprintf(`{"title":"New title","description":"","sql":"SELECT 42","params":[],"databaseId":%d}`, dbID)
	req := httptest.NewRequest(http.MethodPut, "/api/dashboards/"+strconv.FormatInt(id, 10), strings.NewReader(body))
	s.updateDashboard(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("update code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	var chat []ChatMessage
	err := s.db.QueryRow(context.Background(),
		`SELECT chat FROM dashboards WHERE id = $1`, id).Scan(&chat)
	if err != nil {
		t.Fatalf("read chat: %v", err)
	}
	if len(chat) != 1 || chat[0].Role != "user" || chat[0].Content == nil || *chat[0].Content != "original transcript" {
		t.Errorf("chat was clobbered by updateDashboard: %#v", chat)
	}
}
