package server

import (
	"strings"
	"testing"
)

func TestNormalizeDashboardCodeLegacySQL(t *testing.T) {
	got := normalizeDashboardCode("select * from users")
	if got == "select * from users" {
		t.Fatalf("legacy SQL was not wrapped")
	}
	if want := "sqlToTable"; !strings.Contains(got, want) {
		t.Fatalf("wrapped code %q does not contain %q", got, want)
	}
}

func TestEvalDashboardScriptTable(t *testing.T) {
	res, err := evalDashboardScript(`function main() { return sqlToTable("select 1 as n") }`)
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
	_, err := evalDashboardScript(`const x = 1`)
	if err == nil {
		t.Fatal("expected error")
	}
}

// TestRepairLegacySingleQuoteBackfill verifies the runtime recovers a row
// written by migration 025's original (buggy) backfill, which wrapped the SQL
// in a single-quoted JS string with Postgres ” doubling. That form is invalid
// JS whenever the SQL contains a quote; the repair unquotes it, JSON-encodes
// it, and rewraps it so the dashboard renders and the next save persists the
// fixed form. This is the fix for the lost-code symptom on installed DBs.
func TestRepairLegacySingleQuoteBackfill(t *testing.T) {
	// Exactly the shape 025 produced for a SQL body with string literals
	// ('' doubling of embedded single quotes).
	code := `function main() {
  return sqlToTable('select
replace(p.root_path, ''/Users/shri/'', ''~/'') as root_path
from projects p group by p.slug, p.root_path
')
}`
	repaired, ok := repairLegacySingleQuoteBackfill(code)
	if !ok {
		t.Fatalf("repairLegacySingleQuoteBackfill did not recognize the legacy backfill")
	}
	wantSQL := "select\nreplace(p.root_path, '/Users/shri/', '~/') as root_path\nfrom projects p group by p.slug, p.root_path\n"
	res, err := evalDashboardScript(repaired)
	if err != nil {
		t.Fatalf("evalDashboardScript on repaired code: %v", err)
	}
	if res.Widget.SQL != wantSQL {
		t.Fatalf("recovered SQL =\n%q\nwant\n%q", res.Widget.SQL, wantSQL)
	}
}

// TestNormalizeDashboardCodeLeavesValidCodeUntouched ensures the repair never
// rewrites already-valid dashboard source — only the legacy single-quote
// backfill shape.
func TestNormalizeDashboardCodeLeavesValidCodeUntouched(t *testing.T) {
	good := "function main() {\n  return sqlToTable(`select * from t`)\n}"
	if got := normalizeDashboardCode(good); got != good {
		t.Fatalf("valid code was rewritten:\n%s", got)
	}
}

// TestRepairLegacySingleQuoteBackfillRejectsNonMatch ensures the repair is
// conservative: unrelated code (including valid sqlToTable with double-quoted
// strings) is not touched.
func TestRepairLegacySingleQuoteBackfillRejectsNonMatch(t *testing.T) {
	for _, code := range []string{
		"function main() { return sqlToTable(`select 1`) }",
		"function main() { return sqlToTable(\"select 1\") }",
		"const x = 1",
		"",
	} {
		if _, ok := repairLegacySingleQuoteBackfill(code); ok {
			t.Errorf("repair matched non-legacy code: %q", code)
		}
	}
}

func TestEvalDashboardScriptRejectsWrite(t *testing.T) {
	_, err := evalDashboardScript(`function main() { return sqlToTable("delete from users") }`)
	if err == nil {
		t.Fatal("expected error")
	}
}
