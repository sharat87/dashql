package server

import (
	"reflect"
	"testing"
)

func TestBuildBoundSQLPositional(t *testing.T) {
	binds := map[string]any{"level": "error", "limit": float64(10)}
	names := []string{"level", "limit"}
	out, args := buildBoundSQL(
		"SELECT * FROM errors WHERE level = $level ORDER BY id LIMIT $limit",
		binds, names,
	)
	want := "SELECT * FROM errors WHERE level = $1 ORDER BY id LIMIT $2"
	if out != want {
		t.Errorf("sql = %q, want %q", out, want)
	}
	if !reflect.DeepEqual(args, []any{"error", float64(10)}) {
		t.Errorf("args = %#v, want [error 10]", args)
	}
}

func TestBuildBoundSQLUnboundBecomesNull(t *testing.T) {
	// An unbound declared param renders as SQL NULL so optional filters use
	// `WHERE ($p IS NULL OR col = $p)` and never produce broken SQL.
	binds := map[string]any{}
	names := []string{"level"}
	out, args := buildBoundSQL(
		"SELECT * FROM errors WHERE $level IS NULL OR level = $level",
		binds, names,
	)
	want := "SELECT * FROM errors WHERE NULL IS NULL OR level = NULL"
	if out != want {
		t.Errorf("sql = %q, want %q", out, want)
	}
	if len(args) != 0 {
		t.Errorf("args = %#v, want empty", args)
	}
}

func TestBuildBoundSQLUndeclaredLeftAlone(t *testing.T) {
	// A $placeholder that is not a declared param must be left raw.
	binds := map[string]any{"level": "error"}
	names := []string{"level"}
	out, _ := buildBoundSQL(
		"SELECT * FROM errors WHERE level = $level AND other = $other",
		binds, names,
	)
	want := "SELECT * FROM errors WHERE level = $1 AND other = $other"
	if out != want {
		t.Errorf("sql = %q, want %q", out, want)
	}
}

func TestBuildBoundSQLWordBoundary(t *testing.T) {
	// $level must not match inside $level_id.
	binds := map[string]any{"level": "error"}
	names := []string{"level"}
	out, _ := buildBoundSQL(
		"SELECT * FROM errors WHERE level = $level AND level_id = $level_id",
		binds, names,
	)
	want := "SELECT * FROM errors WHERE level = $1 AND level_id = $level_id"
	if out != want {
		t.Errorf("sql = %q, want %q", out, want)
	}
}

func TestBindParams(t *testing.T) {
	spec := []BindParam{
		{Name: "level", Type: "text", Required: true},
		{Name: "limit", Type: "number", Required: false, Default: "50"},
	}
	binds, err := bindParams(spec, map[string]any{"level": "error"})
	if err != nil {
		t.Fatalf("bindParams: %v", err)
	}
	if binds["level"] != "error" {
		t.Errorf("level = %#v", binds["level"])
	}
	// Default applied and converted to a number.
	if binds["limit"] != float64(50) {
		t.Errorf("limit = %#v (float64(50) expected from default)", binds["limit"])
	}
}

func TestBindParamsMissingRequired(t *testing.T) {
	spec := []BindParam{{Name: "level", Type: "text", Required: true}}
	if _, err := bindParams(spec, map[string]any{}); err == nil {
		t.Fatal("expected error for missing required param")
	}
}

func TestBindParamsNoDefaultNotProvided(t *testing.T) {
	// Optional param with no default that the client omits is left unbound
	// (rendered as NULL by buildBoundSQL), not an error.
	spec := []BindParam{{Name: "url", Type: "text", Required: false}}
	binds, err := bindParams(spec, map[string]any{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(binds) != 0 {
		t.Errorf("binds = %#v, want empty", binds)
	}
}

func TestBindParamsBadNumber(t *testing.T) {
	spec := []BindParam{{Name: "n", Type: "number", Required: true}}
	if _, err := bindParams(spec, map[string]any{"n": "abc"}); err == nil {
		t.Fatal("expected error for non-numeric number param")
	}
}

func TestBindParamsLoose(t *testing.T) {
	// Verify never fails on a missing param (even a "required" one) — it
	// leaves it unbound so buildBoundSQL renders it as NULL. Provided values
	// are still type-checked.
	spec := []BindParam{
		{Name: "level", Type: "text", Required: true},
		{Name: "limit", Type: "number", Required: false, Default: "50"},
		{Name: "other", Type: "text", Required: false},
	}
	// Missing required param + missing optional-with-default: not an error.
	binds, err := bindParamsLoose(spec, map[string]any{})
	if err != nil {
		t.Fatalf("bindParamsLoose with no values should not error: %v", err)
	}
	if binds["limit"] != float64(50) {
		t.Errorf("limit = %#v (expected float64(50) from default)", binds["limit"])
	}
	if _, ok := binds["level"]; ok {
		t.Error("level should be unbound (left as NULL), got a value")
	}
	if _, ok := binds["other"]; ok {
		t.Error("other should be unbound (left as NULL), got a value")
	}
	// A provided-but-invalid value still fails loud.
	if _, err := bindParamsLoose(spec, map[string]any{"limit": "abc"}); err == nil {
		t.Error("expected error for non-numeric provided value")
	}
}

func TestApiKeyHashRoundTrip(t *testing.T) {
	key := "abcdefghijk"
	if !hashEqual(apiKeyHash(key), apiKeyHash(key)) {
		t.Error("same key should hash to same value")
	}
	if hashEqual(apiKeyHash("a"), apiKeyHash("b")) {
		t.Error("different keys should not collide")
	}
}

func TestValidateDashboardSpec(t *testing.T) {
	dbID := int64(1)
	valid := &Dashboard{
		Title: "Errors", SQL: "SELECT * FROM errors",
		DatabaseID: &dbID,
	}
	if err := validateDashboardSpec(valid); err != nil {
		t.Fatalf("valid dashboard rejected: %v", err)
	}
	// Dashboards have no name requirement, and SELECT is the norm.
	a := &Dashboard{Title: "T", SQL: "SELECT * FROM t", DatabaseID: &dbID}
	if err := validateDashboardSpec(a); err != nil {
		t.Errorf("SELECT dashboard rejected: %v", err)
	}

	cases := map[string]*Dashboard{
		"empty title": {Title: "", SQL: "SELECT 1", DatabaseID: &dbID},
		"empty sql":   {Title: "T", SQL: "  ", DatabaseID: &dbID},
		"no database": {Title: "T", SQL: "SELECT 1"},
	}
	for name, d := range cases {
		if err := validateDashboardSpec(d); err == nil {
			t.Errorf("%s: expected validation error, got none", name)
		}
	}

	// A dashboard must never get to run a write: reject a write verb even
	// though the SQL would otherwise validate. (The guaranteed enforcement is
	// the read-only transaction at run time — see runDashboard.)
	writes := []string{
		"INSERT INTO t (x) VALUES (1)",
		"update t set x = 2",
		"DELETE FROM t",
		"  insert into t (x) values (1)",
	}
	for _, sql := range writes {
		d := &Dashboard{Title: "T", SQL: sql, DatabaseID: &dbID}
		if err := validateDashboardSpec(d); err == nil {
			t.Errorf("validateDashboardSpec(%q) should reject a write, got nil", sql)
		}
	}
}
