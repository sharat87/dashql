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
	// Provided values are passed through (stringified — Postgres is the only
	// coercer; params carry no type).
	spec := []BindParam{{Name: "level"}, {Name: "limit"}}
	binds := bindParams(spec, map[string]any{"level": "error", "limit": float64(10)})
	if binds["level"] != "error" {
		t.Errorf("level = %#v", binds["level"])
	}
	if binds["limit"] != "10" {
		t.Errorf("limit = %#v (stringified to \"10\")", binds["limit"])
	}
}

func TestBindParamsOmitsMissing(t *testing.T) {
	// A param the client omits is left unbound (rendered as NULL by
	// buildBoundSQL), never an error — there is no "required" anymore; a
	// NOT NULL column enforces that at run time.
	spec := []BindParam{{Name: "level"}, {Name: "limit"}}
	binds := bindParams(spec, map[string]any{"level": "error"})
	if _, ok := binds["limit"]; ok {
		t.Error("limit should be unbound (missing), got a value")
	}
	if binds["level"] != "error" {
		t.Errorf("level = %#v", binds["level"])
	}
}

// Keys are stored as issued, so the only property left to hold is that
// newSecretToken (which mints them) never repeats itself.
func TestNewApiKeyIsUnique(t *testing.T) {
	seen := map[string]bool{}
	for range 100 {
		k, err := newSecretToken()
		if err != nil {
			t.Fatalf("newSecretToken: %v", err)
		}
		if k == "" || seen[k] {
			t.Fatalf("key %q repeated or empty", k)
		}
		seen[k] = true
	}
}

func TestWrapForPage(t *testing.T) {
	cases := []struct {
		name   string
		sql    string
		nargs  int
		sort   *sortSpec
		limit  int
		offset int
		want   string
		wantX  []any
	}{
		{
			name:  "no sort",
			sql:   "SELECT * FROM errors",
			limit: 100, offset: 0,
			want:  "SELECT * FROM (\nSELECT * FROM errors\n) AS q LIMIT $1 OFFSET $2",
			wantX: []any{101, 0},
		},
		{
			name:  "ascending",
			sql:   "SELECT * FROM errors",
			sort:  &sortSpec{Col: 3, Dir: "asc"},
			limit: 100, offset: 0,
			want:  "SELECT * FROM (\nSELECT * FROM errors\n) AS q ORDER BY 3 ASC LIMIT $1 OFFSET $2",
			wantX: []any{101, 0},
		},
		{
			name:  "descending",
			sql:   "SELECT * FROM errors",
			sort:  &sortSpec{Col: 3, Dir: "desc"},
			limit: 50, offset: 200,
			want:  "SELECT * FROM (\nSELECT * FROM errors\n) AS q ORDER BY 3 DESC LIMIT $1 OFFSET $2",
			wantX: []any{51, 200},
		},
		{
			name:  "trailing semicolon",
			sql:   "SELECT * FROM errors;\n",
			sort:  &sortSpec{Col: 1, Dir: "asc"},
			limit: 10, offset: 0,
			want:  "SELECT * FROM (\nSELECT * FROM errors\n) AS q ORDER BY 1 ASC LIMIT $1 OFFSET $2",
			wantX: []any{11, 0},
		},
		{
			name:  "trailing semicolon blank lines",
			sql:   "SELECT * FROM errors;\n\n",
			limit: 10, offset: 0,
			want:  "SELECT * FROM (\nSELECT * FROM errors\n) AS q LIMIT $1 OFFSET $2",
			wantX: []any{11, 0},
		},
		{
			name:  "nargs zero",
			sql:   "SELECT 1",
			limit: 5, offset: 5,
			want:  "SELECT * FROM (\nSELECT 1\n) AS q LIMIT $1 OFFSET $2",
			wantX: []any{6, 5},
		},
		{
			name:  "nargs three",
			sql:   "SELECT 1",
			nargs: 3,
			limit: 5, offset: 5,
			want:  "SELECT * FROM (\nSELECT 1\n) AS q LIMIT $4 OFFSET $5",
			wantX: []any{6, 5},
		},
		{
			name:  "inner order and limit wrapped verbatim",
			sql:   "SELECT * FROM (SELECT * FROM t ORDER BY id LIMIT 10) x",
			sort:  &sortSpec{Col: 2, Dir: "desc"},
			limit: 100, offset: 0,
			want:  "SELECT * FROM (\nSELECT * FROM (SELECT * FROM t ORDER BY id LIMIT 10) x\n) AS q ORDER BY 2 DESC LIMIT $1 OFFSET $2",
			wantX: []any{101, 0},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sql, extra := wrapForPage(c.sql, c.nargs, c.sort, c.limit, c.offset)
			if sql != c.want {
				t.Errorf("sql = %q, want %q", sql, c.want)
			}
			if !reflect.DeepEqual(extra, c.wantX) {
				t.Errorf("extra = %#v, want %#v", extra, c.wantX)
			}
		})
	}
}

func TestWrapForCount(t *testing.T) {
	cases := []struct {
		name  string
		sql   string
		nargs int
		cap   int
		want  string
		wantX []any
	}{
		{
			name:  "nargs zero",
			sql:   "SELECT * FROM errors",
			cap:   500,
			want:  "SELECT COUNT(*) FROM (SELECT 1 FROM (\nSELECT * FROM errors\n) AS q LIMIT $1) AS c",
			wantX: []any{501},
		},
		{
			name:  "nargs three",
			sql:   "SELECT * FROM errors WHERE level = $level",
			nargs: 3,
			cap:   500,
			want:  "SELECT COUNT(*) FROM (SELECT 1 FROM (\nSELECT * FROM errors WHERE level = $level\n) AS q LIMIT $4) AS c",
			wantX: []any{501},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sql, extra := wrapForCount(c.sql, c.nargs, c.cap)
			if sql != c.want {
				t.Errorf("sql = %q, want %q", sql, c.want)
			}
			if !reflect.DeepEqual(extra, c.wantX) {
				t.Errorf("extra = %#v, want %#v", extra, c.wantX)
			}
		})
	}
}

func TestRunRequestValidate(t *testing.T) {
	good := &runRequest{Sort: &sortSpec{Col: 3, Dir: "desc"}}
	if err := good.validate(); err != nil {
		t.Fatalf("valid runRequest rejected: %v", err)
	}

	cases := []struct {
		name string
		req  *runRequest
		want string
	}{
		{"bad dir", &runRequest{Sort: &sortSpec{Col: 3, Dir: "DESC"}}, "sort.dir must be \"asc\" or \"desc\""},
		{"zero col", &runRequest{Sort: &sortSpec{Col: 0, Dir: "asc"}}, "sort.col must be >= 1"},
		{"limit zero", &runRequest{Limit: intPtr(0)}, "limit must be between 1 and 100"},
		{"limit too big", &runRequest{Limit: intPtr(101)}, "limit must be between 1 and 100"},
		{"offset negative", &runRequest{Offset: intPtr(-1)}, "offset must be >= 0"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.req.validate()
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if err.Error() != c.want {
				t.Errorf("error = %q, want %q", err.Error(), c.want)
			}
		})
	}
}

func intPtr(v int) *int { return &v }

func TestValidateDashboardSpec(t *testing.T) {
	valid := &Dashboard{
		Title: "Errors",
		Code:  "function main() { return sqlToTable(db`Local`, \"SELECT * FROM errors\") }",
	}
	if err := validateDashboardSpec(valid); err != nil {
		t.Fatalf("valid dashboard rejected: %v", err)
	}

	// validateDashboardSpec no longer requires a database — the code names its
	// own (or doesn't yet, for a brand-new dashboard); only title and code are
	// checked here.
	cases := map[string]*Dashboard{
		"empty title": {Title: "", Code: "function main() {}"},
		"empty code":  {Title: "T", Code: "  "},
	}
	for name, d := range cases {
		if err := validateDashboardSpec(d); err == nil {
			t.Errorf("%s: expected validation error, got none", name)
		}
	}

	// A dashboard must never get to run a write: the dashboard runtime rejects
	// a returned table SQL that is a write. (The guaranteed enforcement is the
	// read-only transaction at run time — see runDashboard.)
	for _, sql := range []string{
		"INSERT INTO t (x) VALUES (1)",
		"update t set x = 2",
		"DELETE FROM t",
	} {
		if _, err := evalDashboardScript("function main() { return sqlToTable(db`Local`, \"" + sql + "\") }"); err == nil {
			t.Errorf("evalDashboardScript(%q) should reject a write, got nil", sql)
		}
	}
}

func TestParamTypeCategory(t *testing.T) {
	cases := []struct {
		oid  uint32
		want string
	}{
		{pgBoolOID, "bool"},
		{pgDateOID, "date"},
		{pgInt2OID, "number"},
		{pgInt4OID, "number"},
		{pgInt8OID, "number"},
		{pgOIDOID, "number"},
		{pgFloat4OID, "number"},
		{pgFloat8OID, "number"},
		{pgMoneyOID, "number"},
		{pgNumericOID, "number"},
		{0, "text"},             // unknown / unresolvable → text
		{25, "text"},            // text
		{1043, "text"},          // varchar
		{2950, "text"},          // uuid
		{pgTimestamp, "text"},   // timestamp — no datetime widget, text input
		{pgTimestamptz, "text"}, // timestamptz — same
	}
	for _, c := range cases {
		if got := paramTypeCategory(c.oid); got != c.want {
			t.Errorf("paramTypeCategory(%d) = %q, want %q", c.oid, got, c.want)
		}
	}
}

func TestJoinParamTypes(t *testing.T) {
	// Names are the authority (from the SQL); types are the cached inference
	// joined by name. A placeholder not in the cache gets "" (text); a cached
	// entry for a placeholder no longer in the SQL is dropped.
	stored := []BindParam{
		{Name: "level", Type: "number"},
		{Name: "gone", Type: "date"}, // not in the SQL → dropped
	}
	got := joinParamTypes("SELECT * FROM t WHERE level = $level AND name = $name", stored)
	want := []BindParam{
		{Name: "level", Type: "number"},
		{Name: "name", Type: ""}, // new placeholder, no cached type
	}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d; got %#v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("param %d: got %#v, want %#v", i, got[i], want[i])
		}
	}
}
