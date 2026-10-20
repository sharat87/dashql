package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// A dashboard table may carry actions — sqlToTable(db`Title`, sql,
// {actions: {delete, update, "Mark as paid": sql}}) — each one write
// statement whose $names are columns of the table's result, filled from the
// row the viewer acted on. delete asks first, update opens a form, and any
// other key is a one-click button of that label. Everything else about a
// dashboard stays read-only: the code's db`Title` handle, /run. Only
// POST /api/dashboards/{id}/action writes, and only the statement the SAVED
// code declares — the client sends values, never SQL.

// maxActionRows bounds one bulk action: a page of the table, the most the view
// can select at once.
const maxActionRows = maxDashboardRows

var whereKeyword = regexp.MustCompile(`(?i)\bWHERE\b`)

// maxButtonLabel bounds a named action's label: it is a button on a row.
const maxButtonLabel = 40

// editFields is the edit form an update action implies: the $names before its
// first WHERE (the SET part) are the fields, prefilled from the row; the ones
// after identify the row and are not editable. nil without an update.
func editFields(update string) []string {
	if update == "" {
		return nil
	}
	set := update
	if loc := whereKeyword.FindStringIndex(maskSQL(update)); loc != nil {
		set = update[:loc[0]]
	}
	return parseParamNames(set)
}

// validateTableActions checks a table's actions without a database: each is a
// write statement, and each names its row. Columns and syntax are checked at
// save against the database (verifyTableActions).
func validateTableActions(w dashboardWidget) error {
	if w.Delete != "" {
		if !isWriteStatement(w.Delete) {
			return fmt.Errorf("the delete action must be one INSERT, UPDATE or DELETE statement")
		}
		if len(parseParamNames(w.Delete)) == 0 {
			return fmt.Errorf("the delete action must name its row with a $column, as in WHERE id = $id")
		}
	}
	if w.Update != "" {
		if !isWriteStatement(w.Update) {
			return fmt.Errorf("the update action must be one INSERT, UPDATE or DELETE statement")
		}
		edit := editFields(w.Update)
		if len(edit) == 0 {
			return fmt.Errorf("the update action must set at least one $column before its WHERE — those are the edit form's fields")
		}
		if len(parseParamNames(w.Update)) == len(edit) {
			return fmt.Errorf("the update action must name its row with a $column after WHERE, as in WHERE id = $id")
		}
	}
	for _, b := range w.Buttons {
		label := strings.TrimSpace(b.Label)
		switch {
		case label == "" || label != b.Label:
			return fmt.Errorf("the action %q needs a label without leading or trailing spaces — the key is the button's label", b.Label)
		case utf8.RuneCountInString(label) > maxButtonLabel:
			return fmt.Errorf("the action %q: a label is at most %d characters — it is a button on every row", b.Label, maxButtonLabel)
		case !isWriteStatement(b.SQL):
			return fmt.Errorf("the action %q must be one INSERT, UPDATE or DELETE statement", b.Label)
		case len(parseParamNames(b.SQL)) == 0:
			return fmt.Errorf("the action %q must name its row with a $column, as in WHERE id = $id", b.Label)
		}
	}
	return nil
}

// tableActions is every action a table declares, by the name /action takes:
// delete, update, and each button's label.
func tableActions(w dashboardWidget) []struct{ name, sql string } {
	out := []struct{ name, sql string }{}
	if w.Delete != "" {
		out = append(out, struct{ name, sql string }{"delete", w.Delete})
	}
	if w.Update != "" {
		out = append(out, struct{ name, sql string }{"update", w.Update})
	}
	for _, b := range w.Buttons {
		out = append(out, struct{ name, sql string }{b.Label, b.SQL})
	}
	return out
}

// verifyTableActions is the save-time check of a table's actions against its
// database, on the connection the table's own SQL was just Parsed on: every
// action $name must be a column of the table's result (that is where its
// value comes from), and every action must Parse.
func verifyTableActions(ctx context.Context, conn *pgx.Conn, w dashboardWidget) error {
	actions := tableActions(w)
	if len(actions) == 0 {
		return nil
	}
	sd, err := conn.PgConn().Prepare(ctx, "", positionalSQL(w.SQL, parseParamNames(w.SQL)), nil)
	if err != nil {
		return err
	}
	columns := map[string]bool{}
	for _, f := range sd.Fields {
		columns[f.Name] = true
	}
	for _, a := range actions {
		for _, n := range parseParamNames(a.sql) {
			if !columns[n] {
				return &databaseTitleError{fmt.Sprintf("the %q action's $%s is not a column of the table's SQL — an action's $names are filled from the row, so select it (changing the SELECT and the action together? make both edits in one change)", a.name, n)}
			}
		}
		if _, err := inferParams(ctx, conn, a.sql); err != nil {
			return &databaseTitleError{fmt.Sprintf("the %q action: %s", a.name, userQueryError(err))}
		}
	}
	return nil
}

// actionRequest is the body of POST /api/dashboards/{id}/action: which table,
// which action ("delete", "update", or a button's label), and the rows to
// apply it to — each a column → value object as the table showed it (for
// update, with the edited fields replaced). Update takes exactly one row;
// delete and a button up to maxActionRows.
type actionRequest struct {
	Widget string           `json:"widget"`
	Action string           `json:"action"`
	Rows   []map[string]any `json:"rows"`
}

// dashboardAction handles POST /api/dashboards/{id}/action. The statement is
// the one the saved code declares for that table (re-evaluated, like /run);
// each row binds its $names and runs, all in one transaction, and each must
// affect exactly one row — otherwise nothing is changed. That guard is what
// keeps a key that is not unique (or a row already gone) from quietly
// changing the wrong amount.
func (s *Server) dashboardAction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := idFromPath(w, r, "/api/dashboards/")
	if !ok {
		return
	}
	var req actionRequest
	// UseNumber keeps a numeric key exactly as sent (no float64 round trip).
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	switch {
	case req.Action == "":
		writeJSONError(w, http.StatusBadRequest, "action is required")
		return
	case len(req.Rows) == 0:
		writeJSONError(w, http.StatusBadRequest, "rows is required")
		return
	case req.Action == "update" && len(req.Rows) != 1:
		writeJSONError(w, http.StatusBadRequest, "update takes exactly one row")
		return
	case len(req.Rows) > maxActionRows:
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("at most %d rows per action", maxActionRows))
		return
	}

	t, ok := s.openDashboardTable(w, r, id, req.Widget)
	if !ok {
		return
	}
	conn := t.conn
	defer conn.Close(ctx)

	stmt := ""
	for _, a := range tableActions(t.widget) {
		if a.name == req.Action {
			stmt = a.sql
		}
	}
	if stmt == "" {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("widget %d has no %q action", t.index, req.Action))
		return
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		writeRunErr(w, err)
		return
	}
	defer tx.Rollback(ctx) // no-op after a successful Commit

	names := parseParamNames(stmt)
	for i, row := range req.Rows {
		binds := map[string]any{}
		for _, n := range names {
			v, err := actionBindValue(row[n])
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("row %d, $%s: %s", i+1, n, err))
				return
			}
			if v != nil {
				binds[n] = *v
			}
		}
		sql, args := buildBoundSQL(stmt, binds, names)
		tag, err := tx.Exec(ctx, sql, args...)
		if err != nil {
			writeRunErr(w, err)
			return
		}
		if n := tag.RowsAffected(); n != 1 {
			writeJSONError(w, http.StatusConflict, fmt.Sprintf("row %d matched %d rows in the database, not 1 — nothing was changed", i+1, n))
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		writeRunErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"affected": len(req.Rows)})
}

// actionBindValue renders one row value as the text Postgres coerces at bind,
// like bindParams does for the view's params: nil is unbound (SQL NULL), a
// number keeps its exact digits, and an object or array (a json column) is
// sent as JSON.
func actionBindValue(v any) (*string, error) {
	var s string
	switch v := v.(type) {
	case nil:
		return nil, nil
	case string:
		s = v
	case json.Number:
		s = v.String()
	case bool:
		s = strconv.FormatBool(v)
	default:
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			return nil, err
		}
		s = string(bytes.TrimRight(buf.Bytes(), "\n"))
	}
	return &s, nil
}
