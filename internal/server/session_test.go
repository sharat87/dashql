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
	"golang.org/x/crypto/bcrypt"

	"dashql/migrations"
)

// TestSessionTokenStoredHashed walks the real cookie flow — log in, use the
// cookie, log out — and checks that the sessions row never holds the cookie
// value itself, only its sha256 (migration 021).
func TestSessionTokenStoredHashed(t *testing.T) {
	dbURL := os.Getenv("DB_URL")
	if dbURL == "" {
		t.Skip("DB_URL not set; skipping DB-backed test")
	}
	pool, err := pgxpool.New(context.Background(), dbURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := migrations.Run(pool); err != nil {
		t.Fatalf("migrations: %v", err)
	}

	const password = "correct horse battery"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	email := fmt.Sprintf("sess-%d-%d@dashql.local", time.Now().UnixNano(), atomic.AddInt64(&testUserSeq, 1))
	var userID int64
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO users (email, password_hash, email_verified_at) VALUES ($1, $2, NOW()) RETURNING id`,
		email, string(hash),
	).Scan(&userID); err != nil {
		t.Fatalf("create user: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID); err != nil {
			t.Errorf("deleting test user %d: %v", userID, err)
		}
	})

	s := New(pool)
	body, _ := json.Marshal(map[string]string{"email": email, "password": password})
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(string(body))))
	if rec.Code != http.StatusOK {
		t.Fatalf("login: status %d body %s", rec.Code, rec.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			cookie = c
		}
	}
	if cookie == nil || cookie.Value == "" {
		t.Fatal("login did not set the session cookie")
	}
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie flags: HttpOnly=%v SameSite=%v", cookie.HttpOnly, cookie.SameSite)
	}

	var stored int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM sessions WHERE user_id = $1 AND token_hash = $2`, userID, cookie.Value,
	).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Error("the plaintext cookie value must never be stored")
	}
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM sessions WHERE user_id = $1 AND token_hash = $2`, userID, tokenHash(cookie.Value),
	).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 1 {
		t.Errorf("sessions rows with the cookie's hash = %d, want 1", stored)
	}

	// The cookie resolves to the user; after logout it no longer does.
	me := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	me.AddCookie(cookie)
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, me)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), email) {
		t.Fatalf("me with cookie: status %d body %s", rec.Code, rec.Body.String())
	}
	out := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	out.AddCookie(cookie)
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, out)
	if rec.Code != http.StatusOK {
		t.Fatalf("logout: status %d", rec.Code)
	}
	me = httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	me.AddCookie(cookie)
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, me)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("me after logout: status %d, want 401", rec.Code)
	}
}

// TestUnknownAPIPathIsJSON404 covers the /api/ errors that a signed-out
// request can never reach: an unknown path, or an id that is not a number,
// only 404s once a session has been resolved (without one it is a 401
// first). Like every other error under /api/, it must be JSON — http.NotFound wraps http.Error and would serve
// text/plain. The rest of the contract is in hardening_test.go.
func TestUnknownAPIPathIsJSON404(t *testing.T) {
	dbURL := os.Getenv("DB_URL")
	if dbURL == "" {
		t.Skip("DB_URL not set; skipping DB-backed test")
	}
	s, cookie := signedInServer(t, dbURL)

	// The unknown path, then one malformed id per router: each used to answer
	// through http.NotFound.
	for _, path := range []string{
		"/api/nope",
		"/api/dashboards/abc",
		"/api/dashboards/abc/run",
		"/api/apis/abc",
		"/api/scripts/abc",
		"/api/scripts/abc/runs",
		"/api/databases/abc",
		"/api/connections/abc",
		"/api/agent/threads/abc",
		"/api/auth/nope",
		"/api/q/Not_A_Name",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404 (body %s)", path, rec.Code, rec.Body.String())
			continue
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
			t.Errorf("%s: Content-Type = %q, want application/json", path, ct)
		}
		var body struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Error == "" {
			t.Errorf("%s: body is not a JSON error: %q (%v)", path, rec.Body.String(), err)
		}
	}
}

// signedInServer brings up a Server on the real database with a fresh,
// verified user and logs it in, returning the server and the session cookie —
// the setup any test that needs an authenticated request through ServeHTTP
// would otherwise repeat. The user is deleted on cleanup.
func signedInServer(t *testing.T, dbURL string) (*Server, *http.Cookie) {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), dbURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := migrations.Run(pool); err != nil {
		t.Fatalf("migrations: %v", err)
	}

	const password = "correct horse battery"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	email := fmt.Sprintf("sess-%d-%d@dashql.local", time.Now().UnixNano(), atomic.AddInt64(&testUserSeq, 1))
	var userID int64
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO users (email, password_hash, email_verified_at) VALUES ($1, $2, NOW()) RETURNING id`,
		email, string(hash),
	).Scan(&userID); err != nil {
		t.Fatalf("create user: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID); err != nil {
			t.Errorf("deleting test user %d: %v", userID, err)
		}
	})

	s := New(pool)
	body, _ := json.Marshal(map[string]string{"email": email, "password": password})
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(string(body))))
	if rec.Code != http.StatusOK {
		t.Fatalf("login: status %d body %s", rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName && c.Value != "" {
			return s, c
		}
	}
	t.Fatal("login did not set the session cookie")
	return nil, nil
}
