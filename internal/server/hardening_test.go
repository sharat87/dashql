package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// These run without a database: every path they exercise is answered before
// the session lookup (no cookie → no query) or by the public health route.

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	// Whatever .env says, start from a plain-http origin.
	t.Setenv("BASE_URL", "http://localhost:7050")
	s := New(nil)
	for _, path := range []string{"/api/health", "/", "/login", "/static/nothing"} {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		h := rec.Header()
		for name, want := range map[string]string{
			"Content-Security-Policy": "frame-ancestors 'none'",
			"X-Content-Type-Options":  "nosniff",
			"X-Frame-Options":         "DENY",
			"Referrer-Policy":         "strict-origin-when-cross-origin",
		} {
			if got := h.Get(name); !strings.Contains(got, want) {
				t.Errorf("%s: header %s = %q, want it to contain %q", path, name, got, want)
			}
		}
		if h.Get("Strict-Transport-Security") != "" {
			t.Errorf("%s: HSTS must not be sent when BASE_URL is not https", path)
		}
	}

	t.Setenv("BASE_URL", "https://dashql.example.com")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if got := rec.Header().Get("Strict-Transport-Security"); !strings.Contains(got, "max-age=") {
		t.Errorf("HSTS = %q, want it set for an https BASE_URL", got)
	}
}

func TestCrossOriginStateChangesRefused(t *testing.T) {
	s := New(nil)
	post := func(hdr map[string]string) int {
		// A body that isn't JSON: an allowed request then fails at decode
		// (400) before any database access, which the nil pool can't serve.
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`not json`))
		req.Host = "dashql.example.com"
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec.Code
	}
	refused := []map[string]string{
		{"Origin": "https://evil.example"},
		{"Origin": "null"},
		{"Sec-Fetch-Site": "cross-site"},
		{"Sec-Fetch-Site": "same-site", "Origin": "https://dashql.example.com"},
	}
	for _, h := range refused {
		if code := post(h); code != http.StatusForbidden {
			t.Errorf("headers %v: status %d, want 403", h, code)
		}
	}
	// Same-origin browser requests and header-less clients (curl) get past
	// the check and reach the handler (which rejects the body with a 400).
	allowed := []map[string]string{
		{"Origin": "https://dashql.example.com", "Sec-Fetch-Site": "same-origin"},
		{"Origin": "https://DashQL.example.com"},
		{},
	}
	for _, h := range allowed {
		if code := post(h); code == http.StatusForbidden {
			t.Errorf("headers %v: refused as cross-origin, want it allowed", h)
		}
	}

	// Reads and the key-authed public API are never subject to the check.
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/api/health"},
		{http.MethodPost, "/api/q/errors"},
	} {
		req := httptest.NewRequest(c.method, c.path, nil)
		req.Header.Set("Origin", "https://evil.example")
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code == http.StatusForbidden {
			t.Errorf("%s %s: must not be subject to the same-origin check", c.method, c.path)
		}
	}
}

func TestRequestBodyCapped(t *testing.T) {
	s := New(nil)
	body := `{"email":"` + strings.Repeat("a", maxRequestBody+1) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/auth/forgot", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status %d, want 400 for an over-size body", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "too large") {
		t.Errorf("body %q should say the request was too large", rec.Body.String())
	}
}

func TestRateLimiterWindows(t *testing.T) {
	l := newRateLimiter(3, time.Minute)
	now := time.Unix(1_700_000_000, 0)
	for i := 0; i < 3; i++ {
		if !l.allowAt("a", now) {
			t.Fatalf("hit %d for key a should be allowed", i+1)
		}
	}
	if l.allowAt("a", now) {
		t.Error("4th hit within the window must be refused")
	}
	if !l.allowAt("b", now) {
		t.Error("a different key has its own budget")
	}
	if !l.allowAt("a", now.Add(time.Minute+time.Second)) {
		t.Error("the window must reset once it has elapsed")
	}
}

func TestLoginRateLimited(t *testing.T) {
	s := New(nil)
	s.loginLimit = newRateLimiter(2, time.Minute)
	var last int
	for i := 0; i < 3; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`not json`))
		req.RemoteAddr = "203.0.113.7:4444"
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		last = rec.Code
		if i < 2 && last == http.StatusTooManyRequests {
			t.Fatalf("attempt %d refused too early", i+1)
		}
	}
	if last != http.StatusTooManyRequests {
		t.Errorf("3rd attempt status %d, want 429", last)
	}
	// Another client is unaffected.
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`not json`))
	req.RemoteAddr = "198.51.100.9:4444"
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code == http.StatusTooManyRequests {
		t.Error("a different IP must not share the budget")
	}
}

// TestClientIP pins which address a per-IP limit counts: the first
// X-Forwarded-For entry (Railway's edge writes it), and the peer address
// when the header is missing or does not start with an IP.
func TestClientIP(t *testing.T) {
	for _, c := range []struct{ xff, want string }{
		{"", "10.0.0.1"},
		{"203.0.113.7", "203.0.113.7"},
		{"203.0.113.7, 100.64.0.2", "203.0.113.7"},
		{" 2001:db8::1 ,100.64.0.2", "2001:db8::1"},
		{"garbage, 203.0.113.7", "10.0.0.1"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
		req.RemoteAddr = "10.0.0.1:4444"
		if c.xff != "" {
			req.Header.Set("X-Forwarded-For", c.xff)
		}
		if got := clientIP(req); got != c.want {
			t.Errorf("X-Forwarded-For %q: got %q, want %q", c.xff, got, c.want)
		}
	}
}

func TestHashPasswordMinimumLength(t *testing.T) {
	if _, err := hashPassword("abc"); err == nil || !strings.Contains(err.Error(), "at least") {
		t.Errorf("short password: err = %v, want a minimum-length error", err)
	}
	if _, err := hashPassword("abcd"); err != nil {
		t.Errorf("valid password: unexpected error %v", err)
	}
}

// TestAPIErrorsAreJSON pins the thing that was quietly wrong for a long time:
// every error under /api/ must be a JSON body served as application/json.
// http.Error unconditionally sets text/plain, so reaching for it here (or for
// http.NotFound, which wraps it) silently breaks the contract even though the
// body still looks like JSON. writeJSONError is the only correct route.
//
// Both paths below are answered before the session lookup, so no database is
// needed. The signed-in-only case — an unknown /api/ path, which 404s only
// once a session has been resolved — is covered in session_test.go.
func TestAPIErrorsAreJSON(t *testing.T) {
	t.Setenv("BASE_URL", "http://localhost:7050")
	s := New(nil)

	crossOrigin := httptest.NewRequest(http.MethodPost, "/api/dashboards", nil)
	crossOrigin.Header.Set("Origin", "https://evil.example.com")

	for name, req := range map[string]*http.Request{
		"cross-origin refusal": crossOrigin,
		"signed-out 401":       httptest.NewRequest(http.MethodGet, "/api/dashboards", nil),
	} {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code < 400 {
			t.Fatalf("%s: got status %d, want an error status", name, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
			t.Errorf("%s: Content-Type = %q, want application/json", name, ct)
		}
		var body struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Errorf("%s: body is not JSON (%v): %q", name, err, rec.Body.String())
		} else if body.Error == "" {
			t.Errorf("%s: body has no \"error\" message: %q", name, rec.Body.String())
		}
	}
}

// TestStaticCaching: the page and every fixed-name asset are re-checked on
// each load, so a browser never runs an old build; the hashed bundle the
// page names is cached for good, since a new build is a new name.
func TestStaticCaching(t *testing.T) {
	s := New(nil)
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	page := get("/")
	hashed := regexp.MustCompile(`/static/(main|styles)-[A-Za-z0-9]{8}\.(js|css)`).FindAllString(page.Body.String(), -1)
	if len(hashed) != 2 {
		t.Fatalf("the page names %v, want the hashed script and stylesheet", hashed)
	}
	for _, path := range hashed {
		rec := get(path)
		if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
			t.Errorf("%s: %d, Cache-Control %q, want 200 and immutable", path, rec.Code, rec.Header().Get("Cache-Control"))
		}
	}
	for _, path := range []string{"/", "/login", "/static/manifest.json", "/static/landing/agent-demo.mp4"} {
		if got := get(path).Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("%s: Cache-Control %q, want no-cache", path, got)
		}
	}
}
