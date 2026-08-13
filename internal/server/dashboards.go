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
		FROM dashboards ORDER BY title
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

// runDashboard handles POST /api/dashboards/{id}/run — executes the dashboard's
// SELECT against its configured database with the supplied bind params.
func (s *Server) runDashboard(w http.ResponseWriter, r *http.Request) {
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
	conn, err := s.connectDatabase(r.Context(), *d.DatabaseID)
	if err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	defer conn.Close(r.Context())

	sql, args := buildBoundSQL(d.SQL, binds, orderOf(d.Params))
	rows, err := conn.Query(r.Context(), sql, args...)
	if err != nil {
		writeRunErr(w, err)
		return
	}
	defer rows.Close()

	cols := rows.FieldDescriptions()
	columnNames := make([]string, len(cols))
	for i, c := range cols {
		columnNames[i] = string(c.Name)
	}

	out := [][]any{}
	for rows.Next() {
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

	writeJSON(w, http.StatusOK, map[string]any{
		"columns": columnNames,
		"rows":    out,
	})
}
