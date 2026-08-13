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

func (s *Server) fetchDatabase(ctx context.Context, id int64) (*databaseRow, error) {
	return scanDatabase(s.db.QueryRow(ctx, `
		SELECT id, title, host, port, database, "user", password,
		       created_at, updated_at
		FROM databases WHERE id = $1
	`, id))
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

// routeDatabaseDetail handles /api/databases/{id}.
func (s *Server) routeDatabaseDetail(w http.ResponseWriter, r *http.Request) {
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
// how many dashboards and APIs currently reference it (dashboardCount /
// apiCount), so the UI can show a database's usage without an N+1 of detail
// calls.
func (s *Server) listDatabases(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(), `
		SELECT d.id, d.title, d.host, d.port, d.database, d."user", d.password,
		       d.created_at, d.updated_at,
		       count(dash.id)::int AS dashboard_count,
		       count(api.id)::int AS api_count
		FROM databases d
		LEFT JOIN dashboards dash ON dash.database_id = d.id
		LEFT JOIN apis api ON api.database_id = d.id
		GROUP BY d.id
		ORDER BY d.title
	`)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rows.Close()

	list := []Database{}
	for rows.Next() {
		var r databaseRow
		var dashboardCount, apiCount int
		if err := rows.Scan(
			&r.ID, &r.Title, &r.Host, &r.Port, &r.Database.Database,
			&r.User, &r.Password, &r.CreatedAt, &r.UpdatedAt,
			&dashboardCount, &apiCount,
		); err != nil {
			writeErr(w, err)
			return
		}
		r.HasPassword = r.Password != ""
		r.DashboardCount = dashboardCount
		r.ApiCount = apiCount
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

	var d Database
	err := s.db.QueryRow(r.Context(), `
		INSERT INTO databases (title, host, port, database, "user", password)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, created_at, updated_at
	`, spec.Title, normHost(spec.Host), normPort(spec.Port),
		spec.Database, spec.User, spec.Password,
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
	row, err := s.fetchDatabase(r.Context(), id)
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
func (s *Server) updateDatabase(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/databases/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	existing, err := s.fetchDatabase(r.Context(), id)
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

	var d Database
	err = s.db.QueryRow(r.Context(), `
		UPDATE databases
		SET title = $1, host = $2, port = $3, database = $4, "user" = $5, password = $6
		WHERE id = $7
		RETURNING id, created_at, updated_at
	`, spec.Title, normHost(spec.Host), normPort(spec.Port), spec.Database,
		spec.User, spec.Password, id,
	).Scan(&d.ID, &d.CreatedAt, &d.UpdatedAt)
	if err != nil {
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
// dashboards or apis reference is rejected so nothing is left pointing nowhere.
func (s *Server) deleteDatabase(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/databases/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	var refCount int
	err := s.db.QueryRow(r.Context(), `
		SELECT (SELECT count(*) FROM dashboards WHERE database_id = $1)
		     + (SELECT count(*) FROM apis WHERE database_id = $1)
	`, id).Scan(&refCount)
	if err != nil {
		writeErr(w, err)
		return
	}
	if refCount > 0 {
		http.Error(w, `{"error":"this database still has dashboards or apis; move or delete them first"}`, http.StatusConflict)
		return
	}
	tag, err := s.db.Exec(r.Context(), `DELETE FROM databases WHERE id = $1`, id)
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

// connectDatabase opens a live connection to database id and returns it. The
// caller is responsible for closing it. It fails loudly if the database row is
// missing or the connection cannot be made.
func (s *Server) connectDatabase(ctx context.Context, id int64) (*pgx.Conn, error) {
	row, err := s.fetchDatabase(ctx, id)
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
