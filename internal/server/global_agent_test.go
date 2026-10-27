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

func threadCall(id, name string, args map[string]any) ChatToolCall {
	b, _ := json.Marshal(args)
	return ChatToolCall{ID: id, Type: "function", Function: ChatFunction{Name: name, Arguments: string(b)}}
}

// TestThreadTargetWiring covers the pure parts: which tools pause for
// consent, how pending calls and progress are labelled, and the title rule.
func TestThreadTargetWiring(t *testing.T) {
	tg := &threadTarget{}
	for _, name := range []string{toolExecuteSQL, toolRunScript, "delete_dashboard", "delete_script", "delete_api", "delete_database"} {
		if !needsApproval(name) {
			t.Errorf("%s must need approval", name)
		}
	}
	for _, name := range []string{"get_dashboard", "create_dashboard", "update_script", toolReplaceInCode, toolGetTableSchema} {
		if needsApproval(name) {
			t.Errorf("%s must not need approval", name)
		}
	}
	// Every declared tool the target treats specially exists in the
	// declaration list, and vice versa.
	declared := map[string]bool{}
	for _, tool := range threadTools() {
		declared[tool.Function.Name] = true
	}
	for _, name := range []string{"get_dashboard", "get_script", "get_script_runs", "get_email", "get_api", toolGetTableSchema,
		"create_dashboard", "update_dashboard", "create_script", "update_script", "create_api", "update_api",
		toolReplaceInCode, toolExecuteSQL, toolRunScript, "delete_dashboard", "delete_script", "delete_api", "delete_database"} {
		if !declared[name] {
			t.Errorf("tool %s is not declared", name)
		}
	}

	p := tg.describePending(threadCall("c1", toolExecuteSQL, map[string]any{"database": "Main", "sql": "SELECT 1"}))
	if p.ToolCallID != "c1" || p.SQL != "SELECT 1" || p.Database != "Main" || p.Label != "" {
		t.Fatalf("execute_sql pending: %+v", p)
	}
	tg.remember("script", 7, "Nightly")
	p = tg.describePending(threadCall("c2", toolRunScript, map[string]any{"id": 7}))
	if p.SQL != "" || p.Label != "Run script “Nightly”" {
		t.Fatalf("run_script pending: %+v", p)
	}
	p = tg.describePending(threadCall("c3", "delete_dashboard", map[string]any{"id": "12"}))
	if p.Label != "Deleting dashboard #12" {
		t.Fatalf("delete pending: %+v", p)
	}
	if l := tg.describeCall(threadCall("c4", "create_api", map[string]any{"title": "Report error"})); l != "Creating API “Report error”" {
		t.Fatalf("create label: %q", l)
	}
	if l := tg.describeCall(threadCall("c5", toolReplaceInCode, map[string]any{"kind": "script", "id": 7, "old": "a", "new": "b"})); l != "Editing script “Nightly”" {
		t.Fatalf("replace label: %q", l)
	}

	if got := threadTitle("  Make me a dashboard\nof sales  "); got != "Make me a dashboard" {
		t.Fatalf("title = %q", got)
	}
	if got := threadTitle(strings.Repeat("x", 200)); len([]rune(got)) != threadTitleMax+1 || !strings.HasSuffix(got, "…") {
		t.Fatalf("long title = %q", got)
	}
}

// TestThreadTargetDashboards drives the dashboard tools end to end against
// the test database: create (verified), read, update, replace_in_code as a
// batch, and delete through the consent path.
func TestThreadTargetDashboards(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)
	ctx := context.Background()
	tg := &threadTarget{s: s, teamID: teamOf(uid), userID: uid}

	if r := tg.execute(ctx, threadCall("1", "create_dashboard", map[string]any{"title": "Sales", "code": "function main() { return sqlToTable(db`Nope`, \"SELECT 1\") }"})); !strings.HasPrefix(r, "error: verification failed") {
		t.Fatalf("unknown database must fail verification: %q", r)
	}
	r := tg.execute(ctx, threadCall("2", "create_dashboard", map[string]any{"title": " Sales ", "description": "Daily sales", "code": dashCode(testDBTitle, "SELECT 1 AS a")}))
	if !strings.HasPrefix(r, "ok: created dashboard ") {
		t.Fatalf("create: %q", r)
	}
	if tg.created["dashboard"] == 0 {
		t.Fatal("a creation must be recorded for the focus rule")
	}
	var id int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM dashboards WHERE team_id = $1 AND title = 'Sales'`, teamOf(uid)).Scan(&id); err != nil {
		t.Fatalf("created row: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM dashboards WHERE id = $1`, id) })

	r = tg.execute(ctx, threadCall("3", "get_dashboard", map[string]any{"id": id}))
	var got map[string]any
	if err := json.Unmarshal([]byte(r), &got); err != nil || got["title"] != "Sales" || got["description"] != "Daily sales" {
		t.Fatalf("get: %q (%v)", r, err)
	}
	if dbs, _ := got["databases"].([]any); len(dbs) != 1 || dbs[0] != testDBTitle {
		t.Fatalf("databases = %v", got["databases"])
	}

	if r := tg.execute(ctx, threadCall("4", "update_dashboard", map[string]any{"id": id})); !strings.HasPrefix(r, "error: nothing to change") {
		t.Fatalf("empty update: %q", r)
	}
	if r := tg.execute(ctx, threadCall("5", "update_dashboard", map[string]any{"id": id, "title": "Sales 2", "code": "function main() { return 42 }"})); !strings.HasPrefix(r, "error: verification failed") {
		t.Fatalf("bad code must not apply: %q", r)
	}
	var title string
	if err := s.db.QueryRow(ctx, `SELECT title FROM dashboards WHERE id = $1`, id).Scan(&title); err != nil || title != "Sales" {
		t.Fatalf("a failed update must change nothing: %q %v", title, err)
	}
	if r := tg.execute(ctx, threadCall("6", "update_dashboard", map[string]any{"id": id, "title": "Sales 2"})); !strings.HasPrefix(r, "ok: updated dashboard") {
		t.Fatalf("update title: %q", r)
	}

	// replace_in_code: a coupled batch on one entity is one verified change.
	results := tg.executeBatch(ctx, []ChatToolCall{
		threadCall("7", toolReplaceInCode, map[string]any{"kind": "dashboard", "id": id, "old": "SELECT 1 AS a", "new": "SELECT 2 AS b"}),
		threadCall("8", toolReplaceInCode, map[string]any{"kind": "dashboard", "id": id, "old": "AS b", "new": "AS c"}),
	})
	if results[0] != "ok" || results[1] != "ok" {
		t.Fatalf("batch: %v", results)
	}
	var code string
	if err := s.db.QueryRow(ctx, `SELECT code FROM dashboards WHERE id = $1`, id).Scan(&code); err != nil || !strings.Contains(code, "SELECT 2 AS c") {
		t.Fatalf("code after batch = %q (%v)", code, err)
	}
	results = tg.executeBatch(ctx, []ChatToolCall{
		threadCall("9", toolReplaceInCode, map[string]any{"kind": "dashboard", "id": id, "old": "SELECT 2 AS c", "new": "SELECT nope FROM nowhere"}),
	})
	if !strings.HasPrefix(results[0], "error: verification failed") {
		t.Fatalf("bad replacement: %v", results)
	}
	results = tg.executeBatch(ctx, []ChatToolCall{
		threadCall("10", toolReplaceInCode, map[string]any{"kind": "widget", "id": id, "old": "a", "new": "b"}),
	})
	if !strings.HasPrefix(results[0], "error: kind must be") {
		t.Fatalf("bad kind: %v", results)
	}

	if r := tg.execute(ctx, threadCall("12", "delete_dashboard", map[string]any{"id": id})); r != "ok: deleted dashboard "+jsonNumber(id) {
		t.Fatalf("delete: %q", r)
	}
	if r := tg.execute(ctx, threadCall("13", "delete_dashboard", map[string]any{"id": id})); !strings.HasPrefix(r, "error: no dashboard") {
		t.Fatalf("second delete: %q", r)
	}
}

// TestThreadTargetRunScriptEvent covers run_script's optional event: an
// email event reaches main(event) whole, a malformed one is an error rather
// than a silent manual run, and either way the run is recorded as manual —
// the trigger is what started the run, not what the code was handed.
func TestThreadTargetRunScriptEvent(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	tg := &threadTarget{s: s, teamID: teamOf(uid), userID: uid}

	code := "function main(event) { console.log(event.type, event.from, event.subject, event.to.join('|'), event.attachments[0].filename) }"
	if r := tg.execute(ctx, threadCall("1", "create_script", map[string]any{"title": "Mailed", "code": code})); !strings.HasPrefix(r, "ok: created script ") {
		t.Fatalf("create: %q", r)
	}
	var id int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM scripts WHERE team_id = $1 AND title = 'Mailed'`, teamOf(uid)).Scan(&id); err != nil {
		t.Fatalf("created row: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM scripts WHERE id = $1`, id) })

	event := map[string]any{
		"type": "email", "from": "a@b.com", "to": []any{"in@dashql", "cc@dashql"},
		"subject": "Invoice 7", "text": "body",
		"attachments": []any{map[string]any{"filename": "inv.pdf", "contentType": "application/pdf"}},
	}
	r := tg.execute(ctx, threadCall("2", toolRunScript, map[string]any{"id": id, "event": event}))
	if !strings.HasPrefix(r, "status: ok") || !strings.Contains(r, "email a@b.com Invoice 7 in@dashql|cc@dashql inv.pdf") {
		t.Fatalf("email run: %q", r)
	}
	// Recorded like any other hand-started run.
	runs := tg.execute(ctx, threadCall("3", "get_script_runs", map[string]any{"id": id, "limit": 1}))
	if !strings.Contains(runs, `"trigger":"manual"`) {
		t.Fatalf("runs: %q", runs)
	}

	if r := tg.execute(ctx, threadCall("4", toolRunScript, map[string]any{"id": id, "event": map[string]any{"type": "webhook"}})); !strings.HasPrefix(r, "error: event.type must be") {
		t.Fatalf("bad event type: %q", r)
	}
	if r := tg.execute(ctx, threadCall("5", toolRunScript, map[string]any{"id": id, "event": "email"})); r != "error: event must be an object" {
		t.Fatalf("non-object event: %q", r)
	}

	// The approval line says what the run will be handed.
	p := tg.describePending(threadCall("6", toolRunScript, map[string]any{"id": id, "event": event}))
	if !strings.Contains(p.Label, "with an email event (Invoice 7)") {
		t.Fatalf("pending label: %q", p.Label)
	}
}

func jsonNumber(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// TestThreadTargetScripts drives the script tools: creation validates code
// and schedule and reports next runs, updates apply any subset, runs are
// read back, and run_script through the consent path records a real run.
func TestThreadTargetScripts(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	tg := &threadTarget{s: s, teamID: teamOf(uid), userID: uid, clientTZ: "Asia/Kolkata"}

	if r := tg.execute(ctx, threadCall("1", "create_script", map[string]any{"title": "X", "code": "const = 1"})); !strings.Contains(r, "syntax error") {
		t.Fatalf("bad code: %q", r)
	}
	if r := tg.execute(ctx, threadCall("2", "create_script", map[string]any{"title": "X", "code": "function main() {}", "schedule": "nope"})); !strings.Contains(r, "invalid schedule") {
		t.Fatalf("bad schedule: %q", r)
	}
	r := tg.execute(ctx, threadCall("3", "create_script", map[string]any{"title": "Nightly", "description": "Logs", "code": "function main(event) { console.log('hi', event.type) }", "schedule": "30 13 * * *"}))
	if !strings.HasPrefix(r, "ok: created script ") || !strings.Contains(r, "next runs: ") || !strings.Contains(r, "13:30 UTC = ") || !strings.Contains(r, "19:00 IST") {
		t.Fatalf("create: %q", r)
	}
	var id int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM scripts WHERE team_id = $1 AND title = 'Nightly'`, teamOf(uid)).Scan(&id); err != nil {
		t.Fatalf("created row: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM scripts WHERE id = $1`, id) })

	r = tg.execute(ctx, threadCall("4", "get_script", map[string]any{"id": id}))
	var got map[string]any
	if err := json.Unmarshal([]byte(r), &got); err != nil || got["title"] != "Nightly" || got["enabled"] != true || got["inboundEmail"] == nil || got["nextRuns"] == nil {
		t.Fatalf("get: %q (%v)", r, err)
	}
	if r := tg.execute(ctx, threadCall("5", "get_script_runs", map[string]any{"id": id})); r != "no runs yet" {
		t.Fatalf("runs before any: %q", r)
	}

	if r := tg.execute(ctx, threadCall("6", "update_script", map[string]any{"id": id, "enabled": false})); !strings.HasSuffix(r, ", disabled") {
		t.Fatalf("disable: %q", r)
	}
	if r := tg.execute(ctx, threadCall("7", "update_script", map[string]any{"id": id, "enabled": true, "schedule": ""})); !strings.HasSuffix(r, ", manual only") {
		t.Fatalf("manual: %q", r)
	}

	if r := tg.execute(ctx, threadCall("8", toolRunScript, map[string]any{"id": id})); !strings.HasPrefix(r, "status: ok") || !strings.Contains(r, "hi manual") {
		t.Fatalf("run: %q", r)
	}
	r = tg.execute(ctx, threadCall("9", "get_script_runs", map[string]any{"id": id, "limit": 1}))
	var runs []map[string]any
	if err := json.Unmarshal([]byte(r), &runs); err != nil || len(runs) != 1 || runs[0]["status"] != "ok" || runs[0]["trigger"] != "manual" {
		t.Fatalf("runs: %q (%v)", r, err)
	}

	results := tg.executeBatch(ctx, []ChatToolCall{
		threadCall("10", toolReplaceInCode, map[string]any{"kind": "script", "id": id, "old": "'hi'", "new": "'bye'"}),
	})
	if results[0] != "ok" {
		t.Fatalf("replace: %v", results)
	}
	if r := tg.execute(ctx, threadCall("11", "delete_script", map[string]any{"id": id})); !strings.HasPrefix(r, "ok: deleted script") {
		t.Fatalf("delete: %q", r)
	}
	if r := tg.execute(ctx, threadCall("12", "get_script", map[string]any{"id": id})); !strings.HasPrefix(r, "error: no script") {
		t.Fatalf("get after delete: %q", r)
	}
}

// TestThreadTargetApis drives the API tools: the name rule, verification by
// preparing the write against the database, partial updates, and delete.
func TestThreadTargetApis(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)
	ctx := context.Background()
	tg := &threadTarget{s: s, teamID: teamOf(uid), userID: uid}

	if r := tg.execute(ctx, threadCall("1", "create_api", map[string]any{"name": "bad_name", "title": "T", "database": testDBTitle, "sql": "DELETE FROM users WHERE id = $id"})); !strings.HasPrefix(r, "error: name must match") {
		t.Fatalf("bad name: %q", r)
	}
	if r := tg.execute(ctx, threadCall("2", "create_api", map[string]any{"name": "ddl", "title": "T", "database": testDBTitle, "sql": "CREATE TABLE nope (id int)"})); !strings.Contains(r, "must be one SELECT") {
		t.Fatalf("ddl: %q", r)
	}
	if r := tg.execute(ctx, threadCall("3", "create_api", map[string]any{"name": "bad-sql", "title": "T", "database": testDBTitle, "sql": "DELETE FROM nowhere WHERE id = $id"})); !strings.HasPrefix(r, "error: verification failed") {
		t.Fatalf("bad sql: %q", r)
	}
	r := tg.execute(ctx, threadCall("4", "create_api", map[string]any{"name": "Drop-User", "title": "Drop user", "database": testDBTitle, "sql": "DELETE FROM users WHERE id = $id"}))
	if !strings.HasPrefix(r, "ok: created api ") || !strings.Contains(r, "POST /api/q/drop-user") {
		t.Fatalf("create: %q", r)
	}
	var id int64
	var key string
	if err := s.db.QueryRow(ctx, `SELECT id, api_key FROM apis WHERE team_id = $1 AND name = 'drop-user'`, teamOf(uid)).Scan(&id, &key); err != nil || key == "" {
		t.Fatalf("created row: %v key=%q", err, key)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM apis WHERE id = $1`, id) })

	r = tg.execute(ctx, threadCall("5", "get_api", map[string]any{"id": id}))
	var got map[string]any
	if err := json.Unmarshal([]byte(r), &got); err != nil || got["database"] != testDBTitle || got["endpoint"] != "POST /api/q/drop-user" {
		t.Fatalf("get: %q (%v)", r, err)
	}
	if strings.Contains(r, key) {
		t.Fatal("get_api must not reveal the key")
	}
	if ps, _ := got["params"].([]any); len(ps) != 1 {
		t.Fatalf("params = %v", got["params"])
	}

	if r := tg.execute(ctx, threadCall("6", "update_api", map[string]any{"id": id, "sql": "DELETE FROM users WHERE id = $id AND email = $email"})); !strings.HasPrefix(r, "ok: updated api") {
		t.Fatalf("update sql: %q", r)
	}
	results := tg.executeBatch(ctx, []ChatToolCall{
		threadCall("7", toolReplaceInCode, map[string]any{"kind": "api", "id": id, "old": "AND email = $email", "new": ""}),
	})
	if results[0] != "ok" {
		t.Fatalf("replace: %v", results)
	}
	a, err := s.fetchApi(ctx, teamOf(uid), id)
	if err != nil || len(a.Params) != 1 || a.Params[0].Name != "id" {
		t.Fatalf("params after replace: %+v %v", a, err)
	}
	if r := tg.execute(ctx, threadCall("8", "delete_api", map[string]any{"id": id})); !strings.HasPrefix(r, "ok: deleted api") {
		t.Fatalf("delete: %q", r)
	}
}

// TestThreadTargetDeleteDatabase: the delete guard from the databases page
// applies to the agent too.
func TestThreadTargetDeleteDatabase(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	dashID := insertTestDashboard(t, s, uid, dbID)
	ctx := context.Background()
	tg := &threadTarget{s: s, teamID: teamOf(uid), userID: uid}

	if r := tg.execute(ctx, threadCall("1", "delete_database", map[string]any{"id": dbID})); !strings.Contains(r, "still used by 1") {
		t.Fatalf("guarded delete: %q", r)
	}
	if _, err := s.db.Exec(ctx, `DELETE FROM dashboards WHERE id = $1`, dashID); err != nil {
		t.Fatal(err)
	}
	if r := tg.execute(ctx, threadCall("2", "delete_database", map[string]any{"id": dbID})); !strings.HasPrefix(r, "ok: deleted database") {
		t.Fatalf("delete: %q", r)
	}
}

// TestThreadHandlers covers the thread endpoints around the LLM: listing,
// reading a thread with its pending approvals and labels, deleting, and the
// chat request's validation (everything that answers before an upstream
// call).
func TestThreadHandlers(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()

	do := func(method, path, body string) *httptest.ResponseRecorder {
		var r *http.Request
		if body == "" {
			r = httptest.NewRequest(method, path, nil)
		} else {
			r = httptest.NewRequest(method, path, strings.NewReader(body))
		}
		rec := httptest.NewRecorder()
		s.routeThreads(rec, withTestUser(r, uid))
		return rec
	}

	rec := do(http.MethodGet, "/api/agent/threads", "")
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"threads":[]}` {
		t.Fatalf("empty list: %d %s", rec.Code, rec.Body.String())
	}

	var id int64
	if err := s.db.QueryRow(ctx, `INSERT INTO agent_threads (team_id, title) VALUES ($1, 'First') RETURNING id`, teamOf(uid)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	content := "run it"
	transcript := []ChatMessage{
		{Role: "user", Content: &content},
		{Role: "assistant", ToolCalls: []ChatToolCall{threadCall("c1", toolExecuteSQL, map[string]any{"database": "Main", "sql": "SELECT 1"})}},
	}
	if err := s.saveChat(ctx, id, transcript); err != nil {
		t.Fatal(err)
	}

	rec = do(http.MethodGet, "/api/agent/threads", "")
	var list struct{ Threads []agentThread }
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Threads) != 1 || list.Threads[0].Title != "First" {
		t.Fatalf("list: %s (%v)", rec.Body.String(), err)
	}

	rec = do(http.MethodGet, "/api/agent/threads/"+jsonNumber(id), "")
	var got struct {
		Thread         agentThread
		Messages       []ChatMessage
		PendingQueries []agentPendingQuery
		Labels         map[string]string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 {
		t.Fatalf("get: %d %s (%v)", rec.Code, rec.Body.String(), err)
	}
	if got.Thread.ID != id || len(got.Messages) != 2 || len(got.PendingQueries) != 1 || got.PendingQueries[0].SQL != "SELECT 1" || got.Labels["c1"] != "Running SQL on Main" {
		t.Fatalf("get: %+v", got)
	}

	// A message can't be sent while calls are pending; a resume needs
	// approvals; both at once is a bad request; an unknown thread is 404.
	for _, tc := range []struct {
		body string
		code int
	}{
		{`{"threadId":` + jsonNumber(id) + `,"message":"more"}`, 400},
		{`{"threadId":` + jsonNumber(id) + `}`, 400},
		{`{"threadId":` + jsonNumber(id) + `,"message":"x","approvals":[{"toolCallId":"c1","approved":true}]}`, 400},
		{`{"threadId":999999999,"message":"x"}`, 404},
		{`{"approvals":[{"toolCallId":"c1","approved":true}]}`, 400},
		// The agent creates no database, so a database has no create-page focus.
		{`{"message":"x","focus":{"kind":"database","id":0}}`, 400},
	} {
		t.Setenv("DEEPINFRA_API_KEY", "test")
		rec = do(http.MethodPost, "/api/agent/threads/chat", tc.body)
		if rec.Code != tc.code {
			t.Errorf("%s: code %d, want %d (%s)", tc.body, rec.Code, tc.code, rec.Body.String())
		}
	}

	rec = do(http.MethodDelete, "/api/agent/threads/"+jsonNumber(id), "")
	if rec.Code != 200 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	var n int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM llm_messages WHERE thread_id = $1`, id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("messages after delete: %d (%v)", n, err)
	}
	if rec = do(http.MethodDelete, "/api/agent/threads/"+jsonNumber(id), ""); rec.Code != 404 {
		t.Fatalf("second delete: %d", rec.Code)
	}
}

// TestExecuteDatabaseSQL: an approved execute_sql runs any SQL — DDL
// included, several statements in one transaction — and reports each
// statement's result; a failure rolls the whole call back.
func TestExecuteDatabaseSQL(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	ctx := context.Background()

	conn, err := s.connectDatabase(ctx, teamOf(uid), dbID)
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
		c, err := s.connectDatabase(context.Background(), teamOf(uid), dbID)
		if err != nil {
			return
		}
		_, _ = c.Exec(context.Background(), `DROP TABLE IF EXISTS db_agent_test; DROP FUNCTION IF EXISTS db_agent_test_touch()`)
		c.Close(context.Background())
	})
	tg := &threadTarget{s: s, teamID: teamOf(uid), userID: uid}
	sql := func(id, q string) ChatToolCall {
		return threadCall(id, toolExecuteSQL, map[string]any{"database": testDBTitle, "sql": q})
	}

	out := tg.execute(ctx, sql("1", `
		ALTER TABLE db_agent_test ADD COLUMN note text;
		CREATE INDEX db_agent_test_note_idx ON db_agent_test (note);
		CREATE OR REPLACE FUNCTION db_agent_test_touch() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN NEW.updated_at = now(); RETURN NEW; END $$;
		CREATE TRIGGER db_agent_test_touch BEFORE UPDATE ON db_agent_test FOR EACH ROW EXECUTE FUNCTION db_agent_test_touch();
	`))
	for _, want := range []string{"statement 1: ALTER TABLE", "statement 2: CREATE INDEX", "statement 3: CREATE FUNCTION", "statement 4: CREATE TRIGGER"} {
		if !strings.Contains(out, want) {
			t.Fatalf("DDL result should contain %q: %s", want, out)
		}
	}
	snap := tg.ephemeral(ctx)
	if !strings.Contains(snap, "db_agent_test(id, name, updated_at, note)") || !strings.Contains(snap, "trigger functions: db_agent_test_touch()") {
		t.Fatalf("workspace index after DDL: %s", snap)
	}
	ddl := tg.execute(ctx, threadCall("ddl", toolGetTableSchema, map[string]any{"database": testDBTitle, "tables": []string{"db_agent_test"}}))
	for _, want := range []string{"note text", "CREATE INDEX db_agent_test_note_idx", "CREATE TRIGGER db_agent_test_touch", "NEW.updated_at = now()"} {
		if !strings.Contains(ddl, want) {
			t.Fatalf("get_table_schema DDL should contain %q:\n%s", want, ddl)
		}
	}

	out = tg.execute(ctx, sql("2", `
		ALTER TABLE db_agent_test ADD COLUMN rolled_back int;
		ALTER TABLE no_such_table ADD COLUMN y int;
	`))
	if !strings.HasPrefix(out, "error: ") || !strings.Contains(out, "no_such_table") {
		t.Fatalf("failed call should report the error: %s", out)
	}
	if strings.Contains(tg.ephemeral(ctx), "rolled_back") {
		t.Fatal("the earlier statement of a failed call must be rolled back")
	}
	if out := tg.execute(ctx, sql("3", `INSERT INTO db_agent_test (name) VALUES ('a'), ('b')`)); out != "INSERT 0 2" {
		t.Fatalf("insert tag: %q", out)
	}
	out = tg.execute(ctx, sql("4", `SELECT name, note FROM db_agent_test ORDER BY id`))
	if !strings.HasPrefix(out, "2 row(s):") || !strings.Contains(out, `{"name":"a","note":null}`) {
		t.Fatalf("select rows: %q", out)
	}
	if out := tg.execute(ctx, sql("5", "  ")); !strings.Contains(out, "must not be empty") {
		t.Fatalf("empty sql: %q", out)
	}
	if out := tg.execute(ctx, threadCall("6", toolExecuteSQL, map[string]any{"database": "Nope", "sql": "SELECT 1"})); !strings.HasPrefix(out, "error: ") {
		t.Fatalf("unknown database: %q", out)
	}

	// query_sql reads without approval, and nothing it is handed can write:
	// not a plain write, not a COMMIT that would end the read-only
	// transaction, not a data-modifying CTE.
	query := func(id, q string) string {
		return tg.execute(ctx, threadCall(id, toolQuerySQL, map[string]any{"database": testDBTitle, "sql": q}))
	}
	if out := query("q1", `SELECT name FROM db_agent_test ORDER BY id`); out != `2 row(s):
[{"name":"a"},{"name":"b"}]` {
		t.Fatalf("query rows: %q", out)
	}
	for _, q := range []string{
		`INSERT INTO db_agent_test (name) VALUES ('w')`,
		`COMMIT; INSERT INTO db_agent_test (name) VALUES ('w')`,
		`WITH x AS (INSERT INTO db_agent_test (name) VALUES ('w') RETURNING id) SELECT * FROM x`,
	} {
		if out := query("q2", q); !strings.HasPrefix(out, "error: ") {
			t.Fatalf("query_sql must refuse %q, got %q", q, out)
		}
	}
	if out := query("q3", `SELECT count(*) AS n FROM db_agent_test`); !strings.Contains(out, `"n":2`) {
		t.Fatalf("a refused write must leave nothing behind: %q", out)
	}
}

// TestThreadFocus: a thread opened from an entity's page carries that
// entity's full state under # FOCUS; a create-page thread says so and adopts
// what the agent creates; a deleted focus is reported gone. The list filter
// and the request validation round-trip the focus.
func TestThreadFocus(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	dashID := insertTestDashboard(t, s, uid, dbID)
	ctx := context.Background()

	tg := &threadTarget{s: s, teamID: teamOf(uid), userID: uid, focusKind: "dashboard", focusID: dashID}
	snap := tg.ephemeral(ctx)
	if !strings.Contains(snap, "# FOCUS") || !strings.Contains(snap, "this dashboard") || !strings.Contains(snap, `"title":"Agent test"`) {
		t.Fatalf("focus should carry the dashboard: %s", snap)
	}
	var email string
	if err := s.db.QueryRow(ctx, `SELECT email FROM users WHERE id = $1`, uid).Scan(&email); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snap, "Talking to: "+email+" ") {
		t.Fatalf("the catalog should name who the agent is talking to: %s", snap)
	}
	tg = &threadTarget{s: s, teamID: teamOf(uid), userID: uid, focusKind: "script", focusID: 0}
	if snap := tg.ephemeral(ctx); !strings.Contains(snap, "new-script page") {
		t.Fatalf("create-page focus: %s", snap)
	}
	tg = &threadTarget{s: s, teamID: teamOf(uid), userID: uid, focusKind: "api", focusID: 999999999}
	if snap := tg.ephemeral(ctx); !strings.Contains(snap, "no longer exists") {
		t.Fatalf("gone focus: %s", snap)
	}
	if snap := (&threadTarget{s: s, teamID: teamOf(uid), userID: uid}).ephemeral(ctx); strings.Contains(snap, "# FOCUS") {
		t.Fatal("no focus, no section")
	}
	// Labels name an entity by its title outside a turn too, with nothing
	// rendered first.
	labels := (&threadTarget{s: s, teamID: teamOf(uid), userID: uid}).callLabels(ctx, []ChatMessage{{
		Role: "assistant", ToolCalls: []ChatToolCall{threadCall("c1", "get_dashboard", map[string]any{"id": dashID})},
	}})
	if labels["c1"] != "Reading dashboard “Agent test”" {
		t.Fatalf("label: %q", labels["c1"])
	}

	do := func(method, path, body string) *httptest.ResponseRecorder {
		var r *http.Request
		if body == "" {
			r = httptest.NewRequest(method, path, nil)
		} else {
			r = httptest.NewRequest(method, path, strings.NewReader(body))
		}
		rec := httptest.NewRecorder()
		s.routeThreads(rec, withTestUser(r, uid))
		return rec
	}
	if _, err := s.db.Exec(ctx, `INSERT INTO agent_threads (team_id, title, focus_kind, focus_id) VALUES ($1, 'Focused', 'dashboard', $2), ($1, 'Loose', NULL, NULL)`, teamOf(uid), dashID); err != nil {
		t.Fatal(err)
	}
	rec := do(http.MethodGet, "/api/agent/threads?focusKind=dashboard&focusId="+jsonNumber(dashID), "")
	var list struct{ Threads []agentThread }
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Threads) != 1 || list.Threads[0].Title != "Focused" || list.Threads[0].FocusKind != "dashboard" || list.Threads[0].FocusID == nil || *list.Threads[0].FocusID != dashID {
		t.Fatalf("filtered list: %s (%v)", rec.Body.String(), err)
	}
	if rec := do(http.MethodGet, "/api/agent/threads", ""); !strings.Contains(rec.Body.String(), "Loose") {
		t.Fatalf("unfiltered list: %s", rec.Body.String())
	}
	if rec := do(http.MethodGet, "/api/agent/threads?focusKind=widget&focusId=1", ""); rec.Code != 400 {
		t.Fatalf("bad focus kind: %d", rec.Code)
	}
	t.Setenv("DEEPINFRA_API_KEY", "test")
	if rec := do(http.MethodPost, "/api/agent/threads/chat", `{"message":"x","focus":{"kind":"widget","id":1}}`); rec.Code != 400 {
		t.Fatalf("bad focus on chat: %d %s", rec.Code, rec.Body.String())
	}
}

// TestCloseOutInterrupted: an interrupted transcript gets an answer for
// every unanswered tool call except the consent-gated ones.
func TestCloseOutInterrupted(t *testing.T) {
	tg := &threadTarget{}
	content := "x"
	tr := []ChatMessage{
		{Role: "user", Content: &content},
		{Role: "assistant", ToolCalls: []ChatToolCall{
			threadCall("a", "get_dashboard", map[string]any{"id": 1}),
			threadCall("b", toolExecuteSQL, map[string]any{"database": "D", "sql": "SELECT 1"}),
			threadCall("c", "create_script", map[string]any{"title": "T"}),
		}},
		{Role: "tool", ToolCallID: "a", Name: "get_dashboard", Content: &content},
	}
	out := closeOutInterrupted(tr, "stopped")
	if len(out) != 4 || out[3].ToolCallID != "c" || *out[3].Content != "error: stopped" {
		t.Fatalf("close-out: %+v", out)
	}
	if p := pendingApprovals(tg, out); len(p) != 1 || p[0].ToolCallID != "b" {
		t.Fatalf("the consent-gated call must stay pending: %+v", p)
	}
	if again := closeOutInterrupted(out, "stopped"); len(again) != len(out) {
		t.Fatal("closing out twice must change nothing")
	}
}

// TestThreadRunningAndRepair: the running mark is reported, a stop on an
// idle thread is a no-op, and RepairThreads closes out what a restart left
// running.
func TestThreadRunningAndRepair(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	var id int64
	if err := s.db.QueryRow(ctx, `INSERT INTO agent_threads (team_id, title, running_since) VALUES ($1, 'Stuck', now()) RETURNING id`, teamOf(uid)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	content := "go"
	if err := s.saveChat(ctx, id, []ChatMessage{
		{Role: "user", Content: &content},
		{Role: "assistant", ToolCalls: []ChatToolCall{threadCall("a", "get_script", map[string]any{"id": 1})}},
	}); err != nil {
		t.Fatal(err)
	}

	do := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.routeThreads(rec, withTestUser(httptest.NewRequest(method, path, nil), uid))
		return rec
	}
	rec := do(http.MethodGet, "/api/agent/threads/"+jsonNumber(id))
	var got struct{ Thread agentThread }
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || !got.Thread.Running {
		t.Fatalf("running thread: %s (%v)", rec.Body.String(), err)
	}
	rec = do(http.MethodGet, "/api/agent/threads")
	if !strings.Contains(rec.Body.String(), `"running":true`) {
		t.Fatalf("list should mark it running: %s", rec.Body.String())
	}
	// Nothing in this process runs the turn: a stop has nothing to cancel.
	rec = do(http.MethodPost, "/api/agent/threads/"+jsonNumber(id)+"/stop")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"stopped":false`) {
		t.Fatalf("stop idle: %d %s", rec.Code, rec.Body.String())
	}
	// A message while marked running is refused.
	t.Setenv("DEEPINFRA_API_KEY", "test")
	crec := httptest.NewRecorder()
	s.routeThreads(crec, withTestUser(httptest.NewRequest(http.MethodPost, "/api/agent/threads/chat", strings.NewReader(`{"threadId":`+jsonNumber(id)+`,"message":"more"}`)), uid))
	if crec.Code != http.StatusConflict {
		t.Fatalf("message on a running thread: %d %s", crec.Code, crec.Body.String())
	}
	// The refusal must not leave a phantom turn behind in this process.
	if runningTurnFor(id) != nil {
		t.Fatal("a refused message must not register a running turn")
	}

	if err := s.RepairThreads(ctx); err != nil {
		t.Fatal(err)
	}
	rec = do(http.MethodGet, "/api/agent/threads/"+jsonNumber(id))
	var after struct {
		Thread   agentThread
		Messages []ChatMessage
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &after); err != nil || after.Thread.Running {
		t.Fatalf("after repair: %s (%v)", rec.Body.String(), err)
	}
	if len(after.Messages) != 3 || after.Messages[2].Role != "tool" || after.Messages[2].ToolCallID != "a" || !strings.Contains(*after.Messages[2].Content, "interrupted") {
		t.Fatalf("repair should answer the unanswered call: %+v", after.Messages)
	}
}

// TestThreadTargetGetEmail drives get_email: fetching a receipt's message
// from Resend (with body truncation), the missing/unknown id errors,
// ownership (another user's receipt reads as "unknown" and never reaches
// Resend), and the tool-call label.
func TestThreadTargetGetEmail(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	tg := &threadTarget{s: s, teamID: teamOf(uid), userID: uid}

	r := tg.execute(ctx, threadCall("1", "create_script", map[string]any{"title": "Mailer", "code": "function main(event) {}"}))
	if !strings.HasPrefix(r, "ok: created script ") {
		t.Fatalf("create: %q", r)
	}
	var scriptID int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM scripts WHERE team_id = $1 AND title = 'Mailer'`, teamOf(uid)).Scan(&scriptID); err != nil {
		t.Fatalf("created row: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM scripts WHERE id = $1`, scriptID) })

	emailID := fmt.Sprintf("em_get_%d", time.Now().UnixNano())
	if _, err := s.db.Exec(ctx,
		`INSERT INTO inbound_emails (email_id, script_id, sender, recipients, subject) VALUES ($1, $2, $3, $4, $5)`,
		emailID, scriptID, "sender@example.com", []string{"token@in.sharats.me"}, "Order 42"); err != nil {
		t.Fatalf("insert receipt: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM inbound_emails WHERE email_id = $1`, emailID) })

	html := strings.Repeat("<p>Hello world, this is filler content for testing truncation.</p>", 400)
	if len(html) <= threadEmailBodyMax {
		t.Fatalf("test html too short: %d bytes", len(html))
	}
	var reqCount int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		atomic.AddInt32(&reqCount, 1)
		switch req.URL.Path {
		case "/download/att_1":
			// The signed download URL: bytes, no auth.
			_, _ = w.Write([]byte("id,amount\n1,42\n"))
			return
		case "/" + emailID + "/attachments/att_1":
			if got := req.Header.Get("Authorization"); got != "Bearer testkey" {
				t.Errorf("attachment Authorization = %q", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "att_1", "download_url": srv.URL + "/download/att_1"})
			return
		case "/" + emailID:
		default:
			t.Errorf("unexpected fetch path %q", req.URL.Path)
		}
		if got := req.Header.Get("Authorization"); got != "Bearer testkey" {
			t.Errorf("fetch Authorization = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(receivedEmailMessage{
			From: "sender@example.com", To: []string{"token@in.sharats.me"}, Subject: "Order 42",
			Text: "hello", HTML: html,
			Attachments: []receivedMessageAttachment{{ID: "att_1", Filename: "report.csv", ContentType: "text/csv", Size: 15}},
		})
	}))
	t.Cleanup(srv.Close)
	oldURL := resendReceivingURL
	resendReceivingURL = srv.URL + "/"
	t.Cleanup(func() { resendReceivingURL = oldURL })
	t.Setenv("RESEND_API_KEY", "testkey")

	if r := tg.execute(ctx, threadCall("2", "get_email", map[string]any{})); r != "error: missing id" {
		t.Fatalf("missing id: %q", r)
	}
	if r := tg.execute(ctx, threadCall("3", "get_email", map[string]any{"id": "unknown_xyz"})); !strings.HasPrefix(r, "error: no inbound email with that id") {
		t.Fatalf("unknown id: %q", r)
	}
	if n := atomic.LoadInt32(&reqCount); n != 0 {
		t.Fatalf("unknown id must not reach Resend: %d requests", n)
	}

	r = tg.execute(ctx, threadCall("4", "get_email", map[string]any{"id": emailID}))
	var got map[string]any
	if err := json.Unmarshal([]byte(r), &got); err != nil {
		t.Fatalf("get_email result: %q (%v)", r, err)
	}
	if got["from"] != "sender@example.com" || got["subject"] != "Order 42" || got["text"] != "hello" {
		t.Fatalf("get_email: %v", got)
	}
	wantCut := len(html) - threadEmailBodyMax
	gotHTML, _ := got["html"].(string)
	if !strings.HasSuffix(gotHTML, fmt.Sprintf("… [cut: %d more characters]", wantCut)) {
		t.Fatalf("html truncation: %q", gotHTML)
	}
	if !strings.HasPrefix(gotHTML, html[:100]) {
		t.Fatalf("html head not preserved: %q", gotHTML[:100])
	}
	atts, _ := got["attachments"].([]any)
	if len(atts) != 1 || atts[0].(map[string]any)["filename"] != "report.csv" {
		t.Fatalf("attachments: %v", got["attachments"])
	}
	// A text-like attachment comes along with its content, fetched through
	// the attachment endpoint and its download URL.
	if text := atts[0].(map[string]any)["text"]; text != "id,amount\n1,42\n" {
		t.Fatalf("attachment text: %q", text)
	}
	scriptLabel, _ := got["script"].(string)
	if !strings.HasPrefix(scriptLabel, "script") {
		t.Fatalf("script label: %q", scriptLabel)
	}
	if n := atomic.LoadInt32(&reqCount); n != 3 {
		t.Fatalf("message + attachment + download = 3 fetches expected, got %d", n)
	}

	// Ownership: a receipt on another user's script reads the same as
	// unknown, and Resend is never contacted for it.
	var uid2 int64
	uid2 = insertTestUser(t, s.db, fmt.Sprintf("test-other-%d@dashql.local", time.Now().UnixNano()), "x", false)
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM users WHERE id = $1`, uid2) })
	var otherScriptID int64
	if err := s.db.QueryRow(ctx, `INSERT INTO scripts (title, code, team_id) VALUES ('Other', 'function main() {}', $1) RETURNING id`, teamOf(uid2)).Scan(&otherScriptID); err != nil {
		t.Fatalf("create other script: %v", err)
	}
	otherEmailID := fmt.Sprintf("em_other_%d", time.Now().UnixNano())
	if _, err := s.db.Exec(ctx,
		`INSERT INTO inbound_emails (email_id, script_id, sender, recipients, subject) VALUES ($1, $2, $3, $4, $5)`,
		otherEmailID, otherScriptID, "x@y.com", []string{"x@y.com"}, "Other subject"); err != nil {
		t.Fatalf("insert other receipt: %v", err)
	}

	before := atomic.LoadInt32(&reqCount)
	if r := tg.execute(ctx, threadCall("5", "get_email", map[string]any{"id": otherEmailID})); !strings.HasPrefix(r, "error: no inbound email with that id") {
		t.Fatalf("other user's email: %q", r)
	}
	if n := atomic.LoadInt32(&reqCount); n != before {
		t.Fatalf("another user's receipt must not reach Resend: %d requests (before %d)", n, before)
	}

	if l := tg.describeCall(threadCall("6", "get_email", map[string]any{"id": emailID})); l != "Reading inbound email "+emailID {
		t.Fatalf("describeCall: %q", l)
	}
}

// TestThreadTargetGetEmailOnRuns covers the "email" decoration
// get_script_runs and get_script attach to a run whose receipt names it: a
// run linked to a receipt carries an "email" object, a run without one
// doesn't.
func TestThreadTargetGetEmailOnRuns(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	tg := &threadTarget{s: s, teamID: teamOf(uid), userID: uid}

	r := tg.execute(ctx, threadCall("1", "create_script", map[string]any{"title": "Linked", "code": "function main(event) { console.log('ran') }"}))
	if !strings.HasPrefix(r, "ok: created script ") {
		t.Fatalf("create: %q", r)
	}
	var scriptID int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM scripts WHERE team_id = $1 AND title = 'Linked'`, teamOf(uid)).Scan(&scriptID); err != nil {
		t.Fatalf("created row: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM scripts WHERE id = $1`, scriptID) })

	// First run: nothing points a receipt at it.
	if r := tg.execute(ctx, threadCall("2", toolRunScript, map[string]any{"id": scriptID})); !strings.HasPrefix(r, "status: ok") {
		t.Fatalf("run 1: %q", r)
	}
	// Second (latest) run: linked to a receipt below.
	if r := tg.execute(ctx, threadCall("3", toolRunScript, map[string]any{"id": scriptID})); !strings.HasPrefix(r, "status: ok") {
		t.Fatalf("run 2: %q", r)
	}
	var runID int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM script_runs WHERE script_id = $1 ORDER BY id DESC LIMIT 1`, scriptID).Scan(&runID); err != nil {
		t.Fatalf("latest run: %v", err)
	}

	emailID := fmt.Sprintf("em_run_%d", time.Now().UnixNano())
	if _, err := s.db.Exec(ctx,
		`INSERT INTO inbound_emails (email_id, script_id, sender, recipients, subject) VALUES ($1, $2, $3, $4, $5)`,
		emailID, scriptID, "buyer@example.com", []string{"token@in.sharats.me"}, "Invoice 7"); err != nil {
		t.Fatalf("insert receipt: %v", err)
	}
	if _, err := s.db.Exec(ctx, `UPDATE inbound_emails SET run_id = $1 WHERE email_id = $2`, runID, emailID); err != nil {
		t.Fatalf("link receipt to run: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM inbound_emails WHERE email_id = $1`, emailID) })

	r = tg.execute(ctx, threadCall("4", "get_script_runs", map[string]any{"id": scriptID, "limit": 2}))
	var runs []map[string]any
	if err := json.Unmarshal([]byte(r), &runs); err != nil || len(runs) != 2 {
		t.Fatalf("get_script_runs: %q (%v)", r, err)
	}
	email, ok := runs[0]["email"].(map[string]any)
	if !ok {
		t.Fatalf("latest run should carry an email object: %v", runs[0])
	}
	if email["id"] != emailID || email["from"] != "buyer@example.com" || email["subject"] != "Invoice 7" || email["receivedAt"] == nil {
		t.Fatalf("email object: %v", email)
	}
	if _, ok := runs[1]["email"]; ok {
		t.Fatalf("older run without a receipt must not carry an email object: %v", runs[1])
	}

	r = tg.execute(ctx, threadCall("5", "get_script", map[string]any{"id": scriptID}))
	var got map[string]any
	if err := json.Unmarshal([]byte(r), &got); err != nil {
		t.Fatalf("get_script: %q (%v)", r, err)
	}
	lastRun, ok := got["lastRun"].(map[string]any)
	if !ok {
		t.Fatalf("lastRun missing: %v", got)
	}
	lastEmail, ok := lastRun["email"].(map[string]any)
	if !ok || lastEmail["id"] != emailID {
		t.Fatalf("get_script lastRun.email: %v", lastRun)
	}
}

// TestThreadTargetGetInboundEmails drives get_inbound_emails: summarising a
// script's receipts (a skipped one and a run-linked one), ownership (another
// user's script id errors, not merely reads empty), the no-script view
// (unowned receipts only — never this user's own script receipts), the two
// empty-result strings, and the tool-call label.
func TestThreadTargetGetInboundEmails(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	tg := &threadTarget{s: s, teamID: teamOf(uid), userID: uid}

	// The no-script empty string, checked only while the table is actually
	// empty of unowned receipts — this test doesn't own that global state,
	// so it can assert the message but must not force the state.
	var existingUnowned int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM inbound_emails WHERE script_id IS NULL`).Scan(&existingUnowned); err != nil {
		t.Fatalf("count existing unowned receipts: %v", err)
	}
	if existingUnowned == 0 {
		if r := tg.execute(ctx, threadCall("0", "get_inbound_emails", map[string]any{})); r != "no mail has arrived for an address no script owns" {
			t.Fatalf("empty no-script receipts: %q", r)
		}
	} else {
		t.Logf("skipping the no-script empty-string check: %d unowned receipt(s) already exist", existingUnowned)
	}

	r := tg.execute(ctx, threadCall("1", "create_script", map[string]any{"title": "Inbox", "code": "function main(event) { console.log('ran') }"}))
	if !strings.HasPrefix(r, "ok: created script ") {
		t.Fatalf("create: %q", r)
	}
	var scriptID int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM scripts WHERE team_id = $1 AND title = 'Inbox'`, teamOf(uid)).Scan(&scriptID); err != nil {
		t.Fatalf("created row: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(context.Background(), `DELETE FROM scripts WHERE id = $1`, scriptID) })

	// Empty: a script with no receipts yet.
	if r := tg.execute(ctx, threadCall("2", "get_inbound_emails", map[string]any{"script": scriptID})); r != "no mail has arrived for this script" {
		t.Fatalf("empty script receipts: %q", r)
	}

	// A run to link a receipt to.
	if r := tg.execute(ctx, threadCall("3", toolRunScript, map[string]any{"id": scriptID})); !strings.HasPrefix(r, "status: ok") {
		t.Fatalf("run: %q", r)
	}
	var runID int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM script_runs WHERE script_id = $1 ORDER BY id DESC LIMIT 1`, scriptID).Scan(&runID); err != nil {
		t.Fatalf("latest run: %v", err)
	}

	// Older receipt: linked to the run above.
	linkedEmailID := fmt.Sprintf("em_test_tool_linked_%d", time.Now().UnixNano())
	if _, err := s.db.Exec(ctx,
		`INSERT INTO inbound_emails (email_id, script_id, run_id, sender, recipients, subject) VALUES ($1, $2, $3, $4, $5, $6)`,
		linkedEmailID, scriptID, runID, "buyer@example.com", []string{"a@in.sharats.me"}, "Order 1"); err != nil {
		t.Fatalf("insert linked receipt: %v", err)
	}
	// Newer receipt: skipped because the script was disabled.
	skippedEmailID := fmt.Sprintf("em_test_tool_skipped_%d", time.Now().UnixNano())
	if _, err := s.db.Exec(ctx,
		`INSERT INTO inbound_emails (email_id, script_id, sender, recipients, subject, skipped) VALUES ($1, $2, $3, $4, $5, $6)`,
		skippedEmailID, scriptID, "buyer2@example.com", []string{"a@in.sharats.me"}, "Order 2", skippedDisabled); err != nil {
		t.Fatalf("insert skipped receipt: %v", err)
	}

	r = tg.execute(ctx, threadCall("4", "get_inbound_emails", map[string]any{"script": scriptID}))
	var got []map[string]any
	if err := json.Unmarshal([]byte(r), &got); err != nil || len(got) != 2 {
		t.Fatalf("get_inbound_emails(script): %q (%v)", r, err)
	}
	// Newest first: the skipped receipt was inserted after the linked one.
	if got[0]["id"] != skippedEmailID || got[0]["skipped"] != skippedDisabled {
		t.Fatalf("newest (skipped) entry: %v", got[0])
	}
	if _, ok := got[0]["run"]; ok {
		t.Fatalf("a skipped receipt must not carry a run: %v", got[0])
	}
	run, ok := got[1]["run"].(map[string]any)
	if got[1]["id"] != linkedEmailID || !ok || run["status"] != "ok" {
		t.Fatalf("older (linked) entry: %v", got[1])
	}
	if _, ok := got[1]["skipped"]; ok {
		t.Fatalf("a run-linked receipt must not carry skipped: %v", got[1])
	}

	// Ownership: another user's script id errors, distinct from an empty read.
	var uid2 int64
	uid2 = insertTestUser(t, s.db, fmt.Sprintf("test-other-%d@dashql.local", time.Now().UnixNano()), "x", false)
	t.Cleanup(func() { _, _ = s.db.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid2) })
	var otherScriptID int64
	if err := s.db.QueryRow(ctx, `INSERT INTO scripts (title, code, team_id) VALUES ('Other', 'function main() {}', $1) RETURNING id`, teamOf(uid2)).Scan(&otherScriptID); err != nil {
		t.Fatalf("create other script: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(context.Background(), `DELETE FROM scripts WHERE id = $1`, otherScriptID) })
	if r := tg.execute(ctx, threadCall("5", "get_inbound_emails", map[string]any{"script": otherScriptID})); !strings.HasPrefix(r, "error: no script with that id") {
		t.Fatalf("other user's script: %q", r)
	}

	// No script: only unowned receipts — never this user's script receipts,
	// which live under a different script_id, not NULL.
	unownedEmailID := fmt.Sprintf("em_test_tool_unowned_%d", time.Now().UnixNano())
	if _, err := s.db.Exec(ctx,
		`INSERT INTO inbound_emails (email_id, script_id, sender, recipients, subject, skipped) VALUES ($1, NULL, $2, $3, $4, $5)`,
		unownedEmailID, "nobody@example.com", []string{"stale@in.sharats.me"}, "Stale address", skippedNoScript); err != nil {
		t.Fatalf("insert unowned receipt: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DELETE FROM inbound_emails WHERE email_id = $1`, unownedEmailID)
	})

	r = tg.execute(ctx, threadCall("6", "get_inbound_emails", map[string]any{}))
	if err := json.Unmarshal([]byte(r), &got); err != nil {
		t.Fatalf("get_inbound_emails(no script): %q (%v)", r, err)
	}
	for _, e := range got {
		if e["id"] == linkedEmailID || e["id"] == skippedEmailID {
			t.Fatalf("no-script listing leaked this user's script receipt: %v", got)
		}
	}
	found := false
	for _, e := range got {
		if e["id"] == unownedEmailID {
			found = true
			if e["skipped"] != skippedNoScript {
				t.Fatalf("unowned entry: %v", e)
			}
		}
	}
	if !found {
		t.Fatalf("no-script listing missing the unowned receipt: %v", got)
	}

	if l := tg.describeCall(threadCall("7", "get_inbound_emails", map[string]any{"script": scriptID})); l != "Reading mail received by "+tg.entityLabel("script", scriptID) {
		t.Fatalf("describeCall(script): %q", l)
	}
	if l := tg.describeCall(threadCall("8", "get_inbound_emails", map[string]any{})); l != "Reading mail no script owns" {
		t.Fatalf("describeCall(no script): %q", l)
	}
}

// TestAgentToolTable pins what the model is given — the tools by name, in
// order — and which of them are consent-gated. Both come from the one table
// (agentTools), so a tool added, dropped, reordered or ungated shows up here.
func TestAgentToolTable(t *testing.T) {
	want := []string{
		"get_dashboard", "get_script", "get_script_runs", "get_script_run", "get_script_storage",
		"set_script_storage", "request_connection", "get_inbound_emails", "get_email", "get_api",
		"get_api_calls", "run_dashboard", "get_code_history", "get_code_version", "get_table_schema",
		"create_dashboard", "update_dashboard", "create_script", "update_script", "create_api", "update_api",
		"replace_in_code",
		"query_sql", "execute_sql", "run_script", "delete_dashboard", "delete_script", "delete_api", "delete_database",
	}
	gated := map[string]bool{
		"set_script_storage": true, "execute_sql": true, "run_script": true,
		"delete_dashboard": true, "delete_script": true, "delete_api": true, "delete_database": true,
	}
	tools := threadTools()
	if len(tools) != len(want) {
		t.Fatalf("%d tools declared, want %d", len(tools), len(want))
	}
	for i, tool := range tools {
		name := tool.Function.Name
		if name != want[i] {
			t.Errorf("tool %d is %s, want %s", i, name, want[i])
		}
		entry := agentToolByName[name]
		if entry == nil || entry.run == nil || entry.label == nil {
			t.Fatalf("%s has no complete entry in the table", name)
		}
		if entry.gated != gated[name] || needsApproval(name) != gated[name] {
			t.Errorf("%s gated = %v, want %v", name, entry.gated, gated[name])
		}
		if !json.Valid([]byte(entry.params)) {
			t.Errorf("%s: params is not valid JSON", name)
		}
	}
}

// gatedTurn runs one turn in which the model's first answer is calls, and
// its next (if the turn gets that far) is plain text. It returns the turn and
// how many times the model was asked.
func gatedTurn(t *testing.T, tg *threadTarget, transcript []ChatMessage, approvals []agentApproval, calls []ChatToolCall) (agentTurn, int32) {
	t.Helper()
	asked := fakeUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []ChatMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("upstream request: %v", err)
		}
		delta := map[string]any{"role": "assistant", "content": "done"}
		finish := "stop"
		// The model calls its tools once: when no tool has answered yet.
		answered := false
		for _, m := range req.Messages {
			answered = answered || m.Role == "tool"
		}
		if !answered && calls != nil {
			tcs := []map[string]any{}
			for i, c := range calls {
				tcs = append(tcs, map[string]any{"index": i, "id": c.ID, "type": "function", "function": c.Function})
			}
			delta = map[string]any{"role": "assistant", "tool_calls": tcs}
			finish = "tool_calls"
		}
		chunk, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": delta, "finish_reason": finish}}})
		fmt.Fprintf(w, "data: %s\n\ndata: {\"choices\":[],\"usage\":{\"estimated_cost\":0}}\n\ndata: [DONE]\n", chunk)
	})
	turn, err := runAgentTurn(context.Background(), tg, transcript, approvals, func(string) {}, func([]ChatMessage) error { return nil })
	if err != nil {
		t.Fatalf("turn: %v", err)
	}
	return turn, asked.Load()
}

// TestGatedToolsWaitForApproval pins the one place consent is enforced: the
// loop. Whatever gated tool the model calls, the turn pauses with the call
// unanswered — it did not run — while a plain tool beside it does run. Then,
// on a real script: a denial leaves it alone, an approval deletes it, and a
// verdict for anything but a pending gated call is refused.
func TestGatedToolsWaitForApproval(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	tg := &threadTarget{s: s, teamID: teamOf(uid), userID: uid}
	t.Setenv("DEEPINFRA_API_KEY", "test")
	t.Setenv("AGENT_MODEL", "test")
	hello := "go"
	start := []ChatMessage{{Role: "user", Content: &hello}}

	for _, tool := range agentTools {
		if !tool.gated {
			continue
		}
		calls := []ChatToolCall{
			threadCall("plain", "get_script", map[string]any{"id": 0}),
			threadCall("gated", tool.name, map[string]any{"id": 0}),
		}
		turn, asked := gatedTurn(t, tg, start, nil, calls)
		if turn.Outcome != turnAwaitingApproval || asked != 1 {
			t.Fatalf("%s: outcome %v after %d model calls, want a pause after 1", tool.name, turn.Outcome, asked)
		}
		var answeredIDs []string
		for _, m := range turn.Transcript {
			if m.Role == "tool" {
				answeredIDs = append(answeredIDs, m.ToolCallID)
			}
		}
		if len(answeredIDs) != 1 || answeredIDs[0] != "plain" {
			t.Fatalf("%s: answered calls %v, want only the plain one", tool.name, answeredIDs)
		}
		if p := pendingApprovals(tg, turn.Transcript); len(p) != 1 || p[0].ToolCallID != "gated" {
			t.Fatalf("%s: pending %+v, want the gated call", tool.name, p)
		}
	}

	var scriptID int64
	if err := s.db.QueryRow(ctx, `INSERT INTO scripts (title, code, team_id) VALUES ('Gate', 'function main() {}', $1) RETURNING id`, teamOf(uid)).Scan(&scriptID); err != nil {
		t.Fatal(err)
	}
	exists := func() bool {
		var n int
		if err := s.db.QueryRow(ctx, `SELECT count(*) FROM scripts WHERE id = $1`, scriptID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	del := []ChatToolCall{threadCall("del", "delete_script", map[string]any{"id": scriptID})}
	paused, _ := gatedTurn(t, tg, start, nil, del)
	if paused.Outcome != turnAwaitingApproval || !exists() {
		t.Fatalf("an unapproved delete: outcome %v, script exists %v", paused.Outcome, exists())
	}

	for _, id := range []string{"nope", "plain"} {
		tr := append([]ChatMessage{}, paused.Transcript...)
		if _, err := resolveApprovals(ctx, tg, &tr, []agentApproval{{ToolCallID: id, Approved: true}}, func(string) {}); err == nil {
			t.Fatalf("a verdict for %q, which is not a pending gated call, was accepted", id)
		}
	}

	denied, _ := gatedTurn(t, tg, paused.Transcript, []agentApproval{{ToolCallID: "del", Approved: false, Reason: "no"}}, nil)
	if denied.Outcome != turnFinished || !exists() {
		t.Fatalf("a denied delete: outcome %v, script exists %v", denied.Outcome, exists())
	}
	approved, _ := gatedTurn(t, tg, paused.Transcript, []agentApproval{{ToolCallID: "del", Approved: true}}, nil)
	if approved.Outcome != turnFinished || exists() {
		t.Fatalf("an approved delete: outcome %v, script exists %v", approved.Outcome, exists())
	}
}

// TestPendingCardsNameEntities: a fresh target (a GET, a reload) names the
// entity on a pending card by its title, not its id — the titles are loaded
// before the cards are described.
func TestPendingCardsNameEntities(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dashID := insertTestDashboard(t, s, uid, insertTestDatabase(t, s, uid))
	transcript := []ChatMessage{{Role: "assistant", ToolCalls: []ChatToolCall{
		threadCall("c1", "delete_dashboard", map[string]any{"id": dashID}),
	}}}
	st := s.threadState(context.Background(), &threadTarget{s: s, teamID: teamOf(uid), userID: uid}, &agentThread{}, transcript)
	p := st["pendingQueries"].([]agentPendingQuery)
	if len(p) != 1 || !strings.Contains(p[0].Label, "“Agent test”") {
		t.Fatalf("pending card: %+v, want it to name the dashboard by title", p)
	}
}
