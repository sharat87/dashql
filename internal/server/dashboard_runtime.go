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
// return in v1: exactly one table backed by SQL.
type dashboardWidget struct {
	Type string `json:"type"`
	SQL  string `json:"sql"`
}

// dashboardScriptResult is the normalized outcome of evaluating a dashboard's
// JS source: the returned widget.
type dashboardScriptResult struct {
	Widget dashboardWidget
}

// normalizeDashboardCode accepts either the new JS source or a legacy bare SQL
// body and returns runnable JS. This keeps old rows and any stale clients from
// breaking mid-rollout.
func normalizeDashboardCode(code string) string {
	trimmed := strings.TrimSpace(code)
	if trimmed == "" {
		return ""
	}
	upper := strings.ToUpper(trimmed)
	if strings.HasPrefix(upper, "SELECT") || strings.HasPrefix(upper, "WITH") {
		b, _ := json.Marshal(trimmed)
		return "function main() {\n  return sqlToTable(" + string(b) + ")\n}"
	}
	// Repair the legacy migration-025 backfill. It wrapped the SQL in a
	// single-quoted JS string (sqlToTable('<sql>')) using quote_literal's ''
	// doubling, which is invalid JS whenever the SQL itself contains a quote
	// (e.g. a string literal). Recover the SQL, JSON-encode it (escaping every
	// quote/backslash/newline safely), and re-wrap — so the first read renders
	// and the next save persists the fixed form.
	if repaired, ok := repairLegacySingleQuoteBackfill(code); ok {
		return repaired
	}
	return code
}

// repairLegacySingleQuoteBackfill recovers a dashboard row written by
// migration 025's original backfill: `return sqlToTable('<postgres-quoted
// sql>')`. It unquotes the Postgres literal (collapsing the ” escape back to
// a single quote) and rewraps the SQL in a JSON-encoded string literal. ok is
// false when code does not match that shape, so valid code is never touched.
func repairLegacySingleQuoteBackfill(code string) (string, bool) {
	idx := strings.Index(code, "sqlToTable(")
	if idx < 0 {
		return "", false
	}
	rest := code[idx+len("sqlToTable("):]
	rest = strings.TrimLeft(rest, " \t\r\n")
	if !strings.HasPrefix(rest, "'") {
		return "", false
	}
	rest = rest[1:]
	var sb strings.Builder
	closed := false
	for i := 0; i < len(rest); i++ {
		if rest[i] == '\'' {
			if i+1 < len(rest) && rest[i+1] == '\'' {
				sb.WriteByte('\'')
				i++
				continue
			}
			closed = true
			break
		}
		sb.WriteByte(rest[i])
	}
	if !closed {
		return "", false
	}
	sql := sb.String()
	if strings.TrimSpace(sql) == "" {
		return "", false
	}
	b, _ := json.Marshal(sql)
	return "function main() {\n  return sqlToTable(" + string(b) + ")\n}", true
}

// evalDashboardScript runs one dashboard's code server-side and returns the one
// widget it described. The dashboard runtime is intentionally tiny: the script
// defines function main() and returns one plain object produced by sqlToTable.
func evalDashboardScript(code string) (dashboardScriptResult, error) {
	src := normalizeDashboardCode(code)
	if strings.TrimSpace(src) == "" {
		return dashboardScriptResult{}, fmt.Errorf("code is required")
	}

	vm := goja.New()
	installDashboardGlobals(vm)
	prog, err := goja.Compile("dashboard.js", dashboardPrelude()+"\n"+src+`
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
	if strings.TrimSpace(w.SQL) == "" {
		return dashboardScriptResult{}, fmt.Errorf("table sql is required")
	}
	if isWriteStatement(w.SQL) {
		return dashboardScriptResult{}, fmt.Errorf("dashboard table SQL must not write to the database (SELECT only)")
	}
	return dashboardScriptResult{Widget: w}, nil
}

func dashboardPrelude() string {
	return `
function sqlToTable(sql) {
  if (typeof sql !== "string" || sql.trim() === "") {
    throw new Error("sqlToTable(sql): sql must be a non-empty string")
  }
  return { type: "table", sql: sql }
}
`
}

func installDashboardGlobals(vm *goja.Runtime) {
	vm.Set("console", vm.NewObject())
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
