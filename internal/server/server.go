package server

import (
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dashql"
)

type Server struct {
	db *pgxpool.Pool

	// Limiters for the endpoints that are public or cheap to abuse; see
	// ratelimit.go for why they are keyed the way they are.
	loginLimit       *rateLimiter // per client IP
	signupLimit      *rateLimiter // per client IP
	forgotIPLimit    *rateLimiter // per client IP
	forgotEmailLimit *rateLimiter // per requested email
	resendLimit      *rateLimiter // per signed-in user
	inviteLimit      *rateLimiter // per inviting user
	passwordLimit    *rateLimiter // change-password, per signed-in user
}

func New(db *pgxpool.Pool) *Server {
	return &Server{
		db:               db,
		loginLimit:       newRateLimiter(20, time.Minute),
		signupLimit:      newRateLimiter(30, time.Hour),
		forgotIPLimit:    newRateLimiter(30, time.Hour),
		forgotEmailLimit: newRateLimiter(5, time.Hour),
		resendLimit:      newRateLimiter(5, time.Hour),
		inviteLimit:      newRateLimiter(20, time.Hour),
		passwordLimit:    newRateLimiter(10, time.Hour),
	}
}

// isPublicPath reports whether r may proceed without a valid session:
// health, signup, login, the emailed-link endpoints (verify, forgot, reset —
// the user is typically signed out when they follow one), the public
// API (/api/q/...), and anything outside /api/ (static assets + the SPA
// shell, which handle their own auth client-side).
func isPublicPath(r *http.Request) bool {
	switch {
	case r.URL.Path == "/api/health":
		return true
	case r.URL.Path == "/api/auth/signup" && r.Method == http.MethodPost:
		return true
	case r.URL.Path == "/api/auth/login" && r.Method == http.MethodPost:
		return true
	case r.URL.Path == "/api/auth/verify" && r.Method == http.MethodPost:
		return true
	case r.URL.Path == "/api/auth/forgot" && r.Method == http.MethodPost:
		return true
	case r.URL.Path == "/api/auth/reset" && r.Method == http.MethodPost:
		return true
	case r.URL.Path == "/api/invites/preview" && r.Method == http.MethodPost:
		// What an invite link is for, shown before the invitee signs in.
		return true
	case strings.HasPrefix(r.URL.Path, "/api/q/"):
		// API-key auth, handled inside servePublicApi. A missing or bad key
		// returns 401 there; the session cookie is irrelevant.
		return true
	case r.URL.Path == inboundEmailPath:
		// Resend's inbound email webhook. Unauthenticated by design; its only
		// authorization is the Svix signature checked inside the handler.
		return true
	case !strings.HasPrefix(r.URL.Path, "/api/"):
		return true
	default:
		return false
	}
}

// isUnverifiedAllowedPath reports whether a session whose email is not yet
// verified may reach r. Everything else under /api/ is gated with a 403 until
// the user follows the verification link. The exemptions are exactly what
// the verify-your-email screen needs: who am I (so the client can show that
// screen at all), sign out, and ask for the email again — plus accepting a
// team invite, whose link proves the inbox as well (acceptInvite).
func isUnverifiedAllowedPath(r *http.Request) bool {
	switch r.URL.Path {
	case "/api/auth/me", "/api/auth/logout", "/api/auth/resend-verification", "/api/invites/accept":
		return true
	default:
		return false
	}
}

// hashedAsset matches the bundle build.mjs names by content hash: main-<hash>.js
// (esbuild's 8-character hash), styles-<hash>.css (8 hex) and the script's
// source map.
var hashedAsset = regexp.MustCompile(`^/static/(main|styles)-[A-Za-z0-9]{8}\.(js|css|js\.map)$`)

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w)
	if isStateChanging(r) && !isSameOrigin(r) {
		writeJSONError(w, http.StatusForbidden, "cross-origin request refused")
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	}

	u, err := s.loadSession(r)
	if err != nil {
		// A DB hiccup during session lookup must not be silently treated as
		// "not logged in" — fail loudly instead of guessing.
		log.Printf("session lookup: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if u != nil {
		teamID, err := s.resolveTeam(r, u.ID)
		if errors.Is(err, errNoSuchTeam) {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		if err != nil {
			log.Printf("team lookup: %v", err)
			writeJSONError(w, http.StatusInternalServerError, "internal error")
			return
		}
		r = withTeam(withUser(r, u), teamID)
	}

	if !isPublicPath(r) && currentUser(r) == nil {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	// A signed-in but unverified account is held at the verify-your-email
	// screen. isPublicPath already lets everything outside /api/ through, so
	// static assets and the SPA shell are never gated.
	if u := currentUser(r); u != nil && !u.EmailVerified && !isPublicPath(r) && !isUnverifiedAllowedPath(r) {
		writeJSONError(w, http.StatusForbidden, "email not verified")
		return
	}
	// A viewer changes nothing (roles.go). Public writes have no session
	// and authorize themselves.
	if currentUser(r) != nil && isStateChanging(r) && !viewerMayCall(r) && !s.requireEditor(w, r) {
		return
	}

	switch {
	case r.URL.Path == "/api/health":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))

	case strings.HasPrefix(r.URL.Path, "/api/auth/"):
		s.routeAuth(w, r)

	case strings.HasPrefix(r.URL.Path, "/api/q/"):
		// Public API (API-key auth). Always reaches the handler so a
		// bad key gets a 401, not a session redirect.
		s.servePublicApi(w, r)

	case r.URL.Path == inboundEmailPath:
		s.inboundEmailHandler(w, r)

	case r.URL.Path == "/api/dashboards":
		s.routeDashboards(w, r)

	case r.URL.Path == "/api/team" || strings.HasPrefix(r.URL.Path, "/api/team/"):
		s.routeTeam(w, r)

	case r.URL.Path == "/api/teams" || strings.HasPrefix(r.URL.Path, "/api/teams/"):
		s.routeTeams(w, r)

	case strings.HasPrefix(r.URL.Path, "/api/invites/"):
		s.routeInvites(w, r)

	case r.URL.Path == "/api/agent/usage":
		s.agentUsage(w, r)

	case strings.HasPrefix(r.URL.Path, "/api/agent/threads"):
		// The global agent's threads (threads.go).
		s.routeThreads(w, r)

	case strings.HasPrefix(r.URL.Path, "/api/dashboards/"):
		s.routeDashboardDetail(w, r)

	case r.URL.Path == "/api/apis":
		s.routeApis(w, r)

	case strings.HasPrefix(r.URL.Path, "/api/apis/"):
		s.routeApiDetail(w, r)

	case r.URL.Path == "/api/databases":
		s.routeDatabases(w, r)

	case r.URL.Path == "/api/databases/schema":
		// Reconstructed CREATE TABLE statements for a stored database, by id.
		// Routed before /api/databases/{id} so "schema" isn't parsed as an id.
		s.handleSchema(w, r)

	case strings.HasPrefix(r.URL.Path, "/api/databases/"):
		s.routeDatabaseDetail(w, r)

	case r.URL.Path == "/api/connections":
		s.routeConnections(w, r)

	case strings.HasPrefix(r.URL.Path, "/api/connections/"):
		s.routeConnectionDetail(w, r)

	case r.URL.Path == "/api/scripts":
		s.routeScripts(w, r)

	case strings.HasPrefix(r.URL.Path, "/api/scripts/"):
		s.routeScriptDetail(w, r)

	case strings.HasPrefix(r.URL.Path, "/static/"):
		// The bundle is named by its content's hash (build.mjs), so a name
		// never holds two versions and can be cached for good. Everything
		// else keeps its name across builds and is checked on every load:
		// without that, a browser guesses a freshness lifetime from
		// Last-Modified and keeps an old copy. Unchanged files answer 304.
		if hashedAsset.MatchString(r.URL.Path) {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		http.StripPrefix("/static/", http.FileServer(dashql.StaticFS())).ServeHTTP(w, r)

	default:
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeJSONError(w, http.StatusNotFound, "not found")
			return
		}
		f, err := dashql.StaticFS().Open("index.html")
		if err != nil {
			http.Error(w, "index.html not found", http.StatusInternalServerError)
			return
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, "index.html", fi.ModTime(), f)
	}
}
