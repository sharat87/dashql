package server

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
)

// TestEmailTokenHash checks the stored form of a token: deterministic sha256
// hex, so a lookup by hash finds the row that was inserted.
func TestEmailTokenHash(t *testing.T) {
	hexSHA256 := regexp.MustCompile(`^[0-9a-f]{64}$`)
	cases := []struct {
		token string
		want  string
	}{
		{"", "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		{"abc", "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
	}
	for _, c := range cases {
		got := emailTokenHash(c.token)
		if got != c.want {
			t.Errorf("emailTokenHash(%q) = %q, want %q", c.token, got, c.want)
		}
		if !hexSHA256.MatchString(got) {
			t.Errorf("emailTokenHash(%q) = %q is not sha256 hex", c.token, got)
		}
		if again := emailTokenHash(c.token); again != got {
			t.Errorf("emailTokenHash(%q) not deterministic: %q then %q", c.token, got, again)
		}
	}
	if emailTokenHash("a") == emailTokenHash("b") {
		t.Error("different tokens must not hash alike")
	}
}

// TestRequestBaseURL covers the origin emailed links are built against: the
// Host the client used, over https only when TLS or the proxy header says so.
func TestRequestBaseURL(t *testing.T) {
	cases := []struct {
		host  string
		proto string // X-Forwarded-Proto; "" leaves the header unset
		want  string
	}{
		{"localhost:7050", "", "http://localhost:7050"},
		{"dashql.example.com", "https", "https://dashql.example.com"},
		{"dashql.example.com", "http", "http://dashql.example.com"},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Host = c.host
		if c.proto != "" {
			r.Header.Set("X-Forwarded-Proto", c.proto)
		}
		if got := requestBaseURL(r); got != c.want {
			t.Errorf("requestBaseURL(host=%q, proto=%q) = %q, want %q", c.host, c.proto, got, c.want)
		}
	}
}

// TestIsUnverifiedAllowedPath checks the few endpoints an unverified session
// may still reach; everything else under /api/ is gated with a 403.
func TestIsUnverifiedAllowedPath(t *testing.T) {
	cases := []struct {
		method string
		path   string
		want   bool
	}{
		{http.MethodGet, "/api/auth/me", true},
		{http.MethodPost, "/api/auth/logout", true},
		{http.MethodPost, "/api/auth/resend-verification", true},
		{http.MethodGet, "/api/scripts", false},
		{http.MethodPost, "/api/dashboards", false},
		{http.MethodPost, "/api/auth/change-password", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.path, nil)
		if got := isUnverifiedAllowedPath(r); got != c.want {
			t.Errorf("isUnverifiedAllowedPath(%s %s) = %v, want %v", c.method, c.path, got, c.want)
		}
	}
}
