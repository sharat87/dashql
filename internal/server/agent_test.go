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
