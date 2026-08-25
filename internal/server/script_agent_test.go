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
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dashql/migrations"
)

func scriptCall(id, name string, args map[string]any) ChatToolCall {
	b, _ := json.Marshal(args)
	return ChatToolCall{ID: id, Type: "function", Function: ChatFunction{Name: name, Arguments: string(b)}}
}

// TestScriptTargetExecute covers the pure (non-DB) tool semantics: field
// edits, schedule validation, syntax-checked code edits, and the batch rule.
func TestScriptTargetExecute(t *testing.T) {
	sc := &Script{Code: "console.log(1)\nconsole.log(2)\n", Enabled: true, Timezone: "UTC"}
	tg := &scriptTarget{sc: sc}
	ctx := context.Background()

	if r, ch := tg.execute(ctx, scriptCall("1", "set_title", map[string]any{"title": " Stars "})); r != "ok" || !ch || sc.Title != "Stars" {
		t.Fatalf("set_title: %q %v %q", r, ch, sc.Title)
	}
	if r, ch := tg.execute(ctx, scriptCall("2", "set_title", map[string]any{"title": " "})); ch || !strings.HasPrefix(r, "error") {
		t.Fatalf("blank title should fail: %q %v", r, ch)
	}
	if r, ch := tg.execute(ctx, scriptCall("3", "set_schedule", map[string]any{"schedule": "0 19 * * *"})); !ch || !strings.HasPrefix(r, "ok, next run") || sc.Schedule != "0 19 * * *" || sc.Timezone != "UTC" {
		t.Fatalf("set_schedule: %q %v", r, ch)
	}
	// A zone may ride along; a bad one is rejected without touching the script.
	if r, ch := tg.execute(ctx, scriptCall("3b", "set_schedule", map[string]any{"schedule": "0 19 * * *", "timezone": "Asia/Kolkata"})); !ch || !strings.Contains(r, "IST") || sc.Timezone != "Asia/Kolkata" {
		t.Fatalf("set_schedule with zone: %q %v %q", r, ch, sc.Timezone)
	}
	if r, ch := tg.execute(ctx, scriptCall("3c", "set_schedule", map[string]any{"schedule": "0 19 * * *", "timezone": "Nope/Nope"})); ch || !strings.Contains(r, "invalid time zone") || sc.Timezone != "Asia/Kolkata" {
		t.Fatalf("bad zone: %q %v %q", r, ch, sc.Timezone)
	}
	if r, ch := tg.execute(ctx, scriptCall("4", "set_schedule", map[string]any{"schedule": "nope"})); ch || !strings.Contains(r, "invalid schedule") || sc.Schedule != "0 19 * * *" {
		t.Fatalf("bad schedule should fail and keep old: %q %v %q", r, ch, sc.Schedule)
	}
	if r, ch := tg.execute(ctx, scriptCall("5", "set_schedule", map[string]any{"schedule": ""})); !ch || !strings.HasPrefix(r, "ok, manual only") || sc.Schedule != "" {
		t.Fatalf("clearing schedule: %q %v", r, ch)
	}
	if r, ch := tg.execute(ctx, scriptCall("6", "set_code", map[string]any{"code": "const = 1"})); ch || !strings.Contains(r, "syntax error") {
		t.Fatalf("bad code should fail: %q %v", r, ch)
	}
	if r, ch := tg.execute(ctx, scriptCall("7", "set_code", map[string]any{"code": "await sleep(1)\nconsole.log('x')"})); r != "ok" || !ch {
		t.Fatalf("set_code: %q %v", r, ch)
	}
	// Coupled batch: individually the first edit leaves an unbalanced brace.
	sc.Code = "function f() {\n  return 1\n}\nf()\n"
	results, ch := tg.executeBatch(ctx, []ChatToolCall{
		scriptCall("8", "replace_in_code", map[string]any{"old": "return 1\n}", "new": "if (true) {\n    return 1"}),
		scriptCall("9", "replace_in_code", map[string]any{"old": "f()\n", "new": "  }\n}\nconsole.log(f())\n"}),
	})
	if !ch || results[0] != "ok" || results[1] != "ok" || !strings.Contains(sc.Code, "console.log(f())") {
		t.Fatalf("coupled batch: %v %v\n%s", results, ch, sc.Code)
	}
	before := sc.Code
	results, ch = tg.executeBatch(ctx, []ChatToolCall{
		scriptCall("10", "replace_in_code", map[string]any{"old": "console.log(f())", "new": "console.log(f()"}),
	})
	if ch || !strings.Contains(results[0], "syntax error") || sc.Code != before {
		t.Fatalf("batch breaking syntax must not apply: %v %v", results, ch)
	}
	results, ch = tg.executeBatch(ctx, []ChatToolCall{
		scriptCall("11", "replace_in_code", map[string]any{"old": "return", "new": "x"}),
		scriptCall("12", "replace_in_code", map[string]any{"old": "zzz", "new": "y"}),
	})
	if ch || results[0] != "error: old not found" && results[1] != "error: old not found" {
		t.Fatalf("missing old: %v %v", results, ch)
	}
	if r, ch := tg.execute(ctx, scriptCall("13", toolRunScript, map[string]any{})); ch || !strings.Contains(r, "approval") {
		t.Fatalf("run_script must not run autonomously: %q %v", r, ch)
	}
	if r, ch := tg.execute(ctx, scriptCall("14", "nope", map[string]any{})); ch || r != "error: unknown tool" {
		t.Fatalf("unknown tool: %q %v", r, ch)
	}
}

// TestScriptAgentPersistence exercises the DB side: create-on-first-change
// (with a default title), update, an approved run recorded as a manual run,
// the chat storage under script_id, and the request validation of the
// endpoint (no upstream call is made for those).
func TestScriptAgentPersistence(t *testing.T) {
	dbURL := os.Getenv("DB_URL")
	if dbURL == "" {
		t.Skip("DB_URL not set; skipping DB-backed test")
	}
	pool, err := pgxpool.New(context.Background(), dbURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := migrations.Run(pool); err != nil {
		t.Fatalf("migrations: %v", err)
	}
	seq := atomic.AddInt64(&testUserSeq, 1)
	var uid int64
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO users (email, password_hash) VALUES ($1, 'x') RETURNING id`,
		fmt.Sprintf("sag-%d-%d@dashql.local", time.Now().UnixNano(), seq)).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid) })
	s := New(pool)
	ctx := context.Background()

	tg := &scriptTarget{s: s, userID: uid, sc: &Script{Enabled: true, Schedule: "@daily", Timezone: "UTC"}}
	if r, _ := tg.execute(ctx, scriptCall("1", "set_code", map[string]any{"code": "console.log('hi')"})); r != "ok" {
		t.Fatal(r)
	}
	if err := tg.persist(ctx); err != nil {
		t.Fatal(err)
	}
	if tg.sc.ID == 0 || tg.sc.Title != "Untitled script" || tg.sc.NextRunAt == nil {
		t.Fatalf("create-on-persist: %+v", tg.sc)
	}
	id := tg.sc.ID
	tg.execute(ctx, scriptCall("2", "set_title", map[string]any{"title": "Hi"}))
	if err := tg.persist(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := s.fetchScript(ctx, uid, id)
	if err != nil || got.Title != "Hi" || got.Code != "console.log('hi')" {
		t.Fatalf("update: %v %+v", err, got)
	}

	// Approved run: recorded as a manual run, outcome rendered for the model.
	out := tg.runApproved(ctx, scriptCall("3", toolRunScript, map[string]any{}))
	if !strings.HasPrefix(out, "status: ok\n") || !strings.Contains(out, "log:\nhi\n") {
		t.Fatalf("runApproved: %q", out)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM script_runs WHERE script_id = $1 AND trigger = 'manual' AND status = 'ok'`, id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("run not recorded: %v %d", err, n)
	}
	tg.sc.Code = "throw new Error('boom')"
	if out := tg.runApproved(ctx, scriptCall("4", toolRunScript, map[string]any{})); !strings.HasPrefix(out, "status: error\nerror: ") || !strings.Contains(out, "boom") {
		t.Fatalf("failed run: %q", out)
	}

	// Chat storage under script_id, through the HTTP handlers.
	req := func(method, path, body string) *http.Request {
		var r *http.Request
		if body != "" {
			r = httptest.NewRequest(method, path, strings.NewReader(body))
		} else {
			r = httptest.NewRequest(method, path, nil)
		}
		return withTestUser(r, uid)
	}
	path := "/api/scripts/" + strconv.FormatInt(id, 10) + "/chat"
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req(http.MethodPut, path, `{"messages":[{"role":"user","content":"hello"},{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"run_script","arguments":"{}"}}]}]}`))
	if rec.Code != 200 {
		t.Fatalf("put chat: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req(http.MethodGet, path, ""))
	var chat struct {
		Messages []ChatMessage `json:"messages"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &chat); err != nil || len(chat.Messages) != 2 || chat.Messages[1].ToolCalls[0].ID != "c1" {
		t.Fatalf("get chat: %d %s", rec.Code, rec.Body.String())
	}
	if p := pendingFor(tg, chat.Messages); len(p) != 1 || p[0].ToolCallID != "c1" || p[0].Label == "" {
		t.Fatalf("pending run should be reported with a label: %+v", p)
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req(http.MethodGet, "/api/scripts/999999999/chat", ""))
	if rec.Code != 404 {
		t.Fatalf("missing script chat: %d", rec.Code)
	}

	// Endpoint validation happens before any upstream call.
	for _, body := range []string{`{}`, `{"messages":[{"role":"user","content":"x"}]}`, `{"messages":[{"role":"nope"}],"form":{}}`} {
		rec = httptest.NewRecorder()
		s.ServeHTTP(rec, req(http.MethodPost, "/api/scripts/agent/chat", body))
		if rec.Code != 400 {
			t.Fatalf("%s: %d (want 400)", body, rec.Code)
		}
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req(http.MethodPost, "/api/scripts/agent/chat", `{"messages":[{"role":"user","content":"x"}],"form":{},"scriptId":999999999}`))
	if rec.Code != 404 {
		t.Fatalf("unknown script: %d", rec.Code)
	}

	// Deleting the script cascades its chat.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req(http.MethodDelete, "/api/scripts/"+strconv.FormatInt(id, 10), ""))
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM llm_messages WHERE script_id = $1`, id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("chat should cascade: %v %d", err, n)
	}
}
