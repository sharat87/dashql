package server

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// writeRoute is one state-changing route: its method and path, with {id}
// standing for an entity id. viewer marks the ones a viewer may call
// (viewerRoutes and teamlessWrites in roles.go); every other one must be a
// 403 for a viewer.
type writeRoute struct {
	method, path string
	viewer       bool
}

// writeRoutes is every state-changing /api/ route the server answers. A new
// endpoint fails TestEveryRouteIsClassified until it is listed here (or in
// readRoutes), which is where it gets decided whether a viewer may call it.
var writeRoutes = []writeRoute{
	// Account and team membership: not about the current team's work.
	{"POST", "/api/auth/signup", true},
	{"POST", "/api/auth/login", true},
	{"POST", "/api/auth/logout", true},
	{"POST", "/api/auth/change-password", true},
	{"POST", "/api/auth/verify", true},
	{"POST", "/api/auth/resend-verification", true},
	{"POST", "/api/auth/forgot", true},
	{"POST", "/api/auth/reset", true},
	{"POST", "/api/teams", true},
	{"POST", "/api/teams/switch", true},
	{"POST", "/api/team/leave", true},
	{"POST", "/api/invites/preview", true},
	{"POST", "/api/invites/accept", true},

	// Running what is saved, and reading through a POST.
	{"POST", "/api/scripts/{id}/run", true},
	{"POST", "/api/dashboards/{id}/run", true},
	{"POST", "/api/dashboards/{id}/export", true},
	{"POST", "/api/dashboards/{id}/action", true},
	{"POST", "/api/databases/schema", true},

	// Team management.
	{"PUT", "/api/team", false},
	{"DELETE", "/api/team", false},
	{"POST", "/api/team/invites", false},
	{"DELETE", "/api/team/invites/{id}", false},
	{"PUT", "/api/team/members/{id}", false},
	{"DELETE", "/api/team/members/{id}", false},

	// The agent.
	{"POST", "/api/agent/threads/chat", false},
	{"POST", "/api/agent/threads/{id}/stop", false},
	{"DELETE", "/api/agent/threads/{id}", false},

	{"POST", "/api/dashboards", false},
	{"PUT", "/api/dashboards/{id}", false},
	{"DELETE", "/api/dashboards/{id}", false},

	{"POST", "/api/scripts", false},
	{"PUT", "/api/scripts/{id}", false},
	{"DELETE", "/api/scripts/{id}", false},
	{"PUT", "/api/scripts/{id}/storage", false},
	{"POST", "/api/scripts/{id}/regenerate-email", false},

	{"POST", "/api/apis", false},
	{"PUT", "/api/apis/{id}", false},
	{"DELETE", "/api/apis/{id}", false},
	{"POST", "/api/apis/{id}/regenerate-key", false},

	{"POST", "/api/databases", false},
	{"PUT", "/api/databases/{id}", false},
	{"DELETE", "/api/databases/{id}", false},
	{"POST", "/api/databases/{id}/test", false},
	{"POST", "/api/databases/{id}/query", false},

	{"POST", "/api/connections", false},
	{"PUT", "/api/connections/{id}", false},
	{"DELETE", "/api/connections/{id}", false},
	{"POST", "/api/connections/oauth/start", false},
}

// readRoutes are the GET routes, and the paths that are not session routes
// at all, so that every route literal in the server is accounted for. The
// OAuth callback is a GET that writes: it finishes a flow only an editor
// could start, and only while they are still one (connection_oauth.go).
var readRoutes = []string{
	"/api/health",
	"/api/auth/me",
	"/api/team",
	"/api/agent/usage",
	"/api/agent/threads",
	"/api/agent/threads/{id}",
	"/api/dashboards",
	"/api/dashboards/{id}",
	"/api/scripts",
	"/api/scripts/{id}",
	"/api/scripts/{id}/runs",
	"/api/scripts/{id}/emails",
	"/api/scripts/{id}/storage",
	"/api/apis",
	"/api/apis/{id}",
	"/api/apis/{id}/calls",
	"/api/databases",
	"/api/databases/{id}",
	"/api/connections",
	"/api/connections/{id}",
	"/api/connections/oauth/callback",
	// Not session routes: the key-authed public API, the Svix-signed
	// inbound webhook, and the prefix isStateChanging tests for.
	"/api/q/{name}",
	"/api/inbound/email",
	"/api/",
}

// TestEveryRouteIsClassified reads the server's source for the strings its
// routing matches on — every "/api/…" literal and every suffix a path is
// tested for with strings.HasSuffix — and fails on one that no route above
// mentions. Adding an endpoint adds such a string, so it can't land without
// being listed in writeRoutes (deciding what a viewer may do) or readRoutes.
// Unlisted, a write is already refused to a viewer (ServeHTTP); this keeps
// the list, and so the test below, complete.
func TestEveryRouteIsClassified(t *testing.T) {
	known := append([]string{}, readRoutes...)
	for _, wr := range writeRoutes {
		known = append(known, wr.path)
	}
	mentioned := func(s string) bool {
		for _, k := range known {
			if strings.Contains(k, s) {
				return true
			}
		}
		return false
	}

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			var lit *ast.BasicLit
			switch n := n.(type) {
			case *ast.CallExpr:
				// strings.HasSuffix(r.URL.Path, "/x")
				sel, ok := n.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "HasSuffix" || len(n.Args) != 2 || !strings.Contains(exprString(n.Args[0]), "URL.Path") {
					return true
				}
				lit, _ = n.Args[1].(*ast.BasicLit)
			case *ast.BasicLit:
				lit = n
			}
			if lit == nil || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			if _, isCall := n.(*ast.CallExpr); !isCall && !strings.HasPrefix(s, "/api/") {
				return true
			}
			if !mentioned(s) {
				t.Errorf("%s: route string %q is in no route of roles_test.go: list it in writeRoutes (and decide whether a viewer may call it) or readRoutes",
					fset.Position(lit.Pos()), s)
			}
			return true
		})
	}
}

// exprString renders an expression like r.URL.Path back to text.
func exprString(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return exprString(e.X) + "." + e.Sel.Name
	}
	return ""
}

// TestViewerMayCallMatchesRoutes: roles.go's exceptions are exactly the
// routes marked viewer above — no more, so widening what a viewer may do is
// a change to this list too.
func TestViewerMayCallMatchesRoutes(t *testing.T) {
	for _, wr := range writeRoutes {
		r, _ := http.NewRequest(wr.method, strings.ReplaceAll(wr.path, "{id}", "7"), nil)
		if got := viewerMayCall(r); got != wr.viewer {
			t.Errorf("viewerMayCall(%s %s) = %v, want %v", wr.method, wr.path, got, wr.viewer)
		}
	}
	// And a route nobody has listed is an editor's.
	for _, c := range [][2]string{
		{"POST", "/api/scripts/7/clone"},
		{"PATCH", "/api/scripts/7/run"},
		{"POST", "/api/scripts/x/run"},
		{"POST", "/api/scripts/7/run/extra"},
		{"POST", "/api/widgets"},
	} {
		r, _ := http.NewRequest(c[0], c[1], nil)
		if viewerMayCall(r) {
			t.Errorf("viewerMayCall(%s %s) = true for an unlisted route", c[0], c[1])
		}
	}
}

// viewerFixture is a team with an editor (alice, whose personal team it is)
// and a viewer (bob), and one of everything in it.
type viewerFixture struct {
	*teamFixture
	alice, bob int64
	team       int64
	cookies    map[int64][]*http.Cookie
	ids        map[string]int64 // by the path segment naming the kind
}

func newViewerFixture(t *testing.T) *viewerFixture {
	f := &viewerFixture{teamFixture: newTeamFixture(t), cookies: map[int64][]*http.Cookie{}, ids: map[string]int64{}}
	f.alice, _ = f.user(true)
	f.bob, _ = f.user(true)
	f.team = teamOf(f.alice)
	f.addMember(f.team, f.bob, "viewer")
	f.cookies[f.alice] = []*http.Cookie{f.session(f.alice)}
	f.cookies[f.bob] = []*http.Cookie{f.session(f.bob)}

	ctx := context.Background()
	db := insertTestDatabase(t, f.s, f.alice)
	f.ids["databases"] = db
	f.ids["dashboards"] = insertTestDashboard(t, f.s, f.alice, db)
	scan := func(kind, sql string, args ...any) {
		var id int64
		if err := f.s.db.QueryRow(ctx, sql, args...).Scan(&id); err != nil {
			t.Fatalf("insert %s: %v", kind, err)
		}
		f.ids[kind] = id
	}
	scan("scripts", `INSERT INTO scripts (title, code, team_id) VALUES ('Viewer test', 'function main() {}', $1) RETURNING id`, f.team)
	scan("apis", `INSERT INTO apis (name, title, description, sql, database_id, api_key, team_id)
		VALUES ($1, 'Viewer test', '', 'SELECT 1', $2, $3, $4) RETURNING id`,
		fmt.Sprintf("viewer-test-%d", f.team), db, fmt.Sprintf("secret-key-%d", f.team), f.team)
	sealed := mustSealSecret(t, "a-long-enough-key")
	scan("connections", `INSERT INTO connections (team_id, title, kind, secret, access_token) VALUES ($1, 'Viewer test', 'key', $2, $2) RETURNING id`, f.team, sealed)
	scan("threads", `INSERT INTO agent_threads (team_id, title) VALUES ($1, 'Viewer test') RETURNING id`, f.team)
	return f
}

// call sends a request through ServeHTTP as uid, acting in the fixture's
// team.
func (f *viewerFixture) call(uid int64, method, path, body string) (int, map[string]any) {
	f.t.Helper()
	rec := f.serve(method, path, body, f.cookies[uid], "X-Dashql-Team", strconv.FormatInt(f.team, 10))
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// path fills a route's {id} with the fixture's entity of that kind.
func (f *viewerFixture) path(route string) string {
	if !strings.Contains(route, "{id}") {
		return route
	}
	kind := strings.Split(strings.TrimPrefix(route, "/api/"), "/")[0]
	switch kind {
	case "agent":
		kind = "threads"
	case "team":
		return strings.ReplaceAll(route, "{id}", strconv.FormatInt(f.alice, 10))
	}
	return strings.ReplaceAll(route, "{id}", strconv.FormatInt(f.ids[kind], 10))
}

// TestViewerRefusedEveryWrite walks every state-changing route as a viewer:
// each one a viewer may not call is a 403 that changed nothing. DB-backed.
func TestViewerRefusedEveryWrite(t *testing.T) {
	f := newViewerFixture(t)
	snapshot := func() string {
		var s string
		if err := f.s.db.QueryRow(context.Background(), `
			SELECT concat_ws('|',
				(SELECT string_agg(id||title||code||updated_at::text, ',') FROM scripts WHERE team_id = $1),
				(SELECT string_agg(id||title||code||updated_at::text, ',') FROM dashboards WHERE team_id = $1),
				(SELECT string_agg(id||name||api_key||updated_at::text, ',') FROM apis WHERE team_id = $1),
				(SELECT string_agg(id||title||host||updated_at::text, ',') FROM databases WHERE team_id = $1),
				(SELECT string_agg(id||title||updated_at::text, ',') FROM connections WHERE team_id = $1),
				(SELECT string_agg(id||title||updated_at::text, ',') FROM agent_threads WHERE team_id = $1),
				(SELECT count(*) FROM database_checks dc JOIN databases d ON d.id = dc.database_id WHERE d.team_id = $1),
				(SELECT string_agg(user_id||role, ',' ORDER BY user_id) FROM team_members WHERE team_id = $1),
				(SELECT name FROM teams WHERE id = $1))`, f.team).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := snapshot()

	for _, wr := range writeRoutes {
		if wr.viewer {
			continue
		}
		// A body an editor's call would act on, so a refusal can't be a
		// 400 for want of one.
		body := `{"title":"Changed","name":"Changed","code":"function main() {}","sql":"SELECT 2","message":"hi","email":"x@example.com","role":"editor","confirm":"x","values":{"k":1},"secret":"another-long-key","provider":"github"}`
		code, out := f.call(f.bob, wr.method, f.path(wr.path), body)
		if code != http.StatusForbidden || out["error"] != "only an editor of this team can do that" {
			t.Errorf("viewer %s %s: %d %v, want 403", wr.method, wr.path, code, out)
		}
	}
	if after := snapshot(); after != before {
		t.Errorf("a refused call changed the team:\nbefore %s\nafter  %s", before, after)
	}
}

// TestViewerCanRunAndRead: a viewer reads everything and runs scripts and
// dashboards, but is never sent an API key or a database's connection
// settings, which an editor is. DB-backed.
func TestViewerCanRunAndRead(t *testing.T) {
	f := newViewerFixture(t)
	id := func(kind string) string { return strconv.FormatInt(f.ids[kind], 10) }

	for _, p := range readRoutes {
		if !strings.HasPrefix(p, "/api/") || p == "/api/" || strings.Contains(p, "/q/") || strings.Contains(p, "/inbound/") || strings.Contains(p, "oauth/callback") || p == "/api/health" {
			continue
		}
		if code, out := f.call(f.bob, "GET", f.path(p), ""); code != http.StatusOK {
			t.Errorf("viewer GET %s: %d %v", p, code, out)
		}
	}

	if code, out := f.call(f.bob, "POST", "/api/scripts/"+id("scripts")+"/run", ""); code/100 != 2 {
		t.Errorf("viewer runs script: %d %v", code, out)
	}
	_, dash := f.call(f.bob, "GET", "/api/dashboards/"+id("dashboards"), "")
	widgets, _ := dash["dashboard"].(map[string]any)["widgets"].([]any)
	if len(widgets) == 0 {
		t.Fatalf("dashboard has no widgets: %v", dash)
	}
	widget := widgets[0].(map[string]any)["id"].(string)
	if code, out := f.call(f.bob, "POST", "/api/dashboards/"+id("dashboards")+"/run", fmt.Sprintf(`{"widget":%q}`, widget)); code != http.StatusOK {
		t.Errorf("viewer runs dashboard table: %d %v", code, out)
	}
	rec := f.serve("POST", "/api/dashboards/"+id("dashboards")+"/export", fmt.Sprintf(`{"widget":%q}`, widget), f.cookies[f.bob], "X-Dashql-Team", strconv.FormatInt(f.team, 10))
	if rec.Code != http.StatusOK {
		t.Errorf("viewer exports dashboard table: %d %s", rec.Code, rec.Body)
	}
	// The table has no actions, so this is refused — but by the dashboard,
	// not the role.
	if code, out := f.call(f.bob, "POST", "/api/dashboards/"+id("dashboards")+"/action", fmt.Sprintf(`{"widget":%q,"action":"delete","rows":[{}]}`, widget)); code == http.StatusForbidden {
		t.Errorf("viewer dashboard action refused by role: %d %v", code, out)
	}
	if code, out := f.call(f.bob, "POST", "/api/databases/schema", fmt.Sprintf(`{"databaseId":%s}`, id("databases"))); code != http.StatusOK {
		t.Errorf("viewer reads schema: %d %v", code, out)
	}

	// Secrets: an editor gets them, a viewer doesn't.
	for _, c := range []struct {
		uid      int64
		withheld bool
	}{{f.alice, false}, {f.bob, true}} {
		_, out := f.call(c.uid, "GET", "/api/apis/"+id("apis"), "")
		if _, has := out["api"].(map[string]any)["apiKey"]; has == c.withheld {
			t.Errorf("user %d: apiKey present = %v", c.uid, has)
		}
		_, out = f.call(c.uid, "GET", "/api/databases/"+id("databases"), "")
		one := out["database"].(map[string]any)
		_, out = f.call(c.uid, "GET", "/api/databases", "")
		listed := out["databases"].([]any)[0].(map[string]any)
		for _, d := range []map[string]any{one, listed} {
			if d["title"] != testDBTitle {
				t.Errorf("user %d: database title %v", c.uid, d["title"])
			}
			for _, k := range []string{"host", "port", "database", "user"} {
				if _, has := d[k]; has == c.withheld {
					t.Errorf("user %d: database %s present = %v", c.uid, k, has)
				}
			}
		}
	}
}

// TestEditorPassesGate: the gate lets an editor's write through to its
// handler (here a 404 for a missing id, not a 403).
func TestEditorPassesGate(t *testing.T) {
	f := newViewerFixture(t)
	if code, out := f.call(f.alice, "DELETE", "/api/scripts/999999999", ""); code != http.StatusNotFound {
		t.Errorf("editor DELETE missing script: %d %v", code, out)
	}
	// Demoted, the same user is refused.
	if _, err := f.s.db.Exec(context.Background(),
		`UPDATE team_members SET role = 'viewer' WHERE team_id = $1 AND user_id = $2`, f.team, f.alice); err != nil {
		t.Fatal(err)
	}
	if code, _ := f.call(f.alice, "DELETE", "/api/scripts/"+strconv.FormatInt(f.ids["scripts"], 10), ""); code != http.StatusForbidden {
		t.Errorf("demoted editor DELETE: %d", code)
	}
}
