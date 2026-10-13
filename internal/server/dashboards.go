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
)

// Dashboard is a browsable SELECT against one of the owner's databases, named
// in its code (sqlToTable(db`Title`, sql)) — there is no database column. It
// has no `name` (routing uses the numeric id) and no API key — it is never
// exposed through the public API endpoint. Databases lists the titles the
// code references, from dashboard_databases.
type Dashboard struct {
	ID          int64       `json:"id"`
	Title       string      `json:"title"`
	Description string      `json:"description"`
	Databases   []string    `json:"databases"`
	Code        string      `json:"code,omitempty"` // only in single-dashboard responses
	Params      []BindParam `json:"params,omitempty"`
	// Widgets is what the code describes, in order — the view page's layout.
	// Only in the GET of one dashboard, derived by evaluating Code.
	Widgets []dashboardWidget `json:"widgets,omitempty"`
	// EvalError is why Widgets is missing from that GET: the saved code did
	// not evaluate just now (an API it fetches is down, a database is
	// unreachable, it timed out). The row is still answered, so the page can
	// open and the code can be fixed.
	EvalError string    `json:"evalError,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// dashboardListRow is the lightweight row shape used by list queries (no code
// body).
type dashboardListRow struct {
	ID          int64     `json:"id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Databases   []string  `json:"databases"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// dashboardDatabasesSQL is the correlated subquery that lists a dashboard's
// database titles, for the row shapes above. `d` is the dashboards alias.
const dashboardDatabasesSQL = `(SELECT coalesce(array_agg(db.title ORDER BY db.title), '{}')
		 FROM dashboard_databases dd JOIN databases db ON db.id = dd.database_id
		 WHERE dd.dashboard_id = d.id)`

// runRequest is the body of POST /api/dashboards/{id}/run.
//
//	{
//	  "widget": "3f9a1c0b7d2e",                         // the table's id, from the dashboard's widgets
//	  "params": {...flat param values as before...},   // optional → {}
//	  "sort":   { "col": 3, "dir": "asc"|"desc" },      // optional; col 1-based
//	  "limit":  100,                                    // optional; default maxDashboardRows
//	  "offset": 0                                       // optional; default 0
//	}
//
// One run is one table: a dashboard with several tables is run once per
// table, each with its own sort and page. Params are shared — every table
// binds the ones its SQL uses.
type runRequest struct {
	Widget string         `json:"widget"` // the table's id, from the dashboard's widgets
	Params map[string]any `json:"params"` // may be omitted/null → {}
	Sort   *sortSpec      `json:"sort"`
	Limit  *int           `json:"limit"`
	Offset *int           `json:"offset"`
}

// validate checks the paging/sort bounds that are knowable before the query
// runs. The maximum page size is maxDashboardRows. It deliberately does NOT
// check sort.col against the result column count — that can't be known until
// the query runs, so Postgres itself errors (`ORDER BY position N is not in
// select list`) and surfaces via writeRunErr.
func (r *runRequest) validate() error {
	if err := r.Sort.validate(); err != nil {
		return err
	}
	if r.Limit != nil {
		if *r.Limit < 1 || *r.Limit > maxDashboardRows {
			return fmt.Errorf("limit must be between 1 and %d", maxDashboardRows)
		}
	}
	if r.Offset != nil && *r.Offset < 0 {
		return fmt.Errorf("offset must be >= 0")
	}
	return nil
}

// --- persistence -----------------------------------------------------------

// fetchDashboard loads a dashboard row, scoped to the owning user. A dashboard
// that exists but belongs to another user is indistinguishable from a missing
// one (errNotFound) — both 404. It reads the row and nothing else: the code
// is not run, so a dashboard whose code currently fails is still readable —
// which is what lets it be fixed. Params is the inference cached at save.
func (s *Server) fetchDashboard(ctx context.Context, userID, id int64) (*Dashboard, error) {
	var d Dashboard
	var stored qParamsJSON
	err := s.db.QueryRow(ctx, `
		SELECT d.id, d.title, d.description, d.code, d.params, d.updated_at,
		       `+dashboardDatabasesSQL+`
		FROM dashboards d WHERE d.id = $1 AND d.user_id = $2
	`, id, userID).Scan(
		&d.ID, &d.Title, &d.Description, &d.Code,
		&stored, &d.UpdatedAt, &d.Databases,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	d.Params = []BindParam(stored)
	return &d, nil
}

// evaluateDashboard runs d's code — the one evaluation a request makes — and
// fills in what only an evaluation knows: Widgets, and Params as the tables
// returned just now name them (names are a pure function of that SQL; types
// are the cached inference, joined by name, default "text").
func (s *Server) evaluateDashboard(ctx context.Context, userID int64, d *Dashboard) (dashboardScriptResult, error) {
	res, err := s.evalDashboard(ctx, userID, d.Code)
	if err != nil {
		return res, err
	}
	d.Params = paramsForTables(res.tableSQLs(), d.Params)
	d.Widgets = res.Widgets
	return res, nil
}

// fetchEvaluatedDashboard is a dashboard as the view page shows it: the row,
// evaluated. A failed evaluation is not an error here — it is the dashboard's
// state, reported in EvalError.
func (s *Server) fetchEvaluatedDashboard(ctx context.Context, userID, id int64) (*Dashboard, error) {
	d, err := s.fetchDashboard(ctx, userID, id)
	if err != nil {
		return nil, err
	}
	if _, err := s.evaluateDashboard(ctx, userID, d); err != nil {
		d.EvalError = err.Error()
	}
	return d, nil
}

// openTable is one table of a saved dashboard, opened for a request: the
// row, the table as the code describes it right now, and a connection to the
// database it names.
type openTable struct {
	dashboard *Dashboard
	index     int // the table's position among the widgets
	widget    dashboardWidget
	conn      *pgx.Conn
}

// openDashboardTable is how /run, /export and /action all begin: load the
// user's dashboard, evaluate its saved code once, find the table by its
// widget id (a stale id is the 412 that makes the page refetch) and connect
// to its database. It answers the error itself; on ok the caller closes
// conn.
func (s *Server) openDashboardTable(w http.ResponseWriter, r *http.Request, id int64, widgetID string) (*openTable, bool) {
	ctx, uid := r.Context(), currentUser(r).ID
	d, err := s.fetchDashboard(ctx, uid, id)
	if err != nil {
		writeErr(w, err)
		return nil, false
	}
	res, err := s.evaluateDashboard(ctx, uid, d)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return nil, false
	}
	index, widget, err := res.tableByID(widgetID)
	if err != nil {
		writeWidgetErr(w, err)
		return nil, false
	}
	conn, err := s.connectWidgetDatabase(ctx, uid, widget)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return nil, false
	}
	return &openTable{dashboard: d, index: index, widget: widget, conn: conn}, true
}

// paramsForTables is joinParamTypes over every table's SQL: the union of
// their $names in first-seen order, each typed from the stored inference.
func paramsForTables(sqls []string, stored []BindParam) []BindParam {
	out := []BindParam{}
	seen := map[string]bool{}
	for _, sql := range sqls {
		for _, p := range joinParamTypes(sql, stored) {
			if seen[p.Name] {
				continue
			}
			seen[p.Name] = true
			out = append(out, p)
		}
	}
	return out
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
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// routeDashboardDetail handles /api/dashboards/{id} plus its sub-resources
// (run, export, action). Sub-paths are matched by suffix.
func (s *Server) routeDashboardDetail(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/run") && r.Method == http.MethodPost:
		s.runDashboard(w, r)
	case strings.HasSuffix(r.URL.Path, "/export") && r.Method == http.MethodPost:
		s.exportDashboard(w, r)
	case strings.HasSuffix(r.URL.Path, "/action") && r.Method == http.MethodPost:
		s.dashboardAction(w, r)
	default:
		switch r.Method {
		case http.MethodGet:
			s.getDashboard(w, r)
		case http.MethodPut:
			s.updateDashboard(w, r)
		case http.MethodDelete:
			s.deleteDashboard(w, r)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	}
}

// listDashboards handles GET /api/dashboards.
func (s *Server) listDashboards(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(), `
		SELECT d.id, d.title, d.description, d.updated_at, `+dashboardDatabasesSQL+`
		FROM dashboards d WHERE d.user_id = $1 ORDER BY lower(d.title)
	`, currentUser(r).ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rows.Close()

	list := []dashboardListRow{}
	for rows.Next() {
		var d dashboardListRow
		if err := rows.Scan(&d.ID, &d.Title, &d.Description, &d.UpdatedAt, &d.Databases); err != nil {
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
	var spec struct {
		Title       string `json:"title"`
		Description string `json:"description"`
		Code        string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	d := Dashboard{Title: spec.Title, Description: spec.Description, Code: spec.Code}
	if err := validateDashboardSpec(&d); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	uid := currentUser(r).ID
	res, err := s.evalDashboard(r.Context(), uid, d.Code)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Params: names are a pure function of the table SQL returned by the
	// dashboard code; types are inferred from the named database's schema.
	// The inference (Parse) IS the verification — a syntax/column/table error
	// fails the save here with the Postgres message. Resolving the title is
	// scoped to the user, so a dashboard can never reach another user's
	// database, and an unknown title fails the save too.
	params, err := s.inferParamsForWidgets(r.Context(), uid, res)
	if err != nil {
		writeInferErr(w, err)
		return
	}
	d.Params = params

	if err := s.createDashboardRow(r.Context(), uid, &d); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"dashboard": d})
}

// createDashboardRow inserts a brand-new dashboard and sets d.ID to the new id.
// Unlike the manual createDashboard endpoint it skips spec validation: the agent
// is allowed to persist a dashboard incrementally as it builds it up (a title
// here, the SQL next), rather than requiring a complete valid spec up front.
// The dashboard is owned by userID (the session user driving the agent). The
// row and its dashboard_databases links are written in one transaction, and
// d.Databases is refreshed from the links.
func (s *Server) createDashboardRow(ctx context.Context, userID int64, d *Dashboard) error {
	return s.saveDashboardRow(ctx, userID, d, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			INSERT INTO dashboards (title, description, code, params, user_id)
			VALUES ($1, $2, $3, $4, $5)
			RETURNING id, updated_at
		`, d.Title, d.Description, d.Code, qParamsJSON(d.Params), userID,
		).Scan(&d.ID, &d.UpdatedAt)
	})
}

// updateDashboardRow persists the full current state of an existing dashboard
// after an agent tool call, bypassing spec validation for the same incremental
// reason as createDashboardRow. The WHERE user_id clause scopes the update to
// the owning user, so a cross-user id affects nothing.
func (s *Server) updateDashboardRow(ctx context.Context, userID int64, d *Dashboard) error {
	return s.saveDashboardRow(ctx, userID, d, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			UPDATE dashboards
			SET title = $1, description = $2, code = $3, params = $4
			WHERE id = $5 AND user_id = $6
			RETURNING updated_at
		`, d.Title, d.Description, d.Code, qParamsJSON(d.Params), d.ID, userID,
		).Scan(&d.UpdatedAt)
	})
}

// saveDashboardRow runs one write of the dashboards row and, in the same
// transaction, re-derives dashboard_databases from the code and reloads
// d.Databases from it. Every path that writes a dashboard goes through here,
// so the links never drift from the code.
func (s *Server) saveDashboardRow(ctx context.Context, userID int64, d *Dashboard, write func(tx pgx.Tx) error) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := write(tx); err != nil {
		return err
	}
	if err := syncCodeLinks(ctx, tx, dashboardCode, userID, d.ID, d.Code); err != nil {
		return err
	}
	if err := recordCodeVersion(ctx, tx, "dashboard", d.ID, d.Code); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `
		SELECT coalesce(array_agg(db.title ORDER BY db.title), '{}')
		FROM dashboard_databases dd JOIN databases db ON db.id = dd.database_id
		WHERE dd.dashboard_id = $1
	`, d.ID).Scan(&d.Databases); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// getDashboard handles GET /api/dashboards/{id}: the row, evaluated — with
// `widgets`, or `evalError` when the saved code does not evaluate.
func (s *Server) getDashboard(w http.ResponseWriter, r *http.Request) {
	id, ok := idFromPath(w, r, "/api/dashboards/")
	if !ok {
		return
	}
	d, err := s.fetchEvaluatedDashboard(r.Context(), currentUser(r).ID, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"dashboard": d})
}

// updateDashboard handles PUT /api/dashboards/{id}.
func (s *Server) updateDashboard(w http.ResponseWriter, r *http.Request) {
	id, ok := idFromPath(w, r, "/api/dashboards/")
	if !ok {
		return
	}
	uid := currentUser(r).ID
	d, err := s.fetchDashboard(r.Context(), uid, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in Dashboard
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateDashboardSpec(&in); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	d.Title = in.Title
	d.Description = in.Description
	d.Code = in.Code
	res, err := s.evalDashboard(r.Context(), uid, d.Code)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Params: names are a pure function of the table SQL returned by the new
	// dashboard code; types are re-inferred from the named database's schema.
	// The inference (Parse) IS the verification — a syntax/column/table error
	// fails the save here with the Postgres message, as does a title that is
	// not one of the user's databases.
	params, err := s.inferParamsForWidgets(r.Context(), uid, res)
	if err != nil {
		writeInferErr(w, err)
		return
	}
	d.Params = params

	if err := s.updateDashboardRow(r.Context(), uid, d); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"dashboard": d})
}

// deleteDashboard handles DELETE /api/dashboards/{id}.
func (s *Server) deleteDashboard(w http.ResponseWriter, r *http.Request) {
	id, ok := idFromPath(w, r, "/api/dashboards/")
	if !ok {
		return
	}
	tag, err := s.db.Exec(r.Context(), `DELETE FROM dashboards WHERE id = $1 AND user_id = $2`, id, currentUser(r).ID)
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

// maxExactCount is the largest total a dashboard run reports exactly — beyond
// it the client shows "N+" ("Showing 50 of 500+"). The count query stops after
// maxExactCount+1 rows (see wrapForCount), so keeping the exact total is cheap
// up to this many rows and capped past it, instead of a full COUNT(*) over a
// potentially huge result set.
const maxExactCount = 500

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

// inferParamsForDB infers the param types for `sql` against the configured
// database `dbID` by preparing it (Parse + Describe) and reading the parameter
// OIDs. The Parse IS the query's verification — a syntax error, a bad column,
// a missing table all fail here — so callers treat a non-nil error as a failed
// save. A connection failure to the target database also fails: if the SQL
// can't be verified against its target, it can't be saved. (runDashboard
// remains the read-only runtime boundary that catches writes/locks the Parse
// can't; isWriteStatement catches the obvious first-keyword writes cheaply.)
// The fetch is user-scoped, so a dashboard/api can only be saved against a
// database the user owns — a cross-user id fails as "not found".
func (s *Server) inferParamsForDB(ctx context.Context, userID, dbID int64, sql string) ([]BindParam, error) {
	conn, err := s.connectDatabase(ctx, userID, dbID)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)
	return inferParams(ctx, conn, sql)
}

// inferParamsForWidgets is inferParamsForDB over every table widget of an
// evaluated dashboard: each table's database is the title its code named,
// resolved among the user's own (an unknown title is a databaseTitleError,
// which handlers surface as a 400), and its SQL is Parsed there. The result
// is the union of the tables' params in first-seen order; a name two tables
// type differently is an error, since the view has one input per name.
func (s *Server) inferParamsForWidgets(ctx context.Context, userID int64, res dashboardScriptResult) ([]BindParam, error) {
	out := []BindParam{}
	typeOf := map[string]string{}
	for i, w := range res.Widgets {
		if w.Type != "table" {
			continue
		}
		ps, err := s.verifyTableWidget(ctx, userID, w)
		if err != nil {
			return nil, fmt.Errorf("widget %d: %w", i, err)
		}
		for _, p := range ps {
			if t, seen := typeOf[p.Name]; seen {
				if t != p.Type {
					return nil, &databaseTitleError{fmt.Sprintf("param $%s is %s in one table and %s in another; a dashboard's params share one input each", p.Name, t, p.Type)}
				}
				continue
			}
			typeOf[p.Name] = p.Type
			out = append(out, p)
		}
	}
	return out, nil
}

// verifyTableWidget Parses one table widget's SQL — and its actions, if any —
// against the database it names, returning the SQL's inferred params.
func (s *Server) verifyTableWidget(ctx context.Context, userID int64, w dashboardWidget) ([]BindParam, error) {
	conn, err := s.connectWidgetDatabase(ctx, userID, w)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)
	ps, err := inferParams(ctx, conn, w.SQL)
	if err != nil {
		return nil, err
	}
	if err := verifyTableActions(ctx, conn, w); err != nil {
		return nil, err
	}
	return ps, nil
}

// connectWidgetDatabase opens the database a dashboard widget named, resolved
// among the user's own. The caller closes the connection.
func (s *Server) connectWidgetDatabase(ctx context.Context, userID int64, w dashboardWidget) (*pgx.Conn, error) {
	id, err := scriptDBProvider{s: s, userID: userID}.resolve(ctx, w.DB)
	if err != nil {
		return nil, err
	}
	return s.connectDatabase(ctx, userID, id)
}

// runDashboard handles POST /api/dashboards/{id}/run — one table of the saved
// dashboard (see runRequest), run with the supplied bind params and ordered
// and paged server-side. The table's SQL is wrapped as a derived table and
// ORDER BY (by column ordinal) + LIMIT/OFFSET are appended to the OUTER
// query — no SQL parsing. Response:
//
//	{ "columns": [...], "types": [...], "rows": [...],
//	  "offset": <effective offset>, "limit": <effective limit>,
//	  "hasMore": true|false, "total": <bounded count>,
//	  "totalExact": true|false }
func (s *Server) runDashboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := idFromPath(w, r, "/api/dashboards/")
	if !ok {
		return
	}
	var req runRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := req.validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Params == nil {
		req.Params = map[string]any{}
	}

	t, ok := s.openDashboardTable(w, r, id, req.Widget)
	if !ok {
		return
	}
	defer t.conn.Close(ctx)

	params := joinParamTypes(t.widget.SQL, t.dashboard.Params)
	binds := bindParams(params, req.Params)
	resp, err := runPagedQuery(ctx, t.conn, t.widget.SQL, params, binds, &req)
	if err != nil {
		writeRunErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// runPagedQuery runs a (read-only) SQL template on an already-connected
// database, binding the flattened param values and paging/ordering the result
// server-side. It is the shared runtime for the view page's runs and the
// agent's run_dashboard: the SQL and param specs come from the caller, so the
// two stay in lockstep. Connection management (and its error mapping) stays
// with the caller.
//
// The query runs in a read-only transaction so it can never write to or lock
// rows on the target database — even if a SQL body slips past the
// validation-time guardrail (a data-modifying CTE, a side-effecting function,
// `SELECT ... FOR UPDATE`, …). Postgres refuses any non-read-only operation in
// this mode.
//
// The total is free on a single page (the whole result set is already fetched)
// and only costs a second, bounded COUNT(*) when there is a next page — so
// single-page dashboards make exactly one query.
func runPagedQuery(
	ctx context.Context,
	conn *pgx.Conn,
	sqlTpl string,
	paramSpec []BindParam,
	binds map[string]any,
	req *runRequest,
) (map[string]any, error) {
	limit := maxDashboardRows
	if req.Limit != nil {
		limit = *req.Limit
	}
	offset := 0
	if req.Offset != nil {
		offset = *req.Offset
	}

	innerSQL, args := buildBoundSQL(sqlTpl, binds, orderOf(paramSpec))
	nargs := len(args)

	bg, err := conn.BeginTx(ctx, pgx.TxOptions{
		AccessMode: pgx.ReadOnly,
		IsoLevel:   pgx.RepeatableRead,
	})
	if err != nil {
		return nil, err
	}
	defer bg.Rollback(ctx) // no-op after a successful Commit; safety net otherwise

	pageSQL, extra := wrapForPage(innerSQL, nargs, req.Sort, limit, offset)
	pageArgs := make([]any, 0, nargs+len(extra))
	pageArgs = append(pageArgs, args...)
	pageArgs = append(pageArgs, extra...)

	rows, err := bg.Query(ctx, pageSQL, pageArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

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
			return nil, err
		}
		out = append(out, vals)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// pgx requires the result set to be closed before the connection can be
	// used again — a Commit on a busy connection would fail with "conn busy".
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// The total: on the first page with no next page the whole result set is
	// already here, so the count is free (no second query — the common case).
	// Only multi-page results pay for a bounded COUNT(*) (up to
	// maxExactCount+1 rows), and it runs after the rows are fetched, in the
	// same repeatable-read transaction so the two can never disagree.
	total := offset + len(out)
	totalExact := true
	if hasMore {
		total, totalExact, err = queryTotal(ctx, bg, innerSQL, args, nargs)
		if err != nil {
			return nil, err
		}
	}

	if err := bg.Commit(ctx); err != nil {
		return nil, err
	}

	return map[string]any{
		"columns":    columnNames,
		"types":      columnTypes,
		"rows":       out,
		"offset":     offset,
		"limit":      limit,
		"hasMore":    hasMore,
		"total":      total,
		"totalExact": totalExact,
	}, nil
}

// queryTotal returns the (bounded) row count of the bound SQL as it would run
// for paging — the same inner derived table, counted up to maxExactCount+1
// rows then stopped. `exact` is true when the count was not clipped, i.e. the
// result set genuinely has `n` (≤ maxExactCount) rows; when it clips, `n` is
// maxExactCount and the client renders it as "maxExactCount+".
func queryTotal(
	ctx context.Context,
	bg pgx.Tx,
	innerSQL string,
	args []any,
	nargs int,
) (n int, exact bool, err error) {
	countSQL, extra := wrapForCount(innerSQL, nargs, maxExactCount)
	countArgs := make([]any, 0, nargs+len(extra))
	countArgs = append(countArgs, args...)
	countArgs = append(countArgs, extra...)

	var count int64
	if err := bg.QueryRow(ctx, countSQL, countArgs...).Scan(&count); err != nil {
		return 0, false, err
	}
	if count > maxExactCount {
		return maxExactCount, false, nil
	}
	return int(count), true, nil
}
