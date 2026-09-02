package server

import (
	"net/http"
	"net/url"
	"os"
	"strings"
)

// The request/response hardening that applies to every request, wired at the
// top of ServeHTTP: response security headers, a cap on request bodies, and
// a same-origin check on state-changing API calls. It is all here, in one
// place, so there is exactly one answer to "what does the server do to every
// request before routing it".

// maxRequestBody caps what a handler will read from a request body. The
// biggest legitimate bodies are agent transcripts and script code — well
// under a megabyte — so 4 MiB leaves room without letting a client make the
// server buffer arbitrary amounts.
const maxRequestBody = 4 << 20

// contentSecurityPolicy locks the SPA down to its own origin plus the Google
// Fonts stylesheet/font hosts index.html links. There is no inline script
// anywhere; inline styles set by Preact go through the CSSOM, which CSP does
// not restrict, so 'unsafe-inline' is not needed for style-src either.
// form-action 'self' and frame-ancestors 'none' are the two that matter for
// security: no page content (however it got into the DOM) can post a form
// elsewhere, and nobody can frame the app to clickjack an approval.
const contentSecurityPolicy = "default-src 'self'; " +
	"script-src 'self'; " +
	"style-src 'self' https://fonts.googleapis.com; " +
	"font-src 'self' https://fonts.gstatic.com; " +
	"img-src 'self' data:; " +
	"connect-src 'self'; " +
	"form-action 'self'; " +
	"frame-ancestors 'none'; " +
	"base-uri 'self'; " +
	"object-src 'none'"

// setSecurityHeaders adds the fixed response headers. HSTS is sent only when
// the deployment is https (per BASE_URL) — on a plain-http local instance it
// would be ignored by browsers anyway, and must never be cached for
// localhost.
func setSecurityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", contentSecurityPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	if baseURLIsHTTPS() {
		h.Set("Strict-Transport-Security", "max-age=31536000")
	}
}

// baseURLIsHTTPS reports whether the configured public origin is https —
// the deployment's own statement of how it is reached, which is what the
// Secure cookie flag and HSTS should follow (a proxy may or may not set
// X-Forwarded-Proto).
func baseURLIsHTTPS() bool {
	return strings.HasPrefix(strings.ToLower(os.Getenv("BASE_URL")), "https://")
}

// isStateChanging reports whether r is a request that CSRF could abuse: any
// non-read method against the session-authenticated API. The public write
// API is excluded — it is authorized by a Bearer key, never a cookie, so a
// cross-site call to it carries nothing an attacker doesn't already hold.
func isStateChanging(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return strings.HasPrefix(r.URL.Path, "/api/") &&
		!strings.HasPrefix(r.URL.Path, "/api/q/") &&
		!strings.HasPrefix(r.URL.Path, "/api/inbound/")
}

// isSameOrigin is the CSRF check for state-changing requests. The session
// cookie is SameSite=Lax, which already keeps browsers from sending it on
// cross-site POSTs; this is the second, independent line: a browser that
// says the request is cross-site (Sec-Fetch-Site) or comes from a different
// Origin is refused outright. Requests that carry neither header (curl,
// scripts) pass — they have no ambient cookie to abuse.
func isSameOrigin(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "cross-site", "same-site":
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}
