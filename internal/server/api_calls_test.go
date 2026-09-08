package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestPublicApiRecordsCalls drives POST /api/q/{name} against a real
// database and checks every answer leaves a receipt (api_calls.go): a
// successful call (200, body echoed back, rows affected), a bad-JSON body
// (400) and a wrong name for a valid key (404, JSON — never http.NotFound)
// all land as receipts, newest first; then GET /api/apis/{id}/calls and the
// agent's get_api_calls read them back, and another user's api id errors.
func TestPublicApiRecordsCalls(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	ctx := context.Background()

	conn, err := s.connectDatabase(ctx, uid, dbID)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if _, err := conn.Exec(ctx, `
		DROP TABLE IF EXISTS api_calls_test_tbl;
		CREATE TABLE api_calls_test_tbl (id bigserial PRIMARY KEY, name text)
	`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	conn.Close(ctx)
	t.Cleanup(func() {
		c, err := s.connectDatabase(context.Background(), uid, dbID)
		if err != nil {
			return
		}
		_, _ = c.Exec(context.Background(), `DROP TABLE IF EXISTS api_calls_test_tbl`)
		c.Close(context.Background())
	})

	tg := &threadTarget{s: s, userID: uid}
	r := tg.execute(ctx, threadCall("1", "create_api", map[string]any{
		"name": "record-name", "title": "Record", "database": testDBTitle,
		"sql": "INSERT INTO api_calls_test_tbl (name) VALUES ($name)",
	}))
	if !strings.HasPrefix(r, "ok: created api ") {
		t.Fatalf("create: %q", r)
	}
	var id int64
	var key string
	if err := s.db.QueryRow(ctx, `SELECT id, api_key FROM apis WHERE user_id = $1 AND name = 'record-name'`, uid).Scan(&id, &key); err != nil || key == "" {
		t.Fatalf("created row: %v key=%q", err, key)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM apis WHERE id = $1`, id) })

	call := func(name, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/q/"+name, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		s.servePublicApi(rec, req)
		return rec
	}

	// Good call: 200, and the body plus rows affected are on the receipt.
	rec := call("record-name", `{"name":"alice"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("good call: %d %s", rec.Code, rec.Body.String())
	}

	// Bad JSON body: 400, recorded before any database connection is made.
	rec = call("record-name", `not json`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json: %d %s", rec.Code, rec.Body.String())
	}

	// Wrong name for a valid key: JSON 404 (was http.NotFound), recorded too.
	rec = call("wrong-name", `{}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("wrong name: %d %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("wrong name content-type = %q, want application/json", ct)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] == nil {
		t.Fatalf("wrong name body must be JSON with an error: %s (%v)", rec.Body.String(), err)
	}

	calls, err := s.listApiCalls(ctx, id, 20)
	if err != nil {
		t.Fatalf("listApiCalls: %v", err)
	}
	if len(calls) != 3 {
		t.Fatalf("calls = %d, want 3", len(calls))
	}
	// Newest first: wrong name, bad json, good.
	if calls[0].Status != http.StatusNotFound || calls[0].Error == "" {
		t.Fatalf("call[0] (wrong name) = %+v", calls[0])
	}
	if calls[1].Status != http.StatusBadRequest || calls[1].Error == "" {
		t.Fatalf("call[1] (bad json) = %+v", calls[1])
	}
	if calls[2].Status != http.StatusOK || calls[2].Error != "" || calls[2].RowsAffected == nil || *calls[2].RowsAffected != 1 {
		t.Fatalf("call[2] (good) = %+v", calls[2])
	}
	var storedBody map[string]any
	if err := json.Unmarshal(calls[2].Body, &storedBody); err != nil || storedBody["name"] != "alice" {
		t.Fatalf("call[2] body = %s, want the request body", calls[2].Body)
	}

	// GET /api/apis/{id}/calls, newest first.
	getRec := httptest.NewRecorder()
	getReq := withTestUser(httptest.NewRequest(http.MethodGet, "/api/apis/"+strconv.FormatInt(id, 10)+"/calls", nil), uid)
	s.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET calls: %d %s", getRec.Code, getRec.Body.String())
	}
	var listed struct {
		Calls []map[string]any `json:"calls"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &listed); err != nil || len(listed.Calls) != 3 {
		t.Fatalf("GET calls body: %s (%v)", getRec.Body.String(), err)
	}
	if listed.Calls[0]["status"] != float64(http.StatusNotFound) {
		t.Fatalf("GET calls[0] status = %v, want 404 (newest first)", listed.Calls[0]["status"])
	}

	// The agent tool.
	toolOut := tg.execute(ctx, threadCall("2", "get_api_calls", map[string]any{"id": id}))
	var toolCalls []map[string]any
	if err := json.Unmarshal([]byte(toolOut), &toolCalls); err != nil || len(toolCalls) != 3 {
		t.Fatalf("get_api_calls: %q (%v)", toolOut, err)
	}
	if toolCalls[0]["status"] != float64(http.StatusNotFound) || toolCalls[0]["error"] == nil {
		t.Fatalf("get_api_calls[0]: %v", toolCalls[0])
	}
	if toolCalls[2]["rowsAffected"] != float64(1) {
		t.Fatalf("get_api_calls[2].rowsAffected: %v", toolCalls[2])
	}

	// An api with no calls yet.
	r = tg.execute(ctx, threadCall("3", "create_api", map[string]any{
		"name": "no-calls-yet", "title": "Quiet", "database": testDBTitle,
		"sql": "DELETE FROM api_calls_test_tbl WHERE id = $id",
	}))
	if !strings.HasPrefix(r, "ok: created api ") {
		t.Fatalf("create quiet api: %q", r)
	}
	var quietID int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM apis WHERE user_id = $1 AND name = 'no-calls-yet'`, uid).Scan(&quietID); err != nil {
		t.Fatalf("quiet row: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM apis WHERE id = $1`, quietID) })
	if r := tg.execute(ctx, threadCall("4", "get_api_calls", map[string]any{"id": quietID})); r != "no calls yet" {
		t.Fatalf("no calls yet: %q", r)
	}

	// Another user's api id.
	var uid2 int64
	if err := s.db.QueryRow(ctx, `INSERT INTO users (email, password_hash) VALUES ($1, 'x') RETURNING id`,
		fmt.Sprintf("test-api-calls-other-%d@dashql.local", time.Now().UnixNano())).Scan(&uid2); err != nil {
		t.Fatalf("create other user: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM users WHERE id = $1`, uid2) })
	tg2 := &threadTarget{s: s, userID: uid2}
	if r := tg2.execute(ctx, threadCall("5", "get_api_calls", map[string]any{"id": id})); !strings.HasPrefix(r, "error: no api with that id") {
		t.Fatalf("other user's api id: %q", r)
	}
}
