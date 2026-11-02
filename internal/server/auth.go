package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/bcrypt"
)

const (
	sessionCookieName = "dashql_session"
	sessionTTL        = 30 * 24 * time.Hour

	// minPasswordLength is the one rule on new passwords. bcrypt caps input
	// at 72 bytes (see hashPassword); anything shorter than this is a
	// guessable password, not a typo.
	minPasswordLength = 4
)

// tokenHash is the stored form of a secret token the server only ever has to
// recognise: sha256 hex. A session cookie, an emailed verify or reset token
// and an OAuth state are all kept this way — the plaintext is with whoever
// was handed it, so a leaked table is not a set of usable logins or links.
func tokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// emailPattern is a deliberately basic format check (mirrors the DB CHECK in
// the users migration) — no MX lookup, no RFC 5322 edge cases. It exists to
// catch typos, not to fully validate deliverability.
var emailPattern = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

// User is the public user shape returned by auth endpoints.
type User struct {
	ID    int64  `json:"id"`
	Email string `json:"email"`
	// EmailVerified is false until the user follows the link mailed at
	// signup (or resets their password, which proves the inbox too). Until
	// then the API is gated, see isUnverifiedAllowedPath.
	EmailVerified bool `json:"emailVerified"`
}

type authCtxKey struct{}

func currentUser(r *http.Request) *User {
	if u, ok := r.Context().Value(authCtxKey{}).(*User); ok {
		return u
	}
	return nil
}

func withUser(r *http.Request, u *User) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), authCtxKey{}, u))
}

type teamCtxKey struct{}

// currentTeam is the id of the team the request acts for: everything a
// signed-in request lists, reads or writes is scoped to it. Set beside the
// user by ServeHTTP (resolveTeam); 0 only on a request with no user.
func currentTeam(r *http.Request) int64 {
	id, _ := r.Context().Value(teamCtxKey{}).(int64)
	return id
}

func withTeam(r *http.Request, teamID int64) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), teamCtxKey{}, teamID))
}

const (
	// teamCookieName holds the id of the team the browser last switched to
	// (POST /api/teams/switch). It is a preference, re-checked against the
	// memberships on every request.
	teamCookieName = "dashql_team"
	// teamHeader names the team for one request, overriding the cookie —
	// for a client that acts in several teams at once.
	teamHeader = "X-Dashql-Team"
)

// errNoSuchTeam is a team the request named that the user is not a member
// of: a 404, like any other team's row.
var errNoSuchTeam = errors.New("team not found")

// resolveTeam picks the team a signed-in user's request acts for, always
// one they are a member of. A team named by the X-Dashql-Team header must
// be one of theirs, else errNoSuchTeam (a 404). Otherwise the team cookie
// chooses; a cookie naming a team they have since left or that was deleted
// is ignored rather than locking them out, and they land in their personal
// team (else their oldest membership). A user with no team is an error,
// never a guess.
func (s *Server) resolveTeam(r *http.Request, userID int64) (int64, error) {
	if h := r.Header.Get(teamHeader); h != "" {
		id, err := strconv.ParseInt(h, 10, 64)
		if err != nil {
			return 0, errNoSuchTeam
		}
		var ok bool
		if err := s.db.QueryRow(r.Context(),
			`SELECT EXISTS (SELECT 1 FROM team_members WHERE team_id = $1 AND user_id = $2)`, id, userID).Scan(&ok); err != nil {
			return 0, err
		}
		if !ok {
			return 0, errNoSuchTeam
		}
		return id, nil
	}
	var chosen int64
	if c, err := r.Cookie(teamCookieName); err == nil {
		chosen, _ = strconv.ParseInt(c.Value, 10, 64)
	}
	var teamID int64
	err := s.db.QueryRow(r.Context(), `
		SELECT m.team_id FROM team_members m JOIN teams t ON t.id = m.team_id
		WHERE m.user_id = $1
		ORDER BY m.team_id = $2 DESC, t.personal_user_id IS NOT DISTINCT FROM $1 DESC, m.team_id
		LIMIT 1`, userID, chosen).Scan(&teamID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("user %d belongs to no team", userID)
	}
	return teamID, err
}

// setTeamCookie makes teamID the team this browser's later requests act
// for. A teamID of 0 clears the choice.
func setTeamCookie(w http.ResponseWriter, r *http.Request, teamID int64) {
	c := &http.Cookie{
		Name:     teamCookieName,
		Value:    strconv.FormatInt(teamID, 10),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r) || baseURLIsHTTPS(),
		MaxAge:   int(sessionTTL.Seconds()),
	}
	if teamID == 0 {
		c.Value, c.MaxAge = "", -1
	}
	http.SetCookie(w, c)
}

// loadSession resolves the session cookie to a user, renewing the session's
// expiry on every request. A missing/invalid/expired cookie is not an error —
// it just means no user (nil, nil).
func (s *Server) loadSession(r *http.Request) (*User, error) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return nil, nil
	}
	hash := tokenHash(c.Value)
	var u User
	var expiresAt time.Time
	err = s.db.QueryRow(r.Context(), `
		SELECT u.id, u.email, u.email_verified_at IS NOT NULL, s.expires_at
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = $1
	`, hash).Scan(&u.ID, &u.Email, &u.EmailVerified, &expiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if time.Now().After(expiresAt) {
		if _, err := s.db.Exec(r.Context(), `DELETE FROM sessions WHERE token_hash = $1`, hash); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if _, err := s.db.Exec(r.Context(),
		`UPDATE sessions SET expires_at = $1 WHERE token_hash = $2`,
		time.Now().Add(sessionTTL), hash,
	); err != nil {
		return nil, err
	}
	return &u, nil
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r) || baseURLIsHTTPS(),
		MaxAge:   int(sessionTTL.Seconds()),
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r) || baseURLIsHTTPS(),
		MaxAge:   -1,
	})
}

// isHTTPS reports whether this request arrived over TLS, directly or via a
// proxy that says so. The cookie's Secure flag also consults BASE_URL
// (baseURLIsHTTPS) so a proxy that doesn't forward the scheme can't
// silently downgrade it.
func isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return r.Header.Get("X-Forwarded-Proto") == "https"
}

// newSecretToken is 32 random bytes, URL-safe base64 — the shape of a
// session token and of the one-time tokens in emailed links.
func newSecretToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func (s *Server) routeAuth(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/auth/signup":
		if r.Method == http.MethodPost {
			s.signup(w, r)
			return
		}
	case "/api/auth/login":
		if r.Method == http.MethodPost {
			s.login(w, r)
			return
		}
	case "/api/auth/logout":
		if r.Method == http.MethodPost {
			s.logout(w, r)
			return
		}
	case "/api/auth/me":
		if r.Method == http.MethodGet {
			s.me(w, r)
			return
		}
	case "/api/auth/change-password":
		if r.Method == http.MethodPost {
			s.changePassword(w, r)
			return
		}
	case "/api/auth/verify":
		if r.Method == http.MethodPost {
			s.verifyEmail(w, r)
			return
		}
	case "/api/auth/resend-verification":
		if r.Method == http.MethodPost {
			s.resendVerification(w, r)
			return
		}
	case "/api/auth/forgot":
		if r.Method == http.MethodPost {
			s.forgotPassword(w, r)
			return
		}
	case "/api/auth/reset":
		if r.Method == http.MethodPost {
			s.resetPassword(w, r)
			return
		}
	}
	writeJSONError(w, http.StatusNotFound, "not found")
}

func (s *Server) signup(w http.ResponseWriter, r *http.Request) {
	// Signup is open, and every one sends a verification mail, so it is
	// bounded per IP like forgot-password.
	if !s.signupLimit.allow(clientIP(r)) {
		writeRateLimited(w)
		return
	}
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
		// Invite is the token of the team invite the signup came from. A
		// live one for this very address proves the inbox the way the
		// verification link would, so the account is born verified and no
		// verification mail is sent; the client accepts it next.
		Invite string `json:"invite"`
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
	hash, err := hashPassword(req.Password)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	// The dev build's throwaway account can't receive mail, so it is born
	// verified; everyone else has to follow the emailed link.
	verified := isDevVerifiedEmail(email)
	if req.Invite != "" && !verified {
		ok, err := s.inviteIsFor(r.Context(), req.Invite, email)
		if err != nil {
			writeErr(w, err)
			return
		}
		verified = ok
	}
	userID, err := s.createUser(r.Context(), email, hash, verified)
	if err != nil {
		if isUniqueViolation(err) {
			writeJSONError(w, http.StatusConflict, "an account with this email already exists")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// The account and session exist before the mail goes out, so if sending
	// fails the user is still signed in and can hit resend-verification.
	if err := s.createSession(w, r, userID); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !verified {
		if err := s.sendVerificationEmail(r, userID, email); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": User{ID: userID, Email: email, EmailVerified: verified}})
}

// createUser inserts the account together with its personal team, the user
// that team's editor, in one transaction: there is never a user without a
// team to own what they make.
func (s *Server) createUser(ctx context.Context, email, passwordHash string, verified bool) (int64, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var userID int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, email_verified_at)
		VALUES ($1, $2, CASE WHEN $3::boolean THEN NOW() END)
		RETURNING id
	`, email, passwordHash, verified).Scan(&userID); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `
		WITH t AS (INSERT INTO teams (name, personal_user_id) VALUES ($1, $2) RETURNING id)
		INSERT INTO team_members (team_id, user_id, role) SELECT id, $2, 'editor' FROM t
	`, email, userID); err != nil {
		return 0, err
	}
	return userID, tx.Commit(ctx)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	// Bound password guessing. Keyed by IP only: a per-email limit would let
	// anyone lock the owner out by hammering their address.
	if !s.loginLimit.allow(clientIP(r)) {
		writeRateLimited(w)
		return
	}
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))

	var userID int64
	var hash string
	var verified bool
	err := s.db.QueryRow(r.Context(),
		`SELECT id, password_hash, email_verified_at IS NOT NULL FROM users WHERE email = $1`, email,
	).Scan(&userID, &hash, &verified)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSONError(w, http.StatusUnauthorized, "invalid email or password")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)); err != nil {
		writeJSONError(w, http.StatusUnauthorized, "invalid email or password")
		return
	}

	if err := s.createSession(w, r, userID); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": User{ID: userID, Email: email, EmailVerified: verified}})
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request, userID int64) error {
	token, err := newSecretToken()
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(r.Context(),
		`INSERT INTO sessions (token_hash, user_id, expires_at) VALUES ($1, $2, $3)`,
		tokenHash(token), userID, time.Now().Add(sessionTTL),
	); err != nil {
		return err
	}
	setSessionCookie(w, r, token)
	return nil
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		if _, err := s.db.Exec(r.Context(), `DELETE FROM sessions WHERE token_hash = $1`, tokenHash(c.Value)); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// me handles GET /api/auth/me. Like every non-public path it is only reached
// with a session: signed out, ServeHTTP has already answered the 401. It
// also names the team the session acts in and every team the user is in
// (the sidebar's switcher).
func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	teams, err := s.userTeams(r.Context(), currentUser(r).ID, currentTeam(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	var team *teamInfo
	for i := range teams {
		if teams[i].Current {
			team = &teams[i]
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": currentUser(r), "team": team, "teams": teams})
}

// hashPassword bcrypt-hashes a new password, mapping an over-long input to a
// 400 rather than a generic 500. Shared by signup, change-password and
// reset, so the length rule lives here once.
func hashPassword(password string) (string, error) {
	if password == "" {
		return "", fmt.Errorf("password is required")
	}
	if len(password) < minPasswordLength {
		return "", fmt.Errorf("password must be at least %d characters", minPasswordLength)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if errors.Is(err, bcrypt.ErrPasswordTooLong) {
		return "", fmt.Errorf("password is too long (max 72 bytes)")
	}
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

// changePassword handles POST /api/auth/change-password. It is session-
// protected (not in isPublicPath), so currentUser is always set here. It
// verifies the current password, then replaces the stored hash with the new
// password's. The current session is left valid; the user stays logged in.
func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	// The current password is checked here, so a stolen session cookie must
	// not turn this into an unthrottled password oracle. Keyed per user: the
	// session already names the account.
	if !s.passwordLimit.allow(strconv.FormatInt(u.ID, 10)) {
		writeRateLimited(w)
		return
	}
	var req struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	var storedHash string
	if err := s.db.QueryRow(r.Context(),
		`SELECT password_hash FROM users WHERE id = $1`, u.ID,
	).Scan(&storedHash); err != nil {
		writeErr(w, err)
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(storedHash), []byte(req.CurrentPassword)); err != nil {
		writeJSONError(w, http.StatusBadRequest, "current password is incorrect")
		return
	}

	newHash, err := hashPassword(req.NewPassword)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	// A password change is what someone does when they think the account is
	// exposed, so every other session ends with it; this browser stays signed
	// in. Both writes in one transaction.
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "session cookie missing")
		return
	}
	tx, err := s.db.Begin(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	defer tx.Rollback(r.Context())
	if _, err := tx.Exec(r.Context(),
		`UPDATE users SET password_hash = $1 WHERE id = $2`, newHash, u.ID,
	); err != nil {
		writeErr(w, err)
		return
	}
	if _, err := tx.Exec(r.Context(),
		`DELETE FROM sessions WHERE user_id = $1 AND token_hash <> $2`, u.ID, tokenHash(c.Value),
	); err != nil {
		writeErr(w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
