package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"dashql/internal/jsrun"
	"github.com/dop251/goja"
)

// dashboardWidget is the minimal server-side UI spec a dashboard script may
// return in v1: exactly one table backed by SQL, run against the database the
// code named by title (sqlToTable(db`Title`, sql)). The JS never queries
// anything itself — it describes the widget and the server runs it.
type dashboardWidget struct {
	Type string `json:"type"`
	DB   string `json:"db"`
	SQL  string `json:"sql"`
}

// dashboardScriptResult is the normalized outcome of evaluating a dashboard's
// JS source: the returned widget.
type dashboardScriptResult struct {
	Widget dashboardWidget
}

// evalDashboardScript runs one dashboard's code server-side and returns the one
// widget it described. The dashboard runtime is intentionally tiny: the script
// defines function main() and returns one plain object produced by sqlToTable.
// The code is compiled and run verbatim — there is no normalization or repair.
// If it does not compile or does not return a valid table widget, the dashboard
// fails to load with a clear error.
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

	var w dashboardWidget
	bs, err := json.Marshal(v.Export())
	if err != nil {
		return dashboardScriptResult{}, fmt.Errorf("dashboard main() must return a serializable object")
	}
	if err := json.Unmarshal(bs, &w); err != nil {
		return dashboardScriptResult{}, fmt.Errorf("dashboard main() returned an invalid widget")
	}
	if w.Type != "table" {
		return dashboardScriptResult{}, fmt.Errorf("dashboard main() must return a table widget")
	}
	if strings.TrimSpace(w.DB) == "" {
		return dashboardScriptResult{}, fmt.Errorf("table database is required")
	}
	if strings.TrimSpace(w.SQL) == "" {
		return dashboardScriptResult{}, fmt.Errorf("table sql is required")
	}
	if isWriteStatement(w.SQL) {
		return dashboardScriptResult{}, fmt.Errorf("dashboard table SQL must not write to the database (SELECT only)")
	}
	return dashboardScriptResult{Widget: w}, nil
}

// dashboardPrelude defines the widget constructors. sqlToTable takes the
// database first, as the handle db`Title` returns — a plain marker object; the
// title is what the widget carries out.
func dashboardPrelude() string {
	return `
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
