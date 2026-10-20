package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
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
// checkbox for bulk delete, Update an edit form, and each of Buttons a
// one-click button of its own label. Edit is derived, never authored — the
// $names of Update's SET part (editFields), which the form shows prefilled
// from the row.
//
// ID names the widget to the view page's calls (/run, /export, /action). It
// is derived, never authored — see widgetID.
//
// The json tags are how a widget is read from what main() returned. What the
// page is sent is narrower — see MarshalJSON.
type dashboardWidget struct {
	ID      string        `json:"id"`
	Type    string        `json:"type"`
	DB      string        `json:"db,omitempty"`
	SQL     string        `json:"sql,omitempty"`
	Delete  string        `json:"delete,omitempty"`
	Update  string        `json:"update,omitempty"`
	Buttons []tableButton `json:"buttons,omitempty"`
	Edit    []string      `json:"edit,omitempty"`
	Text    string        `json:"text,omitempty"`
	Columns []string      `json:"columns,omitempty"`
	Rows    [][]any       `json:"rows,omitempty"`
}

// tableButton is a named action: any key of a table's actions other than
// delete and update. Label is the key, shown on the button; SQL runs on the
// rows it is pressed for, with no form and no dialog.
type tableButton struct {
	Label string `json:"label"`
	SQL   string `json:"sql"`
}

// buttonLabels is what the page gets of a table's named actions.
func buttonLabels(bs []tableButton) []string {
	if len(bs) == 0 {
		return nil
	}
	out := make([]string, len(bs))
	for i, b := range bs {
		out[i] = b.Label
	}
	return out
}

// MarshalJSON is a widget as the page gets it. A table's database, SQL and
// action statements stay on the server: the page names a table by ID and
// needs only to know which actions it has.
func (w dashboardWidget) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ID        string   `json:"id"`
		Type      string   `json:"type"`
		CanDelete bool     `json:"canDelete,omitempty"`
		CanEdit   bool     `json:"canEdit,omitempty"`
		Edit      []string `json:"edit,omitempty"`
		Buttons   []string `json:"buttons,omitempty"`
		Text      string   `json:"text,omitempty"`
		Columns   []string `json:"columns,omitempty"`
		Rows      [][]any  `json:"rows,omitempty"`
	}{w.ID, w.Type, w.Delete != "", w.Update != "", w.Edit, buttonLabels(w.Buttons), w.Text, w.Columns, w.Rows})
}

// dashboardScriptResult is the normalized outcome of evaluating a dashboard's
// JS source: the widgets main() returned, in order. main() may return one
// widget or an array of them; either way this is the array.
type dashboardScriptResult struct {
	Widgets []dashboardWidget
}

// widgetID is a widget's id: a short hash of the dashboard's code, the
// widget's position, and what the code said it is. So an id is stable for as
// long as the saved code is — every evaluation of one version gives the same
// ids — and stops existing the moment the code changes, or the code returns
// something else in that place. A page showing an older version therefore
// cannot address the wrong table: its ids match nothing (errWidgetStale).
// Rows are left out: a data widget's content may differ on every evaluation
// without it being a different widget.
func widgetID(code string, i int, w dashboardWidget) string {
	h := sha256.New()
	parts := []string{code, strconv.Itoa(i), w.Type, w.DB, w.SQL, w.Delete, w.Update, w.Text}
	for _, b := range w.Buttons {
		parts = append(parts, b.Label, b.SQL)
	}
	for _, part := range parts {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// noticingConnections is the connection provider of one evaluation, noting
// every title it was asked for that does not exist. The error reaches the
// code as a thrown JS error, a string by the time the run ends, so the
// provider is the one place that knows the cause.
type noticingConnections struct {
	inner   connectionProvider
	missing []string
}

func (c *noticingConnections) Token(ctx context.Context, name string) (string, error) {
	tok, err := c.inner.Token(ctx, name)
	var nc noConnectionError
	if errors.As(err, &nc) && !slices.Contains(c.missing, nc.title) {
		c.missing = append(c.missing, nc.title)
	}
	return tok, err
}

// missingConnectionsError is an evaluation that failed after asking for a
// connection that does not exist. saveDashboard lets it through: the code
// is written before the connection it needs, and the view says what to
// connect until it is.
type missingConnectionsError struct {
	titles []string
	err    error
}

func (e *missingConnectionsError) Error() string { return e.err.Error() }
func (e *missingConnectionsError) Unwrap() error { return e.err }

// errWidgetStale is a widget id that names nothing in the dashboard as it
// now evaluates: the page that sent it shows an older version.
var errWidgetStale = errors.New("this dashboard has changed since the page loaded it; reload to see the current version")

// tableByID returns the table widget with the given id and its position.
// An unknown id is errWidgetStale.
func (r dashboardScriptResult) tableByID(id string) (int, dashboardWidget, error) {
	if id == "" {
		return 0, dashboardWidget{}, errors.New("widget is required: the id of the table, from the dashboard's widgets")
	}
	for i, w := range r.Widgets {
		if w.ID != id {
			continue
		}
		if w.Type != "table" {
			return 0, dashboardWidget{}, fmt.Errorf("widget %d is a %s, not a table", i, w.Type)
		}
		return i, w, nil
	}
	return 0, dashboardWidget{}, errWidgetStale
}

// writeWidgetErr answers a failed tableByID: a stale id is a 412 (the
// caller's copy of the dashboard is not the current one — the page reloads
// it), anything else a 400.
func writeWidgetErr(w http.ResponseWriter, err error) {
	if errors.Is(err, errWidgetStale) {
		writeJSONError(w, http.StatusPreconditionFailed, err.Error())
		return
	}
	writeJSONError(w, http.StatusBadRequest, err.Error())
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
	conns := &noticingConnections{inner: connectionProvider{s: s, userID: userID}}
	res := jsrun.Run(ctx, src, jsrun.Options{
		Limits: dashboardEvalLimits,
		DB:     dashboardDBProvider{s: s, userID: userID},
		// Tokens for the HTTP APIs a dashboard reads (rowsToTable over a
		// fetch). What it does with one is not read-only by construction the
		// way its db handle is — that is the remote API's to enforce.
		Connections: conns,
	})
	if res.Err != nil {
		if len(conns.missing) > 0 {
			return dashboardScriptResult{}, &missingConnectionsError{titles: conns.missing, err: res.Err}
		}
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
		widgets[i].ID = widgetID(code, i, w)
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
// an options object. Its one key today is `actions` ({delete, update} and
// any number of named one-click actions, each one write statement); a later
// table option is another key beside it, never
// another argument. markdown takes the text to render. rowsToTable takes rows the code computed (an array of plain
// objects) and freezes them into a widget: columns are the union of the
// rows' keys, in the order first seen. That order is the code's: an object
// literal's, a db query's columns, and a fetched response's (res.json()
// parses with JSON.parse, never through a Go map).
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
    if (typeof actions[k] !== "string" || actions[k].trim() === "") {
      throw new Error("sqlToTable(db\x60Title\x60, sql, options): actions[" + JSON.stringify(k) + "] must be a non-empty SQL string")
    }
    if (k === "delete" || k === "update") {
      w[k] = actions[k]
    } else {
      // Any other key is a one-click action, labelled by the key.
      if (!w.buttons) w.buttons = []
      w.buttons.push({ label: k, sql: actions[k] })
    }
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
  const data = rows.map((r) => columns.map((k) => (r[k] === undefined ? null : r[k])))
  return { type: "data", columns: columns, rows: data }
}
`
}
