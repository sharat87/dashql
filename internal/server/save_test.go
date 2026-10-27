package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestScriptFormSaveIsSyntaxChecked: the form's save goes through saveScript,
// so code that does not compile is a 400 from the form exactly as it is an
// error from the agent's create_script — and nothing is written.
func TestScriptFormSaveIsSyntaxChecked(t *testing.T) {
	s, uid := newTestAgentServer(t)
	title := "Bad syntax " + testSlug(t)

	body := fmt.Sprintf(`{"title":%q,"code":"const = 1","enabled":true}`, title)
	rec := httptest.NewRecorder()
	s.createScript(rec, withTestUser(httptest.NewRequest(http.MethodPost, "/api/scripts", strings.NewReader(body)), uid))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "syntax error") {
		t.Fatalf("create = %d %s, want a 400 naming the syntax error", rec.Code, rec.Body.String())
	}
	var n int
	if err := s.db.QueryRow(context.Background(), `SELECT count(*) FROM scripts WHERE title = $1`, title).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d script row(s) written for code that does not compile", n)
	}
}

// TestSavesAreAtomic: a script's or an API's row is written in one
// transaction with what follows it (links, the code version), so a failure
// after the row leaves no row. The failure is a trigger on code_versions that
// refuses this test's marker and nothing else.
func TestSavesAreAtomic(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	ctx := context.Background()
	slug := testSlug(t)
	marker := "atomic-marker-" + slug

	for _, stmt := range []string{
		`CREATE OR REPLACE FUNCTION test_refuse_code_version() RETURNS trigger AS $$
		 BEGIN
		   IF position(TG_ARGV[0] in NEW.code) > 0 THEN RAISE EXCEPTION 'refused by test'; END IF;
		   RETURN NEW;
		 END $$ LANGUAGE plpgsql`,
		`DROP TRIGGER IF EXISTS test_refuse_code_version ON code_versions`,
		`CREATE TRIGGER test_refuse_code_version BEFORE INSERT ON code_versions
		 FOR EACH ROW EXECUTE FUNCTION test_refuse_code_version('` + marker + `')`,
	} {
		if _, err := s.db.Exec(ctx, stmt); err != nil {
			t.Fatalf("install trigger: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DROP TRIGGER IF EXISTS test_refuse_code_version ON code_versions`)
		_, _ = s.db.Exec(context.Background(), `DROP FUNCTION IF EXISTS test_refuse_code_version()`)
	})

	count := func(table, col, val string) int {
		t.Helper()
		var n int
		if err := s.db.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE `+col+` = $1`, val).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	title := "Atomic " + slug
	if _, err := s.saveScript(ctx, teamOf(uid), &Script{Title: title, Code: "function main() { return '" + marker + "' }"}); err == nil {
		t.Fatal("saveScript should fail when its code version is refused")
	}
	if n := count("scripts", "title", title); n != 0 {
		t.Fatalf("%d script row(s) left behind by a failed save", n)
	}

	name := "atomic-" + slug
	err := s.saveApi(ctx, teamOf(uid), &Api{Name: name, Title: title, DatabaseID: dbID, SQL: "SELECT 1 AS a /* " + marker + " */"})
	if err == nil {
		t.Fatal("saveApi should fail when its code version is refused")
	}
	if n := count("apis", "name", name); n != 0 {
		t.Fatalf("%d api row(s) left behind by a failed save", n)
	}
}
