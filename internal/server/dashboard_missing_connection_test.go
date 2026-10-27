package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestDashboardSavesBeforeItsConnection: code is written before the
// connection it asks for. A dashboard whose only failure is a missing
// connection saves, its view names what to connect, and adding the
// connection links the dashboard to it and makes it evaluate. Any other
// failure still refuses the save. DB-backed.
func TestDashboardSavesBeforeItsConnection(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()

	create := func(code string) *httptest.ResponseRecorder {
		cj, _ := json.Marshal(code)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/dashboards", strings.NewReader(`{"title":"Repos","description":"","code":`+string(cj)+`}`))
		s.createDashboard(rec, withTestUser(req, uid))
		return rec
	}
	code := "async function main() {\n  const token = await connection`GitHub`.token()\n  return markdown(\"token has \" + token.length + \" characters\")\n}"
	rec := create(code)
	if rec.Code != http.StatusOK {
		t.Fatalf("save with a missing connection: %d %s, want 200", rec.Code, rec.Body.String())
	}
	var created struct {
		Dashboard Dashboard `json:"dashboard"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	id := created.Dashboard.ID

	d, err := s.fetchEvaluatedDashboard(ctx, teamOf(uid), id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.EvalError, `no connection titled "GitHub"`) {
		t.Fatalf("evalError = %q, want it to name the missing connection", d.EvalError)
	}

	// Anything else wrong still refuses the save.
	if rec := create("async function main() { throw new Error(\"broken\") }"); rec.Code != http.StatusBadRequest {
		t.Fatalf("save of broken code: %d %s, want 400", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/connections", strings.NewReader(`{"title":"GitHub","secret":"ghp_0123456789"}`))
	s.createConnection(rec, withTestUser(req, uid))
	if rec.Code != http.StatusOK {
		t.Fatalf("create connection: %d %s", rec.Code, rec.Body.String())
	}
	var linked int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM dashboard_connections WHERE dashboard_id = $1`, id).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if linked != 1 {
		t.Fatalf("dashboard_connections rows = %d, want the new connection linked to the dashboard", linked)
	}
	d, err = s.fetchEvaluatedDashboard(ctx, teamOf(uid), id)
	if err != nil {
		t.Fatal(err)
	}
	if d.EvalError != "" || len(d.Widgets) != 1 || !strings.Contains(d.Widgets[0].Text, "14 characters") {
		t.Fatalf("after connecting: evalError %q, widgets %+v", d.EvalError, d.Widgets)
	}
}
