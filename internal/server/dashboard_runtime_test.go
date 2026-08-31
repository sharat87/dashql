package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// evalDashboardScript is the old free-function shape these tests were written
// against, now a thin wrapper over the method: evalDashboard opens a database
// only when the code actually calls .query/.exec, so for the pure-JS cases
// here (constructing widgets, never running SQL) an empty *Server and user 0
// are enough.
func evalDashboardScript(code string) (dashboardScriptResult, error) {
	return (&Server{}).evalDashboard(context.Background(), 0, code)
}

// TestEvalDashboardScriptTable verifies the current two-argument form,
// sqlToTable(db`Title`, sql): the widget carries both the database title (from
// the db tag) and the SQL, unchanged.
func TestEvalDashboardScriptTable(t *testing.T) {
	res, err := evalDashboardScript("function main() { return sqlToTable(db`X`, \"select 1 as n\") }")
	if err != nil {
		t.Fatalf("evalDashboardScript: %v", err)
	}
	// main() returning a single (bare, non-array) widget still wraps as a
	// one-element Widgets slice.
	if len(res.Widgets) != 1 {
		t.Fatalf("len(widgets) = %d, want 1", len(res.Widgets))
	}
	if res.Widgets[0].Type != "table" {
		t.Fatalf("widget type = %q, want table", res.Widgets[0].Type)
	}
	if res.Widgets[0].DB != "X" {
		t.Fatalf("widget db = %q, want X", res.Widgets[0].DB)
	}
	if res.Widgets[0].SQL != "select 1 as n" {
		t.Fatalf("widget sql = %q", res.Widgets[0].SQL)
	}
}

// TestEvalDashboardScriptOldFormRejected verifies the old single-argument
// sqlToTable(sql) form (pre-migration-027) is no longer accepted: without a
// db`Title` first argument, sqlToTable rejects the call with a clear error
// rather than silently treating the SQL string as the database.
func TestEvalDashboardScriptOldFormRejected(t *testing.T) {
	_, err := evalDashboardScript("function main() { return sqlToTable(`SELECT 1`) }")
	if err == nil {
		t.Fatal("expected an error for the old single-argument sqlToTable form")
	}
	if !strings.Contains(err.Error(), "first argument must be a database") {
		t.Fatalf("got %v, want the first-argument-must-be-a-database error", err)
	}
}

// TestEvalDashboardScriptDBTagUsage verifies the db tag rejects both a plain
// function call (db("X")) and an interpolated title (db`${x}`) with the
// tag-usage TypeError: the title must be a single literal piece so the server
// can find it by scanning the source (codeDatabaseRefs).
func TestEvalDashboardScriptDBTagUsage(t *testing.T) {
	cases := []string{
		`function main() { const x = "Local"; return sqlToTable(db(x), "select 1") }`,
		"function main() { const x = 'Local'; return sqlToTable(db`${x}`, 'select 1') }",
	}
	for _, code := range cases {
		_, err := evalDashboardScript(code)
		if err == nil {
			t.Fatalf("expected an error for %q", code)
		}
		if !strings.Contains(err.Error(), "must be used as db`Title`") {
			t.Errorf("%q: got %v, want the tag-usage error", code, err)
		}
	}
}

func TestEvalDashboardScriptRequiresMain(t *testing.T) {
	if _, err := evalDashboardScript("const x = 1"); err == nil {
		t.Fatal("expected error for code without main()")
	}
}

func TestEvalDashboardScriptRejectsWrite(t *testing.T) {
	_, err := evalDashboardScript("function main() { return sqlToTable(db`X`, \"delete from users\") }")
	if err == nil {
		t.Fatal("expected error for write SQL")
	}
	if !strings.Contains(err.Error(), "must not write") {
		t.Fatalf("got %v, want a must-not-write error", err)
	}
}

func TestEvalDashboardScriptEmpty(t *testing.T) {
	if _, err := evalDashboardScript("   "); err == nil {
		t.Fatal("expected error for empty code")
	}
}

// backfillCode mirrors the two historical backfills a dashboard's code went
// through, chained: migration 025 wrapped a bare SQL body in a JS template
// literal, escaping the three characters that would otherwise break it —
// backslash (escaped first, so the backslashes introduced for ` and ${ are
// not themselves doubled), the backtick itself, and the ${ sequence (which
// would start JS interpolation) — and migration 027 then rewrote the (only)
// sqlToTable( call to name the database the row was bound to, as
// sqlToTable(db`Title`, ...). This is the Go mirror of both migrations' SQL
// replace chains; the test proves the resulting code is valid JS that goja
// evaluates back to the exact original title and SQL.
func backfillCode(title, sql string) string {
	s := strings.ReplaceAll(sql, `\`, `\\`)
	s = strings.ReplaceAll(s, "`", "\\`")
	s = strings.ReplaceAll(s, "${", "\\${")
	titleTag := strings.ReplaceAll(title, `\`, `\\`)
	return "function main() {\n  return sqlToTable(db`" + titleTag + "`, `" + s + "`)\n}"
}

// TestBackfillRoundTrip verifies the migration-025-then-027 backfill escaping
// produces valid JS for every awkward SQL body — single quotes (which need no
// escaping in a template literal), embedded backticks, ${ interpolation
// sequences, backslashes, and multi-line bodies — and that goja evaluates it
// back to the exact original title and SQL. This is the correctness guarantee
// for the prod backfill chain.
func TestBackfillRoundTrip(t *testing.T) {
	cases := []struct {
		title string
		sql   string
	}{
		{"Local", "select 1"},
		{"Local", "select 'q' as a"},
		{"Local", "select 'has ''quoted''' as a"},
		{"Local", "select `backtick` as a"},
		{"Local", "select '${interp}' as a"},
		{"Local", "select 'back\\slash' as a"},
		{"Local", "select 'a', `b`, ${c}, \\d, 'multi\nline' as x"},
		{"Local", "select 'mixes '' ` ${ \\ all in one' as z"},
		{"Local", "with t as (select 1) select * from t"},
	}
	for _, c := range cases {
		code := backfillCode(c.title, c.sql)
		res, err := evalDashboardScript(code)
		if err != nil {
			t.Errorf("title=%q sql=%q\nbackfilled code failed to evaluate: %v\ncode:\n%s", c.title, c.sql, err, code)
			continue
		}
		if res.Widgets[0].DB != c.title {
			t.Errorf("title=%q sql=%q\nround-trip db mismatch, got %q\ncode:\n%s", c.title, c.sql, res.Widgets[0].DB, code)
		}
		if res.Widgets[0].SQL != c.sql {
			t.Errorf("title=%q sql=%q\nround-trip sql mismatch, got %q\ncode:\n%s", c.title, c.sql, res.Widgets[0].SQL, code)
		}
	}
}

// TestEvalDashboardScriptArrayOfWidgets verifies main() may return an array
// mixing a markdown block and table widgets: every widget comes back in
// order with its own shape (markdown carries Text, table carries DB+SQL), and
// tableSQLs() collects only the tables' SQL, in order.
func TestEvalDashboardScriptArrayOfWidgets(t *testing.T) {
	code := "function main() {\n" +
		"  return [\n" +
		"    markdown(\"# Title\"),\n" +
		"    sqlToTable(db`A`, \"select 1\"),\n" +
		"    sqlToTable(db`B`, \"select 2\")\n" +
		"  ]\n" +
		"}"
	res, err := evalDashboardScript(code)
	if err != nil {
		t.Fatalf("evalDashboardScript: %v", err)
	}
	if len(res.Widgets) != 3 {
		t.Fatalf("len(widgets) = %d, want 3: %#v", len(res.Widgets), res.Widgets)
	}
	if res.Widgets[0].Type != "markdown" || res.Widgets[0].Text != "# Title" {
		t.Fatalf("widget 0 = %#v, want markdown \"# Title\"", res.Widgets[0])
	}
	if res.Widgets[1].Type != "table" || res.Widgets[1].DB != "A" || res.Widgets[1].SQL != "select 1" {
		t.Fatalf("widget 1 = %#v", res.Widgets[1])
	}
	if res.Widgets[2].Type != "table" || res.Widgets[2].DB != "B" || res.Widgets[2].SQL != "select 2" {
		t.Fatalf("widget 2 = %#v", res.Widgets[2])
	}
	sqls := res.tableSQLs()
	if len(sqls) != 2 || sqls[0] != "select 1" || sqls[1] != "select 2" {
		t.Fatalf("tableSQLs = %#v, want [select 1 select 2]", sqls)
	}
}

// TestEvalDashboardScriptEmptyArrayErrors verifies main() returning [] is
// rejected: a dashboard must render at least one widget.
func TestEvalDashboardScriptEmptyArrayErrors(t *testing.T) {
	_, err := evalDashboardScript("function main() { return [] }")
	if err == nil {
		t.Fatal("expected an error for an empty widget array")
	}
	if !strings.Contains(err.Error(), "must return at least one widget") {
		t.Fatalf("got %v, want the at-least-one-widget error", err)
	}
}

// TestEvalDashboardScriptMarkdownRejectsBadInput verifies markdown(text)
// throws for both an empty string and a non-string argument — the same
// input guard sqlToTable applies to its own arguments.
func TestEvalDashboardScriptMarkdownRejectsBadInput(t *testing.T) {
	if _, err := evalDashboardScript(`function main() { return markdown("") }`); err == nil {
		t.Fatal("expected an error for markdown(\"\")")
	} else if !strings.Contains(err.Error(), "non-empty string") {
		t.Fatalf("markdown(\"\"): got %v, want a non-empty-string error", err)
	}
	if _, err := evalDashboardScript(`function main() { return markdown(42) }`); err == nil {
		t.Fatal("expected an error for markdown(42)")
	} else if !strings.Contains(err.Error(), "non-empty string") {
		t.Fatalf("markdown(42): got %v, want a non-empty-string error", err)
	}
}

// TestEvalDashboardScriptHandBuiltUnknownType verifies a widget assembled by
// hand (bypassing the sqlToTable/markdown constructors) with an unrecognized
// type is rejected by validateDashboardWidget with the unknown-widget-type
// message, prefixed by its index.
func TestEvalDashboardScriptHandBuiltUnknownType(t *testing.T) {
	_, err := evalDashboardScript(`function main() { return {type: "chart"} }`)
	if err == nil {
		t.Fatal("expected an error for an unknown widget type")
	}
	want := `widget 0: unknown widget type "chart" (use sqlToTable, rowsToTable or markdown)`
	if err.Error() != want {
		t.Fatalf("got %q, want %q", err.Error(), want)
	}
}

// TestEvalDashboardScriptHandBuiltTableMissingSQL verifies a hand-built table
// widget with a db but no sql is rejected — sqlToTable's own guard never ran,
// so validateDashboardWidget is the thing that catches it.
func TestEvalDashboardScriptHandBuiltTableMissingSQL(t *testing.T) {
	_, err := evalDashboardScript(`function main() { return {type: "table", db: "A"} }`)
	if err == nil {
		t.Fatal("expected an error for a table widget without sql")
	}
	want := "widget 0: table sql is required"
	if err.Error() != want {
		t.Fatalf("got %q, want %q", err.Error(), want)
	}
}

// TestTableWidgetIndexing verifies tableWidget(i): it returns the table at i,
// errors "is a markdown, not a table" for a non-table index, and errors "does
// not exist" for an out-of-range index.
func TestTableWidgetIndexing(t *testing.T) {
	code := "function main() {\n" +
		"  return [markdown(\"x\"), sqlToTable(db`A`, \"select 1\")]\n" +
		"}"
	res, err := evalDashboardScript(code)
	if err != nil {
		t.Fatalf("evalDashboardScript: %v", err)
	}

	if _, err := res.tableWidget(0); err == nil || !strings.Contains(err.Error(), "is a markdown, not a table") {
		t.Fatalf("tableWidget(0) = %v, want a markdown-not-table error", err)
	}

	w, err := res.tableWidget(1)
	if err != nil {
		t.Fatalf("tableWidget(1): %v", err)
	}
	if w.Type != "table" || w.DB != "A" || w.SQL != "select 1" {
		t.Fatalf("tableWidget(1) = %#v", w)
	}

	if _, err := res.tableWidget(5); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("tableWidget(5) = %v, want a does-not-exist error", err)
	}
}

// --- rowsToTable -------------------------------------------------------------

// TestEvalDashboardRowsToTable verifies rowsToTable([{a:1,b:"x"},{b:"y",c:null}])
// unions the rows' keys in first-seen order for the columns, and fills a
// missing key with null in each row — order matters both across columns and
// across rows.
func TestEvalDashboardRowsToTable(t *testing.T) {
	code := `function main() { return rowsToTable([{a: 1, b: "x"}, {b: "y", c: null}]) }`
	res, err := evalDashboardScript(code)
	if err != nil {
		t.Fatalf("evalDashboardScript: %v", err)
	}
	if len(res.Widgets) != 1 {
		t.Fatalf("len(widgets) = %d, want 1", len(res.Widgets))
	}
	w := res.Widgets[0]
	if w.Type != "data" {
		t.Fatalf("widget type = %q, want data", w.Type)
	}
	wantCols := []string{"a", "b", "c"}
	if len(w.Columns) != len(wantCols) {
		t.Fatalf("columns = %#v, want %#v", w.Columns, wantCols)
	}
	for i, c := range wantCols {
		if w.Columns[i] != c {
			t.Fatalf("columns = %#v, want %#v", w.Columns, wantCols)
		}
	}
	if len(w.Rows) != 2 {
		t.Fatalf("rows = %#v, want 2 rows", w.Rows)
	}
	row0 := fmt.Sprint(w.Rows[0])
	row1 := fmt.Sprint(w.Rows[1])
	if want := fmt.Sprint([]any{float64(1), "x", nil}); row0 != want {
		t.Fatalf("row 0 = %v, want %v", w.Rows[0], want)
	}
	if want := fmt.Sprint([]any{nil, "y", nil}); row1 != want {
		t.Fatalf("row 1 = %v, want %v", w.Rows[1], want)
	}
}

// TestEvalDashboardRowsToTableRejectsNonArray verifies rowsToTable("nope")
// throws rather than silently doing nothing.
func TestEvalDashboardRowsToTableRejectsNonArray(t *testing.T) {
	_, err := evalDashboardScript(`function main() { return rowsToTable("nope") }`)
	if err == nil {
		t.Fatal("expected an error for rowsToTable(\"nope\")")
	}
	if !strings.Contains(err.Error(), "rows must be an array") {
		t.Fatalf("got %v, want an array-required error", err)
	}
}

// TestEvalDashboardRowsToTableRejectsNonObjectRows verifies rowsToTable([42])
// throws: every row must be a plain object.
func TestEvalDashboardRowsToTableRejectsNonObjectRows(t *testing.T) {
	_, err := evalDashboardScript(`function main() { return rowsToTable([42]) }`)
	if err == nil {
		t.Fatal("expected an error for rowsToTable([42])")
	}
	if !strings.Contains(err.Error(), "each row must be a plain object") {
		t.Fatalf("got %v, want a plain-object-row error", err)
	}
}

// TestEvalDashboardRowsToTableCap verifies rowsToTable rejects more than 1000
// rows with the cap message, built by a loop in the code itself.
func TestEvalDashboardRowsToTableCap(t *testing.T) {
	code := `function main() {
		const rows = []
		for (let i = 0; i < 1001; i++) rows.push({n: i})
		return rowsToTable(rows)
	}`
	_, err := evalDashboardScript(code)
	if err == nil {
		t.Fatal("expected an error for 1001 rows")
	}
	if !strings.Contains(err.Error(), "1001 rows") || !strings.Contains(err.Error(), "the cap is 1000") {
		t.Fatalf("got %v, want the row-cap message", err)
	}
}

// TestEvalDashboardRowsToTableEmptyIsValid verifies an empty rows array is a
// valid (if useless) data widget.
func TestEvalDashboardRowsToTableEmptyIsValid(t *testing.T) {
	res, err := evalDashboardScript(`function main() { return rowsToTable([]) }`)
	if err != nil {
		t.Fatalf("evalDashboardScript: %v", err)
	}
	w := res.Widgets[0]
	if w.Type != "data" || len(w.Columns) != 0 || len(w.Rows) != 0 {
		t.Fatalf("widget = %#v, want an empty data widget", w)
	}
}

// TestEvalDashboardHandBuiltDataRowColumnMismatch verifies a hand-built data
// widget whose row lengths don't match its columns fails validation.
func TestEvalDashboardHandBuiltDataRowColumnMismatch(t *testing.T) {
	code := `function main() { return {type: "data", columns: ["a"], rows: [[1, 2]]} }`
	_, err := evalDashboardScript(code)
	if err == nil {
		t.Fatal("expected an error for a rows/columns mismatch")
	}
	if !strings.Contains(err.Error(), "rows must match its columns") {
		t.Fatalf("got %v, want a rows-must-match-columns error", err)
	}
}

// --- async main / fetch -------------------------------------------------------

// TestEvalDashboardAsyncMainWithSleep verifies an async main() that awaits
// sleep() before returning still works — the sandbox's fetch/sleep resolve
// synchronously under the hood, but await must still see the settled value.
func TestEvalDashboardAsyncMainWithSleep(t *testing.T) {
	code := `async function main() { await sleep(1); return markdown("# hi") }`
	res, err := evalDashboardScript(code)
	if err != nil {
		t.Fatalf("evalDashboardScript: %v", err)
	}
	if len(res.Widgets) != 1 || res.Widgets[0].Type != "markdown" || res.Widgets[0].Text != "# hi" {
		t.Fatalf("widgets = %#v, want one markdown \"# hi\"", res.Widgets)
	}
}

// TestEvalDashboardFetch verifies main() can fetch a real HTTP endpoint
// (jsrun's fetch hits real HTTP; 127.0.0.1 httptest works) and turn the parsed
// JSON body into a data widget via rowsToTable.
func TestEvalDashboardFetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[{"id": 1, "name": "one"}, {"id": 2, "name": "two"}]`))
	}))
	defer srv.Close()

	code := `async function main() {
		const res = await fetch("` + srv.URL + `/rows")
		const rows = await res.json()
		return rowsToTable(rows)
	}`
	res, err := evalDashboardScript(code)
	if err != nil {
		t.Fatalf("evalDashboardScript: %v", err)
	}
	if len(res.Widgets) != 1 {
		t.Fatalf("widgets = %#v, want 1", res.Widgets)
	}
	w := res.Widgets[0]
	if w.Type != "data" {
		t.Fatalf("widget type = %q, want data", w.Type)
	}
	if len(w.Columns) != 2 || w.Columns[0] != "id" || w.Columns[1] != "name" {
		t.Fatalf("columns = %#v, want [id name]", w.Columns)
	}
	if len(w.Rows) != 2 {
		t.Fatalf("rows = %#v, want 2 rows", w.Rows)
	}
	if fmt.Sprint(w.Rows[0]) != fmt.Sprint([]any{float64(1), "one"}) {
		t.Fatalf("row 0 = %#v, want [1 one]", w.Rows[0])
	}
	if fmt.Sprint(w.Rows[1]) != fmt.Sprint([]any{float64(2), "two"}) {
		t.Fatalf("row 1 = %#v, want [2 two]", w.Rows[1])
	}
}
