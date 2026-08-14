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

// insertTestDashboard inserts a throwaway dashboard (no transcript — its
// llm_messages rows cascade away with it). The row is deleted on test cleanup.
// The dashboards table has no ON DELETE CASCADE to its database, so this must
// run before the database's cleanup — registering it here (after
// insertTestDatabase) does exactly that, since t.Cleanup runs LIFO.
func insertTestDashboard(t *testing.T, s *Server, dbID int64) int64 {
	t.Helper()
	var id int64
	err := s.db.QueryRow(context.Background(), `
		INSERT INTO dashboards (title, description, sql, params, database_id)
		VALUES ('Agent test', '', 'SELECT 1', '[]'::jsonb, $1)
		RETURNING id
	`, dbID).Scan(&id)
	if err != nil {
		t.Fatalf("insert dashboard: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DELETE FROM dashboards WHERE id = $1`, id)
	})
	return id
}

// --- ephemeral context append -----------------------------------------------

// TestAppendEphemeralContext verifies the snapshot is appended to the last
// message (whether it's a user message or a mid-turn tool result) on a copy,
// so neither the caller's slice nor the stored transcript is ever mutated.
func TestAppendEphemeralContext(t *testing.T) {
	suffix := "\n\n# DATABASE SCHEMA\n..."
	userMsg := ChatMessage{Role: "user", Content: ptr("make a level param")}
	assistantMsg := ChatMessage{
		Role:      "assistant",
		Content:   ptr("ok"),
		ToolCalls: []ChatToolCall{{ID: "call_1", Type: "function", Function: ChatFunction{Name: "set_title", Arguments: `{"title":"X"}`}}},
	}
	toolMsg := ChatMessage{Role: "tool", ToolCallID: "call_1", Name: "set_title", Content: ptr("ok")}

	// Last message is a user message.
	got := appendEphemeralContext([]ChatMessage{userMsg}, suffix)
	if len(got) != 1 || got[0].Content == nil || *got[0].Content != "make a level param"+suffix {
		t.Fatalf("user-append wrong: %#v", got)
	}
	if *userMsg.Content != "make a level param" {
		t.Fatalf("input user message was mutated: %q", *userMsg.Content)
	}

	// Last message is a mid-turn tool result (the common continuation case).
	turn := []ChatMessage{userMsg, assistantMsg, toolMsg}
	got = appendEphemeralContext(turn, suffix)
	if len(got) != 3 {
		t.Fatalf("length = %d, want 3", len(got))
	}
	if got[2].Role != "tool" || *got[2].Content != "ok"+suffix {
		t.Fatalf("tool-append wrong: %#v", got[2])
	}
	// The user and assistant messages are untouched copies.
	if *got[0].Content != "make a level param" || got[1].ToolCalls[0].ID != "call_1" {
		t.Fatalf("earlier messages were altered: %#v", got[:2])
	}
	// The original slice is untouched.
	if *toolMsg.Content != "ok" {
		t.Fatalf("input tool message was mutated: %q", *toolMsg.Content)
	}

	// Empty transcript is returned as-is.
	if empty := appendEphemeralContext([]ChatMessage{}, suffix); len(empty) != 0 {
		t.Fatalf("empty should stay empty, got %d", len(empty))
	}
}

func ptr(s string) *string { return &s }

// --- tool execution (pure, no DB needed) -----------------------------------

// TestMergeAgentParams verifies placeholder re-derivation preserves param
// metadata by name: new placeholders become optional text, surviving params
// keep their type/required/default, and dropped placeholders disappear.
func TestMergeAgentParams(t *testing.T) {
	existing := []agentParam{
		{Name: "level", Type: "number", Required: true, Default: "3"},
		{Name: "gone", Type: "text"},
	}
	got := mergeAgentParams("SELECT * FROM t WHERE level = $level AND name = $name", existing)
	want := []agentParam{
		{Name: "level", Type: "number", Required: true, Default: "3"},
		{Name: "name", Type: "text"},
	}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d; got %#v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("param %d: got %#v, want %#v", i, got[i], want[i])
		}
	}
}

// newToolCall builds a ChatToolCall for a named tool with a JSON argument body.
func newToolCall(name, argsJSON string) ChatToolCall {
	return ChatToolCall{
		ID:   "call_1",
		Type: "function",
		Function: ChatFunction{
			Name:      name,
			Arguments: argsJSON,
		},
	}
}

// TestExecuteToolNoDatabaseRefusesSQLEdits verifies the decision-1b behavior:
// with no database selected, set_sql and replace_in_sql refuse to apply and
// report a clear error, and the form's SQL is left untouched. No DB is needed
// because the check happens before any verification.
func TestExecuteToolNoDatabaseRefusesSQLEdits(t *testing.T) {
	s := &Server{} // no db — the no-database path never touches it

	form := &agentForm{SQL: "SELECT 1", DatabaseID: 0}

	res := s.executeTool(context.Background(), form, newToolCall("set_sql", `{"sql":"SELECT * FROM nope"}`))
	if !strings.Contains(res, "no database selected") {
		t.Fatalf("set_sql no-DB: got %q", res)
	}
	if form.SQL != "SELECT 1" {
		t.Fatalf("set_sql should not have applied, SQL = %q", form.SQL)
	}

	form = &agentForm{SQL: "SELECT 1", DatabaseID: 0}
	res = s.executeTool(context.Background(), form, newToolCall("replace_in_sql", `{"old":"1","new":"42"}`))
	if !strings.Contains(res, "no database selected") {
		t.Fatalf("replace_in_sql no-DB: got %q", res)
	}
	if form.SQL != "SELECT 1" {
		t.Fatalf("replace_in_sql should not have applied, SQL = %q", form.SQL)
	}
}

// TestExecuteToolNonSQL verifies the tools that don't touch a database apply to
// the form and return "ok": title, description, and param metadata.
func TestExecuteToolNonSQL(t *testing.T) {
	s := &Server{}
	form := &agentForm{
		Title:       "",
		Description: "",
		Params:      []agentParam{{Name: "level", Type: "text"}},
	}

	if res := s.executeTool(context.Background(), form, newToolCall("set_title", `{"title":"My dash"}`)); res != "ok" {
		t.Fatalf("set_title: %q", res)
	}
	if form.Title != "My dash" {
		t.Fatalf("title = %q", form.Title)
	}

	if res := s.executeTool(context.Background(), form, newToolCall("set_description", `{"description":"desc"}`)); res != "ok" {
		t.Fatalf("set_description: %q", res)
	}
	if form.Description != "desc" {
		t.Fatalf("description = %q", form.Description)
	}

	if res := s.executeTool(context.Background(), form, newToolCall("set_param", `{"name":"level","type":"number","required":true,"default":"7"}`)); res != "ok" {
		t.Fatalf("set_param: %q", res)
	}
	if form.Params[0].Type != "number" || !form.Params[0].Required || form.Params[0].Default != "7" {
		t.Fatalf("param not updated: %#v", form.Params[0])
	}

	if res := s.executeTool(context.Background(), form, newToolCall("set_param", `{"name":"missing","type":"text"}`)); !strings.Contains(res, "no param named") {
		t.Fatalf("set_param unknown: %q", res)
	}
}

// TestExecuteToolErrors verifies the tool rejection paths that don't need a DB:
// malformed args, unknown tools, and replace_in_sql's exact-once guarantee.
func TestExecuteToolErrors(t *testing.T) {
	s := &Server{}
	form := &agentForm{SQL: "SELECT a, a FROM t", DatabaseID: 1}

	if res := s.executeTool(context.Background(), form, newToolCall("set_sql", `not json`)); !strings.Contains(res, "invalid arguments") {
		t.Fatalf("malformed args: %q", res)
	}
	if res := s.executeTool(context.Background(), form, newToolCall("bogus_tool", `{}`)); !strings.Contains(res, "unknown tool") {
		t.Fatalf("unknown tool: %q", res)
	}
	if res := s.executeTool(context.Background(), form, newToolCall("replace_in_sql", `{"old":"a","new":"b"}`)); !strings.Contains(res, "appears more than once") {
		t.Fatalf("replace multi-match: %q", res)
	}
	if res := s.executeTool(context.Background(), form, newToolCall("replace_in_sql", `{"old":"zzz","new":"b"}`)); !strings.Contains(res, "not found") {
		t.Fatalf("replace no-match: %q", res)
	}
	// SQL untouched by all the above.
	if form.SQL != "SELECT a, a FROM t" {
		t.Fatalf("SQL should be untouched, got %q", form.SQL)
	}
}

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
	id := insertTestDashboard(t, s, dbID)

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
	empty := insertTestDashboard(t, s, dbID)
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
// transcript untouched: an edit to the dashboard's form must not wipe its
// history. History now lives in llm_messages (a separate table), so this also
// confirms dashboard updates never touch it.
func TestChatNotClobberedByUpdate(t *testing.T) {
	s := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s)
	id := insertTestDashboard(t, s, dbID)

	// Seed a transcript through the PUT endpoint, then update the dashboard's
	// form fields, and verify the transcript still reads back intact.
	transcript := `{"messages":[{"role":"user","content":"original transcript"}]}`
	preq := httptest.NewRequest(http.MethodPut,
		"/api/dashboards/"+strconv.FormatInt(id, 10)+"/chat",
		strings.NewReader(transcript))
	prec := httptest.NewRecorder()
	s.putDashboardChat(prec, preq)
	if prec.Code != http.StatusOK {
		t.Fatalf("seed PUT code = %d, want 200; body=%s", prec.Code, prec.Body.String())
	}

	rec := httptest.NewRecorder()
	body := fmt.Sprintf(`{"title":"New title","description":"","sql":"SELECT 42","params":[],"databaseId":%d}`, dbID)
	req := httptest.NewRequest(http.MethodPut, "/api/dashboards/"+strconv.FormatInt(id, 10), strings.NewReader(body))
	s.updateDashboard(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("update code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	grec := httptest.NewRecorder()
	greq := httptest.NewRequest(http.MethodGet,
		"/api/dashboards/"+strconv.FormatInt(id, 10)+"/chat", nil)
	s.getDashboardChat(grec, greq)
	if grec.Code != http.StatusOK {
		t.Fatalf("GET code = %d; body=%s", grec.Code, grec.Body.String())
	}
	var got struct {
		Messages []ChatMessage `json:"messages"`
	}
	if err := json.Unmarshal(grec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.Messages) != 1 ||
		got.Messages[0].Role != "user" ||
		got.Messages[0].Content == nil ||
		*got.Messages[0].Content != "original transcript" {
		t.Errorf("chat was clobbered by updateDashboard: %#v", got.Messages)
	}
}

// TestChatMessagesCascadeDelete verifies deleting a dashboard removes its
// llm_messages rows via the ON DELETE CASCADE FK — so no orphan transcript
// survives a dashboard.
func TestChatMessagesCascadeDelete(t *testing.T) {
	s := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s)
	id := insertTestDashboard(t, s, dbID)

	transcript := `{"messages":[{"role":"user","content":"a"},{"role":"assistant","content":"b"}]}`
	preq := httptest.NewRequest(http.MethodPut,
		"/api/dashboards/"+strconv.FormatInt(id, 10)+"/chat",
		strings.NewReader(transcript))
	prec := httptest.NewRecorder()
	s.putDashboardChat(prec, preq)
	if prec.Code != http.StatusOK {
		t.Fatalf("seed PUT code = %d; body=%s", prec.Code, prec.Body.String())
	}

	dreq := httptest.NewRequest(http.MethodDelete,
		"/api/dashboards/"+strconv.FormatInt(id, 10), nil)
	drec := httptest.NewRecorder()
	s.deleteDashboard(drec, dreq)
	if drec.Code != http.StatusOK {
		t.Fatalf("delete code = %d; body=%s", drec.Code, drec.Body.String())
	}

	var n int
	err := s.db.QueryRow(context.Background(),
		`SELECT count(*) FROM llm_messages WHERE dashboard_id = $1`, id).Scan(&n)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Errorf("expected 0 orphaned llm_messages after delete, got %d", n)
	}
}
