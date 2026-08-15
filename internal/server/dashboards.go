package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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

// runRequest is the body of POST /api/dashboards/{id}/run.
//
//	{
//	  "params": {...flat param values as before...},   // optional → {}
//	  "sort":   { "col": 3, "dir": "asc"|"desc" },      // optional; col 1-based
//	  "limit":  100,                                    // optional; default maxDashboardRows
//	  "offset": 0                                       // optional; default 0
//	}
type runRequest struct {
	Params map[string]any `json:"params"` // may be omitted/null → {}
	Sort   *sortSpec      `json:"sort"`
	Limit  *int           `json:"limit"`
	Offset *int           `json:"offset"`
}

// validate checks the paging/sort bounds that are knowable before the query
// runs. `max` is the maximum allowed page size. It deliberately does NOT
// check sort.col against the result column count — that can't be known until
// the query runs, so Postgres itself errors (`ORDER BY position N is not in
// select list`) and surfaces via writeRunErr.
func (r *runRequest) validate(max int) error {
	if r.Sort != nil {
		if r.Sort.Dir != "asc" && r.Sort.Dir != "desc" {
			return fmt.Errorf("sort.dir must be \"asc\" or \"desc\"")
		}
		if r.Sort.Col < 1 {
			return fmt.Errorf("sort.col must be >= 1")
		}
	}
	if r.Limit != nil {
		if *r.Limit < 1 || *r.Limit > max {
			return fmt.Errorf("limit must be between 1 and %d", max)
		}
	}
	if r.Offset != nil && *r.Offset < 0 {
		return fmt.Errorf("offset must be >= 0")
	}
	return nil
}

// --- persistence -----------------------------------------------------------

func (s *Server) fetchDashboard(ctx context.Context, id int64) (*Dashboard, error) {
	var d Dashboard
	var stored qParamsJSON
	err := s.db.QueryRow(ctx, `
		SELECT id, title, description, sql, params, database_id, created_at, updated_at
		FROM dashboards WHERE id = $1
	`, id).Scan(
		&d.ID, &d.Title, &d.Description, &d.SQL,
		&stored, &d.DatabaseID, &d.CreatedAt, &d.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	// Names are a pure function of the SQL; types are the cached inference
	// (joined by name from the stored column, default "text").
	d.Params = joinParamTypes(d.SQL, []BindParam(stored))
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
	case strings.HasSuffix(r.URL.Path, "/chat"):
		s.routeDashboardChat(w, r)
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
	// Params: names are pure f(SQL); types are inferred from the target DB's
	// schema (best-effort — falls back to "text" if the DB is unreachable).
	d.Params = s.inferParamsForDB(r.Context(), *d.DatabaseID, d.SQL)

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

// createDashboardRow inserts a brand-new dashboard and sets d.ID to the new id.
// Unlike the manual createDashboard endpoint it skips spec validation: the agent
// is allowed to persist a dashboard incrementally as it builds it up (a title
// here, the SQL next), rather than requiring a complete valid spec up front.
func (s *Server) createDashboardRow(ctx context.Context, d *Dashboard) error {
	return s.db.QueryRow(ctx, `
		INSERT INTO dashboards (title, description, sql, params, database_id)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, created_at, updated_at
	`, d.Title, d.Description, d.SQL, qParamsJSON(d.Params), d.DatabaseID,
	).Scan(&d.ID, &d.CreatedAt, &d.UpdatedAt)
}

// updateDashboardRow persists the full current state of an existing dashboard
// after an agent tool call, bypassing spec validation for the same incremental
// reason as createDashboardRow.
func (s *Server) updateDashboardRow(ctx context.Context, d *Dashboard) error {
	return s.db.QueryRow(ctx, `
		UPDATE dashboards
		SET title = $1, description = $2, sql = $3, params = $4, database_id = $5
		WHERE id = $6
		RETURNING created_at, updated_at
	`, d.Title, d.Description, d.SQL, qParamsJSON(d.Params), d.DatabaseID, d.ID,
	).Scan(&d.CreatedAt, &d.UpdatedAt)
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
	d.DatabaseID = in.DatabaseID
	// Params: names are pure f(new SQL); types re-inferred from the target
	// DB's schema (best-effort, cached in the column).
	d.Params = s.inferParamsForDB(r.Context(), *d.DatabaseID, d.SQL)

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

// maxDashboardRows is the maximum page size for a dashboard run — the largest
// `limit` a client may request and the default page size when the client omits
// it. Dashboards are browsed on a phone and page through results a screen at a
// time, so they cap out well below this in practice.
//
// This caps OUR memory + JSON payload per run — it does not stop the database
// from computing the full result set (see AGENTS.md: pick the guard that
// genuinely protects the thing you care about). If the concern ever shifts to
// database load, the fix is a statement_timeout, not a bigger row count here.
const maxDashboardRows = 100

// columnTypeInfers a coarse display category for a result column from its
// Postgres type OID. It ignores precision/size and buckets types by how the
// client should render them:
//
//   - "number": an integer — right-aligned, tabular digits, grouped per the
//     browser locale;
//   - "decimal": a fractional numeric (float/numeric/money) — right-aligned,
//     grouped per locale, decimals padded so they line up across a column;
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
	case pgInt8OID, pgInt2OID, pgInt4OID, pgOIDOID:
		return "number"
	case pgFloat4OID, pgFloat8OID, pgMoneyOID, pgNumericOID:
		return "decimal"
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
// SELECT against its configured database with the supplied bind params,
// ordering and paging the results server-side.
//
// Request body (see runRequest):
//
//	{
//	  "params": {...flat param values as before...},   // optional → {}
//	  "sort":   { "col": 3, "dir": "asc"|"desc" },      // optional
//	  "limit":  100,                                    // optional; default maxDashboardRows
//	  "offset": 0                                       // optional; default 0
//	}
//
// The dashboard's SQL is wrapped as a derived table and ORDER BY (by column
// ordinal) + LIMIT/OFFSET are appended to the OUTER query — no SQL parsing.
// Response:
//
//	{ "columns": [...], "types": [...], "rows": [...],
//	  "offset": <effective offset>, "limit": <effective limit>,
//	  "hasMore": true|false }
//
// verifyRequest is the payload for POST /api/dashboards/verify — just a SQL
// body and the database to try it against. The param set is derived from the
// SQL's $placeholders server-side (see paramsFromSQL), so the client sends no
// param list and no stand-in values.
type verifyRequest struct {
	DatabaseID int64  `json:"databaseId"`
	SQL        string `json:"sql"`
}

// validateVerifySpec rejects a verify payload that couldn't possibly run even
// before touching the database. It needs only a database and a non-empty,
// non-write SQL body (no title — that's a save concern, not a run concern).
func validateVerifySpec(v *verifyRequest) error {
	if v.DatabaseID <= 0 {
		return fmt.Errorf("a database is required")
	}
	if strings.TrimSpace(v.SQL) == "" {
		return fmt.Errorf("sql is required")
	}
	if isWriteStatement(v.SQL) {
		return fmt.Errorf("dashboard SQL must not write to the database (SELECT only)")
	}
	return nil
}

// verifySQL runs a SQL body against a database in a read-only transaction and
// confirms it executes without error, without reading any rows. It returns nil
// on success or the raw error — a Postgres error is the query's own fault, so
// it is surfaced verbatim rather than masked. Same guarantee as runDashboard:
// AccessMode ReadOnly + Repeatable Read, so a write / data-modifying CTE /
// `SELECT ... FOR UPDATE` is refused.
func (s *Server) verifySQL(ctx context.Context, databaseID int64, sql string, params []BindParam, values map[string]any) error {
	conn, err := s.connectDatabase(ctx, databaseID)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	return s.verifySQLConn(ctx, conn, sql, params, values)
}

// verifySQLConn is the connection-reusable core of verifySQL: it runs the bound
// SQL in a read-only transaction on `conn` and confirms it executes without
// reading any rows. Split out so the agent's SQL-editing tools can verify and
// then infer param types on the same connection without reconnecting.
func (s *Server) verifySQLConn(ctx context.Context, conn *pgx.Conn, sql string, params []BindParam, values map[string]any) error {
	binds := bindParams(params, values)

	bg, err := conn.BeginTx(ctx, pgx.TxOptions{
		AccessMode: pgx.ReadOnly,
		IsoLevel:   pgx.RepeatableRead,
	})
	if err != nil {
		return err
	}
	defer bg.Rollback(ctx) // no-op after a successful Commit

	sql, args := buildBoundSQL(sql, binds, orderOf(params))
	rows, err := bg.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	// Execute already happened (any bad table/column/write surfaced above).
	// Close without reading any rows — we only want "did it run?", not the data.
	rows.Close()
	if err := bg.Commit(ctx); err != nil {
		return err
	}
	return nil
}

// inferParamsForDB infers the param types for `sql` against the configured
// database `dbID` (best-effort): connect, prepare, read the parameter OIDs.
// On any failure (database down, bad SQL, …) it falls back to paramsFromSQL —
// names with type "" (text) — so a save never depends on the target database
// being reachable. The explicit verify endpoint remains the loud gate for bad
// SQL; this only refines the cached UI hint.
func (s *Server) inferParamsForDB(ctx context.Context, dbID int64, sql string) []BindParam {
	conn, err := s.connectDatabase(ctx, dbID)
	if err != nil {
		return paramsFromSQL(sql)
	}
	defer conn.Close(ctx)
	ps, err := inferParams(ctx, conn, sql)
	if err != nil {
		return paramsFromSQL(sql)
	}
	return ps
}

// verifyDashboard handles POST /api/dashboards/verify — a pre-save check that
// runs a dashboard's SELECT against its configured database and only confirms
// that it executes without error. It deliberately does NOT read any rows: it
// runs in the same read-only transaction as runDashboard, so any write / CTE /
// row-lock is refused, then closes the result without iterating. The caller
// gets `{ok:true}` or a surfaced query error — fail early, before the
// dashboard is saved.
func (s *Server) verifyDashboard(w http.ResponseWriter, r *http.Request) {
	var v verifyRequest
	if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if err := validateVerifySpec(&v); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}

	// Params are a pure function of the SQL; verify runs with every param
	// unbound (NULL) — a structural "does it run?" check that needs no
	// stand-in values.
	params := paramsFromSQL(v.SQL)
	if err := s.verifySQL(r.Context(), v.DatabaseID, v.SQL, params, nil); err != nil {
		// A failure to connect to the configured database (it's down or mis-
		// configured) is the caller's problem to fix, so surface it verbatim as
		// a 400 (the caller's database, not the app's). Anything else — a bad
		// table/column/typo in their SQL — also surfaces, via writeRunErr.
		var ce *pgconn.ConnectError
		if errors.As(err, &ce) {
			http.Error(w, jsonError(err), http.StatusBadRequest)
			return
		}
		writeRunErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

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

	var req runRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if err := req.validate(maxDashboardRows); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if req.Params == nil {
		req.Params = map[string]any{}
	}
	limit := maxDashboardRows
	if req.Limit != nil {
		limit = *req.Limit
	}
	offset := 0
	if req.Offset != nil {
		offset = *req.Offset
	}

	binds := bindParams(d.Params, req.Params)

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
	sql, extra := wrapForPage(sql, len(args), req.Sort, limit, offset)
	args = append(args, extra...)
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

	// The SQL asks for limit+1 rows (see wrapForPage): a limit+1th row means
	// more results exist, so we drop it and report hasMore instead.
	out := [][]any{}
	hasMore := false
	for rows.Next() {
		if len(out) >= limit {
			hasMore = true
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
		"columns": columnNames,
		"types":   columnTypes,
		"rows":    out,
		"offset":  offset,
		"limit":   limit,
		"hasMore": hasMore,
	})
}
