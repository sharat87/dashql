package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Email token purposes, matching the CHECK constraint on email_tokens.purpose.
const (
	purposeVerify = "verify"
	purposeReset  = "reset"
)

// emailTokenTTL is how long a freshly issued token of each purpose stays
// valid. A verification link can sit in an inbox for a day; a reset link is
// acted on right away, so it is kept short.
var emailTokenTTL = map[string]time.Duration{
	purposeVerify: 24 * time.Hour,
	purposeReset:  time.Hour,
}

// errBadToken is returned by consumeEmailToken for anything that isn't a
// live token of the requested purpose — unknown, expired, or wrong purpose
// all look the same to the caller, and to the client.
var errBadToken = errors.New("this link is invalid or has expired")

// emailTokenHash is the stored form of a token: sha256 hex, like
// sessionTokenHash.
// A leaked email_tokens row is then useless without the emailed plaintext.
func emailTokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// issueEmailToken creates a new token for (user, purpose), replacing any
// outstanding one so only the latest emailed link works, and returns the
// plaintext to put in the link. Only its hash is stored.
func (s *Server) issueEmailToken(ctx context.Context, userID int64, purpose string) (string, error) {
	ttl, ok := emailTokenTTL[purpose]
	if !ok {
		return "", fmt.Errorf("unknown email token purpose %q", purpose)
	}
	token, err := newSecretToken()
	if err != nil {
		return "", err
	}
	if _, err := s.db.Exec(ctx,
		`DELETE FROM email_tokens WHERE user_id = $1 AND purpose = $2`, userID, purpose,
	); err != nil {
		return "", err
	}
	if _, err := s.db.Exec(ctx,
		`INSERT INTO email_tokens (token_hash, user_id, purpose, expires_at) VALUES ($1, $2, $3, $4)`,
		emailTokenHash(token), userID, purpose, time.Now().Add(ttl),
	); err != nil {
		return "", err
	}
	return token, nil
}

// consumeEmailToken redeems a plaintext token of the given purpose and
// returns the user it belongs to. The delete and the lookup are one
// statement, so a token can only ever be redeemed once even under concurrent
// requests. Missing, expired, and wrong-purpose tokens all yield errBadToken.
func consumeEmailToken(ctx context.Context, q pgxQueryer, token, purpose string) (int64, error) {
	var userID int64
	err := q.QueryRow(ctx, `
		DELETE FROM email_tokens
		WHERE token_hash = $1 AND purpose = $2 AND expires_at > NOW()
		RETURNING user_id
	`, emailTokenHash(token), purpose).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errBadToken
	}
	if err != nil {
		return 0, err
	}
	return userID, nil
}

// verifyEmail handles POST /api/auth/verify — the link from the verification
// email lands here. It is public: the user may well be opening the link in a
// browser with no session. It marks the email verified and does not create a
// session; the client sends the user on to log in.
func (s *Server) verifyEmail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}

	tx, err := s.db.Begin(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	defer tx.Rollback(r.Context())

	userID, err := consumeEmailToken(r.Context(), tx, req.Token, purposeVerify)
	if errors.Is(err, errBadToken) {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	if _, err := tx.Exec(r.Context(),
		`UPDATE users SET email_verified_at = NOW() WHERE id = $1`, userID,
	); err != nil {
		writeErr(w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, err)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

// resendVerification handles POST /api/auth/resend-verification. It needs a
// session but is exempt from the unverified gate (see isUnverifiedAllowedPath)
// — an unverified user is exactly who needs it.
func (s *Server) resendVerification(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	u := currentUser(r)
	if u == nil {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if u.EmailVerified {
		http.Error(w, `{"error":"email is already verified"}`, http.StatusBadRequest)
		return
	}
	if !s.resendLimit.allow(strconv.FormatInt(u.ID, 10)) {
		writeRateLimited(w)
		return
	}
	if err := s.sendVerificationEmail(r, u.ID, u.Email); err != nil {
		http.Error(w, jsonError(err), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

// forgotPassword handles POST /api/auth/forgot. It is public and answers
// {"ok":true} whether or not the email has an account, so it can't be used
// to probe which addresses are registered. A failure to actually send the
// mail is still a 500 — that is our problem, not a leak.
func (s *Server) forgotPassword(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	var req struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	// Bound the mail flood, before the lookup so the limiter itself can't be
	// used to tell registered addresses apart. Each request also replaces
	// the outstanding token, so the per-email cap is what keeps a stranger
	// from invalidating the owner's live reset link at will.
	if !s.forgotIPLimit.allow(clientIP(r)) || !s.forgotEmailLimit.allow(email) {
		writeRateLimited(w)
		return
	}

	var userID int64
	err := s.db.QueryRow(r.Context(),
		`SELECT id FROM users WHERE email = $1`, email,
	).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		json.NewEncoder(w).Encode(map[string]any{"ok": true})
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.sendResetEmail(r, userID, email); err != nil {
		http.Error(w, jsonError(err), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

// resetPassword handles POST /api/auth/reset — the link from the reset email
// lands here with the new password. Proving control of the inbox also proves
// the email, so an unverified account becomes verified. Every existing
// session is dropped (a reset logs out everywhere) along with every
// outstanding token, then a fresh session is created so the user lands
// signed in.
func (s *Server) resetPassword(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	var req struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	// Validate the password before redeeming the token, so an empty or
	// over-long password doesn't burn the link.
	hash, err := hashPassword(req.Password)
	if err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}

	tx, err := s.db.Begin(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	defer tx.Rollback(r.Context())

	userID, err := consumeEmailToken(r.Context(), tx, req.Token, purposeReset)
	if errors.Is(err, errBadToken) {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	var email string
	if err := tx.QueryRow(r.Context(), `
		UPDATE users
		SET password_hash = $1, email_verified_at = COALESCE(email_verified_at, NOW())
		WHERE id = $2
		RETURNING email
	`, hash, userID).Scan(&email); err != nil {
		writeErr(w, err)
		return
	}
	if _, err := tx.Exec(r.Context(), `DELETE FROM sessions WHERE user_id = $1`, userID); err != nil {
		writeErr(w, err)
		return
	}
	if _, err := tx.Exec(r.Context(), `DELETE FROM email_tokens WHERE user_id = $1`, userID); err != nil {
		writeErr(w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, err)
		return
	}

	if err := s.createSession(w, r, userID); err != nil {
		http.Error(w, jsonError(err), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"user": User{ID: userID, Email: email, EmailVerified: true}})
}
