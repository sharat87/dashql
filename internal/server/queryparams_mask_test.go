package server

import (
	"reflect"
	"testing"
)

func TestParseParamNamesLexing(t *testing.T) {
	for _, c := range []struct {
		name, sql string
		want      []string
	}{
		{"plain", "SELECT * FROM t WHERE a = $a AND b = $b AND c = $a", []string{"a", "b"}},
		{"positional untouched", "SELECT $1, $2, $x", []string{"x"}},
		{"bare dollar", "SELECT $ , $foo-bar", []string{"foo"}},
		{"string", "SELECT 'price is $price', $real", []string{"real"}},
		{"string doubled quote", "SELECT 'it''s $no' || $yes", []string{"yes"}},
		{"E string backslash quote", `SELECT E'it\'s $no', $yes`, []string{"yes"}},
		{"plain string backslash is literal", `SELECT 'a\', $yes`, []string{"yes"}},
		{"quoted identifier", `SELECT "col $x" FROM t WHERE a = $y`, []string{"y"}},
		{"quoted identifier doubled", `SELECT "a""$x" , $y`, []string{"y"}},
		{"line comment", "SELECT 1 -- $no\n, $yes", []string{"yes"}},
		{"block comment", "SELECT /* $no */ $yes", []string{"yes"}},
		{"nested block comment", "SELECT /* a /* $no */ $still_no */ $yes", []string{"yes"}},
		{"dollar quote anon", "SELECT $$ $no $$, $yes", []string{"yes"}},
		{"dollar quote tag", "DO $body$ BEGIN PERFORM $no; END $body$; SELECT $yes", []string{"yes"}},
		{"tag is not a param", "SELECT $body$x$body$", nil},
		{"unmatched tag is code", "SELECT $a$ , $b", []string{"a", "b"}},
		{"inner other tag", "SELECT $a$ $b$ $a$, $c", []string{"c"}},
		{"unterminated string", "SELECT $a, 'oops $b", []string{"a"}},
		{"after literal", "SELECT '$x', $y, '$z', $w", []string{"y", "w"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := parseParamNames(c.sql); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("parseParamNames(%q) = %v, want %v", c.sql, got, c.want)
			}
		})
	}
}

func TestBuildBoundSQLLexing(t *testing.T) {
	for _, c := range []struct {
		name, sql, want string
		binds           map[string]any
	}{
		{"binds in order", "a = $a AND b = $b AND c = $a", "a = $1 AND b = $2 AND c = $1", map[string]any{"a": 1, "b": 2}},
		{"missing is NULL", "$a IS NULL OR x = $a", "NULL IS NULL OR x = NULL", map[string]any{}},
		{"literal untouched", "SELECT '$a', $a -- $a\n/* $a */", "SELECT '$a', $1 -- $a\n/* $a */", map[string]any{"a": 1}},
		{"dollar quote untouched", "SELECT $q$ $a $q$, $a", "SELECT $q$ $a $q$, $1", map[string]any{"a": 1}},
		{"prefix names", "$level_id, $level", "$1, $2", map[string]any{"level_id": 1, "level": 2}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, _ := buildBoundSQL(c.sql, c.binds, parseParamNames(c.sql))
			if got != c.want {
				t.Fatalf("buildBoundSQL(%q) = %q, want %q", c.sql, got, c.want)
			}
		})
	}
}

func TestEditFieldsSkipsLiteralWhere(t *testing.T) {
	got := editFields("UPDATE t SET note = 'where $x', a = $a -- WHERE\nWHERE id = $id")
	if want := []string{"a"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("editFields = %v, want %v", got, want)
	}
}
