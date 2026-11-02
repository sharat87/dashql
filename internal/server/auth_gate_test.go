package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dashql/migrations"
)

// TestUnverifiedAccountIsGatedEverywhere drives the real ServeHTTP with real
// cookies: an account whose email is unverified gets a session from login —
// in any browser, however many times — and that session is refused every
// API call except me/logout/resend until the address is verified. The gate
// is read from the users row on every request, so verifying in one place
// opens every session at once. It also pins that a password change ends
// every other session and that the current-password check is rate limited.
func TestUnverifiedAccountIsGatedEverywhere(t *testing.T) {
	dbURL := os.Getenv("DB_URL")
	if dbURL == "" {
		t.Skip("DB_URL not set; skipping DB-backed test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := migrations.Run(pool); err != nil {
		t.Fatalf("migrations: %v", err)
	}

	const password = "correct-horse"
	hash, err := hashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	seq := atomic.AddInt64(&testUserSeq, 1)
	email := fmt.Sprintf("gate-%d-%d@example.com", time.Now().UnixNano(), seq)
	var uid int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO users (email, password_hash) VALUES ($1, $2) RETURNING id`, email, hash,
	).Scan(&uid); err != nil {
		t.Fatalf("create user: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, uid); err != nil {
			t.Errorf("deleting test user: %v", err)
		}
	})

	s := New(pool)
	do := func(method, path, body, cookie, ip string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = ip + ":4444"
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: cookie})
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec
	}
	login := func(ip string) string {
		t.Helper()
		rec := do(http.MethodPost, "/api/auth/login",
			fmt.Sprintf(`{"email":%q,"password":%q}`, email, password), "", ip)
		if rec.Code != http.StatusOK {
			t.Fatalf("login: %d %s", rec.Code, rec.Body)
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == sessionCookieName && c.Value != "" {
				return c.Value
			}
		}
		t.Fatal("login set no session cookie")
		return ""
	}

	// Two browsers, neither of which ever saw a verification link.
	browserA := login("192.0.2.1")
	browserB := login("192.0.2.2")

	gated := []struct{ method, path, body string }{
		{http.MethodGet, "/api/dashboards", ""},
		{http.MethodGet, "/api/scripts", ""},
		{http.MethodGet, "/api/apis", ""},
		{http.MethodGet, "/api/databases", ""},
		{http.MethodGet, "/api/connections", ""},
		{http.MethodGet, "/api/agent/threads", ""},
		{http.MethodGet, "/api/agent/usage", ""},
		{http.MethodPost, "/api/databases", `{}`},
		{http.MethodPost, "/api/agent/threads/chat", `{"message":"hi"}`},
		{http.MethodPost, "/api/auth/change-password", `{}`},
	}
	for _, cookie := range []string{browserA, browserB} {
		for _, g := range gated {
			rec := do(g.method, g.path, g.body, cookie, "192.0.2.3")
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "email not verified") {
				t.Errorf("unverified %s %s: %d %s, want 403 email not verified", g.method, g.path, rec.Code, rec.Body)
			}
		}
		rec := do(http.MethodGet, "/api/auth/me", "", cookie, "192.0.2.3")
		var me struct {
			User struct{ EmailVerified bool } `json:"user"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &me) != nil || me.User.EmailVerified {
			t.Errorf("unverified me: %d %s, want 200 with emailVerified false", rec.Code, rec.Body)
		}
	}

	// Verifying — signed out, as from the emailed link — opens both sessions.
	token, err := s.issueEmailToken(ctx, uid, purposeVerify)
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}
	if rec := do(http.MethodPost, "/api/auth/verify", fmt.Sprintf(`{"token":%q}`, token), "", "192.0.2.4"); rec.Code != http.StatusOK {
		t.Fatalf("verify: %d %s", rec.Code, rec.Body)
	}
	for _, cookie := range []string{browserA, browserB} {
		if rec := do(http.MethodGet, "/api/dashboards", "", cookie, "192.0.2.3"); rec.Code != http.StatusOK {
			t.Errorf("verified GET /api/dashboards: %d %s", rec.Code, rec.Body)
		}
	}

	// A password change keeps this browser and signs every other one out.
	const newPassword = "battery-staple"
	rec := do(http.MethodPost, "/api/auth/change-password",
		fmt.Sprintf(`{"currentPassword":%q,"newPassword":%q}`, password, newPassword), browserA, "192.0.2.1")
	if rec.Code != http.StatusOK {
		t.Fatalf("change-password: %d %s", rec.Code, rec.Body)
	}
	if rec := do(http.MethodGet, "/api/dashboards", "", browserA, "192.0.2.1"); rec.Code != http.StatusOK {
		t.Errorf("the browser that changed the password: %d, want 200", rec.Code)
	}
	if rec := do(http.MethodGet, "/api/dashboards", "", browserB, "192.0.2.2"); rec.Code != http.StatusUnauthorized {
		t.Errorf("another browser after a password change: %d, want 401", rec.Code)
	}

	// Guessing the current password from a session is throttled.
	s.passwordLimit = newRateLimiter(2, time.Minute)
	var last int
	for i := 0; i < 3; i++ {
		last = do(http.MethodPost, "/api/auth/change-password",
			`{"currentPassword":"wrong","newPassword":"whatever"}`, browserA, "192.0.2.1").Code
	}
	if last != http.StatusTooManyRequests {
		t.Errorf("3rd wrong current password: %d, want 429", last)
	}
}
