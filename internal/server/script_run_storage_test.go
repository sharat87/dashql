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

// TestThreadTargetGetScriptRun checks get_script_runs items now carry id and
// result, get_script_run reads one run in full by that id (log, result,
// script label), and another user's run id errors.
func TestThreadTargetGetScriptRun(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	tg := &threadTarget{s: s, userID: uid}

	code := "function main() { console.log('hello there'); return {ok: true, n: 3} }"
	r := tg.execute(ctx, threadCall("1", "create_script", map[string]any{"title": "Runner", "code": code}))
	if !strings.HasPrefix(r, "ok: created script ") {
		t.Fatalf("create: %q", r)
	}
	var id int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM scripts WHERE user_id = $1 AND title = 'Runner'`, uid).Scan(&id); err != nil {
		t.Fatalf("created row: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM scripts WHERE id = $1`, id) })

	if r := tg.runApproved(ctx, threadCall("2", toolRunScript, map[string]any{"id": id})); !strings.HasPrefix(r, "status: ok") {
		t.Fatalf("run: %q", r)
	}

	runs := tg.execute(ctx, threadCall("3", "get_script_runs", map[string]any{"id": id, "limit": 1}))
	var runsList []map[string]any
	if err := json.Unmarshal([]byte(runs), &runsList); err != nil || len(runsList) != 1 {
		t.Fatalf("runs: %q (%v)", runs, err)
	}
	runIDf, ok := runsList[0]["id"].(float64)
	if !ok {
		t.Fatalf("run listing must carry id: %v", runsList[0])
	}
	if runsList[0]["result"] == nil {
		t.Fatalf("run listing must carry result: %v", runsList[0])
	}
	runID := int64(runIDf)

	full := tg.execute(ctx, threadCall("4", "get_script_run", map[string]any{"run": runID}))
	var got map[string]any
	if err := json.Unmarshal([]byte(full), &got); err != nil {
		t.Fatalf("get_script_run: %q (%v)", full, err)
	}
	log, _ := got["log"].(string)
	if !strings.Contains(log, "hello there") {
		t.Fatalf("full run log: %v", got["log"])
	}
	if got["result"] == nil {
		t.Fatalf("full run must carry result: %v", got)
	}
	if got["id"] != float64(runID) {
		t.Fatalf("full run id: %v", got["id"])
	}
	scriptLabel, _ := got["script"].(string)
	if !strings.HasPrefix(scriptLabel, "script") {
		t.Fatalf("script label: %q", scriptLabel)
	}

	// Missing run.
	if r := tg.execute(ctx, threadCall("5", "get_script_run", map[string]any{})); r != "error: missing run" {
		t.Fatalf("missing run: %q", r)
	}

	// Another user's run.
	var uid2 int64
	if err := s.db.QueryRow(ctx, `INSERT INTO users (email, password_hash) VALUES ($1, 'x') RETURNING id`,
		fmt.Sprintf("test-run-other-%d@dashql.local", time.Now().UnixNano())).Scan(&uid2); err != nil {
		t.Fatalf("create other user: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM users WHERE id = $1`, uid2) })
	tg2 := &threadTarget{s: s, userID: uid2}
	if r := tg2.execute(ctx, threadCall("6", "get_script_run", map[string]any{"run": runID})); !strings.HasPrefix(r, "error: no run with that id") {
		t.Fatalf("other user's run: %q", r)
	}
}

// TestThreadTargetScriptStorage drives $storage's tools and HTTP endpoints:
// the empty string, set_script_storage's consent gate, a set/get round trip,
// null clearing a key, the empty-values error, the describeCall label, and
// GET/PUT /api/scripts/{id}/storage.
func TestThreadTargetScriptStorage(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	tg := &threadTarget{s: s, userID: uid}

	r := tg.execute(ctx, threadCall("1", "create_script", map[string]any{"title": "Stor", "code": "function main() {}"}))
	if !strings.HasPrefix(r, "ok: created script ") {
		t.Fatalf("create: %q", r)
	}
	var id int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM scripts WHERE user_id = $1 AND title = 'Stor'`, uid).Scan(&id); err != nil {
		t.Fatalf("created row: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM scripts WHERE id = $1`, id) })

	if r := tg.execute(ctx, threadCall("2", "get_script_storage", map[string]any{"id": id})); r != "the script's storage is empty" {
		t.Fatalf("empty storage: %q", r)
	}

	if !tg.needsApproval(toolSetScriptStorage) {
		t.Fatal("set_script_storage must need approval")
	}
	if r := tg.execute(ctx, threadCall("3", toolSetScriptStorage, map[string]any{"id": id, "values": map[string]any{"apiKey": "abc"}})); !strings.Contains(r, "approval") {
		t.Fatalf("set without approval: %q", r)
	}

	r = tg.runApproved(ctx, threadCall("4", toolSetScriptStorage, map[string]any{"id": id, "values": map[string]any{"apiKey": "abc", "cursor": float64(1)}}))
	if r != "ok: set apiKey, cursor" {
		t.Fatalf("set: %q", r)
	}

	got := tg.execute(ctx, threadCall("5", "get_script_storage", map[string]any{"id": id}))
	var values map[string]any
	if err := json.Unmarshal([]byte(got), &values); err != nil || values["apiKey"] != "abc" || values["cursor"] != float64(1) {
		t.Fatalf("get: %q (%v)", got, err)
	}

	// null clears.
	if r := tg.runApproved(ctx, threadCall("6", toolSetScriptStorage, map[string]any{"id": id, "values": map[string]any{"cursor": nil}})); r != "ok: set cursor" {
		t.Fatalf("clear: %q", r)
	}
	got = tg.execute(ctx, threadCall("7", "get_script_storage", map[string]any{"id": id}))
	if err := json.Unmarshal([]byte(got), &values); err != nil {
		t.Fatalf("get after clear: %q (%v)", got, err)
	}
	if v, ok := values["cursor"]; !ok || v != nil {
		t.Fatalf("cursor should read back as null, not absent: %v", values)
	}

	// Empty values is an error.
	if r := tg.runApproved(ctx, threadCall("8", toolSetScriptStorage, map[string]any{"id": id, "values": map[string]any{}})); !strings.HasPrefix(r, "error: values must be") {
		t.Fatalf("empty values: %q", r)
	}

	// describeCall label.
	label := tg.describeCall(threadCall("9", toolSetScriptStorage, map[string]any{"id": id, "values": map[string]any{"b": 1, "a": 2}}))
	if !strings.Contains(label, "Setting storage keys a, b on") {
		t.Fatalf("describeCall: %q", label)
	}

	// HTTP endpoints (session cookie pattern).
	path := "/api/scripts/" + strconv.FormatInt(id, 10) + "/storage"
	getRec := httptest.NewRecorder()
	s.ServeHTTP(getRec, withTestUser(httptest.NewRequest(http.MethodGet, path, nil), uid))
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET storage: %d %s", getRec.Code, getRec.Body.String())
	}
	var getResp struct {
		Storage map[string]any `json:"storage"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &getResp); err != nil || getResp.Storage["apiKey"] != "abc" {
		t.Fatalf("GET storage body: %s (%v)", getRec.Body.String(), err)
	}

	putRec := httptest.NewRecorder()
	putReq := withTestUser(httptest.NewRequest(http.MethodPut, path, strings.NewReader(`{"values":{"apiKey":"xyz"}}`)), uid)
	s.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT storage: %d %s", putRec.Code, putRec.Body.String())
	}
	var putResp struct {
		Storage map[string]any `json:"storage"`
	}
	if err := json.Unmarshal(putRec.Body.Bytes(), &putResp); err != nil || putResp.Storage["apiKey"] != "xyz" {
		t.Fatalf("PUT storage body: %s (%v)", putRec.Body.String(), err)
	}

	// Empty values -> 400 JSON.
	badRec := httptest.NewRecorder()
	s.ServeHTTP(badRec, withTestUser(httptest.NewRequest(http.MethodPut, path, strings.NewReader(`{"values":{}}`)), uid))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("PUT empty values: %d %s", badRec.Code, badRec.Body.String())
	}
}
