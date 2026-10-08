package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	// consoleMaxRows caps the rows the SQL console returns for a result set;
	// past it the response says `truncated`.
	consoleMaxRows = 1000
	// consoleMaxCell bounds one cell in the console's response, so a giant
	// jsonb or text value can't make one response megabytes per row.
	consoleMaxCell = 10000
)

// queryDatabase handles POST /api/databases/{id}/query `{sql}` — the database
// page's SQL console. The owner runs SQL they typed against their own
// database, like any DB client: any statements (DDL and DML included), one
// transaction, executeSQLTimeout, through the same runDatabaseSQL that the
// agent's execute_sql uses. The response is the LAST statement's result:
//
//	{ "columns": [...], "rows": [[...]], "truncated": bool,
//	  "command": "INSERT 0 2", "rowsAffected": 2, "statements": 3 }
//
// `columns` is empty for a statement that returns no rows. Cells are
// Postgres's text form (null for NULL). A failure — the SQL's own error, a
// timeout, a database that can't be reached — is a 400 with the message, and
// nothing it did is kept; another user's database id is a 404.
func (s *Server) queryDatabase(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/databases/")
	if !ok {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	var body struct {
		SQL string `json:"sql"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	stmts, err := s.runDatabaseSQL(r.Context(), currentUser(r).ID, id, body.SQL, consoleMaxRows, consoleMaxCell)
	if err != nil {
		var ie *sqlInputError
		var pgErr *pgconn.PgError
		var ce *pgconn.ConnectError
		switch {
		case errors.As(err, &ie):
			writeJSONError(w, http.StatusBadRequest, ie.msg)
		case errors.As(err, &pgErr):
			writeJSONError(w, http.StatusBadRequest, pgErr.Message)
		case errors.As(err, &ce):
			writeJSONError(w, http.StatusBadRequest, err.Error())
		default:
			writeErr(w, err)
		}
		return
	}
	last := sqlStatementResult{Columns: []string{}, Rows: [][]any{}}
	if len(stmts) > 0 {
		last = stmts[len(stmts)-1]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"columns":      last.Columns,
		"rows":         last.Rows,
		"truncated":    last.Truncated,
		"command":      last.Command,
		"rowsAffected": last.RowsAffected,
		"statements":   len(stmts),
	})
}
