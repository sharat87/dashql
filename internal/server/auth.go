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

// resolveTeam picks the team a signed-in user's request acts for. Today
// every user belongs to exactly one team, their personal one, so that is
// the one; choosing among several (from a header or cookie, checked against
// the memberships) belongs here. A user with no team is an error, never a
// guess.
func (s *Server) resolveTeam(r *http.Request, userID int64) (int64, error) {
	var teamID int64
	err := s.db.QueryRow(r.Context(),
		`SELECT team_id FROM team_members WHERE user_id = $1 ORDER BY team_id LIMIT 1`, userID).Scan(&teamID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("user %d belongs to no team", userID)
	}
	return teamID, err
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
// with a session: signed out, ServeHTTP has already answered the 401.
func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"user": currentUser(r)})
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
	if _, err := s.db.Exec(r.Context(),
		`UPDATE users SET password_hash = $1 WHERE id = $2`, newHash, u.ID,
	); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
