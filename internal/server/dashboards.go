package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Dashboard is a browsable SELECT against a configured database. It has no
// `name` (routing uses the numeric id) and no API key — it is never exposed
// through the public write endpoint.
type Dashboard struct {
	ID          int64       `json:"id"`
	Title       string      `json:"title"`
	Description string      `json:"description"`
	DatabaseID  *int64      `json:"databaseId,omitempty"`
	SQL         string      `json:"sql,omitempty"` // only in single-dashboard responses
	Params      []BindParam `json:"params,omitempty"`
	CreatedAt   time.Time   `json:"createdAt"`
	UpdatedAt   time.Time   `json:"updatedAt"`
}

// dashboardListRow is the lightweight row shape used by list queries (no SQL
// body).
type dashboardListRow struct {
	ID          int64     `json:"id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	DatabaseID  *int64    `json:"databaseId,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// --- persistence -----------------------------------------------------------

func (s *Server) fetchDashboard(ctx context.Context, id int64) (*Dashboard, error) {
	var d Dashboard
	var params qParamsJSON
	err := s.db.QueryRow(ctx, `
		SELECT id, title, description, sql, params, database_id, created_at, updated_at
		FROM dashboards WHERE id = $1
	`, id).Scan(
		&d.ID, &d.Title, &d.Description, &d.SQL,
		&params, &d.DatabaseID, &d.CreatedAt, &d.UpdatedAt,
	)
	d.Params = []BindParam(params)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// --- handlers --------------------------------------------------------------

// routeDashboards handles /api/dashboards (the collection).
func (s *Server) routeDashboards(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.listDashboards(w, r)
	case http.MethodPost:
		s.createDashboard(w, r)
	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

// routeDashboardDetail handles /api/dashboards/{id} plus its sub-resource
// action (run). Sub-paths are matched by suffix.
func (s *Server) routeDashboardDetail(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/run") && r.Method == http.MethodPost:
		s.runDashboard(w, r)
	default:
		switch r.Method {
		case http.MethodGet:
			s.getDashboard(w, r)
		case http.MethodPut:
			s.updateDashboard(w, r)
		case http.MethodDelete:
			s.deleteDashboard(w, r)
		default:
			http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		}
	}
}

// listDashboards handles GET /api/dashboards.
func (s *Server) listDashboards(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(), `
		SELECT id, title, description, database_id, created_at, updated_at
		FROM dashboards ORDER BY lower(title)
	`)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rows.Close()

	list := []dashboardListRow{}
	for rows.Next() {
		var d dashboardListRow
		if err := rows.Scan(&d.ID, &d.Title, &d.Description, &d.DatabaseID, &d.CreatedAt, &d.UpdatedAt); err != nil {
			writeErr(w, err)
			return
		}
		list = append(list, d)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"dashboards": list})
}

// createDashboard handles POST /api/dashboards.
func (s *Server) createDashboard(w http.ResponseWriter, r *http.Request) {
	var d Dashboard
	if err := json.NewDecoder(r.Body).Decode(&d); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if err := validateDashboardSpec(&d); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if d.Params == nil {
		d.Params = []BindParam{}
	}

	err := s.db.QueryRow(r.Context(), `
		INSERT INTO dashboards (title, description, sql, params, database_id)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, created_at, updated_at
	`, d.Title, d.Description, d.SQL, qParamsJSON(d.Params), d.DatabaseID,
	).Scan(&d.ID, &d.CreatedAt, &d.UpdatedAt)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"dashboard": d, "created": true})
}

// getDashboard handles GET /api/dashboards/{id}.
func (s *Server) getDashboard(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/dashboards/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	d, err := s.fetchDashboard(r.Context(), id)
	if err != nil {
		handleQueryErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"dashboard": d})
}

// updateDashboard handles PUT /api/dashboards/{id}.
func (s *Server) updateDashboard(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/dashboards/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	d, err := s.fetchDashboard(r.Context(), id)
	if err != nil {
		handleQueryErr(w, err)
		return
	}
	var in Dashboard
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if err := validateDashboardSpec(&in); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	d.Title = in.Title
	d.Description = in.Description
	d.SQL = in.SQL
	d.Params = in.Params
	if d.Params == nil {
		d.Params = []BindParam{}
	}
	d.DatabaseID = in.DatabaseID

	err = s.db.QueryRow(r.Context(), `
		UPDATE dashboards
		SET title = $1, description = $2, sql = $3, params = $4, database_id = $5
		WHERE id = $6
		RETURNING created_at, updated_at
	`, d.Title, d.Description, d.SQL, qParamsJSON(d.Params), d.DatabaseID, d.ID,
	).Scan(&d.CreatedAt, &d.UpdatedAt)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"dashboard": d})
}

// deleteDashboard handles DELETE /api/dashboards/{id}.
func (s *Server) deleteDashboard(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/dashboards/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	tag, err := s.db.Exec(r.Context(), `DELETE FROM dashboards WHERE id = $1`, id)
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

// Postgres type OIDs for the handful of type categories the UI formats for.
// Everything else is treated as plain text. These are the standard built-in
// OIDs (pg_catalog / pg_type); they are stable across major versions.
const (
	pgBoolOID     = 16
	pgInt8OID     = 20
	pgInt2OID     = 21
	pgInt4OID     = 23
	pgOIDOID      = 26
	pgFloat4OID   = 700
	pgFloat8OID   = 701
	pgMoneyOID    = 790
	pgDateOID     = 1082
	pgTimeOID     = 1083
	pgTimestamp   = 1114
	pgTimestamptz = 1184
	pgTimetzOID   = 1266
	pgNumericOID  = 1700
)

// maxDashboardRows caps how many result rows a single dashboard run returns.
// It is a guard against an accidental unbounded SELECT (a missing LIMIT): we
// only read this many rows into memory and tell the client it was truncated.
// Dashboards are browsed on a phone and cap out well below this in practice.
//
// This caps OUR memory + JSON payload — it does not stop the database from
// computing the full result set (see AGENTS.md: pick the guard that genuinely
// protects the thing you care about). If the concern ever shifts to database
// load, the fix is a statement_timeout, not a bigger row count here.
const maxDashboardRows = 100

// columnTypeInfers a coarse display category for a result column from its
// Postgres type OID. It ignores precision/size and buckets types by how the
// client should render them:
//
//   - "number": right-aligned, tabular digits;
//   - "timestamp": a true instant (timestamptz/timetz) — shown in the
//     viewer's local timezone;
//   - "naive": a time-of-day / time-without-zone (timestamp, time) — not an
//     instant, so shown as the literal stored wall-clock value;
//   - "date": a calendar date — shown as its literal date;
//   - "bool": shown as-is;
//   - "text": everything else.
func columnType(oid uint32) string {
	switch oid {
	case pgBoolOID:
		return "bool"
	case pgInt8OID, pgInt2OID, pgInt4OID, pgOIDOID, pgFloat4OID,
		pgFloat8OID, pgMoneyOID, pgNumericOID:
		return "number"
	case pgDateOID:
		return "date"
	case pgTimestamp, pgTimeOID:
		return "naive"
	case pgTimestamptz, pgTimetzOID:
		return "timestamp"
	default:
		return "text"
	}
}

// runDashboard handles POST /api/dashboards/{id}/run — executes the dashboard's
// SELECT against its configured database with the supplied bind params.
func (s *Server) runDashboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(r.URL.Path, "/api/dashboards/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	d, err := s.fetchDashboard(ctx, id)
	if err != nil {
		handleQueryErr(w, err)
		return
	}

	var params map[string]any
	if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if params == nil {
		params = map[string]any{}
	}

	binds, err := bindParams(d.Params, params)
	if err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}

	if d.DatabaseID == nil {
		http.Error(w, `{"error":"this dashboard has no database; edit it to choose one"}`, http.StatusBadRequest)
		return
	}
	conn, err := s.connectDatabase(ctx, *d.DatabaseID)
	if err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	defer conn.Close(ctx)

	sql, args := buildBoundSQL(d.SQL, binds, orderOf(d.Params))
	// Run the query in a read-only transaction so a dashboard can never write
	// to or lock rows on the target database — even if a saved SQL body slips
	// past the validation-time guardrail (a data-modifying CTE, a
	// side-effecting function, `SELECT ... FOR UPDATE`, …). Postgres refuses
	// any non-read-only operation in this mode.
	bg, err := conn.BeginTx(ctx, pgx.TxOptions{
		AccessMode: pgx.ReadOnly,
		IsoLevel:   pgx.RepeatableRead,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := bg.Query(ctx, sql, args...)
	if err != nil {
		_ = bg.Rollback(ctx)
		writeRunErr(w, err)
		return
	}
	defer rows.Close()
	defer bg.Rollback(ctx) // no-op after a successful Commit; safety net otherwise

	cols := rows.FieldDescriptions()
	columnNames := make([]string, len(cols))
	columnTypes := make([]string, len(cols))
	for i, c := range cols {
		columnNames[i] = string(c.Name)
		columnTypes[i] = columnType(c.DataTypeOID)
	}

	out := [][]any{}
	truncated := false
	for rows.Next() {
		if len(out) >= maxDashboardRows {
			truncated = true
			break
		}
		vals, err := rows.Values()
		if err != nil {
			writeRunErr(w, err)
			return
		}
		out = append(out, vals)
	}
	if err := rows.Err(); err != nil {
		writeRunErr(w, err)
		return
	}
	if err := bg.Commit(ctx); err != nil {
		writeErr(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"columns":   columnNames,
		"types":     columnTypes,
		"rows":      out,
		"truncated": truncated,
	})
}
