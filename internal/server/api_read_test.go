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

// TestReadApi drives a SELECT API end to end against a real database: it
// answers {columns, rows, truncated} with rows keyed by column and bound
// from the JSON body; a result past apiReadMaxRows is clipped with
// truncated: true; each call's receipt carries the rows returned; a
// data-modifying CTE is refused on save (agent and form) and, should one
// reach the row anyway, at call time by the read-only transaction —
// writing nothing either way.
func TestReadApi(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	ctx := context.Background()

	conn, err := s.connectDatabase(ctx, teamOf(uid), dbID)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if _, err := conn.Exec(ctx, `
		DROP TABLE IF EXISTS api_read_test_tbl;
		DROP SEQUENCE IF EXISTS api_read_test_seq;
		CREATE SEQUENCE api_read_test_seq;
		CREATE TABLE api_read_test_tbl (id bigint PRIMARY KEY, name text, at date);
		INSERT INTO api_read_test_tbl SELECT g, 'n' || g, DATE '2026-01-01' + g::int FROM generate_series(1, 1500) g
	`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	conn.Close(ctx)
	t.Cleanup(func() {
		c, err := s.connectDatabase(context.Background(), teamOf(uid), dbID)
		if err != nil {
			return
		}
		_, _ = c.Exec(context.Background(), `DROP TABLE IF EXISTS api_read_test_tbl; DROP SEQUENCE IF EXISTS api_read_test_seq`)
		c.Close(context.Background())
	})
	countRows := func() int {
		c, err := s.connectDatabase(ctx, teamOf(uid), dbID)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		defer c.Close(ctx)
		var n int
		if err := c.QueryRow(ctx, `SELECT count(*) FROM api_read_test_tbl`).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}

	tg := &threadTarget{s: s, teamID: teamOf(uid), userID: uid}
	create := func(name, sql string) (int64, string) {
		t.Helper()
		r := tg.execute(ctx, threadCall("1", "create_api", map[string]any{
			"name": name, "title": name, "database": testDBTitle, "sql": sql,
		}))
		if !strings.HasPrefix(r, "ok: created api ") {
			t.Fatalf("create %s: %q", name, r)
		}
		var id int64
		var key string
		if err := s.db.QueryRow(ctx, `SELECT id, api_key FROM apis WHERE team_id = $1 AND name = $2`, teamOf(uid), name).Scan(&id, &key); err != nil {
			t.Fatalf("created row: %v", err)
		}
		t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM apis WHERE id = $1`, id) })
		return id, key
	}
	call := func(key, name, body string) (*httptest.ResponseRecorder, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/q/"+name, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		s.servePublicApi(rec, req)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: body not JSON: %s", name, rec.Body.String())
		}
		return rec, out
	}

	// API names are unique across users, so each carries this test user's id.
	sfx := "-" + strconv.FormatInt(uid, 10)
	names, dup, sneaky := "read-names"+sfx, "read-dup"+sfx, "sneaky"+sfx

	// A read with a bound param: rows as objects, JSON-natural values.
	id, key := create(names, "SELECT id, name, at FROM api_read_test_tbl WHERE id <= $upto ORDER BY id;")
	rec, out := call(key, names, `{"upto": 2}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("read: %d %s", rec.Code, rec.Body.String())
	}
	if cols, _ := out["columns"].([]any); len(cols) != 3 || cols[0] != "id" || cols[2] != "at" {
		t.Fatalf("columns = %v", out["columns"])
	}
	rows, _ := out["rows"].([]any)
	if len(rows) != 2 || out["truncated"] != false {
		t.Fatalf("rows/truncated = %v / %v", out["rows"], out["truncated"])
	}
	first, _ := rows[0].(map[string]any)
	if first["id"] != float64(1) || first["name"] != "n1" || first["at"] != "2026-01-02" {
		t.Fatalf("row[0] = %v", first)
	}
	if _, ok := out["rowsAffected"]; ok {
		t.Fatalf("a read must not answer rowsAffected: %v", out)
	}
	if a, err := s.fetchApi(ctx, teamOf(uid), id); err != nil || a.Kind != apiKindRead {
		t.Fatalf("fetchApi kind = %v (%v)", a, err)
	}

	// Past the cap: clipped to apiReadMaxRows, truncated: true.
	rec, out = call(key, names, `{"upto": 1500}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("big read: %d %s", rec.Code, rec.Body.String())
	}
	if rows, _ := out["rows"].([]any); len(rows) != apiReadMaxRows || out["truncated"] != true {
		t.Fatalf("big read: %d rows, truncated %v", len(rows), out["truncated"])
	}

	// Duplicate column names would collide in a row object: a loud 400.
	_, dupKey := create(dup, "SELECT 1 AS a, 2 AS a")
	if rec, out := call(dupKey, dup, `{}`); rec.Code != http.StatusBadRequest || !strings.Contains(out["error"].(string), "alias") {
		t.Fatalf("duplicate columns: %d %v", rec.Code, out)
	}

	// Receipts: rows returned, newest first.
	calls, err := s.listApiCalls(ctx, id, 20)
	if err != nil || len(calls) != 2 {
		t.Fatalf("calls = %v (%v)", calls, err)
	}
	if calls[0].RowsAffected == nil || *calls[0].RowsAffected != apiReadMaxRows {
		t.Fatalf("big read receipt = %+v", calls[0])
	}
	if calls[1].RowsAffected == nil || *calls[1].RowsAffected != 2 || calls[1].Status != http.StatusOK {
		t.Fatalf("small read receipt = %+v", calls[1])
	}

	// A data-modifying CTE is refused on save — by the agent...
	cte := "WITH ins AS (INSERT INTO api_read_test_tbl (id, name) VALUES (9999, 'x') RETURNING id) SELECT * FROM ins"
	r := tg.execute(ctx, threadCall("2", "create_api", map[string]any{
		"name": sneaky, "title": "Sneaky", "database": testDBTitle, "sql": cte,
	}))
	if !strings.Contains(r, "cannot modify data") {
		t.Fatalf("agent create with a data-modifying CTE: %q", r)
	}
	// ...and by the form.
	body, _ := json.Marshal(map[string]any{"name": sneaky, "title": "Sneaky", "sql": cte, "databaseId": dbID})
	formRec := httptest.NewRecorder()
	s.createApi(formRec, withTestUser(httptest.NewRequest(http.MethodPost, "/api/apis", strings.NewReader(string(body))), uid))
	if formRec.Code != http.StatusBadRequest || !strings.Contains(formRec.Body.String(), "cannot modify data") {
		t.Fatalf("form create with a data-modifying CTE: %d %s", formRec.Code, formRec.Body.String())
	}

	// One that reached the row some other way still cannot write: the read
	// runs read-only, so the call fails and nothing is inserted.
	sneakyKey := "test-sneaky-" + strconv.FormatInt(uid, 10)
	var sneakyID int64
	if err := s.db.QueryRow(ctx, `
		INSERT INTO apis (name, title, description, sql, params, database_id, api_key, team_id)
		VALUES ($5, 'Sneaky', '', $1, '[]', $2, $3, $4) RETURNING id`,
		cte, dbID, sneakyKey, teamOf(uid), sneaky).Scan(&sneakyID); err != nil {
		t.Fatalf("insert sneaky api: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM apis WHERE id = $1`, sneakyID) })
	if rec, out := call(sneakyKey, sneaky, `{}`); rec.Code != http.StatusBadRequest || out["error"] == nil {
		t.Fatalf("data-modifying CTE at call time: %d %v", rec.Code, out)
	}
	if n := countRows(); n != 1500 {
		t.Fatalf("rows after the refused CTE = %d, want 1500", n)
	}
	// A side effect the wrap can't see is stopped by the transaction itself.
	_, seqKey := create("read-seq"+sfx, "SELECT nextval('api_read_test_seq') AS n")
	if rec, out := call(seqKey, "read-seq"+sfx, `{}`); rec.Code != http.StatusBadRequest || !strings.Contains(out["error"].(string), "read-only") {
		t.Fatalf("nextval in a read API: %d %v", rec.Code, out)
	}

	sneakyCalls, err := s.listApiCalls(ctx, sneakyID, 20)
	if err != nil || len(sneakyCalls) != 1 || sneakyCalls[0].Status != http.StatusBadRequest || sneakyCalls[0].RowsAffected != nil {
		t.Fatalf("sneaky receipts = %+v (%v)", sneakyCalls, err)
	}

	// The list carries each API's kind.
	listRec := httptest.NewRecorder()
	s.ServeHTTP(listRec, withTestUser(httptest.NewRequest(http.MethodGet, "/api/apis", nil), uid))
	var listed struct {
		Apis []apiListRow `json:"apis"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("list: %s", listRec.Body.String())
	}
	for _, a := range listed.Apis {
		if a.Kind != apiKindRead {
			t.Fatalf("list kind for %s = %q, want read", a.Name, a.Kind)
		}
	}
}
