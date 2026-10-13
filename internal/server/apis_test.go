package server

import (
	"strings"
	"testing"
)

// TestValidateApiSpecName covers the name-slug rules for the public endpoint.
func TestValidateApiSpecName(t *testing.T) {
	dbID := int64(1)
	base := func(name string) *Api {
		return &Api{
			Name: name, Title: "T", SQL: "INSERT INTO t (x) VALUES (1)",
			DatabaseID: dbID,
		}
	}
	if err := validateApiSpec(base("users-api")); err != nil {
		t.Fatalf("valid name rejected: %v", err)
	}
	// Numbers and dashes are allowed after the first char.
	if err := validateApiSpec(base("users2-api-x")); err != nil {
		t.Fatalf("valid compound name rejected: %v", err)
	}

	// 1users is allowed: the pattern is [a-z0-9] first char.
	if err := validateApiSpec(base("1users")); err != nil {
		t.Errorf("leading-digit name rejected: %v", err)
	}
	invalid := []string{
		"",          // empty
		"Users API", // uppercase + space
		"-users",    // leading dash
		"users!",    // trailing punctuation
		"user name", // embedded space
		"users_api", // underscore: a URL path is hyphenated
		"_users",    // leading underscore
	}
	for _, name := range invalid {
		if err := validateApiSpec(base(name)); err == nil {
			t.Errorf("name %q: expected validation error, got none", name)
		}
	}
}

// TestValidateApiSpecSQLKind ensures an API's SQL must be a read or a write
// statement — anything else (DDL, a bare word) is refused.
func TestValidateApiSpecSQLKind(t *testing.T) {
	dbID := int64(1)
	valid := []string{
		"INSERT INTO t (x) VALUES (1)",
		"update t set x = 1 where id = 2",
		"DELETE FROM t WHERE id = 1",
		"SELECT * FROM t",
		"with x as (select 1) select * from x",
		"VALUES (1), (2)",
	}
	for _, sql := range valid {
		a := &Api{Name: "u", Title: "T", SQL: sql, DatabaseID: dbID}
		if err := validateApiSpec(a); err != nil {
			t.Errorf("sql %q rejected: %v", sql, err)
		}
	}
	for _, sql := range []string{"CREATE TABLE t (id int)", "DROP TABLE t", "TRUNCATE t", "selectx"} {
		a := &Api{Name: "u", Title: "T", SQL: sql, DatabaseID: dbID}
		if err := validateApiSpec(a); err == nil {
			t.Errorf("sql %q should be rejected for an api", sql)
		}
	}
}

// TestApiSQLKind pins the first-keyword classification of an API's SQL.
func TestApiSQLKind(t *testing.T) {
	cases := map[string]string{
		"INSERT INTO t (x) VALUES (1)":             apiKindWrite,
		"  delete from t":                          apiKindWrite,
		"SELECT 1":                                 apiKindRead,
		"select*from t":                            apiKindRead,
		"(SELECT 1) UNION (SELECT 2)":              apiKindRead,
		"\n\tWITH x AS (SELECT 1) SELECT * FROM x": apiKindRead,
		// Classified as a read — and so run read-only, where it fails.
		"WITH x AS (INSERT INTO t VALUES (1) RETURNING *) SELECT * FROM x": apiKindRead,
		"VALUES (1)":   apiKindRead,
		"TABLE t":      apiKindRead,
		"CREATE TABLE": "",
		"":             "",
		"   ":          "",
	}
	for sql, want := range cases {
		if got := apiSQLKind(sql); got != want {
			t.Errorf("apiSQLKind(%q) = %q, want %q", sql, got, want)
		}
	}
}

// TestValidateApiSpecMissingName ensures an API requires a name.
func TestValidateApiSpecMissingName(t *testing.T) {
	dbID := int64(1)
	a := &Api{Title: "T", SQL: "INSERT INTO t (x) VALUES (1)", DatabaseID: dbID}
	if err := validateApiSpec(a); err == nil || !strings.Contains(err.Error(), "name") {
		t.Errorf("expected a name error, got %v", err)
	}
}

// TestOnlyIsWrite verifies the first-keyword guard for write statements.
func TestOnlyIsWrite(t *testing.T) {
	write := []string{
		"INSERT INTO t (x) VALUES (1)",
		"UPDATE t SET x = 2",
		"DELETE FROM t",
		"  insert into t (x) values (1)",
	}
	for _, sql := range write {
		if !isWriteStatement(sql) {
			t.Errorf("isWriteStatement(%q) = false, want true", sql)
		}
	}
	nonWrite := []string{
		"SELECT * FROM t",
		"WITH x AS (SELECT 1) SELECT * FROM x",
		"CREATE TABLE t (id int)",
		// Nothing to classify: these used to index an empty slice and panic.
		"",
		"   ",
		"\n\t",
	}
	for _, sql := range nonWrite {
		if isWriteStatement(sql) {
			t.Errorf("isWriteStatement(%q) = true, want false", sql)
		}
	}
}
