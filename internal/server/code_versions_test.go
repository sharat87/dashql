package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestCodeVersions drives get_code_history / get_code_version against a
// real script: create, an update with unchanged code (no new version), an
// update with different code (a new version), reading the older version
// back, ownership, a bad kind, and that deleting the script drops its
// history (cascade). It also checks a version is recorded for a dashboard
// and an api create through the agent tools.
func TestCodeVersions(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)
	ctx := context.Background()
	tg := &threadTarget{s: s, userID: uid}

	code1 := "function main() { console.log('v1') }"
	r := tg.execute(ctx, threadCall("1", "create_script", map[string]any{"title": "Hist", "code": code1}))
	if !strings.HasPrefix(r, "ok: created script ") {
		t.Fatalf("create: %q", r)
	}
	var scriptID int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM scripts WHERE user_id = $1 AND title = 'Hist'`, uid).Scan(&scriptID); err != nil {
		t.Fatalf("created row: %v", err)
	}

	// Same code again: verified but no new version.
	if r := tg.execute(ctx, threadCall("2", "update_script", map[string]any{"id": scriptID, "code": code1})); !strings.HasPrefix(r, "ok: updated") {
		t.Fatalf("update same code: %q", r)
	}
	code2 := "function main() { console.log('v2') }"
	if r := tg.execute(ctx, threadCall("3", "update_script", map[string]any{"id": scriptID, "code": code2})); !strings.HasPrefix(r, "ok: updated") {
		t.Fatalf("update changed code: %q", r)
	}

	hist := tg.execute(ctx, threadCall("4", "get_code_history", map[string]any{"kind": "script", "id": scriptID}))
	var versions []map[string]any
	if err := json.Unmarshal([]byte(hist), &versions); err != nil {
		t.Fatalf("history: %q (%v)", hist, err)
	}
	if len(versions) != 2 {
		t.Fatalf("expected 2 versions (create + 1 changed update), got %d: %s", len(versions), hist)
	}
	if versions[0]["current"] != true {
		t.Fatalf("newest must be marked current: %v", versions[0])
	}
	if _, ok := versions[1]["current"]; ok {
		t.Fatalf("older version must not be marked current: %v", versions[1])
	}
	oldVersionID := int64(versions[1]["version"].(float64))

	got := tg.execute(ctx, threadCall("5", "get_code_version", map[string]any{"kind": "script", "id": scriptID, "version": oldVersionID}))
	var v map[string]any
	if err := json.Unmarshal([]byte(got), &v); err != nil || v["code"] != code1 {
		t.Fatalf("get_code_version should return the older code: %q (%v)", got, err)
	}

	// Bad kind.
	if r := tg.execute(ctx, threadCall("6", "get_code_history", map[string]any{"kind": "widget", "id": scriptID})); !strings.HasPrefix(r, "error: kind must be") {
		t.Fatalf("bad kind: %q", r)
	}
	if r := tg.execute(ctx, threadCall("6b", "get_code_version", map[string]any{"kind": "widget", "id": scriptID, "version": oldVersionID})); !strings.HasPrefix(r, "error: kind must be") {
		t.Fatalf("bad kind (version): %q", r)
	}

	// Another user's entity.
	var uid2 int64
	if err := s.db.QueryRow(ctx, `INSERT INTO users (email, password_hash) VALUES ($1, 'x') RETURNING id`,
		fmt.Sprintf("test-cv-other-%d@dashql.local", time.Now().UnixNano())).Scan(&uid2); err != nil {
		t.Fatalf("create other user: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM users WHERE id = $1`, uid2) })
	tg2 := &threadTarget{s: s, userID: uid2}
	if r := tg2.execute(ctx, threadCall("7", "get_code_history", map[string]any{"kind": "script", "id": scriptID})); !strings.HasPrefix(r, "error: no script with that id") {
		t.Fatalf("other user's history: %q", r)
	}
	if r := tg2.execute(ctx, threadCall("8", "get_code_version", map[string]any{"kind": "script", "id": scriptID, "version": oldVersionID})); !strings.HasPrefix(r, "error: no script with that id") {
		t.Fatalf("other user's version: %q", r)
	}

	// Deleting the script cascades to its versions.
	var n int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM code_versions WHERE script_id = $1`, scriptID).Scan(&n); err != nil || n != 2 {
		t.Fatalf("versions before delete: %d (%v)", n, err)
	}
	if r := tg.runApproved(ctx, threadCall("9", "delete_script", map[string]any{"id": scriptID})); !strings.HasPrefix(r, "ok: deleted script") {
		t.Fatalf("delete: %q", r)
	}
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM code_versions WHERE script_id = $1`, scriptID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("versions after delete: %d (%v)", n, err)
	}

	// A version is also recorded for a dashboard create and an api create.
	r = tg.execute(ctx, threadCall("10", "create_dashboard", map[string]any{"title": "CV Dash", "code": dashCode(testDBTitle, "SELECT 1 AS a")}))
	if !strings.HasPrefix(r, "ok: created dashboard ") {
		t.Fatalf("create dashboard: %q", r)
	}
	var dashID int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM dashboards WHERE user_id = $1 AND title = 'CV Dash'`, uid).Scan(&dashID); err != nil {
		t.Fatalf("created dashboard row: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM dashboards WHERE id = $1`, dashID) })
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM code_versions WHERE dashboard_id = $1`, dashID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("dashboard versions after create: %d (%v)", n, err)
	}

	// SQL that verifies (prepares) fine but is never actually run — $id AND
	// a never-matching user_id keeps this safe even if something did execute it.
	r = tg.execute(ctx, threadCall("11", "create_api", map[string]any{"name": "cv-api", "title": "CV Api", "database": testDBTitle, "sql": "DELETE FROM apis WHERE id = $id AND user_id = -1"}))
	if !strings.HasPrefix(r, "ok: created api ") {
		t.Fatalf("create api: %q", r)
	}
	var apiID int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM apis WHERE user_id = $1 AND name = 'cv-api'`, uid).Scan(&apiID); err != nil {
		t.Fatalf("created api row: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM apis WHERE id = $1`, apiID) })
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM code_versions WHERE api_id = $1`, apiID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("api versions after create: %d (%v)", n, err)
	}
}
