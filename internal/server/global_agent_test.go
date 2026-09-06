package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
		if !tg.needsApproval(name) {
			t.Errorf("%s must need approval", name)
		}
	}
	for _, name := range []string{"get_dashboard", "create_dashboard", "update_script", toolReplaceInCode, toolGetTableSchema} {
		if tg.needsApproval(name) {
			t.Errorf("%s must not need approval", name)
		}
	}
	if tg.batchTool() != toolReplaceInCode {
		t.Fatalf("batch tool = %q", tg.batchTool())
	}
	// Every declared tool the target treats specially exists in the
	// declaration list, and vice versa.
	declared := map[string]bool{}
	for _, tool := range threadTools() {
		declared[tool.Function.Name] = true
	}
	for _, name := range []string{"get_dashboard", "get_script", "get_script_runs", "get_api", toolGetTableSchema,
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
	tg := &threadTarget{s: s, userID: uid}

	if r, _ := tg.execute(ctx, threadCall("1", "create_dashboard", map[string]any{"title": "Sales", "code": "function main() { return sqlToTable(db`Nope`, \"SELECT 1\") }"})); !strings.HasPrefix(r, "error: verification failed") {
		t.Fatalf("unknown database must fail verification: %q", r)
	}
	r, ch := tg.execute(ctx, threadCall("2", "create_dashboard", map[string]any{"title": " Sales ", "description": "Daily sales", "code": dashCode(testDBTitle, "SELECT 1 AS a")}))
	if ch || !strings.HasPrefix(r, "ok: created dashboard ") {
		t.Fatalf("create: %q %v", r, ch)
	}
	var id int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM dashboards WHERE user_id = $1 AND title = 'Sales'`, uid).Scan(&id); err != nil {
		t.Fatalf("created row: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM dashboards WHERE id = $1`, id) })

	r, _ = tg.execute(ctx, threadCall("3", "get_dashboard", map[string]any{"id": id}))
	var got map[string]any
	if err := json.Unmarshal([]byte(r), &got); err != nil || got["title"] != "Sales" || got["description"] != "Daily sales" {
		t.Fatalf("get: %q (%v)", r, err)
	}
	if dbs, _ := got["databases"].([]any); len(dbs) != 1 || dbs[0] != testDBTitle {
		t.Fatalf("databases = %v", got["databases"])
	}

	if r, _ := tg.execute(ctx, threadCall("4", "update_dashboard", map[string]any{"id": id})); !strings.HasPrefix(r, "error: nothing to change") {
		t.Fatalf("empty update: %q", r)
	}
	if r, _ := tg.execute(ctx, threadCall("5", "update_dashboard", map[string]any{"id": id, "title": "Sales 2", "code": "function main() { return 42 }"})); !strings.HasPrefix(r, "error: verification failed") {
		t.Fatalf("bad code must not apply: %q", r)
	}
	var title string
	if err := s.db.QueryRow(ctx, `SELECT title FROM dashboards WHERE id = $1`, id).Scan(&title); err != nil || title != "Sales" {
		t.Fatalf("a failed update must change nothing: %q %v", title, err)
	}
	if r, _ := tg.execute(ctx, threadCall("6", "update_dashboard", map[string]any{"id": id, "title": "Sales 2"})); !strings.HasPrefix(r, "ok: updated dashboard") {
		t.Fatalf("update title: %q", r)
	}

	// replace_in_code: a coupled batch on one entity is one verified change.
	results, _ := tg.executeBatch(ctx, []ChatToolCall{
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
	results, _ = tg.executeBatch(ctx, []ChatToolCall{
		threadCall("9", toolReplaceInCode, map[string]any{"kind": "dashboard", "id": id, "old": "SELECT 2 AS c", "new": "SELECT nope FROM nowhere"}),
	})
	if !strings.HasPrefix(results[0], "error: verification failed") {
		t.Fatalf("bad replacement: %v", results)
	}
	results, _ = tg.executeBatch(ctx, []ChatToolCall{
		threadCall("10", toolReplaceInCode, map[string]any{"kind": "widget", "id": id, "old": "a", "new": "b"}),
	})
	if !strings.HasPrefix(results[0], "error: kind must be") {
		t.Fatalf("bad kind: %v", results)
	}

	// Deletes never run through execute, only through the consent path.
	if r, _ := tg.execute(ctx, threadCall("11", "delete_dashboard", map[string]any{"id": id})); !strings.Contains(r, "approval") {
		t.Fatalf("delete via execute: %q", r)
	}
	if r := tg.runApproved(ctx, threadCall("12", "delete_dashboard", map[string]any{"id": id})); r != "ok: deleted dashboard "+jsonNumber(id) {
		t.Fatalf("delete: %q", r)
	}
	if r := tg.runApproved(ctx, threadCall("13", "delete_dashboard", map[string]any{"id": id})); !strings.HasPrefix(r, "error: no dashboard") {
		t.Fatalf("second delete: %q", r)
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
	tg := &threadTarget{s: s, userID: uid, clientTZ: "Asia/Kolkata"}

	if r, _ := tg.execute(ctx, threadCall("1", "create_script", map[string]any{"title": "X", "code": "const = 1"})); !strings.Contains(r, "syntax error") {
		t.Fatalf("bad code: %q", r)
	}
	if r, _ := tg.execute(ctx, threadCall("2", "create_script", map[string]any{"title": "X", "code": "function main() {}", "schedule": "nope"})); !strings.Contains(r, "invalid schedule") {
		t.Fatalf("bad schedule: %q", r)
	}
	r, _ := tg.execute(ctx, threadCall("3", "create_script", map[string]any{"title": "Nightly", "description": "Logs", "code": "function main(event) { console.log('hi', event.type) }", "schedule": "30 13 * * *"}))
	if !strings.HasPrefix(r, "ok: created script ") || !strings.Contains(r, "next runs: ") || !strings.Contains(r, "13:30 UTC = ") || !strings.Contains(r, "19:00 IST") {
		t.Fatalf("create: %q", r)
	}
	var id int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM scripts WHERE user_id = $1 AND title = 'Nightly'`, uid).Scan(&id); err != nil {
		t.Fatalf("created row: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM scripts WHERE id = $1`, id) })

	r, _ = tg.execute(ctx, threadCall("4", "get_script", map[string]any{"id": id}))
	var got map[string]any
	if err := json.Unmarshal([]byte(r), &got); err != nil || got["title"] != "Nightly" || got["enabled"] != true || got["inboundEmail"] == nil || got["nextRuns"] == nil {
		t.Fatalf("get: %q (%v)", r, err)
	}
	if r, _ := tg.execute(ctx, threadCall("5", "get_script_runs", map[string]any{"id": id})); r != "no runs yet" {
		t.Fatalf("runs before any: %q", r)
	}

	if r, _ := tg.execute(ctx, threadCall("6", "update_script", map[string]any{"id": id, "enabled": false})); !strings.HasSuffix(r, ", disabled") {
		t.Fatalf("disable: %q", r)
	}
	if r, _ := tg.execute(ctx, threadCall("7", "update_script", map[string]any{"id": id, "enabled": true, "schedule": ""})); !strings.HasSuffix(r, ", manual only") {
		t.Fatalf("manual: %q", r)
	}

	if r := tg.runApproved(ctx, threadCall("8", toolRunScript, map[string]any{"id": id})); !strings.HasPrefix(r, "status: ok") || !strings.Contains(r, "hi manual") {
		t.Fatalf("run: %q", r)
	}
	r, _ = tg.execute(ctx, threadCall("9", "get_script_runs", map[string]any{"id": id, "limit": 1}))
	var runs []map[string]any
	if err := json.Unmarshal([]byte(r), &runs); err != nil || len(runs) != 1 || runs[0]["status"] != "ok" || runs[0]["trigger"] != "manual" {
		t.Fatalf("runs: %q (%v)", r, err)
	}

	results, _ := tg.executeBatch(ctx, []ChatToolCall{
		threadCall("10", toolReplaceInCode, map[string]any{"kind": "script", "id": id, "old": "'hi'", "new": "'bye'"}),
	})
	if results[0] != "ok" {
		t.Fatalf("replace: %v", results)
	}
	if r := tg.runApproved(ctx, threadCall("11", "delete_script", map[string]any{"id": id})); !strings.HasPrefix(r, "ok: deleted script") {
		t.Fatalf("delete: %q", r)
	}
	if r, _ := tg.execute(ctx, threadCall("12", "get_script", map[string]any{"id": id})); !strings.HasPrefix(r, "error: no script") {
		t.Fatalf("get after delete: %q", r)
	}
}

// TestThreadTargetApis drives the API tools: the name rule, verification by
// preparing the write against the database, partial updates, and delete.
func TestThreadTargetApis(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)
	ctx := context.Background()
	tg := &threadTarget{s: s, userID: uid}

	if r, _ := tg.execute(ctx, threadCall("1", "create_api", map[string]any{"name": "bad_name", "title": "T", "database": testDBTitle, "sql": "DELETE FROM users WHERE id = $id"})); !strings.HasPrefix(r, "error: name must match") {
		t.Fatalf("bad name: %q", r)
	}
	if r, _ := tg.execute(ctx, threadCall("2", "create_api", map[string]any{"name": "sel", "title": "T", "database": testDBTitle, "sql": "SELECT 1"})); !strings.Contains(r, "must be an INSERT, UPDATE, or DELETE") {
		t.Fatalf("select: %q", r)
	}
	if r, _ := tg.execute(ctx, threadCall("3", "create_api", map[string]any{"name": "bad-sql", "title": "T", "database": testDBTitle, "sql": "DELETE FROM nowhere WHERE id = $id"})); !strings.HasPrefix(r, "error: verification failed") {
		t.Fatalf("bad sql: %q", r)
	}
	r, _ := tg.execute(ctx, threadCall("4", "create_api", map[string]any{"name": "Drop-User", "title": "Drop user", "database": testDBTitle, "sql": "DELETE FROM users WHERE id = $id"}))
	if !strings.HasPrefix(r, "ok: created api ") || !strings.Contains(r, "POST /api/q/drop-user") {
		t.Fatalf("create: %q", r)
	}
	var id int64
	var key string
	if err := s.db.QueryRow(ctx, `SELECT id, api_key FROM apis WHERE user_id = $1 AND name = 'drop-user'`, uid).Scan(&id, &key); err != nil || key == "" {
		t.Fatalf("created row: %v key=%q", err, key)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM apis WHERE id = $1`, id) })

	r, _ = tg.execute(ctx, threadCall("5", "get_api", map[string]any{"id": id}))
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

	if r, _ := tg.execute(ctx, threadCall("6", "update_api", map[string]any{"id": id, "sql": "DELETE FROM users WHERE id = $id AND email = $email"})); !strings.HasPrefix(r, "ok: updated api") {
		t.Fatalf("update sql: %q", r)
	}
	results, _ := tg.executeBatch(ctx, []ChatToolCall{
		threadCall("7", toolReplaceInCode, map[string]any{"kind": "api", "id": id, "old": "AND email = $email", "new": ""}),
	})
	if results[0] != "ok" {
		t.Fatalf("replace: %v", results)
	}
	a, err := s.fetchApi(ctx, uid, id)
	if err != nil || len(a.Params) != 1 || a.Params[0].Name != "id" {
		t.Fatalf("params after replace: %+v %v", a, err)
	}
	if r := tg.runApproved(ctx, threadCall("8", "delete_api", map[string]any{"id": id})); !strings.HasPrefix(r, "ok: deleted api") {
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
	tg := &threadTarget{s: s, userID: uid}

	if r := tg.runApproved(ctx, threadCall("1", "delete_database", map[string]any{"id": dbID})); !strings.Contains(r, "still used by 1") {
		t.Fatalf("guarded delete: %q", r)
	}
	if _, err := s.db.Exec(ctx, `DELETE FROM dashboards WHERE id = $1`, dashID); err != nil {
		t.Fatal(err)
	}
	if r := tg.runApproved(ctx, threadCall("2", "delete_database", map[string]any{"id": dbID})); !strings.HasPrefix(r, "ok: deleted database") {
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
	if err := s.db.QueryRow(ctx, `INSERT INTO agent_threads (user_id, title) VALUES ($1, 'First') RETURNING id`, uid).Scan(&id); err != nil {
		t.Fatal(err)
	}
	content := "run it"
	transcript := []ChatMessage{
		{Role: "user", Content: &content},
		{Role: "assistant", ToolCalls: []ChatToolCall{threadCall("c1", toolExecuteSQL, map[string]any{"database": "Main", "sql": "SELECT 1"})}},
	}
	if err := s.saveChat(ctx, "thread_id", id, transcript); err != nil {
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
