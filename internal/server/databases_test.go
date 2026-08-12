package server

import (
	"strings"
	"testing"
)

func TestDatabaseDSN(t *testing.T) {
	d := &databaseSpec{
		Host: "db.example.com", Port: 5433, Database: "appdb",
		User: "alice", Password: "p@ss:word/with+chars",
	}
	got := d.dsn()
	// `@`, `:`, `/` must be percent-escaped; `+` is a legal userinfo character
	// that url.UserPassword leaves as-is (and Postgres accepts).
	want := "postgres://alice:p%40ss%3Aword%2Fwith+chars@db.example.com:5433/appdb"
	if got != want {
		t.Errorf("dsn = %q, want %q", got, want)
	}
}

func TestDatabaseDSNDefaults(t *testing.T) {
	// Empty host/port fall back to localhost:5432.
	d := &databaseSpec{Database: "app", User: "u"}
	got := d.dsn()
	if !strings.HasPrefix(got, "postgres://u:@localhost:5432/app") {
		t.Errorf("dsn = %q, want default host/port", got)
	}
}

func TestValidateDatabaseSpec(t *testing.T) {
	valid := &databaseSpec{
		Name: "mydb", Title: "My DB", Host: "localhost", Port: 5432,
		Database: "app", User: "u",
	}
	if err := validateDatabaseSpec(valid); err != nil {
		t.Fatalf("valid spec rejected: %v", err)
	}

	cases := map[string]*databaseSpec{
		"bad name":      {Name: "Bad Name", Title: "x", Database: "d", User: "u", Port: 5432},
		"empty title":   {Name: "db", Title: "", Database: "d", User: "u", Port: 5432},
		"empty db":      {Name: "db", Title: "x", Database: "", User: "u", Port: 5432},
		"empty user":    {Name: "db", Title: "x", Database: "d", User: "", Port: 5432},
		"bad port high": {Name: "db", Title: "x", Database: "d", User: "u", Port: 65536},
		"bad port low":  {Name: "db", Title: "x", Database: "d", User: "u", Port: 0},
	}
	for name, spec := range cases {
		if err := validateDatabaseSpec(spec); err == nil {
			t.Errorf("%s: expected validation error, got none", name)
		}
	}
}

func TestNormHostPort(t *testing.T) {
	if normHost("") != "localhost" {
		t.Error("normHost should default empty to localhost")
	}
	if normHost("db") != "db" {
		t.Error("normHost should keep non-empty host")
	}
	if normPort(0) != 5432 {
		t.Error("normPort should default 0 to 5432")
	}
	if normPort(6000) != 6000 {
		t.Error("normPort should keep non-zero port")
	}
}
