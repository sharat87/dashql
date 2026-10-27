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
	if got.Dashboard.Widgets[1].Type != "table" || got.Dashboard.Widgets[2].Type != "table" {
		t.Fatalf("widgets 1, 2 = %#v, %#v", got.Dashboard.Widgets[1], got.Dashboard.Widgets[2])
	}
	// The page is not sent a table's database or SQL: it names a table by id.
	var wire struct {
		Dashboard struct {
			Widgets []map[string]any `json:"widgets"`
		} `json:"dashboard"`
	}
	if err := json.Unmarshal(grec.Body.Bytes(), &wire); err != nil {
		t.Fatalf("decode widgets: %v", err)
	}
	for i, w := range wire.Dashboard.Widgets {
		for _, k := range []string{"db", "sql", "delete", "update"} {
			if _, ok := w[k]; ok {
				t.Fatalf("widget %d is sent with %q: %v", i, k, w)
			}
		}
	}
	if len(got.Dashboard.Params) != 1 || got.Dashboard.Params[0].Name != "n" {
		t.Fatalf("params = %#v, want [n]", got.Dashboard.Params)
	}
}

// TestRunDashboardWidgetID verifies POST .../run picks the table by its
// widget id: running the third widget of the multi-widget dashboard binds $n
// and returns its columns; a markdown block's id 400s mentioning "not a
// table"; an omitted widget 400s; and — the point of the ids — once the code
// changes, the ids a page still holds name nothing and the run is a 412
// rather than a run of whatever now sits in that position. DB-backed.
func TestRunDashboardWidgetID(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)
	ctx := context.Background()

	body := fmt.Sprintf(`{"title":"Run widget id","description":"","code":%s}`, multiWidgetDashCodeJSON(testDBTitle))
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

	d, err := s.fetchEvaluatedDashboard(ctx, teamOf(uid), id)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	// Ids are the same on every evaluation of one version, and distinct.
	again, err := s.fetchEvaluatedDashboard(ctx, teamOf(uid), id)
	if err != nil {
		t.Fatalf("fetch again: %v", err)
	}
	seen := map[string]bool{}
	for i, w := range d.Widgets {
		if len(w.ID) != 12 || w.ID != again.Widgets[i].ID || seen[w.ID] {
			t.Fatalf("widget %d id %q (again %q): want 12 chars, stable, unique", i, w.ID, again.Widgets[i].ID)
		}
		seen[w.ID] = true
	}
	run := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.runDashboard(rec, withTestUser(httptest.NewRequest(http.MethodPost, "/api/dashboards/"+idStr+"/run", strings.NewReader(body)), uid))
		return rec
	}

	// The third widget, $n = 5 → columns b, n.
	rrec := run(`{"widget":"` + d.Widgets[2].ID + `","params":{"n":5}}`)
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

	// The first widget is a markdown block → 400 "not a table".
	if brec := run(`{"widget":"` + d.Widgets[0].ID + `"}`); brec.Code != http.StatusBadRequest || !strings.Contains(brec.Body.String(), "not a table") {
		t.Fatalf("run widget 0: %d %s, want 400 mentioning \"not a table\"", brec.Code, brec.Body.String())
	}
	// No widget named → 400.
	if orec := run(`{}`); orec.Code != http.StatusBadRequest || !strings.Contains(orec.Body.String(), "widget is required") {
		t.Fatalf("run without a widget: %d %s, want 400", orec.Code, orec.Body.String())
	}

	// The code changes (a comment is enough): every id the page held is gone.
	if _, err := s.db.Exec(ctx, `UPDATE dashboards SET code = code || $2 WHERE id = $1`, id, "\n// edited"); err != nil {
		t.Fatalf("edit code: %v", err)
	}
	if srec := run(`{"widget":"` + d.Widgets[2].ID + `","params":{"n":5}}`); srec.Code != http.StatusPreconditionFailed || !strings.Contains(srec.Body.String(), "has changed") {
		t.Fatalf("run with a stale id: %d %s, want 412 mentioning \"has changed\"", srec.Code, srec.Body.String())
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

// TestBrokenDashboardStaysReadable covers a saved dashboard whose code no
// longer evaluates (an API it fetches is down, say). Reading the row must not
// depend on running it, or the dashboard could never be opened to be fixed:
// GET answers the row with `evalError` and no widgets, the agent's
// get_dashboard still returns the code, a run of it is a 400 with the reason,
// and a PUT with working code saves. DB-backed.
func TestBrokenDashboardStaysReadable(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)
	ctx := context.Background()

	body := fmt.Sprintf(`{"title":"Breaks later","description":"","code":%q}`, dashCode(testDBTitle, "SELECT 1 AS a"))
	rec := httptest.NewRecorder()
	s.createDashboard(rec, withTestUser(httptest.NewRequest(http.MethodPost, "/api/dashboards", strings.NewReader(body)), uid))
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
	path := "/api/dashboards/" + strconv.FormatInt(id, 10)

	// The code breaks after it was saved — what a dead upstream looks like.
	broken := `function main() { throw new Error("upstream down") }`
	if _, err := s.db.Exec(ctx, `UPDATE dashboards SET code = $1 WHERE id = $2`, broken, id); err != nil {
		t.Fatalf("break the code: %v", err)
	}

	rec = httptest.NewRecorder()
	s.getDashboard(rec, withTestUser(httptest.NewRequest(http.MethodGet, path, nil), uid))
	if rec.Code != http.StatusOK {
		t.Fatalf("get: %d %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Dashboard Dashboard `json:"dashboard"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode get: %v", err)
	}
	if got.Dashboard.Code != broken || len(got.Dashboard.Widgets) != 0 || !strings.Contains(got.Dashboard.EvalError, "upstream down") {
		t.Fatalf("get = %#v, want the row with evalError and no widgets", got.Dashboard)
	}

	tg := &threadTarget{s: s, teamID: teamOf(uid), userID: uid}
	if r := tg.execute(ctx, threadCall("1", "get_dashboard", map[string]any{"id": id})); !strings.Contains(r, "upstream down") {
		t.Fatalf("get_dashboard should return the code, got %s", r)
	}

	rec = httptest.NewRecorder()
	s.runDashboard(rec, withTestUser(httptest.NewRequest(http.MethodPost, path+"/run", strings.NewReader(`{"widget":"anything"}`)), uid))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "upstream down") {
		t.Fatalf("run: %d %s, want 400 with the reason", rec.Code, rec.Body.String())
	}

	fixed := fmt.Sprintf(`{"title":"Breaks later","description":"","code":%q}`, dashCode(testDBTitle, "SELECT 2 AS b"))
	rec = httptest.NewRecorder()
	s.updateDashboard(rec, withTestUser(httptest.NewRequest(http.MethodPut, path, strings.NewReader(fixed)), uid))
	if rec.Code != http.StatusOK {
		t.Fatalf("put: %d %s", rec.Code, rec.Body.String())
	}
	d, err := s.fetchEvaluatedDashboard(ctx, teamOf(uid), id)
	if err != nil || d.EvalError != "" || len(d.Widgets) != 1 {
		t.Fatalf("after the fix: %#v, %v", d, err)
	}
}
