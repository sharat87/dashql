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
)

// TestParamsForTables verifies paramsForTables is the union of every table's
// $names in first-seen order, deduped, each typed from the stored inference
// (joined by name). Pure — no DB needed.
func TestParamsForTables(t *testing.T) {
	stored := []BindParam{{Name: "b", Type: "number"}, {Name: "c", Type: "bool"}}
	sqls := []string{
		"select * from t where a = $a and b = $b",
		"select * from t2 where b = $b and c = $c",
	}
	got := paramsForTables(sqls, stored)
	want := []BindParam{{Name: "a", Type: ""}, {Name: "b", Type: "number"}, {Name: "c", Type: "bool"}}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d; got %#v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("param %d: got %#v, want %#v", i, got[i], want[i])
		}
	}
}

// multiWidgetDashCode returns a three-widget dashboard: a markdown heading, a
// table with no params, and a table with a $n param cast to int (so its
// inferred type is unambiguous). Used by the widget-indexing tests below.
func multiWidgetDashCode(title string) string {
	return "function main() {\n" +
		"  return [\n" +
		"    markdown(\"## Stats\"),\n" +
		"    sqlToTable(db`" + title + "`, \"select 1 as a\"),\n" +
		"    sqlToTable(db`" + title + "`, \"select 2 as b, $n::int as n\")\n" +
		"  ]\n" +
		"}"
}

func multiWidgetDashCodeJSON(title string) string {
	b, _ := json.Marshal(multiWidgetDashCode(title))
	return string(b)
}

// TestGetDashboardMultiWidget verifies a saved dashboard whose code returns
// [markdown, table, table] round-trips through create and GET: widgets come
// back in order with the right shapes, and params is the union of the
// tables' $names ([n], since only the third table declares one). DB-backed.
func TestGetDashboardMultiWidget(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)

	body := fmt.Sprintf(`{"title":"Multi widget","description":"","code":%s}`, multiWidgetDashCodeJSON(testDBTitle))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/dashboards", strings.NewReader(body))
	s.createDashboard(rec, withTestUser(req, uid))
	if rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Dashboard Dashboard `json:"dashboard"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	id := created.Dashboard.ID
	t.Cleanup(func() { _, _ = s.db.Exec(context.Background(), `DELETE FROM dashboards WHERE id = $1`, id) })

	grec := httptest.NewRecorder()
	greq := withTestUser(httptest.NewRequest(http.MethodGet, "/api/dashboards/"+strconv.FormatInt(id, 10), nil), uid)
	s.getDashboard(grec, greq)
	if grec.Code != http.StatusOK {
		t.Fatalf("get: %d %s", grec.Code, grec.Body.String())
	}
	var got struct {
		Dashboard Dashboard `json:"dashboard"`
	}
	if err := json.Unmarshal(grec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode get: %v", err)
	}
	if len(got.Dashboard.Widgets) != 3 {
		t.Fatalf("widgets len = %d, want 3: %#v", len(got.Dashboard.Widgets), got.Dashboard.Widgets)
	}
	if got.Dashboard.Widgets[0].Type != "markdown" || got.Dashboard.Widgets[0].Text != "## Stats" {
		t.Fatalf("widget 0 = %#v", got.Dashboard.Widgets[0])
	}
	if got.Dashboard.Widgets[1].Type != "table" || got.Dashboard.Widgets[1].SQL != "select 1 as a" {
		t.Fatalf("widget 1 = %#v", got.Dashboard.Widgets[1])
	}
	if got.Dashboard.Widgets[2].Type != "table" || got.Dashboard.Widgets[2].SQL != "select 2 as b, $n::int as n" {
		t.Fatalf("widget 2 = %#v", got.Dashboard.Widgets[2])
	}
	if len(got.Dashboard.Params) != 1 || got.Dashboard.Params[0].Name != "n" {
		t.Fatalf("params = %#v, want [n]", got.Dashboard.Params)
	}
}

// TestRunDashboardWidgetIndex verifies POST .../run picks the table by the
// "widget" index: running widget 2 of the multi-widget dashboard binds $n and
// returns its columns, running widget 0 (a markdown block) 400s mentioning
// "not a table", and an out-of-range index 400s mentioning "does not exist".
// DB-backed.
func TestRunDashboardWidgetIndex(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)

	body := fmt.Sprintf(`{"title":"Run widget index","description":"","code":%s}`, multiWidgetDashCodeJSON(testDBTitle))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/dashboards", strings.NewReader(body))
	s.createDashboard(rec, withTestUser(req, uid))
	if rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Dashboard Dashboard `json:"dashboard"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	id := created.Dashboard.ID
	t.Cleanup(func() { _, _ = s.db.Exec(context.Background(), `DELETE FROM dashboards WHERE id = $1`, id) })
	idStr := strconv.FormatInt(id, 10)

	// widget 2, $n = 5 → columns b, n.
	rrec := httptest.NewRecorder()
	rreq := withTestUser(httptest.NewRequest(http.MethodPost, "/api/dashboards/"+idStr+"/run",
		strings.NewReader(`{"widget":2,"params":{"n":5}}`)), uid)
	s.runDashboard(rrec, rreq)
	if rrec.Code != http.StatusOK {
		t.Fatalf("run widget 2: %d %s", rrec.Code, rrec.Body.String())
	}
	var runOut struct {
		Columns []string `json:"columns"`
	}
	if err := json.Unmarshal(rrec.Body.Bytes(), &runOut); err != nil {
		t.Fatalf("decode run: %v", err)
	}
	if len(runOut.Columns) != 2 || runOut.Columns[0] != "b" || runOut.Columns[1] != "n" {
		t.Fatalf("columns = %v, want [b n]", runOut.Columns)
	}

	// widget 0 is a markdown block → 400 "not a table".
	brec := httptest.NewRecorder()
	breq := withTestUser(httptest.NewRequest(http.MethodPost, "/api/dashboards/"+idStr+"/run",
		strings.NewReader(`{"widget":0}`)), uid)
	s.runDashboard(brec, breq)
	if brec.Code != http.StatusBadRequest || !strings.Contains(brec.Body.String(), "not a table") {
		t.Fatalf("run widget 0: %d %s, want 400 mentioning \"not a table\"", brec.Code, brec.Body.String())
	}

	// widget 9 doesn't exist → 400 "does not exist".
	orec := httptest.NewRecorder()
	oreq := withTestUser(httptest.NewRequest(http.MethodPost, "/api/dashboards/"+idStr+"/run",
		strings.NewReader(`{"widget":9}`)), uid)
	s.runDashboard(orec, oreq)
	if orec.Code != http.StatusBadRequest || !strings.Contains(orec.Body.String(), "does not exist") {
		t.Fatalf("run widget 9: %d %s, want 400 mentioning \"does not exist\"", orec.Code, orec.Body.String())
	}
}

// TestRunDashboardDefaultWidgetIsFirst verifies an omitted "widget" in the run
// request still runs index 0, unchanged from before widgets existed, for a
// dashboard whose first (and only) widget is a table. DB-backed.
func TestRunDashboardDefaultWidgetIsFirst(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)

	body := fmt.Sprintf(`{"title":"Default widget","description":"","code":%s}`, dashCodeJSON(testDBTitle, "SELECT 1 AS x"))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/dashboards", strings.NewReader(body))
	s.createDashboard(rec, withTestUser(req, uid))
	if rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Dashboard Dashboard `json:"dashboard"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	id := created.Dashboard.ID
	t.Cleanup(func() { _, _ = s.db.Exec(context.Background(), `DELETE FROM dashboards WHERE id = $1`, id) })

	rrec := httptest.NewRecorder()
	rreq := withTestUser(httptest.NewRequest(http.MethodPost, "/api/dashboards/"+strconv.FormatInt(id, 10)+"/run",
		strings.NewReader(`{}`)), uid)
	s.runDashboard(rrec, rreq)
	if rrec.Code != http.StatusOK {
		t.Fatalf("run default widget: %d %s", rrec.Code, rrec.Body.String())
	}
	var out struct {
		Columns []string `json:"columns"`
	}
	if err := json.Unmarshal(rrec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.Columns) != 1 || out.Columns[0] != "x" {
		t.Fatalf("columns = %v, want [x]", out.Columns)
	}
}

// TestCreateDashboardParamTypeConflictAcrossWidgets verifies a dashboard whose
// two tables type the same $name differently (int vs text, here) fails to
// save with a 400 whose message names the conflicting param — a dashboard has
// one input per name, shared across every table that uses it. DB-backed.
func TestCreateDashboardParamTypeConflictAcrossWidgets(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)

	const title = "Param conflict test (cleanup)"
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DELETE FROM dashboards WHERE title = $1`, title)
	})

	code := "function main() {\n" +
		"  return [\n" +
		"    sqlToTable(db`" + testDBTitle + "`, \"select 1 where 1 = $x\"),\n" +
		"    sqlToTable(db`" + testDBTitle + "`, \"select 1 where 'a' = $x\")\n" +
		"  ]\n" +
		"}"
	codeJSON, _ := json.Marshal(code)
	body := fmt.Sprintf(`{"title":%q,"description":"","code":%s}`, title, string(codeJSON))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/dashboards", strings.NewReader(body))
	s.createDashboard(rec, withTestUser(req, uid))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("create: %d %s, want 400", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "param $x is") {
		t.Fatalf("body = %s, want a message containing \"param $x is\"", rec.Body.String())
	}
	var n int
	if err := s.db.QueryRow(context.Background(),
		`SELECT count(*) FROM dashboards WHERE title = $1`, title).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Errorf("param-conflict save should not have created a row, got %d", n)
	}
}

func TestColumnType(t *testing.T) {
	cases := []struct {
		oid  uint32
		want string
	}{
		{pgBoolOID, "bool"},

		{pgInt2OID, "number"},
		{pgInt4OID, "number"},
		{pgInt8OID, "number"},
		{pgOIDOID, "number"},
		{pgFloat4OID, "decimal"},
		{pgFloat8OID, "decimal"},
		{pgMoneyOID, "decimal"},
		{pgNumericOID, "decimal"},

		{pgDateOID, "date"},

		{pgTimestamp, "naive"},
		{pgTimeOID, "naive"},

		{pgTimestamptz, "timestamp"},
		{pgTimetzOID, "timestamp"},

		// Unknown / any other type falls back to text.
		{25, "text"},   // text
		{1043, "text"}, // varchar
		{2950, "text"}, // uuid
		{1042, "text"}, // bpchar
		{0, "text"},
	}
	for _, c := range cases {
		if got := columnType(c.oid); got != c.want {
			t.Errorf("columnType(%d) = %q, want %q", c.oid, got, c.want)
		}
	}
}

func TestColumnTypeAllConstantsCovered(t *testing.T) {
	// Guard against a future constant whose category wasn't exercised above.
	got := map[uint32]string{
		pgBoolOID:     columnType(pgBoolOID),
		pgInt2OID:     columnType(pgInt2OID),
		pgInt4OID:     columnType(pgInt4OID),
		pgInt8OID:     columnType(pgInt8OID),
		pgOIDOID:      columnType(pgOIDOID),
		pgFloat4OID:   columnType(pgFloat4OID),
		pgFloat8OID:   columnType(pgFloat8OID),
		pgMoneyOID:    columnType(pgMoneyOID),
		pgNumericOID:  columnType(pgNumericOID),
		pgDateOID:     columnType(pgDateOID),
		pgTimeOID:     columnType(pgTimeOID),
		pgTimestamp:   columnType(pgTimestamp),
		pgTimestamptz: columnType(pgTimestamptz),
		pgTimetzOID:   columnType(pgTimetzOID),
	}
	// Ensure every category value is a member of the known set.
	valid := map[string]bool{"number": true, "decimal": true, "timestamp": true, "date": true, "bool": true, "text": true, "naive": true}
	for oid, cat := range got {
		if !valid[cat] {
			t.Errorf("constant oid %d maps to unknown category %q", oid, cat)
		}
		if cat == "" {
			t.Errorf("constant oid %d produced empty category", oid)
		}
	}
	if len(got) != 14 {
		t.Errorf("constants not fully covered: %d of 14", len(got))
	}
}
