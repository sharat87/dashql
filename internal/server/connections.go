package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// A connection is a named, workspace-level credential (migration 040) that a
// script or a dashboard reaches by title: connection`Title`, then
// `await c.token()`. Two kinds: `key`, a secret the owner pasted, and
// `oauth`, a grant from a provider in connection_oauth.go, whose refresh
// token the server holds and exchanges for access tokens as they expire.
//
// The secret is stored as itself (the server has to present it) and is
// write-only from then on: no endpoint returns it and the agent sees only
// titles. The one way out is the code that asks for it, and a run's log,
// error and result have it cut out again (jsrun's runSecrets).

// Connection is a connection as the API shows it — never its secret.
type Connection struct {
	ID             int64     `json:"id"`
	Title          string    `json:"title"`
	Kind           string    `json:"kind"`
	Provider       string    `json:"provider"`
	Account        string    `json:"account"`
	ScriptCount    int       `json:"scriptCount"`
	DashboardCount int       `json:"dashboardCount"`
	CreatedAt      time.Time `json:"createdAt"`
}

// connectionKeyMin is the shortest key accepted. It is what keeps scrubbing
// safe: a two-character "secret" would be cut out of every log line that
// happens to contain it.
const connectionKeyMin = 8

// validateConnectionTitle trims a title and refuses what the tag cannot
// carry: connection`Title` is found in source by connectionRefRe, which a
// backtick or a `$` would end early.
func validateConnectionTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	switch {
	case title == "":
		return "", fmt.Errorf("title is required")
	case len(title) > 100:
		return "", fmt.Errorf("title must be at most 100 characters")
	case strings.ContainsAny(title, "`$\n"):
		return "", fmt.Errorf("title cannot contain a backtick, a $ or a line break")
	}
	return title, nil
}

func (s *Server) routeConnections(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.listConnections(w, r)
	case http.MethodPost:
		s.createConnection(w, r)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) routeConnectionDetail(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/connections/oauth/start":
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.startConnectionOAuth(w, r)
		return
	case "/api/connections/oauth/callback":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.finishConnectionOAuth(w, r)
		return
	}
	id, ok := pathID(r.URL.Path, "/api/connections/")
	if !ok {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		c, err := s.fetchConnection(r.Context(), currentUser(r).ID, id)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"connection": c})
	case http.MethodPut:
		s.updateConnection(w, r, id)
	case http.MethodDelete:
		s.deleteConnection(w, r, id)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

const connectionSelect = `
	SELECT c.id, c.title, c.kind, c.provider, c.account, c.created_at,
	       (SELECT count(*) FROM script_connections sc WHERE sc.connection_id = c.id)::int,
	       (SELECT count(*) FROM dashboard_connections dc WHERE dc.connection_id = c.id)::int
	FROM connections c`

func scanConnection(row pgx.Row) (*Connection, error) {
	var c Connection
	err := row.Scan(&c.ID, &c.Title, &c.Kind, &c.Provider, &c.Account, &c.CreatedAt, &c.ScriptCount, &c.DashboardCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// fetchConnection is one of the user's connections; another user's is
// errNotFound, like a missing one.
func (s *Server) fetchConnection(ctx context.Context, userID, id int64) (*Connection, error) {
	return scanConnection(s.db.QueryRow(ctx, connectionSelect+` WHERE c.id = $1 AND c.user_id = $2`, id, userID))
}

// userConnections lists the user's connections by title.
func (s *Server) userConnections(ctx context.Context, userID int64) ([]Connection, error) {
	rows, err := s.db.Query(ctx, connectionSelect+` WHERE c.user_id = $1 ORDER BY c.title`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Connection{}
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, *c)
	}
	return list, rows.Err()
}

// listConnections handles GET /api/connections: the connections, and the
// OAuth providers this server knows with whether each is configured (its
// client id and secret are set), which is what the page offers to connect.
func (s *Server) listConnections(w http.ResponseWriter, r *http.Request) {
	list, err := s.userConnections(r.Context(), currentUser(r).ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	type provider struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Configured bool   `json:"configured"`
	}
	providers := []provider{}
	for _, p := range oauthProviders {
		providers = append(providers, provider{ID: p.ID, Name: p.Name, Configured: p.configured()})
	}
	writeJSON(w, http.StatusOK, map[string]any{"connections": list, "providers": providers})
}

// createConnection handles POST /api/connections {title, secret}: a key
// connection. An OAuth one is created by the consent flow, never here.
func (s *Server) createConnection(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title  string `json:"title"`
		Secret string `json:"secret"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	title, err := validateConnectionTitle(req.Title)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	secret := strings.TrimSpace(req.Secret)
	if len(secret) < connectionKeyMin {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("the key must be at least %d characters", connectionKeyMin))
		return
	}
	uid := currentUser(r).ID
	var id int64
	err = s.db.QueryRow(r.Context(),
		`INSERT INTO connections (user_id, title, kind, secret) VALUES ($1, $2, 'key', $3) RETURNING id`,
		uid, title, secret).Scan(&id)
	if err != nil {
		if isUniqueViolation(err) {
			writeJSONError(w, http.StatusConflict, "a connection with this title already exists")
			return
		}
		writeErr(w, err)
		return
	}
	c, err := s.fetchConnection(r.Context(), uid, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"connection": c})
}

// updateConnection handles PUT /api/connections/{id} {title, secret?}. A
// blank secret keeps the stored one; a typed one replaces a key connection's
// key (an OAuth connection's grant is replaced by reconnecting, not here).
// Renaming rewrites the connection`Old` tag in every script and dashboard
// that uses it, in the same transaction.
func (s *Server) updateConnection(w http.ResponseWriter, r *http.Request, id int64) {
	uid := currentUser(r).ID
	existing, err := s.fetchConnection(r.Context(), uid, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req struct {
		Title  string `json:"title"`
		Secret string `json:"secret"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	title, err := validateConnectionTitle(req.Title)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	secret := strings.TrimSpace(req.Secret)
	if secret != "" {
		if existing.Kind != "key" {
			writeJSONError(w, http.StatusBadRequest, "this connection has no key to replace; reconnect it instead")
			return
		}
		if len(secret) < connectionKeyMin {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("the key must be at least %d characters", connectionKeyMin))
			return
		}
	}

	tx, err := s.db.Begin(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	defer tx.Rollback(r.Context())
	if _, err := tx.Exec(r.Context(),
		`UPDATE connections SET title = $1, secret = CASE WHEN $2 = '' THEN secret ELSE $2 END
		 WHERE id = $3 AND user_id = $4`, title, secret, id, uid); err != nil {
		if isUniqueViolation(err) {
			writeJSONError(w, http.StatusConflict, "a connection with this title already exists")
			return
		}
		writeErr(w, err)
		return
	}
	if title != existing.Title {
		if err := renameConnectionInCode(r.Context(), tx, uid, id, existing.Title, title); err != nil {
			writeErr(w, err)
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, err)
		return
	}
	c, err := s.fetchConnection(r.Context(), uid, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"connection": c})
}

// deleteConnection handles DELETE /api/connections/{id}. A connection that
// code still names is refused, so nothing is left pointing nowhere.
func (s *Server) deleteConnection(w http.ResponseWriter, r *http.Request, id int64) {
	uid := currentUser(r).ID
	c, err := s.fetchConnection(r.Context(), uid, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if c.ScriptCount+c.DashboardCount > 0 {
		writeJSONError(w, http.StatusConflict, "this connection still has scripts or dashboards using it; change or delete them first")
		return
	}
	if _, err := s.db.Exec(r.Context(), `DELETE FROM connections WHERE id = $1 AND user_id = $2`, id, uid); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- the provider code runs against -----------------------------------------

// connectionProvider is jsrun's ConnectionProvider for one user: a title
// resolves only among their own connections.
type connectionProvider struct {
	s      *Server
	userID int64
}

// accessTokenSlack is how long before its expiry a cached access token stops
// being handed out: a run that got it must still be able to use it.
const accessTokenSlack = 2 * time.Minute

// Token is the secret to authenticate with now: a key connection's key, or
// an OAuth connection's access token — the cached one while it has more than
// accessTokenSlack left, else a fresh one from the refresh token. The refresh
// happens under the row's lock, so two runs racing past an expiry make one
// exchange and the second reads what the first stored.
func (p connectionProvider) Token(ctx context.Context, name string) (string, error) {
	tx, err := p.s.db.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)

	var (
		id                             int64
		kind, provider, secret, access string
		expires                        *time.Time
	)
	err = tx.QueryRow(ctx, `
		SELECT id, kind, provider, secret, access_token, access_expires_at
		FROM connections WHERE user_id = $1 AND title = $2 FOR UPDATE`, p.userID, name,
	).Scan(&id, &kind, &provider, &secret, &access, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("no connection titled %q (add it on the Connections page)", name)
	}
	if err != nil {
		return "", err
	}
	if kind == "key" {
		return secret, nil
	}
	if access != "" && expires != nil && time.Until(*expires) > accessTokenSlack {
		return access, nil
	}
	prov := oauthProviderByID(provider)
	if prov == nil || !prov.configured() {
		return "", fmt.Errorf("connection %q: its provider %q is not configured on this server", name, provider)
	}
	tok, err := prov.exchange(ctx, map[string]string{"grant_type": "refresh_token", "refresh_token": secret})
	if err != nil {
		return "", fmt.Errorf("connection %q could not refresh its access (reconnect it on the Connections page if this persists): %w", name, err)
	}
	// A provider that rotates refresh tokens sends the next one here.
	if tok.RefreshToken != "" {
		secret = tok.RefreshToken
	}
	if _, err := tx.Exec(ctx,
		`UPDATE connections SET secret = $1, access_token = $2, access_expires_at = $3 WHERE id = $4`,
		secret, tok.AccessToken, tok.expiresAt(), id); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return tok.AccessToken, nil
}

// --- which connections a script or dashboard uses ----------------------------

// connectionRefRe matches a connection`Title` tag in source, as dbRefRe does
// for databases.
var connectionRefRe = regexp.MustCompile("\\bconnection`([^`$]+)`")

// codeConnectionRefs returns the connection titles a piece of code names,
// trimmed, deduped, in the order they first appear.
func codeConnectionRefs(code string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range connectionRefRe.FindAllStringSubmatch(code, -1) {
		title := strings.TrimSpace(m[1])
		if title == "" || seen[title] {
			continue
		}
		seen[title] = true
		out = append(out, title)
	}
	return out
}

// connLink names a table linking code rows to the connections they name.
type connLink struct {
	codeTable string // scripts / dashboards
	linkTable string // script_connections / dashboard_connections
	ownerCol  string
}

var (
	scriptConnLink    = connLink{codeTable: "scripts", linkTable: "script_connections", ownerCol: "script_id"}
	dashboardConnLink = connLink{codeTable: "dashboards", linkTable: "dashboard_connections", ownerCol: "dashboard_id"}
)

// syncCodeConnections rewrites a code row's link rows from its code. A title
// that is not one of the user's connections is skipped, as an unknown
// database title is: it fails when the code runs, not when it is saved.
func syncCodeConnections(ctx context.Context, q pgxQueryer, link connLink, userID, ownerID int64, code string) error {
	if _, err := q.Exec(ctx, `DELETE FROM `+link.linkTable+` WHERE `+link.ownerCol+` = $1`, ownerID); err != nil {
		return err
	}
	titles := codeConnectionRefs(code)
	if len(titles) == 0 {
		return nil
	}
	_, err := q.Exec(ctx,
		`INSERT INTO `+link.linkTable+` (`+link.ownerCol+`, connection_id)
		 SELECT $1, id FROM connections WHERE user_id = $2 AND title = ANY($3)
		 ON CONFLICT DO NOTHING`, ownerID, userID, titles)
	return err
}

// renameConnectionInCode rewrites connection`Old` to connection`New` in every
// script and dashboard of this user that uses the connection — inside the
// rename's own transaction.
func renameConnectionInCode(ctx context.Context, q pgxQueryer, userID, connectionID int64, oldTitle, newTitle string) error {
	oldTag, newTag := "connection`"+oldTitle+"`", "connection`"+newTitle+"`"
	for _, link := range []connLink{scriptConnLink, dashboardConnLink} {
		if _, err := q.Exec(ctx, `
			UPDATE `+link.codeTable+` c SET code = replace(c.code, $1, $2)
			FROM `+link.linkTable+` l
			WHERE l.`+link.ownerCol+` = c.id AND l.connection_id = $3 AND c.user_id = $4`,
			oldTag, newTag, connectionID, userID); err != nil {
			return err
		}
	}
	return nil
}
