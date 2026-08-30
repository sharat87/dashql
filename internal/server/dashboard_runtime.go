package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"dashql/internal/jsrun"
	"github.com/dop251/goja"
)

// dashboardWidget is one block of a dashboard, as its code describes it:
// a table backed by SQL, run against the database the code named by title
// (sqlToTable(db`Title`, sql)), or a block of markdown (markdown(text)). The
// JS never queries anything itself — it describes the widgets and the server
// runs the tables.
type dashboardWidget struct {
	Type string `json:"type"`
	DB   string `json:"db,omitempty"`
	SQL  string `json:"sql,omitempty"`
	Text string `json:"text,omitempty"`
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

// evalDashboardScript runs one dashboard's code server-side and returns the
// widgets it described. The dashboard runtime is intentionally tiny: the
// script defines function main() and returns plain objects produced by
// sqlToTable and markdown — one, or an array of them. The code is compiled and
// run verbatim — there is no normalization or repair. If it does not compile
// or does not return valid widgets, the dashboard fails to load with a clear
// error.
func evalDashboardScript(code string) (dashboardScriptResult, error) {
	if strings.TrimSpace(code) == "" {
		return dashboardScriptResult{}, fmt.Errorf("code is required")
	}

	vm := goja.New()
	installDashboardGlobals(vm)
	prog, err := goja.Compile("dashboard.js", dashboardPrelude()+"\n"+code+`
const __dashql_main = typeof main === "function" ? main : null
if (!__dashql_main) throw new Error("dashboard code must define function main()")
__dashql_main()
`, false)
	if err != nil {
		return dashboardScriptResult{}, fmt.Errorf("syntax error: %s", cleanDashboardCompileError(err))
	}
	v, err := vm.RunProgram(prog)
	if err != nil {
		return dashboardScriptResult{}, dashboardJSError(err)
	}
	if p, ok := v.Export().(*goja.Promise); ok {
		switch p.State() {
		case goja.PromiseStateRejected:
			return dashboardScriptResult{}, errors.New(formatDashboardThrown(p.Result()))
		case goja.PromiseStatePending:
			return dashboardScriptResult{}, fmt.Errorf("dashboard finished with an unresolved promise")
		case goja.PromiseStateFulfilled:
			v = p.Result()
		}
	}

	exported := v.Export()
	bs, err := json.Marshal(exported)
	if err != nil {
		return dashboardScriptResult{}, fmt.Errorf("dashboard main() must return a serializable widget or array of widgets")
	}
	var widgets []dashboardWidget
	if _, isArray := exported.([]any); isArray {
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
		return nil
	case "markdown":
		if strings.TrimSpace(w.Text) == "" {
			return fmt.Errorf("markdown text is required")
		}
		return nil
	default:
		return fmt.Errorf("unknown widget type %q (use sqlToTable or markdown)", w.Type)
	}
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

// dashboardPrelude defines the widget constructors. sqlToTable takes the
// database first, as the handle db`Title` returns — a plain marker object; the
// title is what the widget carries out. markdown takes the text to render.
func dashboardPrelude() string {
	return `
function markdown(text) {
  if (typeof text !== "string" || text.trim() === "") {
    throw new Error("markdown(text): text must be a non-empty string")
  }
  return { type: "markdown", text: text }
}
function sqlToTable(db, sql) {
  if (db === null || typeof db !== "object" || typeof db.database !== "string") {
    throw new Error("sqlToTable(db\x60Title\x60, sql): the first argument must be a database, as in db\x60Title\x60")
  }
  if (typeof sql !== "string" || sql.trim() === "") {
    throw new Error("sqlToTable(db\x60Title\x60, sql): sql must be a non-empty string")
  }
  return { type: "table", db: db.database, sql: sql }
}
`
}

// installDashboardGlobals installs the dashboard sandbox: a no-op console and
// the db`Title` tag. Unlike a script's db, a dashboard's opens nothing — it
// returns {database: "Title"} for sqlToTable to carry, and the server resolves
// the title when it runs the widget. The tag shape (one literal piece, no
// interpolation) is the same rule as scripts, for the same reason: the source
// is scanned for db`Title` to record which databases a dashboard uses.
func installDashboardGlobals(vm *goja.Runtime) {
	vm.Set("console", vm.NewObject())
	vm.Set("db", func(call goja.FunctionCall) goja.Value {
		title, ok := jsrun.DBTagTitle(call)
		if !ok {
			panic(vm.NewTypeError(jsrun.DBTagUsage))
		}
		obj := vm.NewObject()
		obj.Set("database", title)
		return obj
	})
}

func dashboardJSError(err error) error {
	var exc *goja.Exception
	if errors.As(err, &exc) {
		return errors.New(exc.String())
	}
	var intr *goja.InterruptedError
	if errors.As(err, &intr) {
		return jsrun.ErrTimeout
	}
	return err
}

func formatDashboardThrown(v goja.Value) string {
	if obj, ok := v.(*goja.Object); ok {
		if stack := obj.Get("stack"); stack != nil && !goja.IsUndefined(stack) {
			return stack.String()
		}
	}
	return "Uncaught " + v.String()
}

func cleanDashboardCompileError(err error) string {
	msg := err.Error()
	msg = strings.TrimPrefix(msg, "SyntaxError: ")
	msg = strings.TrimPrefix(msg, "dashboard.js: ")
	return msg
}
