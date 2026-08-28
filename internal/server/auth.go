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

// sessionTokenHash is the stored form of a session token: sha256 hex, like
// email tokens and API keys. The cookie carries the plaintext; the sessions
// row holds only the hash, so a leaked table is not a set of usable logins.
func sessionTokenHash(token string) string {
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

// loadSession resolves the session cookie to a user, renewing the session's
// expiry on every request. A missing/invalid/expired cookie is not an error —
// it just means no user (nil, nil).
func (s *Server) loadSession(r *http.Request) (*User, error) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return nil, nil
	}
	hash := sessionTokenHash(c.Value)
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

func jsonError(err error) string {
	b, _ := json.Marshal(err.Error())
	return `{"error":` + string(b) + `}`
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
	http.NotFound(w, r)
}

func (s *Server) signup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if !emailPattern.MatchString(email) {
		http.Error(w, `{"error":"invalid email address"}`, http.StatusBadRequest)
		return
	}
	// The signup allowlist: only the hardcoded email may create an account.
	// See allowlist.go — removing that restriction is a one-line change.
	if !isAllowedEmail(email) {
		http.Error(w, `{"error":"signup is not open — this email is not allowed"}`, http.StatusForbidden)
		return
	}

	hash, err := hashPassword(req.Password)
	if err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}

	// The dev build's throwaway account can't receive mail, so it is born
	// verified; everyone else has to follow the emailed link.
	verified := isDevVerifiedEmail(email)
	var userID int64
	err = s.db.QueryRow(r.Context(), `
		INSERT INTO users (email, password_hash, email_verified_at)
		VALUES ($1, $2, CASE WHEN $3::boolean THEN NOW() END)
		RETURNING id
	`, email, hash, verified).Scan(&userID)
	if err != nil {
		if isUniqueViolation(err) {
			http.Error(w, `{"error":"an account with this email already exists"}`, http.StatusConflict)
			return
		}
		http.Error(w, jsonError(err), http.StatusInternalServerError)
		return
	}

	// The account and session exist before the mail goes out, so if sending
	// fails the user is still signed in and can hit resend-verification.
	if err := s.createSession(w, r, userID); err != nil {
		http.Error(w, jsonError(err), http.StatusInternalServerError)
		return
	}
	if !verified {
		if err := s.sendVerificationEmail(r, userID, email); err != nil {
			http.Error(w, jsonError(err), http.StatusInternalServerError)
			return
		}
	}
	json.NewEncoder(w).Encode(map[string]any{"user": User{ID: userID, Email: email, EmailVerified: verified}})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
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
		http.Error(w, jsonError(err), http.StatusBadRequest)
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
		http.Error(w, `{"error":"invalid email or password"}`, http.StatusUnauthorized)
		return
	}
	if err != nil {
		http.Error(w, jsonError(err), http.StatusInternalServerError)
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)); err != nil {
		http.Error(w, `{"error":"invalid email or password"}`, http.StatusUnauthorized)
		return
	}

	if err := s.createSession(w, r, userID); err != nil {
		http.Error(w, jsonError(err), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"user": User{ID: userID, Email: email, EmailVerified: verified}})
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request, userID int64) error {
	token, err := newSecretToken()
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(r.Context(),
		`INSERT INTO sessions (token_hash, user_id, expires_at) VALUES ($1, $2, $3)`,
		sessionTokenHash(token), userID, time.Now().Add(sessionTTL),
	); err != nil {
		return err
	}
	setSessionCookie(w, r, token)
	return nil
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		if _, err := s.db.Exec(r.Context(), `DELETE FROM sessions WHERE token_hash = $1`, sessionTokenHash(c.Value)); err != nil {
			http.Error(w, jsonError(err), http.StatusInternalServerError)
			return
		}
	}
	clearSessionCookie(w, r)
	w.Write([]byte(`{"ok":true}`))
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	u := currentUser(r)
	if u == nil {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"user": u})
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
	w.Header().Set("Content-Type", "application/json")
	u := currentUser(r)
	if u == nil {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	var req struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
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
		http.Error(w, `{"error":"current password is incorrect"}`, http.StatusBadRequest)
		return
	}

	newHash, err := hashPassword(req.NewPassword)
	if err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if _, err := s.db.Exec(r.Context(),
		`UPDATE users SET password_hash = $1 WHERE id = $2`, newHash, u.ID,
	); err != nil {
		writeErr(w, err)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"ok": true})
}
