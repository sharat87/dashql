package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dashql/migrations"
)

// TestOwnershipIsolatesTeams is the core guarantee of the ownership model: a
// database, dashboard or agent thread made in one team is invisible and
// untouchable from another. Listing, fetching, updating, running, and
// deleting all scope by the request's team, and a cross-team id is
// indistinguishable from a missing one (404, never 403 — so ownership is not
// leaked by a status distinction). It also confirms a dashboard cannot be
// saved against another team's database (the save-time inference connects
// via the scoped fetch). Access follows the team, not the user: a second
// member of alice's team sees what is in it, and the same member acting in
// their own personal team does not. The public API (/api/q/{name}, API-key
// auth) is out of scope here.
func TestOwnershipIsolatesTeams(t *testing.T) {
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

	// Throwaway users sharing the one pool, each with a personal team.
	// Deleting them deletes their teams, and the teams their data.
	mkUser := func() int64 {
		t.Helper()
		seq := atomic.AddInt64(&testUserSeq, 1)
		var id int64
		id = insertTestUser(t, pool, fmt.Sprintf("iso-%d-%d@dashql.local", time.Now().UnixNano(), seq), "x", false)
		t.Cleanup(func() {
			if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id); err != nil {
				t.Errorf("deleting test user %d: %v", id, err)
			}
		})
		return id
	}
	alice := mkUser()
	bob := mkUser()
	if teamOf(alice) == teamOf(bob) {
		t.Fatal("alice and bob must be in different teams")
	}
	// carol is a member of alice's team as well as of her own.
	carol := mkUser()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO team_members (team_id, user_id, role) VALUES ($1, $2, 'editor')`, teamOf(alice), carol); err != nil {
		t.Fatalf("add carol to alice's team: %v", err)
	}

	s := New(pool)
	// req stamps uid and their personal team onto a request so the handler
	// sees a logged-in user (the real ServeHTTP middleware would have done
	// this); reqIn acts in team instead.
	reqIn := func(method, path, body string, uid, team int64) *http.Request {
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		return withTeam(withUser(httptest.NewRequest(method, path, rdr), &User{ID: uid, EmailVerified: true}), team)
	}
	req := func(method, path, body string, uid int64) *http.Request {
		return reqIn(method, path, body, uid, teamOf(uid))
	}

	// Alice creates a connectable database (mirrors DB_URL so inference runs).
	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatalf("parse DB_URL: %v", err)
	}
	host := u.Hostname()
	port := 5432
	if p := u.Port(); p != "" {
		if port, err = strconv.Atoi(p); err != nil {
			t.Fatalf("parse port: %v", err)
		}
	}
	dbname := strings.TrimPrefix(u.Path, "/")
	dbuser := u.User.Username()
	dbpass, _ := u.User.Password()

	var aliceDB int64
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO databases (title, host, port, database, "user", password, team_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
		"Alice DB", host, port, dbname, dbuser, mustSealSecret(t, dbpass), teamOf(alice),
	).Scan(&aliceDB); err != nil {
		t.Fatalf("insert alice db: %v", err)
	}
	dbPath := "/api/databases/" + strconv.FormatInt(aliceDB, 10)

	// Bob's list does not include Alice's database.
	rec := httptest.NewRecorder()
	s.listDatabases(rec, req(http.MethodGet, "/api/databases", "", bob))
	if rec.Code != http.StatusOK {
		t.Fatalf("bob list databases: %d %s", rec.Code, rec.Body.String())
	}
	var listed struct {
		Databases []Database `json:"databases"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	for _, d := range listed.Databases {
		if d.ID == aliceDB {
			t.Fatalf("bob should not see alice's database %d", aliceDB)
		}
	}

	// Bob's GET on Alice's database id → 404 (indistinguishable from missing).
	rec = httptest.NewRecorder()
	s.getDatabase(rec, req(http.MethodGet, dbPath, "", bob))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("bob get alice db: %d (want 404) %s", rec.Code, rec.Body.String())
	}

	// Bob's DELETE on Alice's database id → 404, and the row survives.
	rec = httptest.NewRecorder()
	s.deleteDatabase(rec, req(http.MethodDelete, dbPath, "", bob))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("bob delete alice db: %d (want 404) %s", rec.Code, rec.Body.String())
	}
	if n := rowCount(t, pool, `SELECT count(*) FROM databases WHERE id = $1`, aliceDB); n != 1 {
		t.Fatalf("alice's database was deleted by bob; rows=%d", n)
	}

	// Bob cannot create a dashboard naming Alice's database by title: title
	// resolution is team-scoped (scriptDBProvider.resolve), so from bob's
	// account "Alice DB" names none of his own databases — an unknown-database
	// 400, never 200, and never a peek at another team's database.
	body := fmt.Sprintf(`{"title":"spy","description":"","code":%s}`, dashCodeJSON("Alice DB", "SELECT 1"))
	rec = httptest.NewRecorder()
	s.createDashboard(rec, req(http.MethodPost, "/api/dashboards", body, bob))
	if rec.Code == http.StatusOK {
		t.Fatalf("bob created a dashboard against alice's database (should be impossible)")
	}
	if !strings.Contains(rec.Body.String(), "unknown database") {
		t.Fatalf("bob's attempt should fail as an unknown database, got %d %s", rec.Code, rec.Body.String())
	}

	// Alice creates a dashboard naming her own database by title.
	body = fmt.Sprintf(`{"title":"Alice dash","description":"","code":%s}`, dashCodeJSON("Alice DB", "SELECT 1"))
	rec = httptest.NewRecorder()
	s.createDashboard(rec, req(http.MethodPost, "/api/dashboards", body, alice))
	if rec.Code != http.StatusOK {
		t.Fatalf("alice create dashboard: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Dashboard Dashboard `json:"dashboard"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	aliceDash := created.Dashboard.ID
	dashPath := "/api/dashboards/" + strconv.FormatInt(aliceDash, 10)

	// Bob's dashboard list excludes it.
	rec = httptest.NewRecorder()
	s.listDashboards(rec, req(http.MethodGet, "/api/dashboards", "", bob))
	if rec.Code != http.StatusOK {
		t.Fatalf("bob list dashboards: %d %s", rec.Code, rec.Body.String())
	}
	var dlist struct {
		Dashboards []dashboardListRow `json:"dashboards"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &dlist); err != nil {
		t.Fatalf("decode dashboard list: %v", err)
	}
	for _, d := range dlist.Dashboards {
		if d.ID == aliceDash {
			t.Fatalf("bob should not see alice's dashboard %d", aliceDash)
		}
	}

	// Bob GET → 404.
	rec = httptest.NewRecorder()
	s.getDashboard(rec, req(http.MethodGet, dashPath, "", bob))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("bob get alice dash: %d (want 404) %s", rec.Code, rec.Body.String())
	}
	// Bob DELETE → 404; row survives.
	rec = httptest.NewRecorder()
	s.deleteDashboard(rec, req(http.MethodDelete, dashPath, "", bob))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("bob delete alice dash: %d (want 404) %s", rec.Code, rec.Body.String())
	}
	if n := rowCount(t, pool, `SELECT count(*) FROM dashboards WHERE id = $1`, aliceDash); n != 1 {
		t.Fatalf("alice's dashboard was deleted by bob; rows=%d", n)
	}
	// Bob RUN → 404 (fetchDashboard is scoped before any connection is made).
	rec = httptest.NewRecorder()
	s.runDashboard(rec, req(http.MethodPost, dashPath+"/run", `{}`, bob))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("bob run alice dash: %d (want 404) %s", rec.Code, rec.Body.String())
	}

	// The agent's threads are the team's: bob cannot read or delete one of
	// alice's team's threads.
	var thread int64
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO agent_threads (team_id, user_id, title) VALUES ($1, $2, 'Alice thread') RETURNING id`,
		teamOf(alice), alice).Scan(&thread); err != nil {
		t.Fatalf("insert thread: %v", err)
	}
	threadPath := "/api/agent/threads/" + strconv.FormatInt(thread, 10)
	rec = httptest.NewRecorder()
	s.routeThreads(rec, req(http.MethodGet, threadPath, "", bob))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("bob get alice thread: %d (want 404) %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.routeThreads(rec, req(http.MethodDelete, threadPath, "", bob))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("bob delete alice thread: %d (want 404) %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.routeThreads(rec, req(http.MethodGet, "/api/agent/threads", "", bob))
	if strings.Contains(rec.Body.String(), "Alice thread") {
		t.Fatalf("bob's thread list carries alice's thread: %s", rec.Body.String())
	}

	// carol, in alice's team, sees its database, dashboard and thread; in
	// her own personal team she sees none of them.
	for _, path := range []string{dbPath, dashPath, threadPath} {
		rec = httptest.NewRecorder()
		s.ServeHTTP(rec, reqIn(http.MethodGet, path, "", carol, teamOf(alice)))
		if rec.Code != http.StatusOK {
			t.Fatalf("carol in alice's team get %s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	rec = httptest.NewRecorder()
	s.listDatabases(rec, req(http.MethodGet, "/api/databases", "", carol))
	if strings.Contains(rec.Body.String(), "Alice DB") {
		t.Fatalf("carol's personal team lists alice's database: %s", rec.Body.String())
	}
	for _, path := range []string{dbPath, dashPath, threadPath} {
		rec = httptest.NewRecorder()
		s.ServeHTTP(rec, req(http.MethodGet, path, "", carol))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("carol in her own team get %s: %d (want 404) %s", path, rec.Code, rec.Body.String())
		}
	}

	// Sanity: alice can still see and run her own dashboard.
	rec = httptest.NewRecorder()
	s.getDashboard(rec, req(http.MethodGet, dashPath, "", alice))
	if rec.Code != http.StatusOK {
		t.Fatalf("alice get own dash: %d %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Dashboard Dashboard `json:"dashboard"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Dashboard.Widgets) == 0 {
		t.Fatalf("alice get own dash: no widgets in %s (%v)", rec.Body.String(), err)
	}
	rec = httptest.NewRecorder()
	s.runDashboard(rec, req(http.MethodPost, dashPath+"/run", `{"widget":"`+got.Dashboard.Widgets[0].ID+`"}`, alice))
	if rec.Code != http.StatusOK {
		t.Fatalf("alice run own dash: %d %s", rec.Code, rec.Body.String())
	}
}

// rowCount runs a `SELECT count(*)` scalar query for a test assertion.
func rowCount(t *testing.T, pool *pgxpool.Pool, q string, arg int64) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), q, arg).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}
