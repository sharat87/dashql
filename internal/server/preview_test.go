package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestDashboardPreviewRunsCurrentSQL verifies the edit page's live preview
// endpoint (POST /api/dashboards/preview) runs the supplied unsaved SQL
// against the database its code names and returns the same RunResult shape as
// a saved run, honoring the declared params (bind + filter). DB-backed.
func TestDashboardPreviewRunsCurrentSQL(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)
	ctx := context.Background()

	drop := "DROP TABLE IF EXISTS preview_test_tmp"
	if _, err := s.db.Exec(ctx, `CREATE TABLE preview_test_tmp (level text, n int)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, drop) })
	if _, err := s.db.Exec(ctx,
		`INSERT INTO preview_test_tmp VALUES ('ERROR',1),('WARN',2),('ERROR',3)`); err != nil {
		t.Fatalf("insert: %v", err)
	}

	body, _ := json.Marshal(map[string]any{
		"code":   "function main() { return sqlToTable(db`" + testDBTitle + "`, \"SELECT level, n FROM preview_test_tmp WHERE level = $level ORDER BY n\") }",
		"params": []map[string]string{{"name": "level", "type": "text"}},
		"values": map[string]string{"level": "ERROR"},
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/dashboards/preview", strings.NewReader(string(body)))
	req = withTestUser(req, uid)
	s.handleDashboardPreview(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	var out struct {
		Columns    []string `json:"columns"`
		Types      []string `json:"types"`
		Rows       [][]any  `json:"rows"`
		Offset     int      `json:"offset"`
		Limit      int      `json:"limit"`
		HasMore    bool     `json:"hasMore"`
		Total      int      `json:"total"`
		TotalExact bool     `json:"totalExact"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(out.Columns) != 2 || out.Columns[0] != "level" || out.Columns[1] != "n" {
		t.Fatalf("columns = %v, want [level n]", out.Columns)
	}
	// Only the ERROR rows pass the bind filter, ordered by n.
	if len(out.Rows) != 2 {
		t.Fatalf("rows = %v, want 2 ERROR rows", out.Rows)
	}
	got := []string{out.Rows[0][0].(string), out.Rows[1][0].(string)}
	if got[0] != "ERROR" || got[1] != "ERROR" {
		t.Fatalf("level column = %v, want [ERROR ERROR]", got)
	}
	if !out.TotalExact || out.Total != 2 {
		t.Fatalf("total = %d (exact=%v), want 2 (exact=true)", out.Total, out.TotalExact)
	}
}

// TestDashboardPreviewWidgetIndex verifies the preview endpoint picks the
// table by the "widget" index the same way a saved run does: widget 1 of a
// [markdown, table] dashboard runs the table, and widget 0 (the markdown
// block) 400s mentioning "not a table". DB-backed.
func TestDashboardPreviewWidgetIndex(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)

	code := "function main() {\n" +
		"  return [markdown(\"# Hi\"), sqlToTable(db`" + testDBTitle + "`, \"select 1 as n\")]\n" +
		"}"

	body, _ := json.Marshal(map[string]any{"code": code, "widget": 1})
	rec := httptest.NewRecorder()
	req := withTestUser(httptest.NewRequest(http.MethodPost, "/api/dashboards/preview", strings.NewReader(string(body))), uid)
	s.handleDashboardPreview(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("widget 1: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Columns []string `json:"columns"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.Columns) != 1 || out.Columns[0] != "n" {
		t.Fatalf("columns = %v, want [n]", out.Columns)
	}

	body0, _ := json.Marshal(map[string]any{"code": code, "widget": 0})
	rec0 := httptest.NewRecorder()
	req0 := withTestUser(httptest.NewRequest(http.MethodPost, "/api/dashboards/preview", strings.NewReader(string(body0))), uid)
	s.handleDashboardPreview(rec0, req0)
	if rec0.Code != http.StatusBadRequest || !strings.Contains(rec0.Body.String(), "not a table") {
		t.Fatalf("widget 0: %d %s, want 400 mentioning \"not a table\"", rec0.Code, rec0.Body.String())
	}
}

// TestDashboardLayout verifies POST /api/dashboards/layout evaluates the
// unsaved code and returns its widgets and derived params, touching no
// database: a 3-widget [markdown, table, table] program yields 3 widgets and
// params typed from the request's own params ([{n number}]).
func TestDashboardLayout(t *testing.T) {
	s := &Server{}
	code := "function main() {\n" +
		"  return [\n" +
		"    markdown(\"## Stats\"),\n" +
		"    sqlToTable(db`A`, \"select 1 as a\"),\n" +
		"    sqlToTable(db`A`, \"select 2 as b, $n::int as n\")\n" +
		"  ]\n" +
		"}"
	body, _ := json.Marshal(map[string]any{
		"code":   code,
		"params": []BindParam{{Name: "n", Type: "number"}},
	})
	rec := httptest.NewRecorder()
	req := withTestUser(httptest.NewRequest(http.MethodPost, "/api/dashboards/layout", strings.NewReader(string(body))), 0)
	s.handleDashboardLayout(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("layout: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Widgets []dashboardWidget `json:"widgets"`
		Params  []BindParam       `json:"params"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.Widgets) != 3 {
		t.Fatalf("widgets = %#v, want len 3", out.Widgets)
	}
	if len(out.Params) != 1 || out.Params[0] != (BindParam{Name: "n", Type: "number"}) {
		t.Fatalf("params = %#v, want [{n number}]", out.Params)
	}
}

// TestDashboardLayoutSyntaxError verifies a code syntax error 400s with the
// eval error.
func TestDashboardLayoutSyntaxError(t *testing.T) {
	s := &Server{}
	body, _ := json.Marshal(map[string]any{"code": "function main( { return 1 }"})
	rec := httptest.NewRecorder()
	req := withTestUser(httptest.NewRequest(http.MethodPost, "/api/dashboards/layout", strings.NewReader(string(body))), 0)
	s.handleDashboardLayout(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("syntax error: %d %s, want 400", rec.Code, rec.Body.String())
	}
}

// TestDashboardLayoutEmptyArray verifies main() returning [] 400s with the
// at-least-one-widget error.
func TestDashboardLayoutEmptyArray(t *testing.T) {
	s := &Server{}
	body, _ := json.Marshal(map[string]any{"code": "function main() { return [] }"})
	rec := httptest.NewRecorder()
	req := withTestUser(httptest.NewRequest(http.MethodPost, "/api/dashboards/layout", strings.NewReader(string(body))), 0)
	s.handleDashboardLayout(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "at least one widget") {
		t.Fatalf("empty array: %d %s, want 400 mentioning \"at least one widget\"", rec.Code, rec.Body.String())
	}
}

// TestDashboardLayoutMethodNotAllowed verifies a GET is rejected.
func TestDashboardLayoutMethodNotAllowed(t *testing.T) {
	s := &Server{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/dashboards/layout", nil)
	s.handleDashboardLayout(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d, want 405", rec.Code)
	}
}
