package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Database is a configured Postgres connection that queries run against. It is
// the app's own config DB (DB_URL), not one of these — this is the set of
// *target* databases the admin manages and wants to query through DashQL.
type Database struct {
	ID             int64     `json:"id"`
	Title          string    `json:"title"`
	Host           string    `json:"host"`
	Port           int       `json:"port"`
	Database       string    `json:"database"`
	User           string    `json:"user"`
	HasPassword    bool      `json:"hasPassword"`    // never echo the password back
	DashboardCount int       `json:"dashboardCount"` // only populated by listDatabases
	ApiCount       int       `json:"apiCount"`       // only populated by listDatabases
	ScriptCount    int       `json:"scriptCount"`    // only populated by listDatabases
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// databaseRow is the storage row plus the stored password (never serialized).
type databaseRow struct {
	Database
	Password string
}

// databaseSpec is the request shape for create/update: password is accepted
// from the client but never returned.
type databaseSpec struct {
	Title    string `json:"title"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Database string `json:"database"`
	User     string `json:"user"`
	Password string `json:"password"`
}

// dsn builds a Postgres connection string for this database, escaping each
// part so passwords/special characters survive in the URL.
func (d *databaseSpec) dsn() string {
	host := d.Host
	if host == "" {
		host = "localhost"
	}
	port := d.Port
	if port == 0 {
		port = 5432
	}
	u := &url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(d.User, d.Password),
		Host:   net.JoinHostPort(host, strconv.Itoa(port)),
		Path:   "/" + d.Database,
	}
	return u.String()
}

// validateDatabaseSpec validates the request shape before touching the DB.
func validateDatabaseSpec(d *databaseSpec) error {
	d.Title = strings.TrimSpace(d.Title)
	d.Database = strings.TrimSpace(d.Database)
	d.User = strings.TrimSpace(d.User)
	d.Host = strings.TrimSpace(d.Host)

	if d.Title == "" {
		return fmt.Errorf("title is required")
	}
	if d.Database == "" {
		return fmt.Errorf("database name is required")
	}
	if d.User == "" {
		return fmt.Errorf("user is required")
	}
	if d.Port <= 0 || d.Port >= 65536 {
		return fmt.Errorf("port must be a valid TCP port")
	}
	return nil
}

// ping attempts a live connection to verify credentials fail loudly at config
// time rather than on first query. It returns the DSN on success.
func (s *Server) pingDatabase(ctx context.Context, d *databaseSpec) (string, error) {
	dsn := d.dsn()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return "", fmt.Errorf("invalid connection string: %w", err)
	}
	// A short connect timeout so a bad host fails fast instead of hanging.
	cfg.ConnectTimeout = 5 * time.Second
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return "", fmt.Errorf("could not connect: %w", err)
	}
	defer conn.Close(ctx)
	if err := conn.Ping(ctx); err != nil {
		return "", fmt.Errorf("could not ping: %w", err)
	}
	return dsn, nil
}

// --- persistence -----------------------------------------------------------

func scanDatabase(sc pgx.Row) (*databaseRow, error) {
	var r databaseRow
	err := sc.Scan(
		&r.ID, &r.Title, &r.Host, &r.Port, &r.Database.Database, &r.User,
		&r.Password, &r.CreatedAt, &r.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	r.HasPassword = r.Password != ""
	return &r, nil
}

// fetchDatabase loads a configured database row, scoped to the owning user.
// A row that exists but belongs to another user is indistinguishable from a
// missing one (errNotFound) — both 404 — so no account can probe another's
// database configs by id. userID is the session user for admin handlers, or
// the api's owner for the public write API path (see apis.go).
func (s *Server) fetchDatabase(ctx context.Context, userID, id int64) (*databaseRow, error) {
	return scanDatabase(s.db.QueryRow(ctx, `
		SELECT id, title, host, port, database, "user", password,
		       created_at, updated_at
		FROM databases WHERE id = $1 AND user_id = $2
	`, id, userID))
}

// --- handlers --------------------------------------------------------------

// routeDatabases handles /api/databases (the collection).
func (s *Server) routeDatabases(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.listDatabases(w, r)
	case http.MethodPost:
		s.createDatabase(w, r)
	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

// routeDatabaseDetail handles /api/databases/{id} and /api/databases/{id}/chat.
func (s *Server) routeDatabaseDetail(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/chat") {
		s.routeDatabaseChat(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.getDatabase(w, r)
	case http.MethodPut:
		s.updateDatabase(w, r)
	case http.MethodDelete:
		s.deleteDatabase(w, r)
	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

// listDatabases handles GET /api/databases. Alongside each database it reports
// how many dashboards, APIs and scripts currently reference it
// (dashboardCount / apiCount / scriptCount), so the UI can show a database's
// usage without an N+1 of detail calls.
func (s *Server) listDatabases(w http.ResponseWriter, r *http.Request) {
	uid := currentUser(r).ID
	rows, err := s.db.Query(r.Context(), `
		SELECT d.id, d.title, d.host, d.port, d.database, d."user", d.password,
		       d.created_at, d.updated_at,
		       (SELECT count(*) FROM dashboard_databases dd WHERE dd.database_id = d.id)::int AS dashboard_count,
		       count(DISTINCT api.id)::int AS api_count,
		       (SELECT count(*) FROM script_databases sd WHERE sd.database_id = d.id)::int AS script_count
		FROM databases d
		LEFT JOIN apis api ON api.database_id = d.id AND api.user_id = d.user_id
		WHERE d.user_id = $1
		GROUP BY d.id
		ORDER BY d.title
	`, uid)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rows.Close()

	list := []Database{}
	for rows.Next() {
		var r databaseRow
		var dashboardCount, apiCount, scriptCount int
		if err := rows.Scan(
			&r.ID, &r.Title, &r.Host, &r.Port, &r.Database.Database,
			&r.User, &r.Password, &r.CreatedAt, &r.UpdatedAt,
			&dashboardCount, &apiCount, &scriptCount,
		); err != nil {
			writeErr(w, err)
			return
		}
		r.HasPassword = r.Password != ""
		r.DashboardCount = dashboardCount
		r.ApiCount = apiCount
		r.ScriptCount = scriptCount
		list = append(list, r.Database)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"databases": list})
}

// createDatabase handles POST /api/databases. It verifies the connection
// live before saving so credentials fail loudly at setup, not on first query.
func (s *Server) createDatabase(w http.ResponseWriter, r *http.Request) {
	var spec databaseSpec
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if err := validateDatabaseSpec(&spec); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if _, err := s.pingDatabase(r.Context(), &spec); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}

	uid := currentUser(r).ID
	var d Database
	err := s.db.QueryRow(r.Context(), `
		INSERT INTO databases (title, host, port, database, "user", password, user_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id, created_at, updated_at
	`, spec.Title, normHost(spec.Host), normPort(spec.Port),
		spec.Database, spec.User, spec.Password, uid,
	).Scan(&d.ID, &d.CreatedAt, &d.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			http.Error(w, `{"error":"a database with this title already exists"}`, http.StatusConflict)
			return
		}
		writeErr(w, err)
		return
	}
	d.Title = spec.Title
	d.Host, d.Port = normHost(spec.Host), normPort(spec.Port)
	d.Database, d.User = spec.Database, spec.User
	d.HasPassword = spec.Password != ""
	writeJSON(w, http.StatusOK, map[string]any{"database": d})
}

// getDatabase handles GET /api/databases/{id}.
func (s *Server) getDatabase(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/databases/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	row, err := s.fetchDatabase(r.Context(), currentUser(r).ID, id)
	if err != nil {
		handleQueryErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"database": row.Database})
}

// updateDatabase handles PUT /api/databases/{id}.
//
// A blank password in the request means "keep the stored one" (so an edit
// form that doesn't re-type the password doesn't wipe it). An explicitly
// typed password replaces it.
//
// Renaming is a rename everywhere: scripts reference a database by title in
// their code (db`Title`), so the same transaction rewrites that tag in every
// script of this user that uses this database. Nothing is left naming a title
// that no longer exists.
func (s *Server) updateDatabase(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/databases/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	uid := currentUser(r).ID
	existing, err := s.fetchDatabase(r.Context(), uid, id)
	if err != nil {
		handleQueryErr(w, err)
		return
	}
	var spec databaseSpec
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if err := validateDatabaseSpec(&spec); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if spec.Password == "" {
		spec.Password = existing.Password
	}
	if _, err := s.pingDatabase(r.Context(), &spec); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}

	tx, err := s.db.Begin(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	defer tx.Rollback(r.Context())

	var d Database
	err = tx.QueryRow(r.Context(), `
		UPDATE databases
		SET title = $1, host = $2, port = $3, database = $4, "user" = $5, password = $6
		WHERE id = $7 AND user_id = $8
		RETURNING id, created_at, updated_at
	`, spec.Title, normHost(spec.Host), normPort(spec.Port), spec.Database,
		spec.User, spec.Password, id, uid,
	).Scan(&d.ID, &d.CreatedAt, &d.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			http.Error(w, `{"error":"a database with this title already exists"}`, http.StatusConflict)
			return
		}
		writeErr(w, err)
		return
	}
	if spec.Title != existing.Title {
		if err := renameDatabaseInCode(r.Context(), tx, uid, id, existing.Title, spec.Title); err != nil {
			writeErr(w, err)
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, err)
		return
	}
	d.Title = spec.Title
	d.Host, d.Port = normHost(spec.Host), normPort(spec.Port)
	d.Database, d.User = spec.Database, spec.User
	d.HasPassword = spec.Password != ""
	writeJSON(w, http.StatusOK, map[string]any{"database": d})
}

// deleteDatabase handles DELETE /api/databases/{id}. Deleting a database that
// dashboards, apis or scripts reference is rejected so nothing is left
// pointing nowhere.
func (s *Server) deleteDatabase(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/databases/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	uid := currentUser(r).ID
	refCount, err := s.databaseInUse(r.Context(), uid, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if refCount > 0 {
		http.Error(w, `{"error":"this database still has dashboards, apis or scripts using it; move or delete them first"}`, http.StatusConflict)
		return
	}
	tag, err := s.db.Exec(r.Context(), `DELETE FROM databases WHERE id = $1 AND user_id = $2`, id, uid)
	if err != nil {
		writeErr(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// databaseInUse counts the user's dashboards, apis and scripts that use
// database id — the delete guard: a database still referenced can't go.
func (s *Server) databaseInUse(ctx context.Context, userID, id int64) (int, error) {
	var refCount int
	err := s.db.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM dashboard_databases dd JOIN dashboards da ON da.id = dd.dashboard_id
		        WHERE dd.database_id = $1 AND da.user_id = $2)
		     + (SELECT count(*) FROM apis WHERE database_id = $1 AND user_id = $2)
		     + (SELECT count(*) FROM script_databases sd JOIN scripts sc ON sc.id = sd.script_id
		        WHERE sd.database_id = $1 AND sc.user_id = $2)
	`, id, userID).Scan(&refCount)
	return refCount, err
}

// --- small helpers ---------------------------------------------------------

func normHost(h string) string {
	if h == "" {
		return "localhost"
	}
	return h
}
func normPort(p int) int {
	if p == 0 {
		return 5432
	}
	return p
}

// databaseTitle is one of a user's databases by id and title, for listings
// that name databases the way code does.
type databaseTitle struct {
	ID    int64
	Title string
}

// databaseTitles lists the user's databases by title order.
func (s *Server) databaseTitles(ctx context.Context, userID int64) ([]databaseTitle, error) {
	rows, err := s.db.Query(ctx, `SELECT id, title FROM databases WHERE user_id = $1 ORDER BY title`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []databaseTitle
	for rows.Next() {
		var d databaseTitle
		if err := rows.Scan(&d.ID, &d.Title); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// connectDatabase opens a live connection to database id and returns it. The
// caller is responsible for closing it. It fails loudly if the database row is
// missing/not owned or the connection cannot be made. The userID scopes the
// fetch: the session user for admin paths, or the api's owner for the public
// write API path (which has no session).
func (s *Server) connectDatabase(ctx context.Context, userID, id int64) (*pgx.Conn, error) {
	row, err := s.fetchDatabase(ctx, userID, id)
	if err != nil {
		return nil, err
	}
	spec := databaseSpec{
		Host: row.Host, Port: row.Port, Database: row.Database.Database,
		User: row.User, Password: row.Password,
	}
	dsn := spec.dsn()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("invalid connection string for %q: %w", row.Title, err)
	}
	cfg.ConnectTimeout = 5 * time.Second
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("could not connect to %q: %w", row.Title, err)
	}
	return conn, nil
}
