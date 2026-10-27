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

// Database is a configured Postgres connection that dashboards, scripts and
// APIs run against. The app's own config DB (DB_URL) is not one of these —
// this is the set of *target* databases the owner reaches through DashQL.
type Database struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
	// The connection settings, absent for a viewer (forViewer).
	Host           string `json:"host,omitempty"`
	Port           int    `json:"port,omitempty"`
	Database       string `json:"database,omitempty"`
	User           string `json:"user,omitempty"`
	DashboardCount int    `json:"dashboardCount"` // only populated by listDatabases
	ApiCount       int    `json:"apiCount"`       // only populated by listDatabases
	ScriptCount    int    `json:"scriptCount"`    // only populated by listDatabases
	// LastCheck is the last recorded attempt at connecting (database_checks),
	// null when there has been none.
	LastCheck *DatabaseCheck `json:"lastCheck"`
}

// forViewer is what a viewer sees of a database: its title, usage and
// status, never where it is or who it connects as (roles.go).
func (d Database) forViewer() Database {
	d.Host, d.Port, d.Database, d.User = "", 0, "", ""
	return d
}

// databaseRow is the storage row plus its password, decrypted (never
// serialized).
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
	u := &url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(d.User, d.Password),
		Host:   net.JoinHostPort(host, strconv.Itoa(d.Port)),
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

// connect opens a connection to this database — the one place a target
// database is dialled. title names it in the error ("" while it is still
// being configured). A short connect timeout makes a bad host fail fast
// instead of hanging. The caller closes the connection.
func (d *databaseSpec) connect(ctx context.Context, title string) (*pgx.Conn, error) {
	var forDB, toDB string
	if title != "" {
		forDB, toDB = fmt.Sprintf(" for %q", title), fmt.Sprintf(" to %q", title)
	}
	cfg, err := pgx.ParseConfig(d.dsn())
	if err != nil {
		return nil, fmt.Errorf("invalid connection string%s: %w", forDB, err)
	}
	cfg.ConnectTimeout = 5 * time.Second
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("could not connect%s: %w", toDB, err)
	}
	return conn, nil
}

// pingDatabase attempts a live connection so credentials fail loudly at
// config time rather than on first query.
func pingDatabase(ctx context.Context, d *databaseSpec) error {
	conn, err := d.connect(ctx, "")
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	if err := conn.Ping(ctx); err != nil {
		return fmt.Errorf("could not ping: %w", err)
	}
	return nil
}

// saved is the response for a create or update: the spec as stored, under
// its id. The password is never part of it.
func (d *databaseSpec) saved(id int64) Database {
	return Database{
		ID: id, Title: d.Title, Host: normHost(d.Host), Port: d.Port,
		Database: d.Database, User: d.User,
	}
}

// --- persistence -----------------------------------------------------------

func scanDatabase(sc pgx.Row) (*databaseRow, error) {
	var r databaseRow
	err := sc.Scan(
		&r.ID, &r.Title, &r.Host, &r.Port, &r.Database.Database, &r.User,
		&r.Password,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	if r.Password, err = openSecret(r.Password); err != nil {
		return nil, fmt.Errorf("database %q: %w", r.Title, err)
	}
	return &r, nil
}

// fetchDatabase loads a configured database row, scoped to the owning team.
// A row that exists but belongs to another team is indistinguishable from a
// missing one (errNotFound) — both 404 — so no account can probe another's
// database configs by id. teamID is the request's team for admin handlers, or
// the api's owner for the public API path (see apis.go).
func (s *Server) fetchDatabase(ctx context.Context, teamID, id int64) (*databaseRow, error) {
	return scanDatabase(s.db.QueryRow(ctx, `
		SELECT id, title, host, port, database, "user", password
		FROM databases WHERE id = $1 AND team_id = $2
	`, id, teamID))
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
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// routeDatabaseDetail handles /api/databases/{id}, its console,
// /api/databases/{id}/query, and its connection test, /api/databases/{id}/test.
func (s *Server) routeDatabaseDetail(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/test") {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.testDatabase(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/query") {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.queryDatabase(w, r)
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
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// listDatabases handles GET /api/databases. Alongside each database it reports
// how many dashboards, APIs and scripts currently reference it
// (dashboardCount / apiCount / scriptCount), so the UI can show a database's
// usage without an N+1 of detail calls, and its last connection check
// (lastCheck).
func (s *Server) listDatabases(w http.ResponseWriter, r *http.Request) {
	tid := currentTeam(r)
	rows, err := s.db.Query(r.Context(), `
		SELECT d.id, d.title, d.host, d.port, d.database, d."user",
		       (SELECT count(*) FROM dashboard_databases dd WHERE dd.database_id = d.id)::int AS dashboard_count,
		       count(DISTINCT api.id)::int AS api_count,
		       (SELECT count(*) FROM script_databases sd WHERE sd.database_id = d.id)::int AS script_count,
		       dc.checked_at, dc.error
		FROM databases d
		LEFT JOIN apis api ON api.database_id = d.id AND api.team_id = d.team_id
		LEFT JOIN database_checks dc ON dc.database_id = d.id
		WHERE d.team_id = $1
		GROUP BY d.id, dc.database_id
		ORDER BY d.title
	`, tid)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rows.Close()

	list := []Database{}
	for rows.Next() {
		var d Database
		var checkedAt *time.Time
		var checkErr *string
		if err := rows.Scan(
			&d.ID, &d.Title, &d.Host, &d.Port, &d.Database, &d.User,
			&d.DashboardCount, &d.ApiCount, &d.ScriptCount,
			&checkedAt, &checkErr,
		); err != nil {
			writeErr(w, err)
			return
		}
		if checkedAt != nil {
			d.LastCheck = &DatabaseCheck{At: *checkedAt, Error: checkErr}
		}
		list = append(list, d)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, err)
		return
	}
	if !s.isEditor(r) {
		for i := range list {
			list[i] = list[i].forViewer()
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"databases": list})
}

// createDatabase handles POST /api/databases. It verifies the connection
// live before saving so credentials fail loudly at setup, not on first query.
func (s *Server) createDatabase(w http.ResponseWriter, r *http.Request) {
	var spec databaseSpec
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateDatabaseSpec(&spec); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := pingDatabase(r.Context(), &spec); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	sealed, err := sealSecret(spec.Password)
	if err != nil {
		writeErr(w, err)
		return
	}
	tid := currentTeam(r)
	var id int64
	err = s.db.QueryRow(r.Context(), `
		INSERT INTO databases (title, host, port, database, "user", password, team_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id
	`, spec.Title, normHost(spec.Host), spec.Port,
		spec.Database, spec.User, sealed, tid,
	).Scan(&id)
	if err != nil {
		if isUniqueViolation(err) {
			writeJSONError(w, http.StatusConflict, "a database with this title already exists")
			return
		}
		writeErr(w, err)
		return
	}
	if err := linkNamedCode(r.Context(), s.db, databaseRef, tid, id, spec.Title); err != nil {
		writeErr(w, err)
		return
	}
	saved := spec.saved(id)
	saved.LastCheck = s.recordDatabaseCheck(r.Context(), id, nil, true)
	writeJSON(w, http.StatusOK, map[string]any{"database": saved})
}

// getDatabase handles GET /api/databases/{id}.
func (s *Server) getDatabase(w http.ResponseWriter, r *http.Request) {
	id, ok := idFromPath(w, r, "/api/databases/")
	if !ok {
		return
	}
	row, err := s.fetchDatabase(r.Context(), currentTeam(r), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if row.LastCheck, err = s.databaseCheck(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	d := row.Database
	if !s.isEditor(r) {
		d = d.forViewer()
	}
	writeJSON(w, http.StatusOK, map[string]any{"database": d})
}

// updateDatabase handles PUT /api/databases/{id}.
//
// A blank password in the request means "keep the stored one" (so an edit
// form that doesn't re-type the password doesn't wipe it). An explicitly
// typed password replaces it.
//
// Renaming is a rename everywhere: scripts and dashboards reference a
// database by title in their code (db`Title`), so the same transaction
// rewrites that tag in every one of this user's that uses this database. Nothing is left naming a title
// that no longer exists.
func (s *Server) updateDatabase(w http.ResponseWriter, r *http.Request) {
	id, ok := idFromPath(w, r, "/api/databases/")
	if !ok {
		return
	}
	tid := currentTeam(r)
	existing, err := s.fetchDatabase(r.Context(), tid, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	var spec databaseSpec
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateDatabaseSpec(&spec); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if spec.Password == "" {
		spec.Password = existing.Password
	}
	if err := pingDatabase(r.Context(), &spec); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	sealed, err := sealSecret(spec.Password)
	if err != nil {
		writeErr(w, err)
		return
	}

	tx, err := s.db.Begin(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	defer tx.Rollback(r.Context())

	err = tx.QueryRow(r.Context(), `
		UPDATE databases
		SET title = $1, host = $2, port = $3, database = $4, "user" = $5, password = $6
		WHERE id = $7 AND team_id = $8
		RETURNING id
	`, spec.Title, normHost(spec.Host), spec.Port, spec.Database,
		spec.User, sealed, id, tid,
	).Scan(&id)
	if err != nil {
		if isUniqueViolation(err) {
			writeJSONError(w, http.StatusConflict, "a database with this title already exists")
			return
		}
		writeErr(w, err)
		return
	}
	if spec.Title != existing.Title {
		if err := renameDatabaseInCode(r.Context(), tx, tid, id, existing.Title, spec.Title); err != nil {
			writeErr(w, err)
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, err)
		return
	}
	// The ping above connected with the new settings: forced, so a failure
	// recorded under the old ones does not linger.
	saved := spec.saved(id)
	saved.LastCheck = s.recordDatabaseCheck(r.Context(), id, nil, true)
	writeJSON(w, http.StatusOK, map[string]any{"database": saved})
}

// deleteDatabase handles DELETE /api/databases/{id}. Deleting a database that
// dashboards, apis or scripts reference is rejected so nothing is left
// pointing nowhere.
func (s *Server) deleteDatabase(w http.ResponseWriter, r *http.Request) {
	id, ok := idFromPath(w, r, "/api/databases/")
	if !ok {
		return
	}
	tid := currentTeam(r)
	refCount, err := s.databaseInUse(r.Context(), tid, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if refCount > 0 {
		writeJSONError(w, http.StatusConflict, "this database still has dashboards, apis or scripts using it; move or delete them first")
		return
	}
	tag, err := s.db.Exec(r.Context(), `DELETE FROM databases WHERE id = $1 AND team_id = $2`, id, tid)
	if err != nil {
		writeErr(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// databaseInUse counts the team's dashboards, apis and scripts that use
// database id — the delete guard: a database still referenced can't go.
func (s *Server) databaseInUse(ctx context.Context, teamID, id int64) (int, error) {
	var refCount int
	err := s.db.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM dashboard_databases dd JOIN dashboards da ON da.id = dd.dashboard_id
		        WHERE dd.database_id = $1 AND da.team_id = $2)
		     + (SELECT count(*) FROM apis WHERE database_id = $1 AND team_id = $2)
		     + (SELECT count(*) FROM script_databases sd JOIN scripts sc ON sc.id = sd.script_id
		        WHERE sd.database_id = $1 AND sc.team_id = $2)
	`, id, teamID).Scan(&refCount)
	return refCount, err
}

// --- small helpers ---------------------------------------------------------

func normHost(h string) string {
	if h == "" {
		return "localhost"
	}
	return h
}

// databaseTitle is one of a team's databases by id and title, for listings
// that name databases the way code does.
type databaseTitle struct {
	ID    int64
	Title string
}

// databaseTitles lists the team's databases by title order.
func (s *Server) databaseTitles(ctx context.Context, teamID int64) ([]databaseTitle, error) {
	rows, err := s.db.Query(ctx, `SELECT id, title FROM databases WHERE team_id = $1 ORDER BY title`, teamID)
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
// missing/not owned or the connection cannot be made. The teamID scopes the
// fetch: the request's team for admin paths, or the api's owner for the public
// API path (which has no session). Every dashboard, script, API, console,
// schema and agent connection comes through here, which is why the outcome
// is recorded here (connectDatabaseRow).
func (s *Server) connectDatabase(ctx context.Context, teamID, id int64) (*pgx.Conn, error) {
	row, err := s.fetchDatabase(ctx, teamID, id)
	if err != nil {
		return nil, err
	}
	return s.connectDatabaseRow(ctx, row)
}

// connectDatabaseRow dials a fetched database row and records the outcome
// as its connection status, throttled (recordDatabaseCheck).
func (s *Server) connectDatabaseRow(ctx context.Context, row *databaseRow) (*pgx.Conn, error) {
	conn, err := row.dial(ctx)
	s.recordDatabaseCheck(ctx, row.ID, err, false)
	return conn, err
}

// dial connects to the row's database without recording anything — for
// the connection test, which records its whole outcome once, ping included.
func (row *databaseRow) dial(ctx context.Context) (*pgx.Conn, error) {
	spec := databaseSpec{
		Host: row.Host, Port: row.Port, Database: row.Database.Database,
		User: row.User, Password: row.Password,
	}
	return spec.connect(ctx, row.Title)
}
