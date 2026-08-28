package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func apiCall(id, name string, args map[string]any) ChatToolCall {
	b, _ := json.Marshal(args)
	return ChatToolCall{ID: id, Type: "function", Function: ChatFunction{Name: name, Arguments: string(b)}}
}

// TestApiTargetExecuteNoDB covers the tool semantics that never reach a
// database: field edits, the write-statement rule, and the two tools that can
// never run on their own.
func TestApiTargetExecuteNoDB(t *testing.T) {
	a := &Api{Name: "log-error", SQL: "INSERT INTO logs (msg) VALUES ($msg)"}
	tg := &apiTarget{a: a}
	ctx := context.Background()

	if r, ch := tg.execute(ctx, apiCall("1", "set_title", map[string]any{"title": " Report an error "})); r != "ok" || !ch || a.Title != "Report an error" {
		t.Fatalf("set_title: %q %v %q", r, ch, a.Title)
	}
	if r, ch := tg.execute(ctx, apiCall("2", "set_title", map[string]any{"title": " "})); ch || !strings.HasPrefix(r, "error") {
		t.Fatalf("blank title should fail: %q %v", r, ch)
	}
	if r, ch := tg.execute(ctx, apiCall("3", "set_description", map[string]any{"description": " what it does "})); r != "ok" || !ch || a.Description != "what it does" {
		t.Fatalf("set_description: %q %v %q", r, ch, a.Description)
	}
	// A SELECT is a dashboard, not an API — rejected before any database is
	// needed, and the SQL is left alone.
	before := a.SQL
	if r, ch := tg.execute(ctx, apiCall("4", "set_sql", map[string]any{"sql": "SELECT 1"})); ch || !strings.Contains(r, "INSERT, UPDATE, or DELETE") || a.SQL != before {
		t.Fatalf("SELECT should be refused: %q %v %q", r, ch, a.SQL)
	}
	if r, ch := tg.execute(ctx, apiCall("5", "set_sql", map[string]any{"sql": "  "})); ch || !strings.Contains(r, "must not be empty") {
		t.Fatalf("empty sql should fail: %q %v", r, ch)
	}
	// With no database there is nothing to verify against, so a write is
	// refused too rather than applied unverified.
	if r, ch := tg.execute(ctx, apiCall("6", "set_sql", map[string]any{"sql": "DELETE FROM logs"})); ch || !strings.Contains(r, "no database selected") || a.SQL != before {
		t.Fatalf("no database should refuse: %q %v", r, ch)
	}
	if r, ch := tg.execute(ctx, apiCall("7", toolExecuteSQL, map[string]any{"sql": "SELECT 1"})); ch || !strings.Contains(r, "approval") {
		t.Fatalf("execute_sql must not run autonomously: %q %v", r, ch)
	}
	if r := tg.runApproved(ctx, apiCall("8", toolExecuteSQL, map[string]any{"sql": "SELECT 1"})); !strings.Contains(r, "no database selected") {
		t.Fatalf("approved query with no database: %q", r)
	}
	if r, ch := tg.execute(ctx, apiCall("9", "nope", map[string]any{})); ch || r != "error: unknown tool" {
		t.Fatalf("unknown tool: %q %v", r, ch)
	}
}

// TestApiTargetSetUrlPath covers the one field the agent may fill but never
// change: it can name a brand-new endpoint, and it can never move a live one.
func TestApiTargetSetUrlPath(t *testing.T) {
	ctx := context.Background()

	// Named already (every saved row is): refused, address untouched.
	named := &Api{Name: "log-error"}
	tg := &apiTarget{a: named}
	if r, ch := tg.execute(ctx, apiCall("1", "set_url_path", map[string]any{"path": "other"})); ch ||
		!strings.Contains(r, "only the user changes it") || named.Name != "log-error" {
		t.Fatalf("rename should be refused: %q %v %q", r, ch, named.Name)
	}

	// Empty (a create-mode form the user hasn't named): filled, normalized.
	blank := &Api{}
	tg = &apiTarget{a: blank}
	if r, ch := tg.execute(ctx, apiCall("2", "set_url_path", map[string]any{"path": " Report-Error "})); r != "ok" || !ch || blank.Name != "report-error" {
		t.Fatalf("set_url_path: %q %v %q", r, ch, blank.Name)
	}

	// A slug that isn't a legal path is refused, so the agent can't propose
	// something the form would reject at submit.
	for _, bad := range []string{"", "  ", "-leading", "has space", "UPPER!", "report_error"} {
		blank = &Api{}
		tg = &apiTarget{a: blank}
		if r, ch := tg.execute(ctx, apiCall("3", "set_url_path", map[string]any{"path": bad})); ch || !strings.Contains(r, "must match") || blank.Name != "" {
			t.Fatalf("path %q should be refused: %q %v %q", bad, r, ch, blank.Name)
		}
	}
}

// TestApiAgent exercises the DB side: verified SQL edits with re-inferred
// params, the atomic replace batch, persistence in edit mode, the deliberate
// no-op persist in create mode, the chat storage under api_id, and the
// endpoint's validation (none of which makes an upstream call).
func TestApiAgent(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	ctx := context.Background()

	conn, err := s.connectDatabase(ctx, uid, dbID)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS api_agent_test (id bigserial PRIMARY KEY, level text, msg text, note text)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	conn.Close(ctx)
	t.Cleanup(func() {
		c, err := s.connectDatabase(context.Background(), uid, dbID)
		if err != nil {
			return
		}
		_, _ = c.Exec(context.Background(), `DROP TABLE IF EXISTS api_agent_test`)
		c.Close(context.Background())
	})

	// Create mode: the agent fills the form in but never creates the row —
	// the API key is minted only by the user's own submit.
	tg := &apiTarget{s: s, userID: uid, a: &Api{Name: "log-it", DatabaseID: &dbID}}
	if r, ch := tg.execute(ctx, apiCall("1", "set_sql", map[string]any{
		"sql": "INSERT INTO api_agent_test (level, msg) VALUES ($level, $msg)",
	})); r != "ok" || !ch {
		t.Fatalf("set_sql: %q %v", r, ch)
	}
	if len(tg.a.Params) != 2 || tg.a.Params[0].Name != "level" || tg.a.Params[1].Name != "msg" {
		t.Fatalf("params should be re-inferred from the SQL: %+v", tg.a.Params)
	}
	if err := tg.persist(ctx); err != nil {
		t.Fatalf("persist in create mode: %v", err)
	}
	if tg.a.ID != 0 {
		t.Fatalf("create mode must not create a row, got id %d", tg.a.ID)
	}
	var n int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM apis WHERE user_id = $1`, uid).Scan(&n); err != nil || n != 0 {
		t.Fatalf("no api should exist yet: %v %d", err, n)
	}
	// A column that doesn't exist fails verification and is not applied.
	before := tg.a.SQL
	if r, ch := tg.execute(ctx, apiCall("2", "set_sql", map[string]any{
		"sql": "INSERT INTO api_agent_test (nope) VALUES ($x)",
	})); ch || !strings.Contains(r, "nope") || tg.a.SQL != before {
		t.Fatalf("bad column should fail: %q %v", r, ch)
	}

	// Edit mode: the row is real, so every change is persisted as it happens.
	var id int64
	if err := s.db.QueryRow(ctx, `
		INSERT INTO apis (name, title, description, sql, params, database_id, api_key_hash, user_id)
		VALUES ('log-it', 'Log it', '', $1, '[]'::jsonb, $2, 'h', $3) RETURNING id
	`, before, dbID, uid).Scan(&id); err != nil {
		t.Fatal(err)
	}
	a, err := s.fetchApi(ctx, uid, id)
	if err != nil {
		t.Fatal(err)
	}
	tg = &apiTarget{s: s, userID: uid, a: a}

	// A coupled batch: a new column and its placeholder together. Either half
	// alone leaves the column and value lists mismatched and fails.
	results, ch := tg.executeBatch(ctx, []ChatToolCall{
		apiCall("3", "replace_in_sql", map[string]any{"old": "(level, msg)", "new": "(level, msg, note)"}),
		apiCall("4", "replace_in_sql", map[string]any{"old": "($level, $msg)", "new": "($level, $msg, $note)"}),
	})
	if !ch || results[0] != "ok" || results[1] != "ok" {
		t.Fatalf("coupled batch: %v %v", results, ch)
	}
	if len(tg.a.Params) != 3 || tg.a.Params[2].Name != "note" {
		t.Fatalf("batch should re-infer params: %+v", tg.a.Params)
	}
	if err := tg.persist(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := s.fetchApi(ctx, uid, id)
	if err != nil || !strings.Contains(got.SQL, "$note") || len(got.Params) != 3 {
		t.Fatalf("persisted: %v %+v", err, got)
	}
	// A batch that breaks verification changes nothing.
	before = tg.a.SQL
	results, ch = tg.executeBatch(ctx, []ChatToolCall{
		apiCall("5", "replace_in_sql", map[string]any{"old": "api_agent_test", "new": "no_such_table"}),
	})
	if ch || !strings.Contains(results[0], "verification failed") || tg.a.SQL != before {
		t.Fatalf("failed batch must not apply: %v %v", results, ch)
	}
	// An approved read-only query runs against the API's database.
	if out := tg.runApproved(ctx, apiCall("6", toolExecuteSQL, map[string]any{"sql": "SELECT count(*) FROM api_agent_test"})); !strings.Contains(out, "count") {
		t.Fatalf("runApproved: %q", out)
	}

	// Chat storage under api_id, through the HTTP handlers.
	req := func(method, path, body string) *http.Request {
		var r *http.Request
		if body != "" {
			r = httptest.NewRequest(method, path, strings.NewReader(body))
		} else {
			r = httptest.NewRequest(method, path, nil)
		}
		return withTestUser(r, uid)
	}
	path := "/api/apis/" + strconv.FormatInt(id, 10) + "/chat"
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req(http.MethodPut, path, `{"messages":[{"role":"user","content":"hello"},{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"execute_sql","arguments":"{\"sql\":\"SELECT 1\"}"}}]}]}`))
	if rec.Code != 200 {
		t.Fatalf("put chat: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req(http.MethodGet, path, ""))
	var chat struct {
		Messages []ChatMessage `json:"messages"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &chat); err != nil || len(chat.Messages) != 2 {
		t.Fatalf("get chat: %d %s", rec.Code, rec.Body.String())
	}
	if p := pendingFor(tg, chat.Messages); len(p) != 1 || p[0].ToolCallID != "c1" || p[0].SQL != "SELECT 1" {
		t.Fatalf("pending query should be reported with its SQL: %+v", p)
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req(http.MethodGet, "/api/apis/999999999/chat", ""))
	if rec.Code != 404 {
		t.Fatalf("missing api chat: %d", rec.Code)
	}

	// Endpoint validation happens before any upstream call.
	for _, body := range []string{`{}`, `{"messages":[{"role":"user","content":"x"}]}`, `{"messages":[{"role":"nope"}],"form":{}}`} {
		rec = httptest.NewRecorder()
		s.ServeHTTP(rec, req(http.MethodPost, "/api/apis/agent/chat", body))
		if rec.Code != 400 {
			t.Fatalf("%s: %d (want 400)", body, rec.Code)
		}
	}
	// Create mode without a database is refused up front.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req(http.MethodPost, "/api/apis/agent/chat", `{"messages":[{"role":"user","content":"x"}],"form":{"databaseId":0}}`))
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "select a database first") {
		t.Fatalf("no database: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req(http.MethodPost, "/api/apis/agent/chat", `{"messages":[{"role":"user","content":"x"}],"form":{},"apiId":999999999}`))
	if rec.Code != 404 {
		t.Fatalf("unknown api: %d", rec.Code)
	}

	// Deleting the api cascades its chat.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req(http.MethodDelete, "/api/apis/"+strconv.FormatInt(id, 10), ""))
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM llm_messages WHERE api_id = $1`, id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("chat should cascade: %v %d", err, n)
	}
}
