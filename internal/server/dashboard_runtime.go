package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"dashql/internal/jsrun"
)

// A dashboard's code runs in the scripts' sandbox (internal/jsrun): async
// main(), fetch, sleep, console, and db`Title` — here read-only — all under
// dashboardEvalLimits. main() returns the widgets; tables by SQL are still
// executed by the server afterwards, but code may also fetch or query and
// return finished rows itself (rowsToTable).

// dashboardEvalLimits bound one evaluation of a dashboard's code. Tighter
// than a script's: this runs on every view (and on save, and when the agent
// verifies an edit), so it must stay interactive.
var dashboardEvalLimits = jsrun.Limits{
	Timeout:          30 * time.Second,
	RequestTimeout:   10 * time.Second,
	MaxResponseBytes: 10 << 20,
	MaxLogBytes:      64 << 10,
}

// dashboardDataMaxRows caps a rowsToTable widget (enforced in the prelude,
// mirrored here for hand-built widgets): a dashboard view is a page, not an
// export.
const dashboardDataMaxRows = 1000

// dashboardWidget is one block of a dashboard, as its code describes it: a
// table backed by SQL, run against the database the code named by title
// (sqlToTable(db`Title`, sql, options?)); a block of markdown
// (markdown(text)); or rows the code computed itself (rowsToTable(rows)).
//
// A table's actions are write statements the view page runs against one of
// its rows (dashboard_actions.go): Delete gives each row a delete button and a
// checkbox for bulk delete, Update an edit form. Edit is derived, never
// authored — the $names of Update's SET part (editFields), which the form
// shows prefilled from the row.
type dashboardWidget struct {
	Type    string   `json:"type"`
	DB      string   `json:"db,omitempty"`
	SQL     string   `json:"sql,omitempty"`
	Delete  string   `json:"delete,omitempty"`
	Update  string   `json:"update,omitempty"`
	Edit    []string `json:"edit,omitempty"`
	Text    string   `json:"text,omitempty"`
	Columns []string `json:"columns,omitempty"`
	Rows    [][]any  `json:"rows,omitempty"`
}

// dashboardScriptResult is the normalized outcome of evaluating a dashboard's
// JS source: the widgets main() returned, in order. main() may return one
// widget or an array of them; either way this is the array.
type dashboardScriptResult struct {
	Widgets []dashboardWidget
}

// tableWidget returns the widget at index i, which must be a table — the
// shape run and preview need.
func (r dashboardScriptResult) tableWidget(i int) (dashboardWidget, error) {
	if i < 0 || i >= len(r.Widgets) {
		return dashboardWidget{}, fmt.Errorf("widget %d does not exist (the dashboard has %d)", i, len(r.Widgets))
	}
	if r.Widgets[i].Type != "table" {
		return dashboardWidget{}, fmt.Errorf("widget %d is a %s, not a table", i, r.Widgets[i].Type)
	}
	return r.Widgets[i], nil
}

// tableSQLs returns the SQL of every table widget, in order.
func (r dashboardScriptResult) tableSQLs() []string {
	var out []string
	for _, w := range r.Widgets {
		if w.Type == "table" {
			out = append(out, w.SQL)
		}
	}
	return out
}

// evalDashboard runs one dashboard's code server-side, as its owner, and
// returns the widgets it described. The code runs in the scripts' sandbox
// (fetch and read-only db access included) under dashboardEvalLimits; the
// prelude defines the widget constructors and the trailer returns main()'s
// value, awaited. There is no normalization or repair: if the code does not
// compile, throws, or does not return valid widgets, the dashboard fails to
// load with a clear error.
func (s *Server) evalDashboard(ctx context.Context, userID int64, code string) (dashboardScriptResult, error) {
	if strings.TrimSpace(code) == "" {
		return dashboardScriptResult{}, fmt.Errorf("code is required")
	}
	src := dashboardPrelude() + "\n" + code + `
if (typeof main !== "function") throw new Error("dashboard code must define function main()")
return await main()
`
	res := jsrun.Run(ctx, src, jsrun.Options{
		Limits: dashboardEvalLimits,
		DB:     dashboardDBProvider{s: s, userID: userID},
	})
	if res.Err != nil {
		return dashboardScriptResult{}, res.Err
	}

	bs, err := json.Marshal(res.Value)
	if err != nil {
		return dashboardScriptResult{}, fmt.Errorf("dashboard main() must return a serializable widget or array of widgets")
	}
	var widgets []dashboardWidget
	if _, isArray := res.Value.([]any); isArray {
		if err := json.Unmarshal(bs, &widgets); err != nil {
			return dashboardScriptResult{}, fmt.Errorf("dashboard main() returned an invalid widget array")
		}
	} else {
		var w dashboardWidget
		if err := json.Unmarshal(bs, &w); err != nil {
			return dashboardScriptResult{}, fmt.Errorf("dashboard main() returned an invalid widget")
		}
		widgets = []dashboardWidget{w}
	}
	if len(widgets) == 0 {
		return dashboardScriptResult{}, fmt.Errorf("dashboard main() must return at least one widget")
	}
	for i, w := range widgets {
		if err := validateDashboardWidget(w); err != nil {
			return dashboardScriptResult{}, fmt.Errorf("widget %d: %w", i, err)
		}
		widgets[i].Edit = editFields(w.Update)
	}
	return dashboardScriptResult{Widgets: widgets}, nil
}

// validateDashboardWidget checks one returned widget against the shapes the
// prelude constructors produce — a defence against main() assembling objects
// by hand, since the constructors already refuse bad input.
func validateDashboardWidget(w dashboardWidget) error {
	switch w.Type {
	case "table":
		if strings.TrimSpace(w.DB) == "" {
			return fmt.Errorf("table database is required")
		}
		if strings.TrimSpace(w.SQL) == "" {
			return fmt.Errorf("table sql is required")
		}
		if isWriteStatement(w.SQL) {
			return fmt.Errorf("table SQL must not write to the database (SELECT only)")
		}
		return validateTableActions(w)
	case "markdown":
		if strings.TrimSpace(w.Text) == "" {
			return fmt.Errorf("markdown text is required")
		}
		return nil
	case "data":
		if len(w.Rows) > dashboardDataMaxRows {
			return fmt.Errorf("data widget has %d rows; the cap is %d — aggregate or slice first", len(w.Rows), dashboardDataMaxRows)
		}
		for _, row := range w.Rows {
			if len(row) != len(w.Columns) {
				return fmt.Errorf("data widget rows must match its columns")
			}
		}
		return nil
	default:
		return fmt.Errorf("unknown widget type %q (use sqlToTable, rowsToTable or markdown)", w.Type)
	}
}

// dashboardPrelude defines the widget constructors. sqlToTable takes the
// database first — the handle db`Title` returns; the title is what the
// widget carries out, and nothing is opened — then the SQL, and optionally
// an options object. Its one key today is `actions` ({delete, update}, each
// one write statement); a later table option is another key beside it, never
// another argument. markdown takes the text to render. rowsToTable takes rows the code computed (an array of plain
// objects) and freezes them into a widget: columns are the union of the
// rows' keys, sorted — "first-seen order" is not deterministic for objects
// parsed from JSON, whose key order comes from a Go map.
func dashboardPrelude() string {
	return `
function markdown(text) {
  if (typeof text !== "string" || text.trim() === "") {
    throw new Error("markdown(text): text must be a non-empty string")
  }
  return { type: "markdown", text: text }
}
function sqlToTable(db, sql, options) {
  if (db === null || typeof db !== "object" || typeof db.title !== "string") {
    throw new Error("sqlToTable(db\x60Title\x60, sql): the first argument must be a database, as in db\x60Title\x60")
  }
  if (typeof sql !== "string" || sql.trim() === "") {
    throw new Error("sqlToTable(db\x60Title\x60, sql): sql must be a non-empty string")
  }
  const w = { type: "table", db: db.title, sql: sql }
  if (options === undefined) return w
  const isObject = (v) => v !== null && typeof v === "object" && !Array.isArray(v)
  if (!isObject(options)) {
    throw new Error("sqlToTable(db\x60Title\x60, sql, options): options must be an object, as in {actions: {delete: sql, update: sql}}")
  }
  for (const k of Object.keys(options)) {
    if (k !== "actions") {
      throw new Error("sqlToTable(db\x60Title\x60, sql, options): unknown option " + JSON.stringify(k) + " (the one option is actions)")
    }
  }
  const actions = options.actions
  if (actions === undefined) return w
  if (!isObject(actions)) {
    throw new Error("sqlToTable(db\x60Title\x60, sql, options): actions must be an object, as in {delete: sql, update: sql}")
  }
  for (const k of Object.keys(actions)) {
    if (k !== "delete" && k !== "update") {
      throw new Error("sqlToTable(db\x60Title\x60, sql, options): unknown action " + JSON.stringify(k) + " (use delete or update)")
    }
    if (typeof actions[k] !== "string" || actions[k].trim() === "") {
      throw new Error("sqlToTable(db\x60Title\x60, sql, options): actions." + k + " must be a non-empty SQL string")
    }
    w[k] = actions[k]
  }
  return w
}
function rowsToTable(rows) {
  if (!Array.isArray(rows)) {
    throw new Error("rowsToTable(rows): rows must be an array of plain objects")
  }
  if (rows.length > ` + fmt.Sprint(dashboardDataMaxRows) + `) {
    throw new Error("rowsToTable(rows): " + rows.length + " rows; the cap is ` + fmt.Sprint(dashboardDataMaxRows) + ` — aggregate or slice first")
  }
  const columns = []
  const seen = Object.create(null)
  for (const r of rows) {
    if (r === null || typeof r !== "object" || Array.isArray(r)) {
      throw new Error("rowsToTable(rows): each row must be a plain object")
    }
    for (const k of Object.keys(r)) {
      if (!seen[k]) { seen[k] = true; columns.push(k) }
    }
  }
  columns.sort()
  const data = rows.map((r) => columns.map((k) => (r[k] === undefined ? null : r[k])))
  return { type: "data", columns: columns, rows: data }
}
`
}
