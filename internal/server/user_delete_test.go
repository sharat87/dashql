package server

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// TestDeletingAUserTakesEverything: a user whose scripts, dashboards and
// APIs use their databases and connections can be deleted in one statement,
// their personal team and everything in it going with them. The links from code to a database or
// connection are checked at commit, by when the cascade has removed them —
// checked mid-statement, they refused the delete. A database still in use,
// deleted on its own, is still refused. DB-backed.
func TestDeletingAUserTakesEverything(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	tid := teamOf(uid)
	dbID := insertTestDatabase(t, s, uid)
	insertTestDashboard(t, s, uid, dbID)

	var connID, scriptID int64
	if err := s.db.QueryRow(ctx,
		`INSERT INTO connections (team_id, title, kind, secret) VALUES ($1, 'Key', 'key', 'secret-123') RETURNING id`,
		tid).Scan(&connID); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(ctx,
		`INSERT INTO scripts (team_id, title, code) VALUES ($1, 'S', 'function main() {}') RETURNING id`,
		tid).Scan(&scriptID); err != nil {
		t.Fatal(err)
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO script_databases (script_id, database_id) VALUES ($1, $2)`, []any{scriptID, dbID}},
		{`INSERT INTO script_connections (script_id, connection_id) VALUES ($1, $2)`, []any{scriptID, connID}},
		{`INSERT INTO apis (team_id, database_id, name, title, sql, api_key) VALUES ($1, $2, $3, 'N', 'SELECT 1', $3)`, []any{tid, dbID, fmt.Sprintf("test-user-delete-%d", uid)}},
		{`INSERT INTO database_checks (database_id, checked_at, error) VALUES ($1, now(), 'boom')`, []any{dbID}},
	} {
		if _, err := s.db.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}

	// On its own, a database something uses still cannot be deleted.
	if _, err := s.db.Exec(ctx, `DELETE FROM databases WHERE id = $1`, dbID); err == nil || !strings.Contains(err.Error(), "foreign key") {
		t.Fatalf("deleting a database in use: %v, want a foreign key refusal", err)
	}

	if _, err := s.db.Exec(ctx, `DELETE FROM users WHERE id = $1`, uid); err != nil {
		t.Fatalf("deleting the user: %v", err)
	}
	var left int
	if err := s.db.QueryRow(ctx, `SELECT (SELECT count(*) FROM databases WHERE team_id = $1) + (SELECT count(*) FROM scripts WHERE team_id = $1)
		+ (SELECT count(*) FROM connections WHERE team_id = $1) + (SELECT count(*) FROM apis WHERE team_id = $1)
		+ (SELECT count(*) FROM database_checks WHERE database_id = $2)
		+ (SELECT count(*) FROM teams WHERE id = $1) + (SELECT count(*) FROM team_members WHERE user_id = $3)`, tid, dbID, uid).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("%d rows of the user's left behind", left)
	}
}
