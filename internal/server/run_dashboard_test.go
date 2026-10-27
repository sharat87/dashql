package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// TestThreadTargetRunDashboard drives run_dashboard against a dashboard with
// a markdown widget, a data widget (rowsToTable) and a table widget backed
// by a real database with a $param — checking each widget's shape, the
// overview list, a param bound into the SQL, and the out-of-range error.
func TestThreadTargetRunDashboard(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)
	ctx := context.Background()
	tg := &threadTarget{s: s, teamID: teamOf(uid), userID: uid}

	code := "function main() {\n" +
		"  return [\n" +
		"    markdown(\"# Report\"),\n" +
		"    rowsToTable([{a:1,b:2},{a:3,b:4}]),\n" +
		"    sqlToTable(db`" + testDBTitle + "`, \"SELECT $level::int AS level\")\n" +
		"  ]\n" +
		"}"
	r := tg.execute(ctx, threadCall("1", "create_dashboard", map[string]any{"title": "Runnable", "code": code}))
	if !strings.HasPrefix(r, "ok: created dashboard ") {
		t.Fatalf("create: %q", r)
	}
	var id int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM dashboards WHERE team_id = $1 AND title = 'Runnable'`, teamOf(uid)).Scan(&id); err != nil {
		t.Fatalf("created row: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM dashboards WHERE id = $1`, id) })

	// Widget 0: markdown.
	out := tg.execute(ctx, threadCall("2", "run_dashboard", map[string]any{"id": id}))
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("widget 0: %q (%v)", out, err)
	}
	if got["type"] != "markdown" || got["text"] != "# Report" {
		t.Fatalf("markdown widget: %v", got)
	}
	widgets, _ := got["widgets"].([]any)
	if len(widgets) != 3 {
		t.Fatalf("widgets overview: %v", got["widgets"])
	}
	if !strings.Contains(widgets[1].(string), "data (2 rows)") {
		t.Fatalf("overview[1]: %v", widgets[1])
	}
	if !strings.Contains(widgets[2].(string), "table on db`"+testDBTitle+"`") {
		t.Fatalf("overview[2]: %v", widgets[2])
	}

	// Widget 1: data.
	out = tg.execute(ctx, threadCall("3", "run_dashboard", map[string]any{"id": id, "widget": 1}))
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("widget 1: %q (%v)", out, err)
	}
	if got["type"] != "data" || got["total"] != float64(2) {
		t.Fatalf("data widget: %v", got)
	}
	cols, _ := got["columns"].([]any)
	if len(cols) != 2 || cols[0] != "a" || cols[1] != "b" {
		t.Fatalf("data columns: %v", got["columns"])
	}
	rows, _ := got["rows"].([]any)
	if len(rows) != 2 {
		t.Fatalf("data rows: %v", got["rows"])
	}

	// Widget 2: table, with a param.
	out = tg.execute(ctx, threadCall("4", "run_dashboard", map[string]any{"id": id, "widget": 2, "params": map[string]any{"level": 7}}))
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("widget 2: %q (%v)", out, err)
	}
	if got["type"] != "table" || got["db"] != testDBTitle {
		t.Fatalf("table widget: %v", got)
	}
	tcols, _ := got["columns"].([]any)
	if len(tcols) != 1 || tcols[0] != "level" {
		t.Fatalf("table columns: %v", got["columns"])
	}
	trows, _ := got["rows"].([]any)
	if len(trows) != 1 {
		t.Fatalf("table rows: %v", got["rows"])
	}
	row0, _ := trows[0].([]any)
	if len(row0) != 1 || row0[0] != float64(7) {
		t.Fatalf("table row: %v", trows[0])
	}

	// Out of range.
	if r := tg.execute(ctx, threadCall("5", "run_dashboard", map[string]any{"id": id, "widget": 3})); r != "error: widget 3 does not exist (the dashboard has 3)" {
		t.Fatalf("out of range: %q", r)
	}
}
