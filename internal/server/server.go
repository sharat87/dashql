package server

import (
	"log"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"dashql"
)

type Server struct {
	db *pgxpool.Pool
}

func New(db *pgxpool.Pool) *Server {
	return &Server{db: db}
}

// isPublicPath reports whether r may proceed without a valid session:
// health, signup, login, the public write API (/api/q/...), and anything
// outside /api/ (static assets + the SPA shell, which handle their own auth
// client-side).
func isPublicPath(r *http.Request) bool {
	switch {
	case r.URL.Path == "/api/health":
		return true
	case r.URL.Path == "/api/auth/signup" && r.Method == http.MethodPost:
		return true
	case r.URL.Path == "/api/auth/login" && r.Method == http.MethodPost:
		return true
	case strings.HasPrefix(r.URL.Path, "/api/q/"):
		// API-key auth, handled inside servePublicApi. A missing or bad key
		// returns 401 there; the session cookie is irrelevant.
		return true
	case !strings.HasPrefix(r.URL.Path, "/api/"):
		return true
	default:
		return false
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u, err := s.loadSession(r)
	if err != nil {
		// A DB hiccup during session lookup must not be silently treated as
		// "not logged in" — fail loudly instead of guessing.
		log.Printf("session lookup: %v", err)
		w.Header().Set("Content-Type", "application/json")
		http.Error(w, `{"error":"internal error"}`, http.StatusInternalServerError)
		return
	}
	if u != nil {
		r = withUser(r, u)
	}

	if !isPublicPath(r) && currentUser(r) == nil {
		w.Header().Set("Content-Type", "application/json")
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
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
		// Public write API (API-key auth). Always reaches the handler so a
		// bad key gets a 401, not a session redirect.
		s.servePublicApi(w, r)

	case r.URL.Path == "/api/dashboards":
		s.routeDashboards(w, r)

	case r.URL.Path == "/api/agent/chat":
		s.agentChat(w, r)

	case strings.HasPrefix(r.URL.Path, "/api/dashboards/"):
		s.routeDashboardDetail(w, r)

	case r.URL.Path == "/api/apis":
		s.routeApis(w, r)

	case strings.HasPrefix(r.URL.Path, "/api/apis/"):
		s.routeApiDetail(w, r)

	case r.URL.Path == "/api/databases":
		s.routeDatabases(w, r)

	case r.URL.Path == "/api/databases/schema":
		// Reconstructed CREATE TABLE statements for a database connection —
		// by id (stored) or by an explicit spec (as the form is being filled).
		// Routed before /api/databases/{id} so "schema" isn't parsed as an id.
		s.handleSchema(w, r)

	case r.URL.Path == "/api/databases/preview":
		// Live preview of the edit page's current (unsaved) dashboard SQL.
		// Routed before /api/databases/{id} so "preview" isn't parsed as an id.
		s.handleDashboardPreview(w, r)

	case strings.HasPrefix(r.URL.Path, "/api/databases/"):
		s.routeDatabaseDetail(w, r)

	case r.URL.Path == "/api/scripts":
		s.routeScripts(w, r)

	case r.URL.Path == "/api/scripts/agent/chat":
		s.scriptAgentChat(w, r)

	case r.URL.Path == "/api/scripts/test":
		// Run unsaved editor code synchronously. Routed before
		// /api/scripts/{id} so "test" isn't parsed as an id.
		s.testScript(w, r)

	case strings.HasPrefix(r.URL.Path, "/api/scripts/"):
		s.routeScriptDetail(w, r)

	case strings.HasPrefix(r.URL.Path, "/static/"):
		http.StripPrefix("/static/", http.FileServer(dashql.StaticFS())).ServeHTTP(w, r)

	default:
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Content-Type", "application/json")
			http.NotFound(w, r)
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
		http.ServeContent(w, r, "index.html", fi.ModTime(), f)
	}
}
