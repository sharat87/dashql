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

// TestDatabaseTargetNoDB covers what never reaches a database: the one tool
// can't run on its own, nothing on the row is ever edited, and there is no
// form to hand back.
func TestDatabaseTargetNoDB(t *testing.T) {
	tg := &databaseTarget{d: &Database{ID: 7, Title: "Prod"}}
	ctx := context.Background()

	if r, ch := tg.execute(ctx, apiCall("1", toolExecuteSQL, map[string]any{"sql": "ALTER TABLE t ADD COLUMN x int"})); ch || !strings.Contains(r, "approval") {
		t.Fatalf("execute_sql must not run autonomously: %q %v", r, ch)
	}
	if r, ch := tg.execute(ctx, apiCall("2", "set_title", map[string]any{"title": "x"})); ch || r != "error: unknown tool" {
		t.Fatalf("unknown tool: %q %v", r, ch)
	}
	if rs, ch := tg.executeBatch(ctx, []ChatToolCall{apiCall("3", "x", nil)}); ch || len(rs) != 1 {
		t.Fatalf("executeBatch: %v %v", rs, ch)
	}
	if err := tg.persist(ctx); err != nil {
		t.Fatalf("persist is a no-op: %v", err)
	}
	if tg.batchTool() != "" || !tg.needsApproval(toolExecuteSQL) || tg.needsApproval(toolGetTableSchema) || tg.idKey() != "databaseId" || tg.id() != 7 {
		t.Fatalf("target wiring: %q %q %d", tg.batchTool(), tg.idKey(), tg.id())
	}
	if bs, _ := json.Marshal(tg.form()); string(bs) != "{}" {
		t.Fatalf("form should be empty: %s", bs)
	}
	p := tg.describePending(apiCall("4", toolExecuteSQL, map[string]any{"sql": "SELECT 1"}))
	if p.ToolCallID != "4" || p.SQL != "SELECT 1" {
		t.Fatalf("describePending: %+v", p)
	}
}

// TestDatabaseAgent runs approved SQL against a real database: DDL lands and
// shows up in the schema dump (indexes, triggers and trigger functions
// included), a failing multi-statement call is rolled back whole, reads
// return rows, and the chat is stored under database_id.
func TestDatabaseAgent(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	ctx := context.Background()

	conn, err := s.connectDatabase(ctx, uid, dbID)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if _, err := conn.Exec(ctx, `
		DROP TABLE IF EXISTS db_agent_test;
		CREATE TABLE db_agent_test (id bigserial PRIMARY KEY, name text, updated_at timestamptz NOT NULL DEFAULT now())
	`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	conn.Close(ctx)
	t.Cleanup(func() {
		c, err := s.connectDatabase(context.Background(), uid, dbID)
		if err != nil {
			return
		}
		_, _ = c.Exec(context.Background(), `DROP TABLE IF EXISTS db_agent_test; DROP FUNCTION IF EXISTS db_agent_test_touch()`)
		c.Close(context.Background())
	})

	row, err := s.fetchDatabase(ctx, uid, dbID)
	if err != nil {
		t.Fatal(err)
	}
	tg := &databaseTarget{s: s, userID: uid, d: &row.Database}

	// The snapshot carries the schema index (not full DDL) before any change.
	snap := tg.ephemeral(ctx)
	if !strings.Contains(snap, "# DATABASE") || !strings.Contains(snap, "# CURRENT SCHEMA") {
		t.Fatalf("ephemeral should carry the schema index: %s", snap)
	}
	if !strings.Contains(snap, "db_agent_test(id, name, updated_at)") {
		t.Fatalf("index should list the table's columns: %s", snap)
	}
	if strings.Contains(snap, "CREATE TABLE") {
		t.Fatalf("ephemeral should carry the index, not full DDL: %s", snap)
	}

	// A multi-statement DDL call: column, index, trigger function and trigger
	// in one transaction. Each statement reports its command tag.
	out := tg.runApproved(ctx, apiCall("1", toolExecuteSQL, map[string]any{"sql": `
		ALTER TABLE db_agent_test ADD COLUMN note text;
		CREATE INDEX db_agent_test_note_idx ON db_agent_test (note);
		CREATE OR REPLACE FUNCTION db_agent_test_touch() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN NEW.updated_at = now(); RETURN NEW; END $$;
		CREATE TRIGGER db_agent_test_touch BEFORE UPDATE ON db_agent_test FOR EACH ROW EXECUTE FUNCTION db_agent_test_touch();
	`}))
	for _, want := range []string{"statement 1: ALTER TABLE", "statement 2: CREATE INDEX", "statement 3: CREATE FUNCTION", "statement 4: CREATE TRIGGER"} {
		if !strings.Contains(out, want) {
			t.Fatalf("DDL result should contain %q: %s", want, out)
		}
	}
	snap = tg.ephemeral(ctx)
	if !strings.Contains(snap, "db_agent_test(id, name, updated_at, note)") {
		t.Fatalf("index after DDL should show the new column: %s", snap)
	}
	if !strings.Contains(snap, "trigger functions: db_agent_test_touch()") {
		t.Fatalf("index after DDL should list the new trigger function: %s", snap)
	}

	// get_table_schema gives the full DDL for the tables named — indexes,
	// triggers and their functions included.
	ddl, changed := tg.execute(ctx, apiCall("ddl", toolGetTableSchema, map[string]any{"tables": []string{"db_agent_test"}}))
	if changed {
		t.Fatalf("get_table_schema should not report a change")
	}
	for _, want := range []string{
		"note text",
		"CREATE INDEX db_agent_test_note_idx ON public.db_agent_test USING btree (note);",
		"CREATE TRIGGER db_agent_test_touch BEFORE UPDATE ON public.db_agent_test FOR EACH ROW EXECUTE FUNCTION db_agent_test_touch();",
		"CREATE OR REPLACE FUNCTION public.db_agent_test_touch()",
		"NEW.updated_at = now()",
	} {
		if !strings.Contains(ddl, want) {
			t.Fatalf("get_table_schema DDL should contain %q:\n%s", want, ddl)
		}
	}
	// The primary key's index is a constraint, not a separate CREATE INDEX.
	if strings.Contains(ddl, "CREATE UNIQUE INDEX db_agent_test_pkey") {
		t.Fatalf("constraint-backed index should not be listed twice:\n%s", ddl)
	}

	// A failure anywhere in the call rolls back everything before it.
	out = tg.runApproved(ctx, apiCall("2", toolExecuteSQL, map[string]any{"sql": `
		ALTER TABLE db_agent_test ADD COLUMN rolled_back int;
		ALTER TABLE no_such_table ADD COLUMN y int;
	`}))
	if !strings.HasPrefix(out, "error: ") || !strings.Contains(out, "no_such_table") {
		t.Fatalf("failed call should report the error: %s", out)
	}
	if strings.Contains(tg.ephemeral(ctx), "rolled_back") {
		t.Fatalf("the earlier statement of a failed call must be rolled back")
	}

	// DML reports its tag; a read returns rows; NULLs survive as null.
	out = tg.runApproved(ctx, apiCall("3", toolExecuteSQL, map[string]any{"sql": `INSERT INTO db_agent_test (name) VALUES ('a'), ('b')`}))
	if out != "INSERT 0 2" {
		t.Fatalf("insert tag: %q", out)
	}
	out = tg.runApproved(ctx, apiCall("4", toolExecuteSQL, map[string]any{"sql": `SELECT name, note FROM db_agent_test ORDER BY id`}))
	if !strings.HasPrefix(out, "2 row(s):") || !strings.Contains(out, `{"name":"a","note":null}`) {
		t.Fatalf("select rows: %q", out)
	}
	out = tg.runApproved(ctx, apiCall("5", toolExecuteSQL, map[string]any{"sql": `SELECT count(*) FROM db_agent_test; SELECT 1 AS one`}))
	if !strings.Contains(out, `statement 1: 1 row(s):`) || !strings.Contains(out, `{"count":"2"}`) || !strings.Contains(out, `statement 2: 1 row(s):`) {
		t.Fatalf("two result sets: %q", out)
	}
	if out := tg.runApproved(ctx, apiCall("6", toolExecuteSQL, map[string]any{"sql": "  "})); !strings.Contains(out, "must not be empty") {
		t.Fatalf("empty sql: %q", out)
	}

	// Chat storage under database_id, through the HTTP handlers.
	req := func(method, path, body string) *http.Request {
		var r *http.Request
		if body != "" {
			r = httptest.NewRequest(method, path, strings.NewReader(body))
		} else {
			r = httptest.NewRequest(method, path, nil)
		}
		return withTestUser(r, uid)
	}
	path := "/api/databases/" + strconv.FormatInt(dbID, 10) + "/chat"
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req(http.MethodPut, path, `{"messages":[{"role":"user","content":"hello"},{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"execute_sql","arguments":"{\"sql\":\"ALTER TABLE t ADD COLUMN x int\"}"}}]}]}`))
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
	if p := pendingFor(tg, chat.Messages); len(p) != 1 || p[0].ToolCallID != "c1" || p[0].SQL != "ALTER TABLE t ADD COLUMN x int" {
		t.Fatalf("pending call should be reported with its SQL: %+v", p)
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req(http.MethodGet, "/api/databases/999999999/chat", ""))
	if rec.Code != 404 {
		t.Fatalf("missing database chat: %d", rec.Code)
	}

	// Endpoint validation happens before any upstream call.
	for _, body := range []string{`{}`, `{"messages":[{"role":"user","content":"x"}]}`, `{"messages":[{"role":"nope"}],"databaseId":1}`} {
		rec = httptest.NewRecorder()
		s.ServeHTTP(rec, req(http.MethodPost, "/api/databases/agent/chat", body))
		if rec.Code != 400 {
			t.Fatalf("%s: %d (want 400)", body, rec.Code)
		}
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req(http.MethodPost, "/api/databases/agent/chat", `{"messages":[{"role":"user","content":"x"}],"databaseId":999999999}`))
	if rec.Code != 404 {
		t.Fatalf("unknown database: %d", rec.Code)
	}

	// Deleting the database cascades its chat.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req(http.MethodDelete, "/api/databases/"+strconv.FormatInt(dbID, 10), ""))
	if rec.Code != 200 {
		t.Fatalf("delete database: %d %s", rec.Code, rec.Body.String())
	}
	var n int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM llm_messages WHERE database_id = $1`, dbID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("chat should cascade: %v %d", err, n)
	}
}
