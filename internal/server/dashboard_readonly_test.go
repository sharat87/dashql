package server

import (
	"context"
	"strings"
	"testing"
)

// TestDashboardReadOnlyQuery verifies a dashboard's main() can query the
// database it names by title and turn the rows into a data widget — the
// same read-only session a saved dashboard's table widgets run against, but
// reached here through db`Title`.query directly. DB-backed.
func TestDashboardReadOnlyQuery(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)

	code := "async function main() {\n" +
		"  const rows = await db`" + testDBTitle + "`.query(\"select 1 as x\")\n" +
		"  return rowsToTable(rows)\n" +
		"}"
	res, err := s.evalDashboard(context.Background(), teamOf(uid), code)
	if err != nil {
		t.Fatalf("evalDashboard: %v", err)
	}
	if len(res.Widgets) != 1 {
		t.Fatalf("widgets = %#v, want 1", res.Widgets)
	}
	w := res.Widgets[0]
	if w.Type != "data" || len(w.Columns) != 1 || w.Columns[0] != "x" {
		t.Fatalf("widget = %#v, want a data widget with column x", w)
	}
	if len(w.Rows) != 1 || len(w.Rows[0]) != 1 || w.Rows[0][0] != float64(1) {
		t.Fatalf("rows = %#v, want [[1]]", w.Rows)
	}
}

// TestDashboardReadOnlyExecRefused verifies a dashboard calling .exec on its
// db handle fails with the read-only exec message, before Postgres is ever
// asked — dashboardDBProvider wraps the handle in readOnlyDB, whose Exec
// refuses outright. DB-backed.
func TestDashboardReadOnlyExecRefused(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)

	code := "async function main() {\n" +
		"  await db`" + testDBTitle + "`.exec(\"select 1\")\n" +
		"  return markdown(\"unreachable\")\n" +
		"}"
	_, err := s.evalDashboard(context.Background(), teamOf(uid), code)
	if err == nil {
		t.Fatal("expected an error for .exec on a dashboard's db handle")
	}
	if !strings.Contains(err.Error(), "dashboards are read-only: exec is not available") {
		t.Fatalf("got %v, want the read-only exec message", err)
	}
}

// TestDashboardReadOnlyWriteQueryRefused verifies a dashboard that sneaks a
// write into .query (not .exec) still fails: the session itself is put in
// default_transaction_read_only, so Postgres refuses the write regardless of
// which method the code used to send it. DB-backed.
func TestDashboardReadOnlyWriteQueryRefused(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)

	table := "dashboard_ro_test_tmp"
	ctx := context.Background()
	if _, err := s.db.Exec(ctx, `DROP TABLE IF EXISTS `+table); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	if _, err := s.db.Exec(ctx, `CREATE TABLE `+table+` (n int)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DROP TABLE IF EXISTS `+table) })

	code := "async function main() {\n" +
		"  const rows = await db`" + testDBTitle + "`.query(\"insert into " + table + " values (1) returning n\")\n" +
		"  return rowsToTable(rows)\n" +
		"}"
	_, err := s.evalDashboard(ctx, teamOf(uid), code)
	if err == nil {
		t.Fatal("expected an error for an insert sent through .query")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "read-only") {
		t.Fatalf("got %v, want an error mentioning read-only", err)
	}
}
