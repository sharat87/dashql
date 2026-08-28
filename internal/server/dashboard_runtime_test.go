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

func TestEvalDashboardScriptRejectsWrite(t *testing.T) {
	_, err := evalDashboardScript(`function main() { return sqlToTable("delete from users") }`)
	if err == nil {
		t.Fatal("expected error")
	}
}
