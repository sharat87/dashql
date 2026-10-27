package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// teamFixture is a set of throwaway users on one server, each with their
// personal team, plus helpers to drive the team endpoints as one of them.
type teamFixture struct {
	t *testing.T
	s *Server
}

func newTeamFixture(t *testing.T) *teamFixture {
	s, _ := newTestAgentServer(t)
	return &teamFixture{t: t, s: s}
}

// user makes a verified (or not) user and their personal team, deleted on
// cleanup.
func (f *teamFixture) user(verified bool) (int64, string) {
	f.t.Helper()
	email := fmt.Sprintf("team-%d-%d@example.com", time.Now().UnixNano(), atomic.AddInt64(&testUserSeq, 1))
	uid := insertTestUser(f.t, f.s.db, email, "x", verified)
	f.t.Cleanup(func() { _, _ = f.s.db.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid) })
	return uid, email
}

// sharedTeam makes a shared team with the given editor, deleted on cleanup
// (a shared team is nobody's to cascade from).
func (f *teamFixture) sharedTeam(editor int64) int64 {
	f.t.Helper()
	var id int64
	if err := f.s.db.QueryRow(context.Background(), `
		WITH t AS (INSERT INTO teams (name) VALUES ('Shared') RETURNING id)
		INSERT INTO team_members (team_id, user_id, role) SELECT id, $1, 'editor' FROM t RETURNING team_id`,
		editor).Scan(&id); err != nil {
		f.t.Fatalf("shared team: %v", err)
	}
	f.t.Cleanup(func() { _, _ = f.s.db.Exec(context.Background(), `DELETE FROM teams WHERE id = $1`, id) })
	return id
}

func (f *teamFixture) addMember(teamID, uid int64, role string) {
	f.t.Helper()
	if _, err := f.s.db.Exec(context.Background(),
		`INSERT INTO team_members (team_id, user_id, role) VALUES ($1, $2, $3)`, teamID, uid, role); err != nil {
		f.t.Fatalf("add member: %v", err)
	}
}

func (f *teamFixture) role(teamID, uid int64) string {
	f.t.Helper()
	var role string
	_ = f.s.db.QueryRow(context.Background(),
		`SELECT role FROM team_members WHERE team_id = $1 AND user_id = $2`, teamID, uid).Scan(&role)
	return role
}

// as calls the team routes as uid acting in teamID, the way ServeHTTP would
// after resolving the session and team.
func (f *teamFixture) as(uid, teamID int64, method, path, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r = withTeam(withUser(r, &User{ID: uid, EmailVerified: true}), teamID)
	rec := httptest.NewRecorder()
	switch {
	case strings.HasPrefix(path, "/api/teams"):
		f.s.routeTeams(rec, r)
	case strings.HasPrefix(path, "/api/invites/"):
		f.s.routeInvites(rec, r)
	default:
		f.s.routeTeam(rec, r)
	}
	return rec
}

// session signs uid in for real requests through ServeHTTP.
func (f *teamFixture) session(uid int64) *http.Cookie {
	f.t.Helper()
	token, err := newSecretToken()
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.s.db.Exec(context.Background(),
		`INSERT INTO sessions (token_hash, user_id, expires_at) VALUES ($1, $2, $3)`,
		tokenHash(token), uid, time.Now().Add(time.Hour)); err != nil {
		f.t.Fatalf("session: %v", err)
	}
	return &http.Cookie{Name: sessionCookieName, Value: token}
}

// serve sends a request through ServeHTTP with the given cookies and
// headers (pairs of name, value).
func (f *teamFixture) serve(method, path, body string, cookies []*http.Cookie, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	for _, c := range cookies {
		r.AddCookie(c)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	f.s.ServeHTTP(rec, r)
	return rec
}

// sentMail is one message the fake Resend received.
type sentMail struct {
	To      []string `json:"to"`
	Subject string   `json:"subject"`
	Text    string   `json:"text"`
}

// fakeResend points sendEmail at a recorder for the test and returns what
// it has received so far.
func fakeResend(t *testing.T) func() []sentMail {
	var mu sync.Mutex
	var sent []sentMail
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m sentMail
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &m)
		mu.Lock()
		sent = append(sent, m)
		mu.Unlock()
		w.Write([]byte(`{"id":"x"}`))
	}))
	t.Cleanup(srv.Close)
	old := resendURL
	resendURL = srv.URL
	t.Cleanup(func() { resendURL = old })
	t.Setenv("RESEND_API_KEY", "testkey")
	t.Setenv("RESEND_FROM", "dashql@example.com")
	t.Setenv("BASE_URL", "https://dash.example")
	return func() []sentMail {
		mu.Lock()
		defer mu.Unlock()
		return append([]sentMail(nil), sent...)
	}
}

var inviteLink = regexp.MustCompile(`https://dash\.example/invite\?token=([A-Za-z0-9_-]+)`)

// TestInviteAndAccept: an editor invites by email; the mail carries a link
// whose token is stored only hashed; the preview is public; only the
// invited address can accept (unverified is fine, and becomes verified),
// which adds the membership with the invite's role, uses the invite up and
// switches the browser to the team. A member can't be invited again, and a
// signup through an invite is born verified. DB-backed.
func TestInviteAndAccept(t *testing.T) {
	f := newTeamFixture(t)
	ctx := context.Background()
	mails := fakeResend(t)
	alice, aliceEmail := f.user(true)
	team := f.sharedTeam(alice)
	bob, bobEmail := f.user(false)
	carol, _ := f.user(true)

	rec := f.as(alice, team, http.MethodPost, "/api/team/invites", `{"email":" `+strings.ToUpper(bobEmail)+` ","role":"viewer"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("invite: %d %s", rec.Code, rec.Body.String())
	}
	sent := mails()
	if len(sent) != 1 || sent[0].To[0] != bobEmail || !strings.Contains(sent[0].Subject, aliceEmail) {
		t.Fatalf("mail = %+v", sent)
	}
	m := inviteLink.FindStringSubmatch(sent[0].Text)
	if m == nil {
		t.Fatalf("no invite link in %q", sent[0].Text)
	}
	token := m[1]
	var stored string
	if err := f.s.db.QueryRow(ctx, `SELECT token_hash FROM team_invites WHERE team_id = $1`, team).Scan(&stored); err != nil || stored != tokenHash(token) {
		t.Fatalf("stored token = %q (%v), want its hash", stored, err)
	}

	// The team page lists it as pending.
	rec = f.as(alice, team, http.MethodGet, "/api/team", "")
	if !strings.Contains(rec.Body.String(), `"email":"`+bobEmail+`"`) {
		t.Fatalf("pending invite not listed: %s", rec.Body.String())
	}

	// Signed out, the link says what it is for.
	rec = f.serve(http.MethodPost, "/api/invites/preview", `{"token":"`+token+`"}`, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"team":"Shared"`) || !strings.Contains(rec.Body.String(), `"role":"viewer"`) {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body.String())
	}

	// Someone else can't take it, and doesn't burn it.
	rec = f.serve(http.MethodPost, "/api/invites/accept", `{"token":"`+token+`"}`, []*http.Cookie{f.session(carol)})
	if rec.Code != http.StatusForbidden || f.role(team, carol) != "" {
		t.Fatalf("accept as another user: %d %s", rec.Code, rec.Body.String())
	}

	// Bob, unverified, accepts through the real middleware.
	bobSession := f.session(bob)
	rec = f.serve(http.MethodPost, "/api/invites/accept", `{"token":"`+token+`"}`, []*http.Cookie{bobSession})
	if rec.Code != http.StatusOK {
		t.Fatalf("accept: %d %s", rec.Code, rec.Body.String())
	}
	if got := f.role(team, bob); got != "viewer" {
		t.Fatalf("bob's role = %q, want viewer", got)
	}
	var verified bool
	if err := f.s.db.QueryRow(ctx, `SELECT email_verified_at IS NOT NULL FROM users WHERE id = $1`, bob).Scan(&verified); err != nil || !verified {
		t.Fatalf("accepting did not verify bob's email (%v)", err)
	}
	var switched bool
	for _, c := range rec.Result().Cookies() {
		switched = switched || (c.Name == teamCookieName && c.Value == fmt.Sprint(team))
	}
	if !switched {
		t.Fatal("accepting did not switch to the team")
	}
	if n := rowCount(t, f.s.db, `SELECT count(*) FROM team_invites WHERE team_id = $1`, team); n != 0 {
		t.Fatalf("invite not used up: %d left", n)
	}
	rec = f.serve(http.MethodPost, "/api/invites/accept", `{"token":"`+token+`"}`, []*http.Cookie{bobSession})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("second accept: %d %s", rec.Code, rec.Body.String())
	}

	// A member can't be invited again.
	if rec := f.as(alice, team, http.MethodPost, "/api/team/invites", `{"email":"`+bobEmail+`","role":"editor"}`); rec.Code != http.StatusConflict {
		t.Fatalf("invite a member: %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.as(alice, team, http.MethodPost, "/api/team/invites", `{"email":"x@example.com","role":"owner"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad role: %d", rec.Code)
	}

	// A new address signs up through its invite: born verified.
	newEmail := fmt.Sprintf("invitee-%d@example.com", time.Now().UnixNano())
	if rec := f.as(alice, team, http.MethodPost, "/api/team/invites", `{"email":"`+newEmail+`","role":"editor"}`); rec.Code != http.StatusOK {
		t.Fatalf("invite new: %d %s", rec.Code, rec.Body.String())
	}
	sent = mails()
	token2 := inviteLink.FindStringSubmatch(sent[len(sent)-1].Text)[1]
	rec = f.serve(http.MethodPost, "/api/auth/signup", `{"email":"`+newEmail+`","password":"secret","invite":"`+token2+`"}`, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"emailVerified":true`) {
		t.Fatalf("signup with invite: %d %s", rec.Code, rec.Body.String())
	}
	var newID int64
	_ = f.s.db.QueryRow(ctx, `SELECT id FROM users WHERE email = $1`, newEmail).Scan(&newID)
	t.Cleanup(func() { _, _ = f.s.db.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, newID) })
	if len(mails()) != len(sent) {
		t.Fatal("signup through an invite sent a verification mail")
	}
	var session *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			session = c
		}
	}
	if rec := f.serve(http.MethodPost, "/api/invites/accept", `{"token":"`+token2+`"}`, []*http.Cookie{session}); rec.Code != http.StatusOK || f.role(team, newID) != "editor" {
		t.Fatalf("accept after signup: %d %s", rec.Code, rec.Body.String())
	}
}

// TestInviteRevokeAndReplace: inviting an address again replaces its link;
// a revoked invite's link is dead; another team's invite is a 404. DB-backed.
func TestInviteRevokeAndReplace(t *testing.T) {
	f := newTeamFixture(t)
	mails := fakeResend(t)
	alice, _ := f.user(true)
	team := f.sharedTeam(alice)
	other, _ := f.user(true)

	for range 2 {
		if rec := f.as(alice, team, http.MethodPost, "/api/team/invites", `{"email":"someone@example.com","role":"viewer"}`); rec.Code != http.StatusOK {
			t.Fatalf("invite: %d %s", rec.Code, rec.Body.String())
		}
	}
	sent := mails()
	first := inviteLink.FindStringSubmatch(sent[0].Text)[1]
	second := inviteLink.FindStringSubmatch(sent[1].Text)[1]
	if rec := f.serve(http.MethodPost, "/api/invites/preview", `{"token":"`+first+`"}`, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("replaced link still works: %d", rec.Code)
	}
	var id int64
	if err := f.s.db.QueryRow(context.Background(), `SELECT id FROM team_invites WHERE team_id = $1`, team).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if rec := f.as(other, teamOf(other), http.MethodDelete, fmt.Sprintf("/api/team/invites/%d", id), ""); rec.Code != http.StatusNotFound {
		t.Fatalf("revoke another team's invite: %d", rec.Code)
	}
	if rec := f.as(alice, team, http.MethodDelete, fmt.Sprintf("/api/team/invites/%d", id), ""); rec.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.serve(http.MethodPost, "/api/invites/preview", `{"token":"`+second+`"}`, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("revoked link still works: %d", rec.Code)
	}
}

// TestInviteRateLimited: one user's invites are bounded. DB-backed.
func TestInviteRateLimited(t *testing.T) {
	f := newTeamFixture(t)
	fakeResend(t)
	f.s.inviteLimit = newRateLimiter(2, time.Hour)
	alice, _ := f.user(true)
	team := f.sharedTeam(alice)
	for i, want := range []int{200, 200, 429} {
		rec := f.as(alice, team, http.MethodPost, "/api/team/invites", fmt.Sprintf(`{"email":"r%d@example.com","role":"viewer"}`, i))
		if rec.Code != want {
			t.Fatalf("invite %d: %d, want %d", i, rec.Code, want)
		}
	}
}

// TestMemberManagementRequiresEditor: a viewer can read the team page and
// leave, but every management call is a 403. DB-backed.
func TestMemberManagementRequiresEditor(t *testing.T) {
	f := newTeamFixture(t)
	alice, _ := f.user(true)
	team := f.sharedTeam(alice)
	bob, _ := f.user(true)
	f.addMember(team, bob, "viewer")

	if rec := f.as(bob, team, http.MethodGet, "/api/team", ""); rec.Code != http.StatusOK {
		t.Fatalf("viewer reads team: %d", rec.Code)
	}
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/team/invites", `{"email":"x@example.com","role":"viewer"}`},
		{http.MethodDelete, "/api/team/invites/1", ""},
		{http.MethodPut, fmt.Sprintf("/api/team/members/%d", alice), `{"role":"viewer"}`},
		{http.MethodPut, fmt.Sprintf("/api/team/members/%d", bob), `{"role":"editor"}`},
		{http.MethodDelete, fmt.Sprintf("/api/team/members/%d", alice), ""},
		{http.MethodPut, "/api/team", `{"name":"Mine now"}`},
		{http.MethodDelete, "/api/team", `{"confirm":"Shared"}`},
	} {
		if rec := f.as(bob, team, c.method, c.path, c.body); rec.Code != http.StatusForbidden {
			t.Errorf("viewer %s %s: %d %s", c.method, c.path, rec.Code, rec.Body.String())
		}
	}
	if f.role(team, alice) != "editor" || f.role(team, bob) != "viewer" {
		t.Fatal("a refused call changed a role")
	}
	if rec := f.as(bob, team, http.MethodPost, "/api/team/leave", ""); rec.Code != http.StatusOK || f.role(team, bob) != "" {
		t.Fatalf("viewer leaves: %d %s", rec.Code, rec.Body.String())
	}
}

// TestRoleChangeAndLastEditor: roles change both ways, members are removed,
// and a team never loses its last editor — not by demotion, removal or
// leaving. A personal team keeps its owner and can't be deleted; a shared
// one is deleted with its name typed, and takes its work with it.
// DB-backed.
func TestRoleChangeAndLastEditor(t *testing.T) {
	f := newTeamFixture(t)
	ctx := context.Background()
	alice, _ := f.user(true)
	team := f.sharedTeam(alice)
	bob, _ := f.user(true)
	carol, _ := f.user(true)
	f.addMember(team, bob, "viewer")
	f.addMember(team, carol, "viewer")
	member := func(uid int64) string { return fmt.Sprintf("/api/team/members/%d", uid) }

	if rec := f.as(alice, team, http.MethodPut, member(alice), `{"role":"viewer"}`); rec.Code != http.StatusConflict {
		t.Fatalf("demote last editor: %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.as(alice, team, http.MethodPost, "/api/team/leave", ""); rec.Code != http.StatusConflict {
		t.Fatalf("last editor leaves: %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.as(alice, team, http.MethodPut, member(bob), `{"role":"editor"}`); rec.Code != http.StatusOK || f.role(team, bob) != "editor" {
		t.Fatalf("promote: %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.as(bob, team, http.MethodPut, member(alice), `{"role":"viewer"}`); rec.Code != http.StatusOK || f.role(team, alice) != "viewer" {
		t.Fatalf("demote with another editor: %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.as(bob, team, http.MethodDelete, member(bob), ""); rec.Code != http.StatusConflict {
		t.Fatalf("last editor removes self: %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.as(bob, team, http.MethodDelete, member(carol), ""); rec.Code != http.StatusOK || f.role(team, carol) != "" {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.as(bob, team, http.MethodDelete, member(carol), ""); rec.Code != http.StatusNotFound {
		t.Fatalf("remove a non-member: %d", rec.Code)
	}

	// A personal team: its owner stays, and it can't be deleted.
	personal := teamOf(alice)
	f.addMember(personal, carol, "editor")
	if rec := f.as(carol, personal, http.MethodDelete, member(alice), ""); rec.Code != http.StatusConflict {
		t.Fatalf("remove a personal team's owner: %d", rec.Code)
	}
	if rec := f.as(carol, personal, http.MethodPut, member(alice), `{"role":"viewer"}`); rec.Code != http.StatusConflict {
		t.Fatalf("demote a personal team's owner: %d", rec.Code)
	}
	var name string
	_ = f.s.db.QueryRow(ctx, `SELECT name FROM teams WHERE id = $1`, personal).Scan(&name)
	if rec := f.as(alice, personal, http.MethodDelete, "/api/team", `{"confirm":"`+name+`"}`); rec.Code != http.StatusConflict {
		t.Fatalf("delete a personal team: %d", rec.Code)
	}

	// Rename, then delete the shared team with its new name.
	if rec := f.as(bob, team, http.MethodPut, "/api/team", `{"name":"  Ops  "}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"Ops"`) {
		t.Fatalf("rename: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := f.s.db.Exec(ctx, `INSERT INTO scripts (title, code, team_id) VALUES ('Doomed', 'function main() {}', $1)`, team); err != nil {
		t.Fatal(err)
	}
	if rec := f.as(bob, team, http.MethodDelete, "/api/team", `{"confirm":"Shared"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("delete with the wrong name: %d", rec.Code)
	}
	if rec := f.as(bob, team, http.MethodDelete, "/api/team", `{"confirm":"Ops"}`); rec.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	if n := rowCount(t, f.s.db, `SELECT count(*) FROM scripts WHERE team_id = $1`, team); n != 0 {
		t.Fatalf("deleted team's scripts remain: %d", n)
	}
	if n := rowCount(t, f.s.db, `SELECT count(*) FROM teams WHERE id = $1`, personal); n != 1 {
		t.Fatal("deleting a shared team touched a personal one")
	}
}

// TestTeamSwitchingIsolation: through the real middleware, a user in two
// teams sees one team's work at a time — their personal team by default,
// the other by the switch cookie or the header — and naming a team they
// aren't in is a 404, by header or by switching. A cookie left over from a
// team they have left falls back to their personal team. DB-backed.
func TestTeamSwitchingIsolation(t *testing.T) {
	f := newTeamFixture(t)
	ctx := context.Background()
	alice, _ := f.user(true)
	bob, _ := f.user(true)
	shared := f.sharedTeam(alice)
	f.addMember(shared, bob, "editor")
	for _, th := range []struct {
		team  int64
		title string
	}{{teamOf(bob), "bob-personal"}, {shared, "shared-work"}, {teamOf(alice), "alice-personal"}} {
		if _, err := f.s.db.Exec(ctx, `INSERT INTO agent_threads (team_id, user_id, title) VALUES ($1, $2, $3)`, th.team, alice, th.title); err != nil {
			t.Fatal(err)
		}
	}
	sess := f.session(bob)
	titles := func(rec *httptest.ResponseRecorder) string {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
		}
		var out struct{ Threads []agentThread }
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		var ts []string
		for _, th := range out.Threads {
			ts = append(ts, th.Title)
		}
		return strings.Join(ts, ",")
	}
	if got := titles(f.serve(http.MethodGet, "/api/agent/threads", "", []*http.Cookie{sess})); got != "bob-personal" {
		t.Fatalf("default team threads = %q", got)
	}
	if got := titles(f.serve(http.MethodGet, "/api/agent/threads", "", []*http.Cookie{sess}, teamHeader, fmt.Sprint(shared))); got != "shared-work" {
		t.Fatalf("header team threads = %q", got)
	}
	if rec := f.serve(http.MethodGet, "/api/agent/threads", "", []*http.Cookie{sess}, teamHeader, fmt.Sprint(teamOf(alice))); rec.Code != http.StatusNotFound {
		t.Fatalf("header naming another's team: %d", rec.Code)
	}
	if rec := f.serve(http.MethodPost, "/api/teams/switch", fmt.Sprintf(`{"teamId":%d}`, teamOf(alice)), []*http.Cookie{sess}); rec.Code != http.StatusNotFound {
		t.Fatalf("switch to another's team: %d", rec.Code)
	}

	rec := f.serve(http.MethodPost, "/api/teams/switch", fmt.Sprintf(`{"teamId":%d}`, shared), []*http.Cookie{sess})
	var teamCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == teamCookieName {
			teamCookie = c
		}
	}
	if rec.Code != http.StatusOK || teamCookie == nil {
		t.Fatalf("switch: %d %s", rec.Code, rec.Body.String())
	}
	jar := []*http.Cookie{sess, teamCookie}
	if got := titles(f.serve(http.MethodGet, "/api/agent/threads", "", jar)); got != "shared-work" {
		t.Fatalf("switched team threads = %q", got)
	}
	rec = f.serve(http.MethodGet, "/api/auth/me", "", jar)
	var me struct {
		Team  teamInfo
		Teams []teamInfo
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &me)
	if me.Team.ID != shared || len(me.Teams) != 2 || !me.Teams[0].Personal || me.Teams[0].ID != teamOf(bob) {
		t.Fatalf("me = %s", rec.Body.String())
	}

	// The cookie can't reach a team by itself: forged, it falls back.
	forged := &http.Cookie{Name: teamCookieName, Value: fmt.Sprint(teamOf(alice))}
	if got := titles(f.serve(http.MethodGet, "/api/agent/threads", "", []*http.Cookie{sess, forged})); got != "bob-personal" {
		t.Fatalf("forged team cookie threads = %q", got)
	}
	// Leaving drops back to the personal team, cookie or not.
	if rec := f.serve(http.MethodPost, "/api/team/leave", "", jar); rec.Code != http.StatusOK {
		t.Fatalf("leave: %d %s", rec.Code, rec.Body.String())
	}
	if got := titles(f.serve(http.MethodGet, "/api/agent/threads", "", jar)); got != "bob-personal" {
		t.Fatalf("after leaving, threads = %q", got)
	}
}

// TestCreateTeam: a new team has its creator as its one editor and is
// switched to. DB-backed.
func TestCreateTeam(t *testing.T) {
	f := newTeamFixture(t)
	alice, _ := f.user(true)
	if rec := f.as(alice, teamOf(alice), http.MethodPost, "/api/teams", `{"name":"  "}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("blank name: %d", rec.Code)
	}
	rec := f.as(alice, teamOf(alice), http.MethodPost, "/api/teams", `{"name":"Data"}`)
	var out struct{ Team teamInfo }
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusOK || out.Team.ID == 0 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	t.Cleanup(func() { _, _ = f.s.db.Exec(context.Background(), `DELETE FROM teams WHERE id = $1`, out.Team.ID) })
	if f.role(out.Team.ID, alice) != "editor" || out.Team.Personal {
		t.Fatalf("new team = %+v, role %q", out.Team, f.role(out.Team.ID, alice))
	}
	if !strings.Contains(rec.Header().Get("Set-Cookie"), fmt.Sprintf("%s=%d", teamCookieName, out.Team.ID)) {
		t.Fatalf("not switched: %q", rec.Header().Get("Set-Cookie"))
	}
}

// TestThreadsSharedWithTeam: another member lists and opens a thread they
// didn't start, sees who started it and who sent each message, and can
// continue it; a non-member can't see it. DB-backed.
func TestThreadsSharedWithTeam(t *testing.T) {
	f := newTeamFixture(t)
	ctx := context.Background()
	alice, aliceEmail := f.user(true)
	bob, _ := f.user(true)
	team := f.sharedTeam(alice)
	f.addMember(team, bob, "editor")
	stranger, _ := f.user(true)

	var id int64
	if err := f.s.db.QueryRow(ctx, `INSERT INTO agent_threads (team_id, user_id, title) VALUES ($1, $2, 'Sales') RETURNING id`, team, alice).Scan(&id); err != nil {
		t.Fatal(err)
	}
	hi, reply := "hi", "hello"
	if err := f.s.saveChat(ctx, id, []ChatMessage{
		{Role: "user", Content: &hi, UserID: alice},
		{Role: "assistant", Content: &reply},
	}); err != nil {
		t.Fatal(err)
	}

	r := withTeam(withUser(httptest.NewRequest(http.MethodGet, "/api/agent/threads", nil), &User{ID: bob, EmailVerified: true}), team)
	rec := httptest.NewRecorder()
	f.s.routeThreads(rec, r)
	var list struct{ Threads []agentThread }
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list.Threads) != 1 || list.Threads[0].StartedBy == nil || *list.Threads[0].StartedBy != aliceEmail {
		t.Fatalf("bob's list = %s", rec.Body.String())
	}

	r = withTeam(withUser(httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/agent/threads/%d", id), nil), &User{ID: bob, EmailVerified: true}), team)
	rec = httptest.NewRecorder()
	f.s.routeThreads(rec, r)
	var state struct {
		Senders []*string
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &state)
	if rec.Code != http.StatusOK || len(state.Senders) != 2 || state.Senders[0] == nil || *state.Senders[0] != aliceEmail || state.Senders[1] != nil {
		t.Fatalf("bob's view of the thread: %d %s", rec.Code, rec.Body.String())
	}

	r = withTestUser(httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/agent/threads/%d", id), nil), stranger)
	rec = httptest.NewRecorder()
	f.s.routeThreads(rec, r)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("a non-member opens the thread: %d", rec.Code)
	}
}

// TestFailureMailGoesToEveryEditor: a script's failure mail goes to each
// editor of its team and no viewer. DB-backed.
func TestFailureMailGoesToEveryEditor(t *testing.T) {
	f := newTeamFixture(t)
	alice, aliceEmail := f.user(true)
	bob, bobEmail := f.user(true)
	viewer, _ := f.user(true)
	team := f.sharedTeam(alice)
	f.addMember(team, bob, "editor")
	f.addMember(team, viewer, "viewer")
	var scriptID int64
	if err := f.s.db.QueryRow(context.Background(),
		`INSERT INTO scripts (title, code, team_id) VALUES ('Nightly', 'function main() {}', $1) RETURNING id`, team).Scan(&scriptID); err != nil {
		t.Fatal(err)
	}
	title, to, err := f.s.failureRecipients(context.Background(), scriptID)
	if err != nil || title != "Nightly" || strings.Join(to, ",") != aliceEmail+","+bobEmail {
		t.Fatalf("recipients = %q %v (%v)", title, to, err)
	}
}
