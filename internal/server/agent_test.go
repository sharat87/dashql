package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"dashql/migrations"
)

// --- test setup ------------------------------------------------------------

// testUserSeq makes throwaway test-user emails unique across tests and runs.
var testUserSeq int64

// newTestAgentServer connects to the config DB (DB_URL), applies migrations,
// and returns a Server backed by it plus the id of a throwaway test user it
// creates. All test fixtures (databases, dashboards, apis) are owned by that
// user and deleted with it (ON DELETE CASCADE) on cleanup, so tests never
// pollute the owner's account — the very isolation the ownership model exists
// to provide. Skips when DB_URL is unset so the package still builds/tests
// without a database.
func newTestAgentServer(t *testing.T) (*Server, int64) {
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

	// Inserted directly (bypassing the signup allowlist) so a test can run
	// without touching the owner's credentials. Cascade removes its databases,
	// dashboards, apis, and their llm_messages.
	seq := atomic.AddInt64(&testUserSeq, 1)
	var uid int64
	err = pool.QueryRow(context.Background(), `
		INSERT INTO users (email, password_hash)
		VALUES ($1, 'test-hash')
		RETURNING id
	`, fmt.Sprintf("test-%d-%d@dashql.local", time.Now().UnixNano(), seq)).Scan(&uid)
	if err != nil {
		t.Fatalf("create test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid)
	})
	return New(pool), uid
}

// withTestUser stamps the test user onto the request context so the auth-gated
// handlers under test see a logged-in, verified user (the real ServeHTTP
// middleware would have done this from the session row).
func withTestUser(r *http.Request, userID int64) *http.Request {
	return withUser(r, &User{ID: userID, EmailVerified: true})
}

// insertTestDatabase inserts a configured-database row that mirrors DB_URL, so
// it is actually connectable, owned by userID. Save-time inference connects to
// the target database to verify the SQL (the Parse), so a fake/unreachable row
// would fail every create/update. The row is deleted on test cleanup.
func insertTestDatabase(t *testing.T, s *Server, userID int64) int64 {
	t.Helper()
	u, err := url.Parse(os.Getenv("DB_URL"))
	if err != nil {
		t.Fatalf("parse DB_URL: %v", err)
	}
	host := u.Hostname()
	port := 5432
	if p := u.Port(); p != "" {
		if port, err = strconv.Atoi(p); err != nil {
			t.Fatalf("parse DB_URL port: %v", err)
		}
	}
	db := strings.TrimPrefix(u.Path, "/")
	user := u.User.Username()
	pass, _ := u.User.Password()

	var id int64
	err = s.db.QueryRow(context.Background(), `
		INSERT INTO databases (title, host, port, database, "user", password, user_id)
		VALUES ('Agent test DB', $1, $2, $3, $4, $5, $6)
		RETURNING id
	`, host, port, db, user, pass, userID).Scan(&id)
	if err != nil {
		t.Fatalf("insert database: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DELETE FROM databases WHERE id = $1`, id)
	})
	return id
}

// insertTestDashboard inserts a throwaway dashboard owned by userID, its code
// naming dbID's database by title (looked up from the row), and links it in
// dashboard_databases the way saveDashboardRow would. No transcript — its
// llm_messages rows cascade away with it. The row is deleted on test cleanup.
// The dashboards table has no ON DELETE CASCADE to its database, so this must
// run before the database's cleanup — registering it here (after
// insertTestDatabase) does exactly that, since t.Cleanup runs LIFO.
func insertTestDashboard(t *testing.T, s *Server, userID, dbID int64) int64 {
	t.Helper()
	var title string
	if err := s.db.QueryRow(context.Background(),
		`SELECT title FROM databases WHERE id = $1`, dbID).Scan(&title); err != nil {
		t.Fatalf("lookup database title: %v", err)
	}
	var id int64
	err := s.db.QueryRow(context.Background(), `
		INSERT INTO dashboards (title, description, code, user_id)
		VALUES ('Agent test', '', $1, $2)
		RETURNING id
	`, dashCode(title, "SELECT 1"), userID).Scan(&id)
	if err != nil {
		t.Fatalf("insert dashboard: %v", err)
	}
	if _, err := s.db.Exec(context.Background(),
		`INSERT INTO dashboard_databases (dashboard_id, database_id) VALUES ($1, $2)`, id, dbID); err != nil {
		t.Fatalf("insert dashboard_databases: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DELETE FROM dashboards WHERE id = $1`, id)
	})
	return id
}

// testDBTitle is the title insertTestDatabase gives its row — the title a
// dashboard's db`Title` tag must name to reach it.
const testDBTitle = "Agent test DB"

// dashCode is the smallest dashboard program around one SQL statement — the
// current sqlToTable(db`Title`, sql) shape.
func dashCode(title, sql string) string {
	return "function main() { return sqlToTable(db`" + title + "`, \"" + sql + "\") }"
}

// dashCodeJSON is dashCode(title, sql) as a JSON string literal, for request
// bodies.
func dashCodeJSON(title, sql string) string {
	b, _ := json.Marshal(dashCode(title, sql))
	return string(b)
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

// quoteLiteral wraps a string as a single-quoted Postgres literal, escaping
// embedded single quotes, for constructing test SQL with literal filters.
func quoteLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// --- tool execution (pure, no DB needed) -----------------------------------

// TestParamsFromSQL verifies params are a pure function of the SQL: one
// BindParam per $placeholder, in first-seen order, deduped. There is no
// metadata to preserve — a param is just a name — so the result is always
// fresh from the SQL, never merged with a prior set.
func TestParamsFromSQL(t *testing.T) {
	got := paramsFromSQL("SELECT * FROM t WHERE level = $level AND name = $name")
	want := []BindParam{{Name: "level"}, {Name: "name"}}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d; got %#v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("param %d: got %#v, want %#v", i, got[i], want[i])
		}
	}
	// No placeholders → empty (non-nil) set.
	if got := paramsFromSQL("SELECT 1"); len(got) != 0 {
		t.Fatalf("expected empty params, got %#v", got)
	}
	// Duplicates collapse to one.
	if got := paramsFromSQL("SELECT $a WHERE a = $a"); len(got) != 1 || got[0].Name != "a" {
		t.Fatalf("dedupe: got %#v", got)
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

// TestExecuteToolUnknownDatabaseFailsVerification verifies the successor to
// the old "no database selected" guard: now that a dashboard's database lives
// in its code (db`Title`), set_code and replace_in_code refuse to apply and
// report a clear "unknown database" error when the new code names a title
// that doesn't resolve to one of the user's databases, and the dashboard's
// code is left untouched. DB-backed, since resolving a title means querying
// the user's databases; skips without DB_URL.
func TestExecuteToolUnknownDatabaseFailsVerification(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)

	original := dashCode(testDBTitle, "SELECT 1")

	dash := &Dashboard{Code: original}
	badCode, _ := json.Marshal(dashCode("NoSuchDB", "SELECT * FROM nope"))
	res, changed := s.executeTool(context.Background(), uid, dash, newToolCall("set_code", `{"code":`+string(badCode)+`}`))
	if !strings.Contains(res, "unknown database") {
		t.Fatalf("set_code unknown-db: got %q", res)
	}
	if changed {
		t.Fatal("set_code unknown-db should report un-changed")
	}
	if dash.Code != original {
		t.Fatalf("set_code should not have applied, Code = %q", dash.Code)
	}

	dash = &Dashboard{Code: original}
	res, changed = s.executeTool(context.Background(), uid, dash, newToolCall("replace_in_code",
		`{"old":"`+testDBTitle+`","new":"NoSuchDB"}`))
	if !strings.Contains(res, "unknown database") {
		t.Fatalf("replace_in_code unknown-db: got %q", res)
	}
	if changed {
		t.Fatal("replace_in_code unknown-db should report un-changed")
	}
	if dash.Code != original {
		t.Fatalf("replace_in_code should not have applied, Code = %q", dash.Code)
	}
}

// TestExecuteToolSetCodeMultiWidget verifies set_code accepts a dashboard
// whose code returns an array of widgets (a markdown block plus two tables)
// — every table is verified against the database it names, so the edit
// applies and dash.Code/Params update — and that a subsequent set_code
// supplying an invalid widget (an unknown type here) fails verification with
// a message prefixed "widget N", leaving the last-good code untouched.
// DB-backed; skips without DB_URL.
func TestExecuteToolSetCodeMultiWidget(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)

	dash := &Dashboard{Code: dashCode(testDBTitle, "SELECT 1")}

	goodCode := "function main() {\n" +
		"  return [\n" +
		"    markdown(\"# Overview\"),\n" +
		"    sqlToTable(db`" + testDBTitle + "`, \"SELECT 1 AS a\"),\n" +
		"    sqlToTable(db`" + testDBTitle + "`, \"SELECT 2 AS b\")\n" +
		"  ]\n" +
		"}"
	goodJSON, _ := json.Marshal(goodCode)
	res, changed := s.executeTool(context.Background(), uid, dash, newToolCall("set_code", `{"code":`+string(goodJSON)+`}`))
	if res != "ok" || !changed {
		t.Fatalf("set_code multi-widget: %q changed=%v", res, changed)
	}
	if dash.Code != goodCode {
		t.Fatalf("dash.Code = %q, want the new multi-widget code", dash.Code)
	}
	if len(dash.Params) != 0 {
		t.Fatalf("params = %#v, want none (neither table declares a $param)", dash.Params)
	}

	badCode := `function main() { return {type: "chart"} }`
	badJSON, _ := json.Marshal(badCode)
	res, changed = s.executeTool(context.Background(), uid, dash, newToolCall("set_code", `{"code":`+string(badJSON)+`}`))
	if changed {
		t.Fatal("set_code with an unknown widget type should not apply")
	}
	if !strings.HasPrefix(res, "error: verification failed: widget") {
		t.Fatalf("res = %q, want it to start with \"error: verification failed: widget\"", res)
	}
	if dash.Code != goodCode {
		t.Fatalf("dash.Code should still be the last good code, got %q", dash.Code)
	}
}

// TestExecuteToolNonSQL verifies the tools that don't touch a database apply to
// the dashboard and return "ok": title and description. (There is no set_param
// tool — params are a pure function of the SQL.)
func TestExecuteToolNonSQL(t *testing.T) {
	s := &Server{}
	dash := &Dashboard{
		Params: []BindParam{{Name: "level"}},
	}

	res, changed := s.executeTool(context.Background(), 0, dash, newToolCall("set_title", `{"title":"My dash"}`))
	if res != "ok" || !changed {
		t.Fatalf("set_title: %q changed=%v", res, changed)
	}
	if dash.Title != "My dash" {
		t.Fatalf("title = %q", dash.Title)
	}

	res, changed = s.executeTool(context.Background(), 0, dash, newToolCall("set_description", `{"description":"desc"}`))
	if res != "ok" || !changed {
		t.Fatalf("set_description: %q changed=%v", res, changed)
	}
	if dash.Description != "desc" {
		t.Fatalf("description = %q", dash.Description)
	}

	// set_param no longer exists — calling it is an unknown tool.
	res, _ = s.executeTool(context.Background(), 0, dash, newToolCall("set_param", `{"name":"level","type":"number"}`))
	if !strings.Contains(res, "unknown tool") {
		t.Fatalf("set_param should be unknown now: %q", res)
	}
}

// TestExecuteToolErrors verifies the tool rejection paths that don't need a DB:
// malformed args, unknown tools, and replace_in_code's exact-once guarantee.
func TestExecuteToolErrors(t *testing.T) {
	s := &Server{}
	dash := &Dashboard{Code: `function main() { return sqlToTable("SELECT a, a FROM t") }`}

	res, changed := s.executeTool(context.Background(), 0, dash, newToolCall("set_code", `not json`))
	if !strings.Contains(res, "invalid arguments") || changed {
		t.Fatalf("malformed args: %q changed=%v", res, changed)
	}
	res, changed = s.executeTool(context.Background(), 0, dash, newToolCall("bogus_tool", `{}`))
	if !strings.Contains(res, "unknown tool") || changed {
		t.Fatalf("unknown tool: %q changed=%v", res, changed)
	}
	res, changed = s.executeTool(context.Background(), 0, dash, newToolCall("replace_in_code", `{"old":"a","new":"b"}`))
	if !strings.Contains(res, "appears more than once") || changed {
		t.Fatalf("replace multi-match: %q changed=%v", res, changed)
	}
	res, changed = s.executeTool(context.Background(), 0, dash, newToolCall("replace_in_code", `{"old":"zzz","new":"b"}`))
	if !strings.Contains(res, "not found") || changed {
		t.Fatalf("replace no-match: %q changed=%v", res, changed)
	}
	// SQL untouched by all the above.
	if dash.Code != `function main() { return sqlToTable("SELECT a, a FROM t") }` {
		t.Fatalf("Code should be untouched, got %q", dash.Code)
	}
}

// TestCountReplacements verifies countReplacements counts substring
// occurrences and reports the index of the first. Pure — no DB needed.
func TestCountReplacements(t *testing.T) {
	cases := []struct {
		old, src string
		count    int
		idx      int
	}{
		{"SELECT", "SELECT 1", 1, 0},
		{"x", "SELECT a WHERE a = x", 1, 19},
		{"a", "SELECT a, a FROM t", 2, 7},
		{"zzz", "SELECT 1", 0, -1},
	}
	for _, c := range cases {
		count, idx := countReplacements(c.old, c.src)
		if count != c.count || idx != c.idx {
			t.Errorf("countReplacements(%q,%q) = (%d,%d), want (%d,%d)", c.old, c.src, count, idx, c.count, c.idx)
		}
	}
}

// TestExecuteReplaceBatchCouple verifies the batch-apply behavior that this
// change exists for: two replace_in_code calls in one message that are each
// individually invalid but jointly valid are applied and verified together as
// one change, so both succeed rather than both failing. DB-backed; skips
// without DB_URL.
func TestExecuteReplaceBatchCouple(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)

	// Deliberately the dashboard-210 shape: switching a column that appears in
	// BOTH the SELECT and the GROUP BY. Each half on its own is invalid SQL
	// (select a column while grouping by a different one), so verifying them
	// individually rejects the batch nobody could have intended to split.
	dash := &Dashboard{
		Code: dashCode(testDBTitle, "SELECT migration_name FROM migration_log GROUP BY migration_name"),
	}
	batch := []ChatToolCall{
		newToolCall("replace_in_code", `{"old":"SELECT migration_name","new":"SELECT created_at"}`),
		newToolCall("replace_in_code", `{"old":"GROUP BY migration_name","new":"GROUP BY created_at"}`),
	}

	results, changed := s.executeReplaceBatch(context.Background(), uid, dash, batch)
	if !changed {
		t.Fatalf("batch should have changed the dashboard")
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d: %#v", len(results), results)
	}
	for i, r := range results {
		if r != "ok" {
			t.Fatalf("result %d = %q, want ok", i, r)
		}
	}
	want := dashCode(testDBTitle, "SELECT created_at FROM migration_log GROUP BY created_at")
	if dash.Code != want {
		t.Fatalf("dash.Code = %q, want %q", dash.Code, want)
	}
	// The combined dashboard code is valid, so its params re-derived cleanly (none here).
	if dash.Params == nil {
		t.Fatalf("params should be a non-nil, empty set after a batch code edit")
	}
}

// TestExecuteReplaceBatchBadMatchFailsWholeBatch verifies a single bad match
// inside a batch aborts the whole batch: later replacements are not applied and
// the dashboard is left untouched. DB-backed; skips without DB_URL.
func TestExecuteReplaceBatchBadMatchFailsWholeBatch(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)

	dash := &Dashboard{
		Code: dashCode(testDBTitle, "SELECT migration_name FROM migration_log GROUP BY migration_name"),
	}
	// First replace targets text that doesn't exist (typo), second is a
	// perfectly good edit. The batch must not apply either.
	batch := []ChatToolCall{
		newToolCall("replace_in_code", `{"old":"SELECT nope_column","new":"SELECT created_at"}`),
		newToolCall("replace_in_code", `{"old":"GROUP BY migration_name","new":"GROUP BY created_at"}`),
	}

	results, changed := s.executeReplaceBatch(context.Background(), uid, dash, batch)
	if changed {
		t.Fatal("batch with a bad match should not change the dashboard")
	}
	if !strings.Contains(results[0], "old not found") {
		t.Fatalf("result 0 = %q, want a not-found error", results[0])
	}
	if !strings.Contains(results[1], "not applied") {
		t.Fatalf("result 1 = %q, want a not-applied marker", results[1])
	}
	if dash.Code != dashCode(testDBTitle, "SELECT migration_name FROM migration_log GROUP BY migration_name") {
		t.Fatalf("dash.Code should be untouched, got %q", dash.Code)
	}
}

// TestExecuteReplaceBatchVerifyFailureFailsWholeBatch verifies that when the
// combined SQL of a batch genuinely fails verification, no edit is applied and
// every call in the batch reports the verification error. DB-backed; skips
// without DB_URL.
func TestExecuteReplaceBatchVerifyFailureFailsWholeBatch(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)

	dash := &Dashboard{
		Code: dashCode(testDBTitle, "SELECT migration_name FROM migration_log GROUP BY migration_name"),
	}
	// Each edit is individually fine, but the combined SQL references a column
	// that doesn't exist, so the joint verification fails — and the whole batch
	// is rejected, not half-applied.
	batch := []ChatToolCall{
		newToolCall("replace_in_code", `{"old":"SELECT migration_name","new":"SELECT bogus_col"}`),
		newToolCall("replace_in_code", `{"old":"GROUP BY migration_name","new":"GROUP BY bogus_col"}`),
	}

	results, changed := s.executeReplaceBatch(context.Background(), uid, dash, batch)
	if changed {
		t.Fatal("batch that doesn't verify should not change the dashboard")
	}
	for i, r := range results {
		if !strings.Contains(r, "verification failed") {
			t.Fatalf("result %d = %q, want a verification-failed error", i, r)
		}
	}
	if dash.Code != dashCode(testDBTitle, "SELECT migration_name FROM migration_log GROUP BY migration_name") {
		t.Fatalf("dash.Code should be untouched, got %q", dash.Code)
	}
}

// TestDashboardFormRoundTrip verifies the Dashboard <-> agentForm conversion
// preserves every field. Params are just names now (derived from the returned table SQL), so
// they copy straight across. Pure — no DB needed.
func TestDashboardFormRoundTrip(t *testing.T) {
	f := agentForm{
		Title:       "T",
		Description: "D",
		Code:        `function main() { return sqlToTable(db` + "`X`" + `, "SELECT $level") }`,
		Params:      []BindParam{{Name: "level"}},
	}
	d := &Dashboard{
		Title:       f.Title,
		Description: f.Description,
		Code:        f.Code,
		Params:      f.Params,
	}
	back := dashboardToAgentForm(d)
	if back.Title != f.Title || back.Description != f.Description || back.Code != f.Code {
		t.Fatalf("round-trip mismatch: got %#v", back)
	}
	if len(back.Params) != 1 || back.Params[0].Name != "level" {
		t.Fatalf("round-trip params: %#v", back.Params)
	}
}

// TestAgentDashboardRowPersistence verifies the agent's row helpers create and
// update a dashboard row, with the working object keeping its id. DB-backed.
func TestAgentDashboardRowPersistence(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)
	d := &Dashboard{
		Title:       "Agent built",
		Description: "",
		Code:        dashCode(testDBTitle, "SELECT $level"),
		Params:      []BindParam{{Name: "level"}},
	}
	if err := s.createDashboardRow(context.Background(), uid, d); err != nil {
		t.Fatalf("create: %v", err)
	}
	if d.ID == 0 {
		t.Fatal("create should set the working object's id")
	}

	d.Title = "Renamed"
	if err := s.updateDashboardRow(context.Background(), uid, d); err != nil {
		t.Fatalf("update: %v", err)
	}

	got, err := s.fetchDashboard(context.Background(), uid, d.ID)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if got.Title != "Renamed" {
		t.Fatalf("title = %q, want Renamed", got.Title)
	}
	if len(got.Params) != 1 || got.Params[0].Name != "level" {
		t.Fatalf("params = %#v", got.Params)
	}
}

func TestAgentChatValidation(t *testing.T) {
	s, _ := newTestAgentServer(t)

	cases := []struct {
		name    string
		payload string
	}{
		{"empty messages", `{"messages":[],"form":{"title":"t"}}`},
		{"bad role", `{"messages":[{"role":"wizard","content":"hi"}],"form":{"title":"t"}}`},
		{"user no content", `{"messages":[{"role":"user"}],"form":{"title":"t"}}`},
		{"assistant empty", `{"messages":[{"role":"assistant"}],"form":{"title":"t"}}`},
		{"tool missing id", `{"messages":[{"role":"tool","content":"x"}],"form":{"title":"t"}}`},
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
	// by the form naming no database (a dashboard's database lives in its code,
	// and an empty/new-dashboard form is fine), and no network call was
	// attempted.
	s, _ := newTestAgentServer(t)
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
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	id := insertTestDashboard(t, s, uid, dbID)

	transcript := `[
		{"role":"user","content":"add a level param"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"set_code","arguments":"{\"sql\":\"SELECT * FROM t WHERE level=$level\"}"}}]},
		{"role":"tool","tool_call_id":"call_1","name":"set_code","content":"ok"}
	]`

	chatPath := "/api/dashboards/" + strconv.FormatInt(id, 10) + "/chat"

	rec := httptest.NewRecorder()
	preq := httptest.NewRequest(http.MethodPut, chatPath, strings.NewReader(`{"messages":`+transcript+`}`))
	s.putDashboardChat(rec, withTestUser(preq, uid))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	grec := httptest.NewRecorder()
	greq := httptest.NewRequest(http.MethodGet, chatPath, nil)
	s.getDashboardChat(grec, withTestUser(greq, uid))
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
	empty := insertTestDashboard(t, s, uid, dbID)
	erec := httptest.NewRecorder()
	ereq := httptest.NewRequest(http.MethodGet, "/api/dashboards/"+strconv.FormatInt(empty, 10)+"/chat", nil)
	s.getDashboardChat(erec, withTestUser(ereq, uid))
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
	s, uid := newTestAgentServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/dashboards/99999999/chat",
		strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`))
	s.putDashboardChat(rec, withTestUser(req, uid))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("code = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
}

func TestChatGetMissingDashboard(t *testing.T) {
	s, uid := newTestAgentServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/dashboards/99999999/chat", nil)
	s.getDashboardChat(rec, withTestUser(req, uid))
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
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	id := insertTestDashboard(t, s, uid, dbID)

	// Seed a transcript through the PUT endpoint, then update the dashboard's
	// form fields, and verify the transcript still reads back intact.
	transcript := `{"messages":[{"role":"user","content":"original transcript"}]}`
	preq := httptest.NewRequest(http.MethodPut,
		"/api/dashboards/"+strconv.FormatInt(id, 10)+"/chat",
		strings.NewReader(transcript))
	prec := httptest.NewRecorder()
	s.putDashboardChat(prec, withTestUser(preq, uid))
	if prec.Code != http.StatusOK {
		t.Fatalf("seed PUT code = %d, want 200; body=%s", prec.Code, prec.Body.String())
	}

	rec := httptest.NewRecorder()
	body := fmt.Sprintf(`{"title":"New title","description":"","code":%s,"params":[]}`, dashCodeJSON(testDBTitle, "SELECT 42"))
	req := httptest.NewRequest(http.MethodPut, "/api/dashboards/"+strconv.FormatInt(id, 10), strings.NewReader(body))
	s.updateDashboard(rec, withTestUser(req, uid))
	if rec.Code != http.StatusOK {
		t.Fatalf("update code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	grec := httptest.NewRecorder()
	greq := httptest.NewRequest(http.MethodGet,
		"/api/dashboards/"+strconv.FormatInt(id, 10)+"/chat", nil)
	s.getDashboardChat(grec, withTestUser(greq, uid))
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
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	id := insertTestDashboard(t, s, uid, dbID)

	transcript := `{"messages":[{"role":"user","content":"a"},{"role":"assistant","content":"b"}]}`
	preq := httptest.NewRequest(http.MethodPut,
		"/api/dashboards/"+strconv.FormatInt(id, 10)+"/chat",
		strings.NewReader(transcript))
	prec := httptest.NewRecorder()
	s.putDashboardChat(prec, withTestUser(preq, uid))
	if prec.Code != http.StatusOK {
		t.Fatalf("seed PUT code = %d; body=%s", prec.Code, prec.Body.String())
	}

	dreq := httptest.NewRequest(http.MethodDelete,
		"/api/dashboards/"+strconv.FormatInt(id, 10), nil)
	drec := httptest.NewRecorder()
	s.deleteDashboard(drec, withTestUser(dreq, uid))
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

// testSlug makes a unique, valid api-name slug from a test's name so api name
// uniqueness can't collide across tests or against leftover rows from a prior
// run. Lowercases and maps any non-[a-z0-9_-] rune to '_'.
func testSlug(t *testing.T) string {
	t.Helper()
	s := strings.ToLower(t.Name())
	return strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			return r
		}
		return '-'
	}, s)
}

// TestCreateDashboardInfersParams verifies the create endpoint infers params
// from the SQL against the target database (names from the placeholders, types
// from the resolved parameter OIDs) and ignores any client-sent params. $level
// is compared to `id` (int4), so its inferred type is "number".
func TestCreateDashboardInfersParams(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)

	body := fmt.Sprintf(`{"title":"T","description":"","code":%s,"params":[{"name":"bogus","type":"text"}]}`,
		dashCodeJSON(testDBTitle, "SELECT * FROM migration_log WHERE id = $level"))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/dashboards", strings.NewReader(body))
	s.createDashboard(rec, withTestUser(req, uid))
	if rec.Code != http.StatusOK {
		t.Fatalf("create code = %d, body=%s", rec.Code, rec.Body.String())
	}
	var got struct {
		Dashboard Dashboard `json:"dashboard"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DELETE FROM dashboards WHERE id = $1`, got.Dashboard.ID)
	})
	want := []BindParam{{Name: "level", Type: "number"}}
	if len(got.Dashboard.Params) != 1 || got.Dashboard.Params[0] != want[0] {
		t.Fatalf("params = %#v, want %#v (bogus client param ignored; $level inferred as number from id)", got.Dashboard.Params, want)
	}
}

// TestUpdateDashboardDerivesParams verifies update re-infers params from the
// new SQL against the target database and ignores client-sent params. $level
// (→ id, int4) is "number"; $name (→ migration_name, text) is "text".
func TestUpdateDashboardDerivesParams(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)

	var id int64
	if err := s.db.QueryRow(context.Background(), `
		INSERT INTO dashboards (title, description, code, user_id)
		VALUES ('T', '', $1, $2)
		RETURNING id`, dashCode(testDBTitle, "SELECT $level"), uid).Scan(&id); err != nil {
		t.Fatalf("insert dashboard: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DELETE FROM dashboards WHERE id = $1`, id)
	})

	body := fmt.Sprintf(`{"title":"T","description":"","code":%s,"params":[{"name":"bogus"}]}`,
		dashCodeJSON(testDBTitle, "SELECT * FROM migration_log WHERE id = $level AND migration_name = $name"))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/dashboards/"+strconv.FormatInt(id, 10), strings.NewReader(body))
	s.updateDashboard(rec, withTestUser(req, uid))
	if rec.Code != http.StatusOK {
		t.Fatalf("update code = %d, body=%s", rec.Code, rec.Body.String())
	}
	var got struct {
		Dashboard Dashboard `json:"dashboard"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := []BindParam{{Name: "level", Type: "number"}, {Name: "name", Type: "text"}}
	if len(got.Dashboard.Params) != 2 || got.Dashboard.Params[0] != want[0] || got.Dashboard.Params[1] != want[1] {
		t.Fatalf("params = %#v, want %#v (inferred from new SQL; bogus client param ignored)", got.Dashboard.Params, want)
	}
}

// TestCreateApiInfersParams verifies the api create endpoint infers params
// from the SQL against the target database and ignores client-sent params.
// $x is inserted into migration_name (text), so its inferred type is "text".
func TestCreateApiInfersParams(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	name := testSlug(t)
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DELETE FROM apis WHERE name = $1`, name)
	})

	body := fmt.Sprintf(`{"name":%q,"title":"T","description":"","sql":"INSERT INTO migration_log (migration_name) VALUES ($x)","params":[{"name":"bogus"}],"databaseId":%d}`, name, dbID)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/apis", strings.NewReader(body))
	s.createApi(rec, withTestUser(req, uid))
	if rec.Code != http.StatusOK {
		t.Fatalf("create code = %d, body=%s", rec.Code, rec.Body.String())
	}
	var got struct {
		Api Api `json:"api"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := []BindParam{{Name: "x", Type: "text"}}
	if len(got.Api.Params) != 1 || got.Api.Params[0] != want[0] {
		t.Fatalf("params = %#v, want %#v (bogus client param ignored; $x inferred as text from migration_name)", got.Api.Params, want)
	}
}

// TestUpdateApiDerivesParams verifies api update re-infers params from the new
// SQL against the target database and ignores client-sent params. $x (→
// migration_name, text) is "text"; $y (→ id, int4) is "number".
func TestUpdateApiDerivesParams(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	name := testSlug(t)

	var id int64
	if err := s.db.QueryRow(context.Background(), `
		INSERT INTO apis (name, title, description, sql, database_id, user_id)
		VALUES ($1, 'T', '', 'INSERT INTO migration_log (migration_name) VALUES ($x)', $2, $3)
		RETURNING id`, name, dbID, uid).Scan(&id); err != nil {
		t.Fatalf("insert api: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DELETE FROM apis WHERE id = $1`, id)
	})

	// `name` travels with every update now that the URL path is editable.
	body := fmt.Sprintf(`{"name":%q,"title":"T","description":"","sql":"INSERT INTO migration_log (migration_name, id) VALUES ($x, $y)","params":[{"name":"bogus"}],"databaseId":%d}`, name, dbID)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/apis/"+strconv.FormatInt(id, 10), strings.NewReader(body))
	s.updateApi(rec, withTestUser(req, uid))
	if rec.Code != http.StatusOK {
		t.Fatalf("update code = %d, body=%s", rec.Code, rec.Body.String())
	}
	var got struct {
		Api Api `json:"api"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := []BindParam{{Name: "x", Type: "text"}, {Name: "y", Type: "number"}}
	if len(got.Api.Params) != 2 || got.Api.Params[0] != want[0] || got.Api.Params[1] != want[1] {
		t.Fatalf("params = %#v, want %#v (inferred from new SQL; bogus client param ignored)", got.Api.Params, want)
	}
}

// TestInferParams verifies the server infers each $placeholder's display type
// from its Postgres parameter OID by preparing the (positional-rewritten) SQL.
// Postgres resolves the type from the SQL context — a cast here, since there's
// no table — so this needs no fixtures. DB-backed: skips without DB_URL.
func TestInferParams(t *testing.T) {
	url := os.Getenv("DB_URL")
	if url == "" {
		t.Skip("DB_URL not set; skipping DB-backed inference test")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })

	cases := []struct {
		sql      string
		name     string
		wantType string
	}{
		{"SELECT $x::int", "x", "number"},
		{"SELECT $b::bool", "b", "bool"},
		{"SELECT $d::date", "d", "date"},
		{"SELECT $s::text", "s", "text"},
		{"SELECT $s", "s", "text"},       // ambiguous, no context → text
		{"SELECT $a + 1", "a", "number"}, // int arithmetic context → int4
		{"SELECT 1", "", ""},             // no placeholders
	}
	for _, c := range cases {
		ps, err := inferParams(ctx, conn, c.sql)
		if err != nil {
			t.Errorf("%q: infer error: %v", c.sql, err)
			continue
		}
		if c.name == "" {
			if len(ps) != 0 {
				t.Errorf("%q: want no params, got %#v", c.sql, ps)
			}
			continue
		}
		if len(ps) != 1 || ps[0].Name != c.name || ps[0].Type != c.wantType {
			t.Errorf("%q: got %#v, want [{%s %s}]", c.sql, ps, c.name, c.wantType)
		}
	}
}

// TestInferParamsDedupes verifies a placeholder used twice is one param whose
// type is inferred from the typed context (not the bare `IS NULL` usage).
func TestInferParamsDedupes(t *testing.T) {
	url := os.Getenv("DB_URL")
	if url == "" {
		t.Skip("DB_URL not set; skipping DB-backed inference test")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })

	// $x appears twice, both usages cast to int → one param, type number.
	// (A bare `IS NULL` usage plus a cast is genuinely ambiguous to Postgres
	// and yields 42P08, so both usages must carry type context here.)
	ps, err := inferParams(ctx, conn, "SELECT $x::int, $x::int")
	if err != nil {
		t.Fatalf("infer: %v", err)
	}
	if len(ps) != 1 || ps[0].Name != "x" || ps[0].Type != "number" {
		t.Fatalf("got %#v, want [{x number}]", ps)
	}
}

// TestCreateDashboardBadSQLFailsSave verifies the collapse: the inference
// (Parse) IS the verification, so a save with bad SQL fails loudly with the
// Postgres message rather than silently storing an unverified query. The
// pre-save verify endpoint is gone — saving is the verify now.
func TestCreateDashboardBadSQLFailsSave(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)

	// Defensive cleanup: if a regression lets the save through, don't leak the
	// row. Registered before the request so it runs even on a fatal.
	const title = "Bad SQL test (cleanup)"
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DELETE FROM dashboards WHERE title = $1`, title)
	})

	// Bad column — Parse fails; the message is surfaced verbatim as a 400.
	body := fmt.Sprintf(`{"title":%q,"description":"","code":%s}`, title, dashCodeJSON(testDBTitle, "SELECT nonexistent FROM migration_log"))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/dashboards", strings.NewReader(body))
	s.createDashboard(rec, withTestUser(req, uid))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("create code = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "does not exist") {
		t.Fatalf("body should surface the Postgres column error, got %s", rec.Body.String())
	}
	// Confirm nothing was saved.
	var n int
	if err := s.db.QueryRow(context.Background(),
		`SELECT count(*) FROM dashboards WHERE title = $1`, title).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Errorf("bad-SQL save should not have created a row, got %d", n)
	}
}

// --- execute_sql approval infrastructure -----------------------------------

func TestPendingToolCall(t *testing.T) {
	mk := func(id, name, args string) ChatMessage {
		return ChatMessage{Role: "assistant", Content: ptr(""), ToolCalls: []ChatToolCall{{
			ID: id, Type: "function", Function: ChatFunction{Name: name, Arguments: args},
		}}}
	}

	// A fresh, unanswered execute_sql is pending.
	tr := []ChatMessage{mk("call_q", "execute_sql", `{"sql":"SELECT 1"}`)}
	if p := pendingToolCall(tr, "call_q"); p == nil || p.ID != "call_q" {
		t.Fatalf("expected call_q pending, got %#v", p)
	}

	// An answering tool message clears the pending state.
	tr = append(tr, ChatMessage{Role: "tool", ToolCallID: "call_q", Name: "execute_sql", Content: ptr("ok")})
	if p := pendingToolCall(tr, "call_q"); p != nil {
		t.Fatalf("call_q should no longer be pending after a tool answer, got %#v", p)
	}

	// Non-matching ids are not pending.
	if p := pendingToolCall(tr, "nope"); p != nil {
		t.Fatalf("call id should not be pending, got %#v", p)
	}
}

// TestPendingSQLQueries verifies pendingSQLQueries collects every unanswered
// execute_sql across the transcript, in order, and drops answered ones and
// other tool types. Pure — no DB needed.
func TestPendingSQLQueries(t *testing.T) {
	assistantWith := func(toolCalls ...ChatToolCall) ChatMessage {
		return ChatMessage{Role: "assistant", Content: ptr(""), ToolCalls: toolCalls}
	}
	sqlCall := func(id, sql string) ChatToolCall {
		return ChatToolCall{ID: id, Type: "function", Function: ChatFunction{Name: "execute_sql", Arguments: `{"sql":"` + sql + `"}`}}
	}
	setTitle := ChatToolCall{ID: "call_t", Type: "function", Function: ChatFunction{Name: "set_title", Arguments: `{"title":"X"}`}}

	tr := []ChatMessage{
		{Role: "user", Content: ptr("inspect")},
		assistantWith(sqlCall("call_1", "SELECT 1"), sqlCall("call_2", "SELECT 2"), setTitle),
	}
	got := pendingSQLQueries(tr)
	if len(got) != 2 || got[0].ToolCallID != "call_1" || got[1].ToolCallID != "call_2" {
		t.Fatalf("expected [call_1 call_2], got %#v", got)
	}
	if got[0].SQL != "SELECT 1" || got[1].SQL != "SELECT 2" {
		t.Fatalf("SQL not parsed: %#v", got)
	}

	// Once answered, a query drops out of the pending set.
	tr = append(tr, ChatMessage{Role: "tool", ToolCallID: "call_1", Name: "execute_sql", Content: ptr("1 row")})
	got = pendingSQLQueries(tr)
	if len(got) != 1 || got[0].ToolCallID != "call_2" {
		t.Fatalf("answered call_1 should drop out, got %#v", got)
	}

	// No pending queries → nil.
	tr = append(tr, ChatMessage{Role: "tool", ToolCallID: "call_2", Name: "execute_sql", Content: ptr("2 rows")})
	if got := pendingSQLQueries(tr); got != nil {
		t.Fatalf("expected nil when nothing is pending, got %#v", got)
	}
}

// TestExecuteAgentQuery verifies an approved query reads bounded rows back into
// a compact model-facing transcript, that it runs read-only (writes fail), and
// that bad SQL surfaces a clean error string. DB-backed; skips without DB_URL.
func TestExecuteAgentQuery(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)

	// Insert a recognizable row (with a unique name) into migration_log via the
	// pool so the query has something to return.
	unique := fmt.Sprintf("agent-exec-%d", time.Now().UnixNano())
	if _, err := s.db.Exec(context.Background(),
		`INSERT INTO migration_log (migration_name) VALUES ($1)`, unique); err != nil {
		t.Fatalf("seed migration_log: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DELETE FROM migration_log WHERE migration_name = $1`, unique)
	})

	// A bounded distinct query returns the seeded name. (No bound params — the
	// tool receives only raw SQL, so literal over filters here.)
	got := s.executeAgentQuery(context.Background(), uid, dbID,
		`SELECT migration_name FROM migration_log WHERE migration_name = `+quoteLiteral(unique)+` LIMIT 5`)
	if !strings.Contains(got, unique) {
		t.Fatalf("expected the seeded name in result, got %q", got)
	}

	// Read-only enforcement: a write attempt must fail (the whole point of the
	// access-mode boundary).
	got = s.executeAgentQuery(context.Background(), uid, dbID,
		`DELETE FROM migration_log WHERE migration_name = `+quoteLiteral(unique))
	if !strings.Contains(got, "error:") {
		t.Fatalf("write query should fail read-only, got %q", got)
	}

	// Bad SQL surfaces a clean error, not a panic.
	got = s.executeAgentQuery(context.Background(), uid, dbID, `SELECT nonexistent_col FROM migration_log`)
	if !strings.Contains(got, "error:") {
		t.Fatalf("bad SQL should report error, got %q", got)
	}
}
