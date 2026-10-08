package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// TestDatabaseConsole pins POST /api/databases/{id}/query: the owner's SQL
// runs read-write in one transaction, the response is the last statement's
// result with rows capped at consoleMaxRows, a failure is a JSON 400 with the
// Postgres message that rolls the whole call back, and another user's
// database is a 404.
func TestDatabaseConsole(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	path := "/api/databases/" + strconv.FormatInt(dbID, 10) + "/query"

	type resp struct {
		Columns      []string `json:"columns"`
		Rows         [][]any  `json:"rows"`
		Truncated    bool     `json:"truncated"`
		Command      string   `json:"command"`
		RowsAffected int64    `json:"rowsAffected"`
		Statements   int      `json:"statements"`
		Error        string   `json:"error"`
	}
	run := func(as int64, sql string) (int, resp) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"sql": sql})
		rec := httptest.NewRecorder()
		s.routeDatabaseDetail(rec, withTestUser(httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body))), as))
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("content type %q: %s", ct, rec.Body.String())
		}
		var r resp
		if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
			t.Fatalf("decode: %v: %s", err, rec.Body.String())
		}
		return rec.Code, r
	}
	t.Cleanup(func() { run(uid, `DROP TABLE IF EXISTS db_console_test`) })

	code, r := run(uid, `
		DROP TABLE IF EXISTS db_console_test;
		CREATE TABLE db_console_test (id int PRIMARY KEY, name text);
		INSERT INTO db_console_test SELECT g, 'n' || g FROM generate_series(1, 1005) g`)
	if code != http.StatusOK || r.Command != "INSERT 0 1005" || r.RowsAffected != 1005 || r.Statements != 3 || len(r.Columns) != 0 {
		t.Fatalf("DDL+insert: %d %+v", code, r)
	}

	code, r = run(uid, `SELECT id, name, NULL AS nothing FROM db_console_test ORDER BY id`)
	if code != http.StatusOK || !r.Truncated || len(r.Rows) != consoleMaxRows {
		t.Fatalf("select should cap at %d rows: %d truncated=%v rows=%d", consoleMaxRows, code, r.Truncated, len(r.Rows))
	}
	if strings.Join(r.Columns, ",") != "id,name,nothing" || r.Rows[0][0] != "1" || r.Rows[0][1] != "n1" || r.Rows[0][2] != nil {
		t.Fatalf("first row: %v %v", r.Columns, r.Rows[0])
	}

	code, r = run(uid, `DELETE FROM db_console_test; SELECT * FROM no_such_table`)
	if code != http.StatusBadRequest || !strings.Contains(r.Error, "no_such_table") {
		t.Fatalf("failed statement should be a 400 with the pg message: %d %+v", code, r)
	}
	if _, r = run(uid, `SELECT count(*) FROM db_console_test`); len(r.Rows) != 1 || r.Rows[0][0] != "1005" {
		t.Fatalf("a failed call must roll back: %+v", r)
	}

	if code, r = run(uid, "  "); code != http.StatusBadRequest || r.Error == "" {
		t.Fatalf("empty sql: %d %+v", code, r)
	}

	other, _ := newTestAgentServer(t)
	_ = other
	if code, _ = run(uid+1_000_000, `SELECT 1`); code != http.StatusNotFound {
		t.Fatalf("another user's database should be 404, got %d", code)
	}
}
