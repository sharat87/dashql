package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Teams, their members and invites.
//
//   GET    /api/team                    → {team, members, invites} (the current team)
//   PUT    /api/team                    {name}            editor
//   DELETE /api/team                    {confirm}         editor; not a personal team
//   POST   /api/team/invites            {email, role}     editor → {invite}
//   DELETE /api/team/invites/{id}                        editor
//   PUT    /api/team/members/{userId}   {role}            editor
//   DELETE /api/team/members/{userId}                    editor
//   POST   /api/team/leave
//   POST   /api/teams                   {name}            → {team} (and switches to it)
//   POST   /api/teams/switch            {teamId}          → {team}
//   POST   /api/invites/preview         {token}           public → what the link is for
//   POST   /api/invites/accept          {token}           → {team} (and switches to it)
//
// The membership rules live in one place each: a team always keeps at least
// one editor (lastEditorErr), and a personal team keeps its owner, who can
// be neither removed nor demoted, and is deleted only with their account.

const (
	// inviteTTL is how long an invite link works.
	inviteTTL = 7 * 24 * time.Hour
	// teamNameMax bounds a team's name.
	teamNameMax = 100
)

// errBadInvite is any invite token that isn't live: unknown, expired,
// revoked or already accepted all look the same.
var errBadInvite = errors.New("this invite is invalid or has expired")

// teamInfo is a team as one of its members sees it.
type teamInfo struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	// Role is the caller's role in the team: "editor" or "viewer".
	Role string `json:"role"`
	// Personal is true for a user's personal team (teams.personal_user_id).
	Personal bool `json:"personal"`
	// Current is the team the request acts in.
	Current bool `json:"current"`
}

// userTeams lists every team userID is a member of, personal first, then by
// name; currentID is marked Current.
func (s *Server) userTeams(ctx context.Context, userID, currentID int64) ([]teamInfo, error) {
	rows, err := s.db.Query(ctx, `
		SELECT t.id, t.name, m.role, t.personal_user_id IS NOT NULL
		FROM team_members m JOIN teams t ON t.id = m.team_id
		WHERE m.user_id = $1
		ORDER BY t.personal_user_id IS NOT DISTINCT FROM $1 DESC, lower(t.name), t.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	teams := []teamInfo{}
	for rows.Next() {
		var t teamInfo
		if err := rows.Scan(&t.ID, &t.Name, &t.Role, &t.Personal); err != nil {
			return nil, err
		}
		t.Current = t.ID == currentID
		teams = append(teams, t)
	}
	return teams, rows.Err()
}

// teamFor is one team as userID sees it, errNotFound when they are not in it.
func (s *Server) teamFor(ctx context.Context, userID, teamID int64) (*teamInfo, error) {
	var t teamInfo
	err := s.db.QueryRow(ctx, `
		SELECT t.id, t.name, m.role, t.personal_user_id IS NOT NULL
		FROM team_members m JOIN teams t ON t.id = m.team_id
		WHERE m.user_id = $1 AND m.team_id = $2`, userID, teamID).Scan(&t.ID, &t.Name, &t.Role, &t.Personal)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// requireEditor answers a 403 and returns false unless the caller is an
// editor of the request's team.
func (s *Server) requireEditor(w http.ResponseWriter, r *http.Request) bool {
	var role string
	err := s.db.QueryRow(r.Context(),
		`SELECT role FROM team_members WHERE team_id = $1 AND user_id = $2`,
		currentTeam(r), currentUser(r).ID).Scan(&role)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, err)
		return false
	}
	if role != "editor" {
		writeJSONError(w, http.StatusForbidden, "only an editor of this team can do that")
		return false
	}
	return true
}

func validRole(role string) bool { return role == "editor" || role == "viewer" }

// cleanTeamName trims a team name and checks it is usable.
func cleanTeamName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("name is required")
	}
	if len([]rune(name)) > teamNameMax {
		return "", fmt.Errorf("name is too long (max %d characters)", teamNameMax)
	}
	return name, nil
}

func (s *Server) routeTeam(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	switch {
	case path == "/api/team":
		switch r.Method {
		case http.MethodGet:
			s.getTeam(w, r)
		case http.MethodPut:
			s.renameTeam(w, r)
		case http.MethodDelete:
			s.deleteTeam(w, r)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	case path == "/api/team/leave" && r.Method == http.MethodPost:
		s.removeMember(w, r, currentUser(r).ID)
	case path == "/api/team/invites" && r.Method == http.MethodPost:
		s.createInvite(w, r)
	case strings.HasPrefix(path, "/api/team/invites/") && r.Method == http.MethodDelete:
		id, ok := idFromPath(w, r, "/api/team/invites/")
		if ok {
			s.revokeInvite(w, r, id)
		}
	case strings.HasPrefix(path, "/api/team/members/"):
		id, ok := idFromPath(w, r, "/api/team/members/")
		if !ok {
			return
		}
		switch r.Method {
		case http.MethodPut:
			s.changeRole(w, r, id)
		case http.MethodDelete:
			if !s.requireEditor(w, r) {
				return
			}
			s.removeMember(w, r, id)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	default:
		writeJSONError(w, http.StatusNotFound, "not found")
	}
}

func (s *Server) routeTeams(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/api/teams" && r.Method == http.MethodPost:
		s.createTeam(w, r)
	case r.URL.Path == "/api/teams/switch" && r.Method == http.MethodPost:
		s.switchTeam(w, r)
	default:
		writeJSONError(w, http.StatusNotFound, "not found")
	}
}

func (s *Server) routeInvites(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/api/invites/preview" && r.Method == http.MethodPost:
		s.previewInvite(w, r)
	case r.URL.Path == "/api/invites/accept" && r.Method == http.MethodPost:
		s.acceptInvite(w, r)
	default:
		writeJSONError(w, http.StatusNotFound, "not found")
	}
}

type teamMember struct {
	UserID   int64     `json:"userId"`
	Email    string    `json:"email"`
	Role     string    `json:"role"`
	JoinedAt time.Time `json:"joinedAt"`
	// Owner marks the user whose personal team this is.
	Owner bool `json:"owner"`
}

type teamInvite struct {
	ID        int64     `json:"id"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	InvitedBy *string   `json:"invitedBy"`
	ExpiresAt time.Time `json:"expiresAt"`
	CreatedAt time.Time `json:"createdAt"`
}

// getTeam handles GET /api/team: the current team, its members and its
// pending invites.
func (s *Server) getTeam(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tid := currentTeam(r)
	team, err := s.teamFor(ctx, currentUser(r).ID, tid)
	if err != nil {
		writeErr(w, err)
		return
	}
	team.Current = true
	rows, err := s.db.Query(ctx, `
		SELECT u.id, u.email, m.role, m.created_at, t.personal_user_id IS NOT DISTINCT FROM u.id
		FROM team_members m JOIN users u ON u.id = m.user_id JOIN teams t ON t.id = m.team_id
		WHERE m.team_id = $1 ORDER BY m.created_at, u.id`, tid)
	if err != nil {
		writeErr(w, err)
		return
	}
	members, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (teamMember, error) {
		var m teamMember
		err := row.Scan(&m.UserID, &m.Email, &m.Role, &m.JoinedAt, &m.Owner)
		return m, err
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err = s.db.Query(ctx, `
		SELECT i.id, i.email, i.role, u.email, i.expires_at, i.created_at
		FROM team_invites i LEFT JOIN users u ON u.id = i.invited_by
		WHERE i.team_id = $1 ORDER BY i.created_at, i.id`, tid)
	if err != nil {
		writeErr(w, err)
		return
	}
	invites, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (teamInvite, error) {
		var i teamInvite
		err := row.Scan(&i.ID, &i.Email, &i.Role, &i.InvitedBy, &i.ExpiresAt, &i.CreatedAt)
		return i, err
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"team": team, "members": members, "invites": invites})
}

// renameTeam handles PUT /api/team {name}.
func (s *Server) renameTeam(w http.ResponseWriter, r *http.Request) {
	if !s.requireEditor(w, r) {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	name, err := cleanTeamName(req.Name)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.db.Exec(r.Context(), `UPDATE teams SET name = $1 WHERE id = $2`, name, currentTeam(r)); err != nil {
		writeErr(w, err)
		return
	}
	team, err := s.teamFor(r.Context(), currentUser(r).ID, currentTeam(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	team.Current = true
	writeJSON(w, http.StatusOK, map[string]any{"team": team})
}

// deleteTeam handles DELETE /api/team {confirm}: confirm must be the team's
// name exactly. Everything the team owns goes with it (ON DELETE CASCADE).
// A personal team is refused: it goes only with its account.
func (s *Server) deleteTeam(w http.ResponseWriter, r *http.Request) {
	if !s.requireEditor(w, r) {
		return
	}
	var req struct {
		Confirm string `json:"confirm"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var name string
	var personal bool
	if err := s.db.QueryRow(r.Context(),
		`SELECT name, personal_user_id IS NOT NULL FROM teams WHERE id = $1`, currentTeam(r)).Scan(&name, &personal); err != nil {
		writeErr(w, err)
		return
	}
	if personal {
		writeJSONError(w, http.StatusConflict, "a personal team can't be deleted")
		return
	}
	if req.Confirm != name {
		writeJSONError(w, http.StatusBadRequest, "type the team's name to confirm")
		return
	}
	if _, err := s.db.Exec(r.Context(),
		`DELETE FROM teams WHERE id = $1 AND personal_user_id IS NULL`, currentTeam(r)); err != nil {
		writeErr(w, err)
		return
	}
	setTeamCookie(w, r, 0)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// createTeam handles POST /api/teams {name}: a new shared team with the
// caller as its one editor, which this browser switches to.
func (s *Server) createTeam(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	name, err := cleanTeamName(req.Name)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var id int64
	if err := s.db.QueryRow(r.Context(), `
		WITH t AS (INSERT INTO teams (name) VALUES ($1) RETURNING id)
		INSERT INTO team_members (team_id, user_id, role) SELECT id, $2, 'editor' FROM t
		RETURNING team_id`, name, currentUser(r).ID).Scan(&id); err != nil {
		writeErr(w, err)
		return
	}
	setTeamCookie(w, r, id)
	writeJSON(w, http.StatusOK, map[string]any{"team": teamInfo{ID: id, Name: name, Role: "editor", Current: true}})
}

// switchTeam handles POST /api/teams/switch {teamId}: later requests from
// this browser act in that team. A team the caller isn't in is a 404.
func (s *Server) switchTeam(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TeamID int64 `json:"teamId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	team, err := s.teamFor(r.Context(), currentUser(r).ID, req.TeamID)
	if err != nil {
		writeErr(w, err)
		return
	}
	team.Current = true
	setTeamCookie(w, r, team.ID)
	writeJSON(w, http.StatusOK, map[string]any{"team": team})
}

// membershipTx locks the team (serialising every membership change to it,
// so two demotions can't each see the other editor) and reads what the
// rules need: the personal team's owner (0 for a shared team) and every
// member's role.
func membershipTx(ctx context.Context, tx pgx.Tx, teamID int64) (owner int64, roles map[int64]string, err error) {
	var ownerPtr *int64
	if err := tx.QueryRow(ctx, `SELECT personal_user_id FROM teams WHERE id = $1 FOR UPDATE`, teamID).Scan(&ownerPtr); err != nil {
		return 0, nil, err
	}
	if ownerPtr != nil {
		owner = *ownerPtr
	}
	rows, err := tx.Query(ctx, `SELECT user_id, role FROM team_members WHERE team_id = $1`, teamID)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	roles = map[int64]string{}
	for rows.Next() {
		var uid int64
		var role string
		if err := rows.Scan(&uid, &role); err != nil {
			return 0, nil, err
		}
		roles[uid] = role
	}
	return owner, roles, rows.Err()
}

// lastEditorErr is why userID can't stop being an editor of the team (by
// demotion, removal or leaving), or "" when they can: the team would be
// left without an editor, or it is their personal team.
func lastEditorErr(owner int64, roles map[int64]string, userID int64) string {
	if userID == owner {
		return "the owner of a personal team can't be removed or made a viewer"
	}
	if roles[userID] != "editor" {
		return ""
	}
	for uid, role := range roles {
		if uid != userID && role == "editor" {
			return ""
		}
	}
	return "a team needs at least one editor: make someone else an editor first"
}

// changeRole handles PUT /api/team/members/{userId} {role}.
func (s *Server) changeRole(w http.ResponseWriter, r *http.Request, userID int64) {
	if !s.requireEditor(w, r) {
		return
	}
	var req struct {
		Role string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !validRole(req.Role) {
		writeJSONError(w, http.StatusBadRequest, `role must be "editor" or "viewer"`)
		return
	}
	ctx := r.Context()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer tx.Rollback(ctx)
	owner, roles, err := membershipTx(ctx, tx, currentTeam(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	if _, ok := roles[userID]; !ok {
		writeErr(w, errNotFound)
		return
	}
	if req.Role == "viewer" {
		if msg := lastEditorErr(owner, roles, userID); msg != "" {
			writeJSONError(w, http.StatusConflict, msg)
			return
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE team_members SET role = $1 WHERE team_id = $2 AND user_id = $3`,
		req.Role, currentTeam(r), userID); err != nil {
		writeErr(w, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// removeMember takes userID out of the current team: an editor removing a
// member (DELETE /api/team/members/{id}, editor checked by the router) or
// anyone leaving (POST /api/team/leave). What they made stays with the
// team.
func (s *Server) removeMember(w http.ResponseWriter, r *http.Request, userID int64) {
	ctx := r.Context()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer tx.Rollback(ctx)
	owner, roles, err := membershipTx(ctx, tx, currentTeam(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	if _, ok := roles[userID]; !ok {
		writeErr(w, errNotFound)
		return
	}
	if msg := lastEditorErr(owner, roles, userID); msg != "" {
		writeJSONError(w, http.StatusConflict, msg)
		return
	}
	if _, err := tx.Exec(ctx, `DELETE FROM team_members WHERE team_id = $1 AND user_id = $2`,
		currentTeam(r), userID); err != nil {
		writeErr(w, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeErr(w, err)
		return
	}
	if userID == currentUser(r).ID {
		setTeamCookie(w, r, 0)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// createInvite handles POST /api/team/invites {email, role}: stores the
// invite (replacing a pending one to the same address, and its link) and
// mails the link. A send failure is a 500 and leaves no invite behind.
func (s *Server) createInvite(w http.ResponseWriter, r *http.Request) {
	if !s.requireEditor(w, r) {
		return
	}
	var req struct {
		Email string `json:"email"`
		Role  string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if !emailPattern.MatchString(email) {
		writeJSONError(w, http.StatusBadRequest, "invalid email address")
		return
	}
	if !validRole(req.Role) {
		writeJSONError(w, http.StatusBadRequest, `role must be "editor" or "viewer"`)
		return
	}
	// Each invite mails a stranger, so it is bounded like the other mail.
	u := currentUser(r)
	if !s.inviteLimit.allow(strconv.FormatInt(u.ID, 10)) {
		writeRateLimited(w)
		return
	}
	ctx := r.Context()
	tid := currentTeam(r)
	var member bool
	if err := s.db.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM team_members m JOIN users u ON u.id = m.user_id
		WHERE m.team_id = $1 AND u.email = $2)`, tid, email).Scan(&member); err != nil {
		writeErr(w, err)
		return
	}
	if member {
		writeJSONError(w, http.StatusConflict, email+" is already a member of this team")
		return
	}
	token, err := newSecretToken()
	if err != nil {
		writeErr(w, err)
		return
	}
	var inv teamInvite
	var teamName string
	if err := s.db.QueryRow(ctx, `
		INSERT INTO team_invites (team_id, email, role, token_hash, invited_by, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (team_id, email) DO UPDATE SET role = EXCLUDED.role, token_hash = EXCLUDED.token_hash,
			invited_by = EXCLUDED.invited_by, expires_at = EXCLUDED.expires_at, created_at = NOW()
		RETURNING id, email, role, expires_at, created_at, (SELECT name FROM teams WHERE id = $1)`,
		tid, email, req.Role, tokenHash(token), u.ID, time.Now().Add(inviteTTL),
	).Scan(&inv.ID, &inv.Email, &inv.Role, &inv.ExpiresAt, &inv.CreatedAt, &teamName); err != nil {
		writeErr(w, err)
		return
	}
	inviter, err := s.userEmail(ctx, u)
	if err != nil {
		writeErr(w, err)
		return
	}
	inv.InvitedBy = &inviter
	subject, body := inviteEmail(inviter, teamName, req.Role, token)
	if err := sendEmail(ctx, email, subject, body); err != nil {
		if _, derr := s.db.Exec(context.WithoutCancel(ctx), `DELETE FROM team_invites WHERE id = $1`, inv.ID); derr != nil {
			log.Printf("invite %d: removing after failed send: %v", inv.ID, derr)
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"invite": inv})
}

// userEmail is u's address: the session carries it, a test's user may not.
func (s *Server) userEmail(ctx context.Context, u *User) (string, error) {
	if u.Email != "" {
		return u.Email, nil
	}
	var email string
	err := s.db.QueryRow(ctx, `SELECT email FROM users WHERE id = $1`, u.ID).Scan(&email)
	return email, err
}

// inviteEmail is the subject and plain-text body of an invite. The link is
// built from BASE_URL, never a request.
func inviteEmail(inviter, teamName, role, token string) (subject, body string) {
	link := baseURL() + "/invite?token=" + token
	as := "an editor, to edit and run its dashboards, scripts and APIs"
	if role == "viewer" {
		as = "a viewer, to see and run its dashboards, scripts and APIs"
	}
	subject = fmt.Sprintf("%s invited you to “%s” on DashQL", inviter, teamName)
	body = fmt.Sprintf("%s invited you to join the team “%s” on DashQL as %s.\n\n"+
		"Accept the invite (sign in, or sign up with this email address):\n\n%s\n\n"+
		"This link expires in 7 days. If you weren't expecting it, ignore this email.",
		inviter, teamName, as, link)
	return subject, body
}

// revokeInvite handles DELETE /api/team/invites/{id}: its link stops working.
func (s *Server) revokeInvite(w http.ResponseWriter, r *http.Request, id int64) {
	if !s.requireEditor(w, r) {
		return
	}
	tag, err := s.db.Exec(r.Context(), `DELETE FROM team_invites WHERE id = $1 AND team_id = $2`, id, currentTeam(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeErr(w, errNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// inviteIsFor reports whether token is a live invite to email (signup uses
// it to skip verifying an address the invite link already proved).
func (s *Server) inviteIsFor(ctx context.Context, token, email string) (bool, error) {
	var ok bool
	err := s.db.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM team_invites WHERE token_hash = $1 AND email = $2 AND expires_at > NOW())`,
		tokenHash(token), email).Scan(&ok)
	return ok, err
}

// previewInvite handles POST /api/invites/preview {token}. Public: the
// invitee is usually signed out when they open the link, and the page says
// what they are joining and which address to sign in with.
func (s *Server) previewInvite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var team, email, role string
	var invitedBy *string
	err := s.db.QueryRow(r.Context(), `
		SELECT t.name, i.email, i.role, u.email
		FROM team_invites i JOIN teams t ON t.id = i.team_id LEFT JOIN users u ON u.id = i.invited_by
		WHERE i.token_hash = $1 AND i.expires_at > NOW()`, tokenHash(req.Token)).Scan(&team, &email, &role, &invitedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSONError(w, http.StatusBadRequest, errBadInvite.Error())
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"team": team, "email": email, "role": role, "invitedBy": invitedBy})
}

// acceptInvite handles POST /api/invites/accept {token}. The session must
// be the invited address's account (anyone else is a 403 and the link stays
// usable). Accepting adds the membership with the invite's role (an existing
// member keeps theirs), uses the invite up, marks the address verified (the
// link proved the inbox, so this path is open to unverified accounts) and
// switches this browser to the team.
func (s *Server) acceptInvite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx := r.Context()
	u := currentUser(r)
	email, err := s.userEmail(ctx, u)
	if err != nil {
		writeErr(w, err)
		return
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer tx.Rollback(ctx)
	var inviteID, teamID int64
	var invited, role string
	err = tx.QueryRow(ctx, `
		SELECT id, team_id, email, role FROM team_invites
		WHERE token_hash = $1 AND expires_at > NOW() FOR UPDATE`, tokenHash(req.Token)).Scan(&inviteID, &teamID, &invited, &role)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSONError(w, http.StatusBadRequest, errBadInvite.Error())
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	if invited != email {
		writeJSONError(w, http.StatusForbidden, "this invite is for "+invited+": sign in with that address to accept it")
		return
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO team_members (team_id, user_id, role) VALUES ($1, $2, $3)
		ON CONFLICT (team_id, user_id) DO NOTHING`, teamID, u.ID, role); err != nil {
		writeErr(w, err)
		return
	}
	if _, err := tx.Exec(ctx, `DELETE FROM team_invites WHERE id = $1`, inviteID); err != nil {
		writeErr(w, err)
		return
	}
	if _, err := tx.Exec(ctx,
		`UPDATE users SET email_verified_at = COALESCE(email_verified_at, NOW()) WHERE id = $1`, u.ID); err != nil {
		writeErr(w, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeErr(w, err)
		return
	}
	team, err := s.teamFor(ctx, u.ID, teamID)
	if err != nil {
		writeErr(w, err)
		return
	}
	team.Current = true
	setTeamCookie(w, r, teamID)
	writeJSON(w, http.StatusOK, map[string]any{"team": team})
}
