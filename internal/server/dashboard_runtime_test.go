package server

import (
	"strings"
	"testing"
)

func TestEvalDashboardScriptTable(t *testing.T) {
	res, err := evalDashboardScript("function main() { return sqlToTable(\"select 1 as n\") }")
	if err != nil {
		t.Fatalf("evalDashboardScript: %v", err)
	}
	if res.Widget.Type != "table" {
		t.Fatalf("widget type = %q, want table", res.Widget.Type)
	}
	if res.Widget.SQL != "select 1 as n" {
		t.Fatalf("widget sql = %q", res.Widget.SQL)
	}
}

func TestEvalDashboardScriptRequiresMain(t *testing.T) {
	if _, err := evalDashboardScript("const x = 1"); err == nil {
		t.Fatal("expected error for code without main()")
	}
}

func TestEvalDashboardScriptRejectsWrite(t *testing.T) {
	if _, err := evalDashboardScript(`function main() { return sqlToTable("delete from users") }`); err == nil {
		t.Fatal("expected error for write SQL")
	}
}

func TestEvalDashboardScriptEmpty(t *testing.T) {
	if _, err := evalDashboardScript("   "); err == nil {
		t.Fatal("expected error for empty code")
	}
}

// backfillCode mirrors migration 025's backfill: it wraps a SQL body in a JS
// template literal (backticks), escaping the three characters that would
// otherwise break a template literal — backslash (escaped first, so the
// backslashes introduced for ` and ${ are not themselves doubled), the backtick
// itself, and the ${ sequence (which would start JS interpolation). This is
// the Go mirror of the migration's SQL replace chain; the test proves the
// resulting code is valid JS that goja evaluates back to the exact original SQL.
func backfillCode(sql string) string {
	s := strings.ReplaceAll(sql, `\`, `\\`)
	s = strings.ReplaceAll(s, "`", "\\`")
	s = strings.ReplaceAll(s, "${", "\\${")
	return "function main() {\n  return sqlToTable(`" + s + "`)\n}"
}

// TestBackfillRoundTrip verifies the migration-025 backfill escaping produces
// valid JS for every awkward SQL body — single quotes (which need no escaping
// in a template literal), embedded backticks, ${ interpolation sequences,
// backslashes, and multi-line bodies — and that goja evaluates it back to the
// exact original SQL. This is the correctness guarantee for the prod backfill.
func TestBackfillRoundTrip(t *testing.T) {
	cases := []string{
		"select 1",
		"select 'q' as a",
		"select 'has ''quoted''' as a",
		"select `backtick` as a",
		"select '${interp}' as a",
		"select 'back\\slash' as a",
		"select 'a', `b`, ${c}, \\d, 'multi\nline' as x",
		"select 'mixes '' ` ${ \\ all in one' as z",
		"with t as (select 1) select * from t",
	}
	for _, sql := range cases {
		code := backfillCode(sql)
		res, err := evalDashboardScript(code)
		if err != nil {
			t.Errorf("sql=%q\nbackfilled code failed to evaluate: %v\ncode:\n%s", sql, err, code)
			continue
		}
		if res.Widget.SQL != sql {
			t.Errorf("sql=%q\nround-trip mismatch, got %q\ncode:\n%s", sql, res.Widget.SQL, code)
		}
	}
}
