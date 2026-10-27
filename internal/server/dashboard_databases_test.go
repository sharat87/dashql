package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
)

// insertTestDatabaseTitled is insertTestDatabase parameterized by title, for
// tests that need more than one of the user's databases distinguishable by
// title — dashboard_databases resolves a dashboard's database by the title in
// its code (db`Title`), scoped to the user, so titles must differ.
func insertTestDatabaseTitled(t *testing.T, s *Server, userID int64, title string) int64 {
	t.Helper()
	u, err := url.Parse(os.Getenv("DB_URL"))
	if err != nil {
		t.Fatalf("parse DB_URL: %v", err)
	}
	host := u.Hostname()
	port := 5432
	if p := u.Port(); p != "" {
		if port, err = strconv.Atoi(p); err != nil {
			t.Fatalf("parse DB_URL port: %v", err)
		}
	}
	db := strings.TrimPrefix(u.Path, "/")
	user := u.User.Username()
	pass, _ := u.User.Password()

	var id int64
	err = s.db.QueryRow(context.Background(), `
		INSERT INTO databases (title, host, port, database, "user", password, team_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id
	`, title, host, port, db, user, mustSealSecret(t, pass), teamOf(userID)).Scan(&id)
	if err != nil {
		t.Fatalf("insert database: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DELETE FROM databases WHERE id = $1`, id)
	})
	return id
}

// dashboardDatabaseLinked reports whether dashboard_databases links dashID to
// dbID.
func dashboardDatabaseLinked(t *testing.T, s *Server, dashID, dbID int64) bool {
	t.Helper()
	var n int
	if err := s.db.QueryRow(context.Background(),
		`SELECT count(*) FROM dashboard_databases WHERE dashboard_id = $1 AND database_id = $2`,
		dashID, dbID).Scan(&n); err != nil {
		t.Fatalf("count dashboard_databases: %v", err)
	}
	return n == 1
}

// databaseDashboardCount reads one database's dashboardCount off GET
// /api/databases, the way the UI would.
func databaseDashboardCount(t *testing.T, s *Server, uid, dbID int64) int {
	t.Helper()
	rec := httptest.NewRecorder()
	req := withTestUser(httptest.NewRequest(http.MethodGet, "/api/databases", nil), uid)
	s.listDatabases(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list databases: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Databases []Database `json:"databases"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode databases list: %v", err)
	}
	for _, d := range out.Databases {
		if d.ID == dbID {
			return d.DashboardCount
		}
	}
	t.Fatalf("database %d missing from list", dbID)
	return -1
}

// TestDashboardDatabasesSyncOnCreateAndUpdate is the end-to-end of a
// dashboard's database plumbing (dashboard_databases): creating a dashboard
// whose code names a database populates the link, GET /api/dashboards and GET
// /api/dashboards/{id} report the title under `databases`, listDatabases'
// dashboardCount reflects it, and editing the code to name a different
// database re-syncs the link — the old database drops out, the new one
// appears — everywhere at once.
func TestDashboardDatabasesSyncOnCreateAndUpdate(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbA := insertTestDatabase(t, s, uid) // titled testDBTitle
	dbB := insertTestDatabaseTitled(t, s, uid, "Second DB")

	// Create a dashboard naming dbA's title.
	body := fmt.Sprintf(`{"title":"Sync test","description":"","code":%s}`, dashCodeJSON(testDBTitle, "SELECT 1"))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/dashboards", strings.NewReader(body))
	s.createDashboard(rec, withTestUser(req, uid))
	if rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Dashboard Dashboard `json:"dashboard"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	id := created.Dashboard.ID
	t.Cleanup(func() { _, _ = s.db.Exec(context.Background(), `DELETE FROM dashboards WHERE id = $1`, id) })

	if len(created.Dashboard.Databases) != 1 || created.Dashboard.Databases[0] != testDBTitle {
		t.Fatalf("create response databases = %#v, want [%q]", created.Dashboard.Databases, testDBTitle)
	}
	if !dashboardDatabaseLinked(t, s, id, dbA) {
		t.Fatal("dashboard_databases should link the new dashboard to dbA")
	}
	if dashboardDatabaseLinked(t, s, id, dbB) {
		t.Fatal("dashboard_databases should not link the new dashboard to dbB yet")
	}

	// GET list and GET detail both report the title.
	lrec := httptest.NewRecorder()
	s.listDashboards(lrec, withTestUser(httptest.NewRequest(http.MethodGet, "/api/dashboards", nil), uid))
	if lrec.Code != http.StatusOK {
		t.Fatalf("list dashboards: %d %s", lrec.Code, lrec.Body.String())
	}
	var listed struct {
		Dashboards []dashboardListRow `json:"dashboards"`
	}
	if err := json.Unmarshal(lrec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	found := false
	for _, d := range listed.Dashboards {
		if d.ID == id {
			found = true
			if len(d.Databases) != 1 || d.Databases[0] != testDBTitle {
				t.Fatalf("list databases = %#v, want [%q]", d.Databases, testDBTitle)
			}
		}
	}
	if !found {
		t.Fatal("created dashboard missing from list")
	}

	grec := httptest.NewRecorder()
	greq := withTestUser(httptest.NewRequest(http.MethodGet, "/api/dashboards/"+strconv.FormatInt(id, 10), nil), uid)
	s.getDashboard(grec, greq)
	if grec.Code != http.StatusOK {
		t.Fatalf("get dashboard: %d %s", grec.Code, grec.Body.String())
	}
	var got struct {
		Dashboard Dashboard `json:"dashboard"`
	}
	if err := json.Unmarshal(grec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode get: %v", err)
	}
	if len(got.Dashboard.Databases) != 1 || got.Dashboard.Databases[0] != testDBTitle {
		t.Fatalf("get databases = %#v, want [%q]", got.Dashboard.Databases, testDBTitle)
	}

	// listDatabases' dashboardCount reflects the link.
	if n := databaseDashboardCount(t, s, uid, dbA); n != 1 {
		t.Fatalf("dbA dashboardCount = %d, want 1", n)
	}
	if n := databaseDashboardCount(t, s, uid, dbB); n != 0 {
		t.Fatalf("dbB dashboardCount = %d, want 0", n)
	}

	// Update the code to name dbB's title instead — the link re-syncs: dbA
	// drops out, dbB appears, everywhere.
	ubody := fmt.Sprintf(`{"title":"Sync test","description":"","code":%s}`, dashCodeJSON("Second DB", "SELECT 1"))
	urec := httptest.NewRecorder()
	ureq := httptest.NewRequest(http.MethodPut, "/api/dashboards/"+strconv.FormatInt(id, 10), strings.NewReader(ubody))
	s.updateDashboard(urec, withTestUser(ureq, uid))
	if urec.Code != http.StatusOK {
		t.Fatalf("update: %d %s", urec.Code, urec.Body.String())
	}
	var updated struct {
		Dashboard Dashboard `json:"dashboard"`
	}
	if err := json.Unmarshal(urec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode update: %v", err)
	}
	if len(updated.Dashboard.Databases) != 1 || updated.Dashboard.Databases[0] != "Second DB" {
		t.Fatalf("update response databases = %#v, want [Second DB]", updated.Dashboard.Databases)
	}
	if dashboardDatabaseLinked(t, s, id, dbA) {
		t.Fatal("dashboard_databases should have dropped dbA after the update")
	}
	if !dashboardDatabaseLinked(t, s, id, dbB) {
		t.Fatal("dashboard_databases should now link to dbB")
	}
	if n := databaseDashboardCount(t, s, uid, dbA); n != 0 {
		t.Fatalf("dbA dashboardCount after update = %d, want 0", n)
	}
	if n := databaseDashboardCount(t, s, uid, dbB); n != 1 {
		t.Fatalf("dbB dashboardCount after update = %d, want 1", n)
	}
}

// TestDeleteDatabaseGuardedByDashboard verifies deleteDatabase refuses (409)
// to delete a database while a dashboard names it, and succeeds once that
// dashboard is gone — the dashboard_databases-backed mirror of the
// script_databases delete guard (see TestScriptDatabaseAccess).
func TestDeleteDatabaseGuardedByDashboard(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	dashID := insertTestDashboard(t, s, uid, dbID)

	rec := httptest.NewRecorder()
	req := withTestUser(httptest.NewRequest(http.MethodDelete, "/api/databases/"+strconv.FormatInt(dbID, 10), nil), uid)
	s.deleteDatabase(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "dashboards") {
		t.Fatalf("delete in-use database: %d %s", rec.Code, rec.Body.String())
	}

	drec := httptest.NewRecorder()
	dreq := withTestUser(httptest.NewRequest(http.MethodDelete, "/api/dashboards/"+strconv.FormatInt(dashID, 10), nil), uid)
	s.deleteDashboard(drec, dreq)
	if drec.Code != http.StatusOK {
		t.Fatalf("delete dashboard: %d %s", drec.Code, drec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = withTestUser(httptest.NewRequest(http.MethodDelete, "/api/databases/"+strconv.FormatInt(dbID, 10), nil), uid)
	s.deleteDatabase(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete now-unused database: %d %s", rec.Code, rec.Body.String())
	}
}

// TestRenameDatabaseRewritesDashboardCode verifies renaming a database (PUT
// /api/databases/{id}) rewrites the db`Old` tag to db`New` in a dashboard's
// code (renameDatabaseInCode), the same as it does for a script, and that the
// dashboard_databases link survives the rename since it's keyed by id, not
// title.
func TestRenameDatabaseRewritesDashboardCode(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabaseTitled(t, s, uid, "Rename Me")

	body := fmt.Sprintf(`{"title":"Rename test","description":"","code":%s}`, dashCodeJSON("Rename Me", "SELECT 1"))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/dashboards", strings.NewReader(body))
	s.createDashboard(rec, withTestUser(req, uid))
	if rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Dashboard Dashboard `json:"dashboard"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	id := created.Dashboard.ID
	t.Cleanup(func() { _, _ = s.db.Exec(context.Background(), `DELETE FROM dashboards WHERE id = $1`, id) })

	drow, err := s.fetchDatabase(context.Background(), teamOf(uid), dbID)
	if err != nil {
		t.Fatalf("fetch database: %v", err)
	}
	ubody := fmt.Sprintf(`{"title":"Renamed DB","host":%q,"port":%d,"database":%q,"user":%q,"password":%q}`,
		drow.Host, drow.Port, drow.Database.Database, drow.User, drow.Password)
	urec := httptest.NewRecorder()
	ureq := httptest.NewRequest(http.MethodPut, "/api/databases/"+strconv.FormatInt(dbID, 10), strings.NewReader(ubody))
	s.updateDatabase(urec, withTestUser(ureq, uid))
	if urec.Code != http.StatusOK {
		t.Fatalf("rename database: %d %s", urec.Code, urec.Body.String())
	}

	got, err := s.fetchDashboard(context.Background(), teamOf(uid), id)
	if err != nil {
		t.Fatalf("fetch dashboard: %v", err)
	}
	if strings.Contains(got.Code, "db`Rename Me`") || !strings.Contains(got.Code, "db`Renamed DB`") {
		t.Fatalf("rename should rewrite the tag: %q", got.Code)
	}
	if len(got.Databases) != 1 || got.Databases[0] != "Renamed DB" {
		t.Fatalf("dashboard databases after rename = %#v, want [Renamed DB]", got.Databases)
	}
	if !dashboardDatabaseLinked(t, s, id, dbID) {
		t.Fatal("dashboard_databases link should survive a rename (it's keyed by id)")
	}
}
