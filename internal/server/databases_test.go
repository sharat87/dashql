package server

import (
	"context"
	"dashql/migrations"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
		Title: "My DB", Host: "localhost", Port: 5432,
		Database: "app", User: "u",
	}
	if err := validateDatabaseSpec(valid); err != nil {
		t.Fatalf("valid spec rejected: %v", err)
	}

	cases := map[string]*databaseSpec{
		"empty title":   {Title: "", Database: "d", User: "u", Port: 5432},
		"empty db":      {Title: "x", Database: "", User: "u", Port: 5432},
		"empty user":    {Title: "x", Database: "d", User: "", Port: 5432},
		"bad port high": {Title: "x", Database: "d", User: "u", Port: 65536},
		"bad port low":  {Title: "x", Database: "d", User: "u", Port: 0},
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

// TestDatabaseTitleUniquePerUser pins the constraint scripts rely on: a title
// names exactly one of a user's databases (db`Title`). Two users may reuse a
// title; one user may not.
func TestDatabaseTitleUniquePerUser(t *testing.T) {
	dbURL := os.Getenv("DB_URL")
	if dbURL == "" {
		t.Skip("DB_URL not set; skipping DB-backed test")
	}
	pool, err := pgxpool.New(context.Background(), dbURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := migrations.Run(pool); err != nil {
		t.Fatalf("migrations: %v", err)
	}
	mkUser := func() int64 {
		t.Helper()
		seq := atomic.AddInt64(&testUserSeq, 1)
		var id int64
		if err := pool.QueryRow(context.Background(),
			`INSERT INTO users (email, password_hash) VALUES ($1, 'x') RETURNING id`,
			fmt.Sprintf("dbt-%d-%d@dashql.local", time.Now().UnixNano(), seq)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id) })
		return id
	}
	alice, bob := mkUser(), mkUser()
	insert := func(uid int64) error {
		_, err := pool.Exec(context.Background(),
			`INSERT INTO databases (title, host, port, database, "user", password, user_id)
			 VALUES ('Same', 'localhost', 5432, 'x', 'u', '', $1)`, uid)
		return err
	}
	if err := insert(alice); err != nil {
		t.Fatal(err)
	}
	if err := insert(bob); err != nil {
		t.Fatalf("another user may reuse a title: %v", err)
	}
	if err := insert(alice); !isUniqueViolation(err) {
		t.Fatalf("duplicate title for one user should violate the unique constraint, got %v", err)
	}
}
