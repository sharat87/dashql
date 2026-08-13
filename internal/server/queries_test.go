package server

import (
	"reflect"
	"testing"
)

func TestBuildBindQueryPositional(t *testing.T) {
	binds := map[string]any{"level": "error", "limit": float64(10)}
	names := []string{"level", "limit"}
	out, args := buildBindQuery(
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

func TestBuildBindQueryUnboundBecomesNull(t *testing.T) {
	// An unbound declared param renders as SQL NULL so optional filters use
	// `WHERE ($p IS NULL OR col = $p)` and never produce broken SQL.
	binds := map[string]any{}
	names := []string{"level"}
	out, args := buildBindQuery(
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

func TestBuildBindQueryUndeclaredLeftAlone(t *testing.T) {
	// A $placeholder that is not a declared param must be left raw.
	binds := map[string]any{"level": "error"}
	names := []string{"level"}
	out, _ := buildBindQuery(
		"SELECT * FROM errors WHERE level = $level AND other = $other",
		binds, names,
	)
	want := "SELECT * FROM errors WHERE level = $1 AND other = $other"
	if out != want {
		t.Errorf("sql = %q, want %q", out, want)
	}
}

func TestBuildBindQueryWordBoundary(t *testing.T) {
	// $level must not match inside $level_id.
	binds := map[string]any{"level": "error"}
	names := []string{"level"}
	out, _ := buildBindQuery(
		"SELECT * FROM errors WHERE level = $level AND level_id = $level_id",
		binds, names,
	)
	want := "SELECT * FROM errors WHERE level = $1 AND level_id = $level_id"
	if out != want {
		t.Errorf("sql = %q, want %q", out, want)
	}
}

func TestBindParams(t *testing.T) {
	spec := []QueryParam{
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
	spec := []QueryParam{{Name: "level", Type: "text", Required: true}}
	if _, err := bindParams(spec, map[string]any{}); err == nil {
		t.Fatal("expected error for missing required param")
	}
}

func TestBindParamsNoDefaultNotProvided(t *testing.T) {
	// Optional param with no default that the client omits is left unbound
	// (rendered as NULL by buildBindQuery), not an error.
	spec := []QueryParam{{Name: "url", Type: "text", Required: false}}
	binds, err := bindParams(spec, map[string]any{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(binds) != 0 {
		t.Errorf("binds = %#v, want empty", binds)
	}
}

func TestBindParamsBadNumber(t *testing.T) {
	spec := []QueryParam{{Name: "n", Type: "number", Required: true}}
	if _, err := bindParams(spec, map[string]any{"n": "abc"}); err == nil {
		t.Fatal("expected error for non-numeric number param")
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

func TestNameOrEmpty(t *testing.T) {
	// Dashboards store NULL in `name`; coalescing must produce "" (which the
	// JSON omits via omitempty) rather than failing the scan.
	if got := nameOrEmpty(nil); got != "" {
		t.Errorf("nameOrEmpty(nil) = %q, want empty", got)
	}
	if got := nameOrEmpty(strPtr("users-api")); got != "users-api" {
		t.Errorf("nameOrEmpty(non-nil) = %q, want %q", got, "users-api")
	}
}

func strPtr(s string) *string { return &s }
