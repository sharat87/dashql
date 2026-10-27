package server

import (
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

// A team member is an editor or a viewer (team_members.role). An editor can
// do everything; a viewer can see and run everything but change nothing.
// The rule is enforced once, in ServeHTTP: every state-changing /api/ call
// (isStateChanging) needs an editor, unless viewerMayCall lets it through.
// A new endpoint is therefore editor-only until it is listed here, and
// roles_test.go walks every write route as a viewer.
//
// Reads are open to every member, but some answers are narrowed for a
// viewer: an API's key and a database's connection settings are withheld
// (apis.go, databases.go).

// viewerRoutes are the writes a viewer may make in their team: running
// what is saved. Each is matched on method and path, the {id} a number.
var viewerRoutes = []struct {
	method string
	path   *regexp.Regexp
}{
	{http.MethodPost, regexp.MustCompile(`^/api/scripts/\d+/run$`)},
	{http.MethodPost, regexp.MustCompile(`^/api/dashboards/\d+/run$`)},
	{http.MethodPost, regexp.MustCompile(`^/api/dashboards/\d+/export$`)},
	{http.MethodPost, regexp.MustCompile(`^/api/dashboards/\d+/action$`)},
	// A POST only to carry its body: it reads a database's DDL.
	{http.MethodPost, regexp.MustCompile(`^/api/databases/schema$`)},
}

// teamlessWrites are the writes that are not about the request's team at
// all — the caller's own account, which team they act in, joining or
// leaving one — so a role in the current team has no say in them.
var teamlessWrites = map[string]bool{
	"/api/auth/signup":              true,
	"/api/auth/login":               true,
	"/api/auth/logout":              true,
	"/api/auth/change-password":     true,
	"/api/auth/verify":              true,
	"/api/auth/resend-verification": true,
	"/api/auth/forgot":              true,
	"/api/auth/reset":               true,
	"/api/teams":                    true, // a new team, the caller its editor
	"/api/teams/switch":             true,
	"/api/team/leave":               true,
	"/api/invites/preview":          true,
	"/api/invites/accept":           true,
}

// viewerMayCall reports whether a state-changing request is one a viewer
// may make.
func viewerMayCall(r *http.Request) bool {
	if teamlessWrites[strings.TrimSuffix(r.URL.Path, "/")] {
		return true
	}
	for _, v := range viewerRoutes {
		if r.Method == v.method && v.path.MatchString(r.URL.Path) {
			return true
		}
	}
	return false
}

// teamRole is the caller's role in the request's team: "editor", "viewer",
// or "" when they are not a member (which resolveTeam rules out for a
// session).
func (s *Server) teamRole(r *http.Request) (string, error) {
	var role string
	err := s.db.QueryRow(r.Context(),
		`SELECT role FROM team_members WHERE team_id = $1 AND user_id = $2`,
		currentTeam(r), currentUser(r).ID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return role, err
}

// isEditor reports whether the caller is an editor of the request's team.
// An error reads as no: a read that narrows its answer for a viewer narrows
// it when unsure.
func (s *Server) isEditor(r *http.Request) bool {
	role, err := s.teamRole(r)
	return err == nil && role == "editor"
}

// requireEditor answers a 403 and returns false unless the caller is an
// editor of the request's team.
func (s *Server) requireEditor(w http.ResponseWriter, r *http.Request) bool {
	role, err := s.teamRole(r)
	if err != nil {
		writeErr(w, err)
		return false
	}
	if role != "editor" {
		writeJSONError(w, http.StatusForbidden, "only an editor of this team can do that")
		return false
	}
	return true
}
