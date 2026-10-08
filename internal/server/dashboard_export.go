package server

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// maxExportRows is the most rows one CSV export of a dashboard table may
// hold. An export is complete or refused, never cut short: a table with more
// rows than this is a 400 asking for a narrower query (params), checked by a
// bounded count before any row is written. Rows are streamed as they are
// read, so this caps how long one export can hold a database connection, not
// our memory.
const maxExportRows = 100000

// exportRequest is the body of POST /api/dashboards/{id}/export: the table to
// export (index into the widgets, like /run), the shared param values, and
// the sort the table is shown with. No paging — the export is every row.
type exportRequest struct {
	Widget int            `json:"widget"`
	Params map[string]any `json:"params"`
	Sort   *sortSpec      `json:"sort"`
}

// exportDashboard handles POST /api/dashboards/{id}/export — one SQL table of
// the saved dashboard as a CSV attachment. It is /run without the page: the
// same read-only transaction, param binding and sort, every row up to
// maxExportRows. Every failure before the first byte of CSV is a JSON error
// like the rest of /api/*; the success body is text/csv. A failure mid-stream
// aborts the connection, so the client sees a failed download rather than a
// file that looks complete but isn't.
func (s *Server) exportDashboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(r.URL.Path, "/api/dashboards/")
	if !ok {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	uid := currentUser(r).ID
	d, err := s.fetchDashboard(ctx, uid, id)
	if err != nil {
		writeErr(w, err)
		return
	}

	var req exportRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := (&runRequest{Sort: req.Sort}).validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Params == nil {
		req.Params = map[string]any{}
	}

	res, err := s.evalDashboard(ctx, uid, d.Code)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	widget, err := res.tableWidget(req.Widget)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	params := joinParamTypes(widget.SQL, d.Params)
	binds := bindParams(params, req.Params)

	conn, err := s.connectWidgetDatabase(ctx, uid, widget)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	defer conn.Close(ctx)

	innerSQL, args := buildBoundSQL(widget.SQL, binds, orderOf(params))
	nargs := len(args)

	tx, err := conn.BeginTx(ctx, pgx.TxOptions{
		AccessMode: pgx.ReadOnly,
		IsoLevel:   pgx.RepeatableRead,
	})
	if err != nil {
		writeRunErr(w, err)
		return
	}
	defer tx.Rollback(ctx) // read-only: nothing to commit

	// Refuse an export that would not fit before writing anything. The count
	// stops at maxExportRows+1 rows, and runs in the same repeatable-read
	// transaction as the rows, so the two can't disagree.
	countSQL, extra := wrapForCount(innerSQL, nargs, maxExportRows)
	var count int64
	if err := tx.QueryRow(ctx, countSQL, append(append([]any{}, args...), extra...)...).Scan(&count); err != nil {
		writeRunErr(w, err)
		return
	}
	if count > maxExportRows {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf(
			"this table has more than %d rows, the most one export holds; narrow it with the dashboard's params", maxExportRows))
		return
	}

	rowsSQL, extra := wrapForPage(innerSQL, nargs, req.Sort, maxExportRows, 0)
	rows, err := tx.Query(ctx, rowsSQL, append(append([]any{}, args...), extra...)...)
	if err != nil {
		writeRunErr(w, err)
		return
	}
	defer rows.Close()

	// The first row is read before the response starts, so an error the
	// query only reports on its first fetch is still a JSON 400.
	first := rows.Next()
	if err := rows.Err(); err != nil {
		writeRunErr(w, err)
		return
	}

	cols := rows.FieldDescriptions()
	header := make([]string, len(cols))
	for i, c := range cols {
		header[i] = string(c.Name)
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+exportFilename(d.Title, req.Widget)+`"`)
	w.WriteHeader(http.StatusOK)
	cw := csv.NewWriter(w)
	cw.UseCRLF = true // RFC 4180, like the view's own CSV of a data table
	abort := func(err error) {
		log.Printf("dashboard %d export: %v", id, err)
		panic(http.ErrAbortHandler)
	}
	if err := cw.Write(header); err != nil {
		abort(err)
	}
	record := make([]string, len(cols))
	for ok := first; ok; ok = rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			abort(err)
		}
		for i, v := range vals {
			record[i] = csvCell(v, cols[i].DataTypeOID)
		}
		if err := cw.Write(record); err != nil {
			abort(err)
		}
	}
	if err := rows.Err(); err != nil {
		abort(err)
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		abort(err)
	}
}

// exportFilename is the attachment's name: the dashboard title as a slug (the
// way the client builds its URLs) and the widget's index, so two tables of
// one dashboard never download over each other.
func exportFilename(title string, widget int) string {
	var sb strings.Builder
	dash := false
	for _, c := range strings.ToLower(strings.TrimSpace(title)) {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			sb.WriteRune(c)
			dash = false
		} else if !dash && sb.Len() > 0 {
			sb.WriteByte('-')
			dash = true
		}
	}
	slug := strings.TrimRight(sb.String(), "-")
	if len(slug) > 60 {
		slug = strings.TrimRight(slug[:60], "-")
	}
	if slug == "" {
		slug = "dashboard"
	}
	return slug + "-" + strconv.Itoa(widget) + ".csv"
}

// csvCell renders one value as CSV text. NULL is the empty cell. Dates and
// times are written as the database means them — a date as a date, a
// timestamp without zone as its wall-clock value, a timestamptz as RFC 3339
// in UTC. Anything else is written as its JSON form (what /run sends the
// view), unquoted when that is a string.
func csvCell(v any, oid uint32) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []byte:
		return string(x)
	case bool:
		return strconv.FormatBool(x)
	case [16]byte: // uuid
		return fmt.Sprintf("%x-%x-%x-%x-%x", x[0:4], x[4:6], x[6:8], x[8:10], x[10:16])
	case time.Time:
		switch oid {
		case pgDateOID:
			return x.Format("2006-01-02")
		case pgTimestamp:
			return x.Format("2006-01-02 15:04:05.999999")
		default:
			return x.UTC().Format(time.RFC3339Nano)
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	var s string
	if len(b) > 0 && b[0] == '"' && json.Unmarshal(b, &s) == nil {
		return s
	}
	return string(b)
}
