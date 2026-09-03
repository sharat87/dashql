// Package jsrun executes a user's JavaScript in a goja sandbox.
//
// goja is a pure-Go ECMAScript interpreter with NO host access of its own: no
// filesystem, no network, no process, no require/import. The only way a script
// can touch the outside world is through the handful of globals installed here
// (console, fetch, sleep, btoa, atob, db) — so the sandbox is exactly that
// list, and nothing else needs blocking. Everything a script can do is
// bounded: a wall-clock timeout interrupts the VM, HTTP responses are read up
// to a size cap, and the captured log is capped so a runaway loop can't fill
// the DB.
//
// db is the one global that is not always there: it exists only when the
// caller supplies an Options.DB provider, and it reaches the *owner's*
// configured databases by title — a script never sees a credential. It is a
// template tag, deliberately: db`Local` only ever takes a literal title, so
// the set of databases a script uses can be read straight off its source
// (interpolation is rejected). It hands back {query(sql, ...args),
// exec(sql, ...args)}; query resolves to an array of plain objects (keys in
// column order), exec to the number of rows affected. Every failure — unknown
// title, connect error, SQL error — is a thrown JS Error carrying the
// underlying message, so try/catch works. This package knows nothing about
// Postgres: the provider is an interface, and the server implements it
// (internal/server/script_db.go).
//
// The code runs wrapped in `(async () => { ... })()`, so `await` works at the
// top level. fetch/sleep block the Go side and hand back already-resolved
// promises, which means `await`/`.then` chains all settle inside a single
// synchronous execution — no event loop is needed, and when RunProgram returns
// the outer promise is always settled (or the script timed out).
//
// Scripts declare their entry point as `function main(event) {}`. RunScript
// wraps the user's code in a trailer that calls main with the event for the
// run (a JSON object whose `type` discriminates: "schedule", "manual",
// "email", …). Plain Run does no such thing: it executes the code as-is and
// hands back whatever a top-level return produced, which is how the dashboard
// runtime supplies its own main() trailer and gets widgets back.
package jsrun

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/dop251/goja"
)

// Limits bound one script execution.
type Limits struct {
	// Timeout is the wall-clock cap on the whole run, including time spent
	// inside fetch/sleep. The VM is interrupted when it elapses.
	Timeout time.Duration
	// RequestTimeout caps a single fetch.
	RequestTimeout time.Duration
	// MaxResponseBytes caps how much of an HTTP response body is read.
	MaxResponseBytes int64
	// MaxLogBytes caps the captured console output.
	MaxLogBytes int
}

// DefaultLimits is what the scheduler and the manual "run now" use.
var DefaultLimits = Limits{
	Timeout:          5 * time.Minute,
	RequestTimeout:   60 * time.Second,
	MaxResponseBytes: 10 << 20,
	MaxLogBytes:      256 << 10,
}

// DBProvider opens a database the script names. It is supplied by the caller
// (the server) so this package stays free of any database driver; when it is
// nil the `db` global refuses every call.
type DBProvider interface {
	// Open resolves name — a database title, owner-scoped — to a live handle.
	Open(ctx context.Context, name string) (DBHandle, error)
}

// DBHandle is one open database, used and then closed within a single run.
type DBHandle interface {
	// Query returns column names and rows of JSON-natural values.
	Query(ctx context.Context, sql string, args ...any) (cols []string, rows [][]any, err error)
	Exec(ctx context.Context, sql string, args ...any) (rowsAffected int64, err error)
	Close()
}

// Options configure one run: the limits it is bounded by, the optional
// database access granted, and — for Script runs — the event that caused it.
type Options struct {
	Limits Limits
	DB     DBProvider
	Event  *Event
}

// Event is the reason a script ran, from the Go side. It is flattened into
// the growable JSON format a script's main(event) receives: key "type" plus
// the per-type keys (EmailFrom, EmailTo, …). The pointer form keeps Options
// zero-valued for plain Run calls; Event carries the fields, and the wire
// object each concrete event becomes is assembled in Event.ToValue.
type Event struct {
	Type string

	EmailFrom        string
	EmailTo          []string
	EmailSubject     string
	EmailText        string
	EmailHTML        string
	EmailAttachments []EmailAttachment
}

// EmailAttachment names one attachment; deliberately metadata-only.
type EmailAttachment struct {
	Filename    string
	ContentType string
}

// ToValue flattens the event into the object handed to main(event). The
// contract — a strict, discriminated union on "type" — is a floor, not a
// wall: this is a growable JSON format, and existing scripts keep working as
// new events (or new keys on existing events) are added. goja marshals maps
// through encoding/json, so a map[string]any nests cleanly as JSON.
func (e *Event) ToValue() map[string]any {
	if e == nil {
		return nil
	}
	m := map[string]any{"type": e.Type}
	switch e.Type {
	case "email":
		if e.EmailTo != nil {
			m["to"] = e.EmailTo
		}
		m["from"] = e.EmailFrom
		m["subject"] = e.EmailSubject
		m["text"] = e.EmailText
		m["html"] = e.EmailHTML
		atts := make([]map[string]any, 0, len(e.EmailAttachments))
		for _, a := range e.EmailAttachments {
			atts = append(atts, map[string]any{"filename": a.Filename, "contentType": a.ContentType})
		}
		m["attachments"] = atts
	}
	return m
}

// Result is the outcome of one run. Err is nil on success; otherwise it is
// the thrown JS error, a timeout, or a failure to compile. Value is what a
// top-level `return` in the code returned (an awaited value settles first),
// exported to plain Go values — nil when the code returns nothing. Scripts
// return nothing; the dashboard runtime returns its widgets this way.
type Result struct {
	Log      string
	Err      error
	Value    any
	Duration time.Duration
}

// ErrTimeout is returned (wrapped) when the run exceeds Limits.Timeout.
var ErrTimeout = errors.New("script timed out")

// Run executes code under the given limits. It never panics on script
// misbehaviour; every failure lands in Result.Err. ctx cancellation is treated
// like a timeout.
func Run(ctx context.Context, code string, opts Options) Result {
	lim := opts.Limits
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, lim.Timeout)
	defer cancel()

	vm := goja.New()
	vm.SetFieldNameMapper(goja.UncapFieldNameMapper())
	logBuf := &logBuffer{max: lim.MaxLogBytes}
	client := &http.Client{Timeout: lim.RequestTimeout}
	// Handles opened by db() live for the run and are closed when it ends,
	// however it ends (return, throw, or timeout).
	dbs := &dbSession{provider: opts.DB}
	defer dbs.closeAll()
	installGlobals(ctx, vm, logBuf, client, lim, dbs, opts.Event)

	// Interrupt the VM when the deadline passes. stop() makes the watcher
	// goroutine exit as soon as the run is over.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			vm.Interrupt(ErrTimeout)
		case <-done:
		}
	}()

	res := Result{}
	res.Value, res.Err = run(vm, code)
	res.Log = logBuf.String()
	res.Duration = time.Since(start)
	// A timeout surfaces from goja as an InterruptedError; ctx also tells us
	// unambiguously. Prefer the plain sentinel so callers can errors.Is it.
	if ctx.Err() != nil {
		res.Err = fmt.Errorf("%w after %s", ErrTimeout, lim.Timeout)
	}
	return res
}

// RunScript runs a user script: code declaring `function main(event) {}`,
// called with the event from opts.Event (which may be nil — callers always
// pass one, so main receives one argument for every trigger). The return
// value of main is ignored: a script's outcome is its side effects, read from
// Result.Log. This is what the scheduler, "run now", the in-editor test, and
// the inbound-email trigger all use; dashboards call Run directly.
//
// RunScript wraps the code exactly the way Run does — `(async () => { <code>
// })()` — and appends a trailer *after* the user's code that invokes its
// main with the event. Because the event is bound as a value (the
// __dashql_event global that installGlobals sets) rather than stringified
// into the source, arbitrary mail text never has to be trusted as JS, and the
// user's own lines keep their editor line numbers. A nil opts.Event still
// passes one (undefined) argument.
func RunScript(ctx context.Context, code string, opts Options) Result {
	// __dashql_event is set only when opts.Event is non-nil; the typeof guard
	// covers a nil (manually constructed) Options so main still receives
	// exactly one argument.
	trailer := "return await main(typeof __dashql_event === 'undefined' ? undefined : __dashql_event)"
	return Run(ctx, code+"\n"+trailer, opts)
}

// Check compiles code without running it — the syntax check the coding agent
// applies before accepting an edit. Same wrapper as Run, so what passes here
// runs.
func Check(code string) error {
	_, err := goja.Compile("script.js", "(async () => {"+code+"\n})()", false)
	if err != nil {
		return fmt.Errorf("syntax error: %s", cleanCompileError(err))
	}
	return nil
}

// run compiles and executes the wrapped script, returning the JS error (if
// any) as a Go error with the goja stack included.
func run(vm *goja.Runtime, code string) (any, error) {
	// Same-line wrapper so the script's own line numbers are preserved in
	// error stacks; the trailing newline guards against a final `//` comment
	// swallowing the closing brace.
	src := "(async () => {" + code + "\n})()"
	prog, err := goja.Compile("script.js", src, false)
	if err != nil {
		return nil, fmt.Errorf("syntax error: %s", cleanCompileError(err))
	}
	v, err := vm.RunProgram(prog)
	if err != nil {
		return nil, jsError(err)
	}
	p, ok := v.Export().(*goja.Promise)
	if !ok {
		return nil, errors.New("internal: script wrapper did not return a promise")
	}
	switch p.State() {
	case goja.PromiseStateFulfilled:
		return p.Result().Export(), nil
	case goja.PromiseStateRejected:
		return nil, errors.New(formatThrown(vm, p.Result()))
	default:
		// Only possible if a promise was left dangling — none of the host
		// functions can do that, but a user can construct one by hand.
		return nil, errors.New("script finished with an unresolved promise (an await never settled)")
	}
}

func jsError(err error) error {
	var exc *goja.Exception
	if errors.As(err, &exc) {
		return errors.New(exc.String())
	}
	var intr *goja.InterruptedError
	if errors.As(err, &intr) {
		return ErrTimeout
	}
	return err
}

// formatThrown renders a rejected value the way a console would: Error
// objects show their stack, anything else its string form.
func formatThrown(vm *goja.Runtime, v goja.Value) string {
	if obj, ok := v.(*goja.Object); ok {
		if stack := obj.Get("stack"); stack != nil && !goja.IsUndefined(stack) {
			return stack.String()
		}
	}
	return "Uncaught " + v.String()
}

// cleanCompileError strips goja's "SyntaxError: script.js: " prefix noise so
// the message reads as "Line 3:5 Unexpected token".
func cleanCompileError(err error) string {
	msg := err.Error()
	msg = strings.TrimPrefix(msg, "SyntaxError: ")
	msg = strings.TrimPrefix(msg, "script.js: ")
	return msg
}

// --- host globals ------------------------------------------------------------

func installGlobals(ctx context.Context, vm *goja.Runtime, logBuf *logBuffer, client *http.Client, lim Limits, dbs *dbSession, event *Event) {
	console := vm.NewObject()
	for _, level := range []string{"log", "info", "debug", "warn", "error"} {
		level := level
		console.Set(level, func(call goja.FunctionCall) goja.Value {
			parts := make([]string, 0, len(call.Arguments))
			for _, a := range call.Arguments {
				parts = append(parts, formatValue(a))
			}
			line := strings.Join(parts, " ")
			if level == "warn" || level == "error" {
				line = strings.ToUpper(level) + ": " + line
			}
			logBuf.WriteLine(line)
			return goja.Undefined()
		})
	}
	vm.Set("console", console)

	vm.Set("fetch", func(call goja.FunctionCall) goja.Value {
		return resolved(vm, func() (goja.Value, error) {
			return doFetch(ctx, vm, client, lim, call)
		})
	})

	vm.Set("sleep", func(call goja.FunctionCall) goja.Value {
		return resolved(vm, func() (goja.Value, error) {
			ms := call.Argument(0).ToFloat()
			if ms < 0 || ms != ms { // NaN
				ms = 0
			}
			select {
			case <-time.After(time.Duration(ms * float64(time.Millisecond))):
			case <-ctx.Done():
			}
			return goja.Undefined(), nil
		})
	})

	vm.Set("db", func(call goja.FunctionCall) goja.Value {
		return dbHandleObject(ctx, vm, dbs, call)
	})

	// __dashql_event carries the event that caused this run (nil when there is
	// none). It is not part of the script-visible API: the Script trailer reads
	// it and passes its value to main(event). Plain Run callers ignore it.
	if event != nil {
		vm.Set("__dashql_event", vm.ToValue(event.ToValue()))
	}

	vm.Set("btoa", func(call goja.FunctionCall) goja.Value {
		return vm.ToValue(base64.StdEncoding.EncodeToString([]byte(call.Argument(0).String())))
	})
	vm.Set("atob", func(call goja.FunctionCall) goja.Value {
		b, err := base64.StdEncoding.DecodeString(call.Argument(0).String())
		if err != nil {
			panic(newError(vm, "atob: "+err.Error()))
		}
		return vm.ToValue(string(b))
	})
}

// newError builds a plain JS `Error` (with a script-side stack) so host
// failures read like any other thrown error, not goja's "GoError:" wrapper.
func newError(vm *goja.Runtime, msg string) goja.Value {
	ctor, ok := goja.AssertConstructor(vm.Get("Error"))
	if !ok {
		return vm.ToValue(msg)
	}
	obj, err := ctor(nil, vm.ToValue(msg))
	if err != nil {
		return vm.ToValue(msg)
	}
	return obj
}

// resolved runs fn synchronously and returns a promise already settled with
// its outcome, so scripts can `await` host calls without an event loop.
func resolved(vm *goja.Runtime, fn func() (goja.Value, error)) goja.Value {
	p, resolve, reject := vm.NewPromise()
	v, err := fn()
	if err != nil {
		reject(newError(vm, err.Error()))
	} else {
		resolve(v)
	}
	return vm.ToValue(p)
}

// doFetch implements the subset of WHATWG fetch a script plausibly needs:
// fetch(url, {method, headers, body}) → {status, ok, statusText, url,
// headers, text(), json()}. The body is read eagerly (up to the cap) so
// text()/json() are instant promises.
func doFetch(ctx context.Context, vm *goja.Runtime, client *http.Client, lim Limits, call goja.FunctionCall) (goja.Value, error) {
	url := call.Argument(0).String()
	if url == "" || goja.IsUndefined(call.Argument(0)) {
		return nil, errors.New("fetch: url is required")
	}
	method := http.MethodGet
	var body io.Reader
	headers := http.Header{}
	if init, ok := call.Argument(1).(*goja.Object); ok {
		if m := init.Get("method"); m != nil && !goja.IsUndefined(m) {
			method = strings.ToUpper(m.String())
		}
		if h, ok := init.Get("headers").(*goja.Object); ok {
			for _, k := range h.Keys() {
				headers.Set(k, h.Get(k).String())
			}
		}
		if b := init.Get("body"); b != nil && !goja.IsUndefined(b) && !goja.IsNull(b) {
			if _, isObj := b.(*goja.Object); isObj {
				return nil, errors.New("fetch: body must be a string (JSON.stringify it first)")
			}
			body = strings.NewReader(b.String())
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, fmt.Errorf("fetch: %w", err)
	}
	req.Header = headers
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "dashql-script/1")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, lim.MaxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("fetch: reading response: %w", err)
	}
	if int64(len(data)) > lim.MaxResponseBytes {
		return nil, fmt.Errorf("fetch: response larger than %d bytes", lim.MaxResponseBytes)
	}
	text := string(data)

	res := vm.NewObject()
	res.Set("status", resp.StatusCode)
	res.Set("ok", resp.StatusCode >= 200 && resp.StatusCode < 300)
	res.Set("statusText", strings.TrimSpace(strings.TrimPrefix(resp.Status, fmt.Sprint(resp.StatusCode))))
	res.Set("url", resp.Request.URL.String())
	hdr := vm.NewObject()
	for k, vs := range resp.Header {
		hdr.Set(strings.ToLower(k), strings.Join(vs, ", "))
	}
	res.Set("headers", hdr)
	res.Set("text", func(goja.FunctionCall) goja.Value {
		return resolved(vm, func() (goja.Value, error) { return vm.ToValue(text), nil })
	})
	res.Set("json", func(goja.FunctionCall) goja.Value {
		return resolved(vm, func() (goja.Value, error) {
			var parsed any
			if err := json.Unmarshal(data, &parsed); err != nil {
				return nil, fmt.Errorf("json: %w", err)
			}
			return vm.ToValue(parsed), nil
		})
	})
	return res, nil
}

// formatValue renders a console argument: strings verbatim, everything else
// as JSON (falling back to goja's String()) — closer to what a developer
// expects from console.log than "[object Object]".
func formatValue(v goja.Value) string {
	if v == nil || goja.IsUndefined(v) {
		return "undefined"
	}
	if goja.IsNull(v) {
		return "null"
	}
	switch v.ExportType().Kind().String() {
	case "string":
		return v.String()
	}
	if obj, ok := v.(*goja.Object); ok {
		// Errors: stack beats JSON ("{}").
		if stack := obj.Get("stack"); stack != nil && !goja.IsUndefined(stack) {
			return stack.String()
		}
		if b, err := json.Marshal(obj.Export()); err == nil {
			return string(b)
		}
	}
	return v.String()
}

// logBuffer collects console lines up to a byte cap, appending one truncation
// marker when the cap is hit.
type logBuffer struct {
	sb        strings.Builder
	max       int
	truncated bool
}

func (b *logBuffer) WriteLine(line string) {
	if b.truncated {
		return
	}
	if b.sb.Len()+len(line)+1 > b.max {
		b.truncated = true
		b.sb.WriteString("… log truncated\n")
		return
	}
	b.sb.WriteString(line)
	b.sb.WriteByte('\n')
}

func (b *logBuffer) String() string { return b.sb.String() }

// --- database access ---------------------------------------------------------

// dbSession holds the handles a run opened, one per database title, so two
// db`X` uses in the same script share a connection. It is used from the single
// goroutine running the VM and closed when the run ends.
type dbSession struct {
	provider DBProvider
	handles  map[string]DBHandle
}

// get returns the run's handle for name, opening it on first use.
func (s *dbSession) get(ctx context.Context, name string) (DBHandle, error) {
	if h, ok := s.handles[name]; ok {
		return h, nil
	}
	h, err := s.provider.Open(ctx, name)
	if err != nil {
		return nil, err
	}
	if s.handles == nil {
		s.handles = map[string]DBHandle{}
	}
	s.handles[name] = h
	return h, nil
}

func (s *dbSession) closeAll() {
	for _, h := range s.handles {
		h.Close()
	}
	s.handles = nil
}

// DBTagUsage is the error a wrong call shape gets. The literal-title rule is
// not stylistic: the server scans script and dashboard source for db`Title` to record which
// databases a script uses, and an interpolated title would be invisible to it.
const DBTagUsage = "db must be used as db`Title` with a literal title (no ${} interpolation), " +
	"so the code that uses a database can be found"

// DBTagTitle enforces the tag shape: exactly one string piece, no
// interpolations. A template tag is called with (stringsArray, ...values),
// where the array carries a `raw` property — that is what distinguishes
// db`Local` from db("Local").
func DBTagTitle(call goja.FunctionCall) (string, bool) {
	if len(call.Arguments) != 1 {
		return "", false
	}
	arr, ok := call.Argument(0).(*goja.Object)
	if !ok {
		return "", false
	}
	raw := arr.Get("raw")
	if raw == nil || goja.IsUndefined(raw) {
		return "", false
	}
	if arr.Get("length").ToInteger() != 1 {
		return "", false
	}
	v := arr.Get("0")
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return "", false
	}
	title := strings.TrimSpace(v.String())
	if title == "" {
		return "", false
	}
	return title, true
}

// dbHandleObject implements the db tag: it validates the call shape and
// returns {query, exec} bound to the named database. Nothing is opened here —
// the provider is called on the first query/exec, so naming a database a
// branch never reaches costs no connection.
func dbHandleObject(ctx context.Context, vm *goja.Runtime, dbs *dbSession, call goja.FunctionCall) goja.Value {
	if dbs.provider == nil {
		panic(newError(vm, "database access is not available here"))
	}
	title, ok := DBTagTitle(call)
	if !ok {
		panic(newError(vm, DBTagUsage))
	}
	obj := vm.NewObject()
	obj.Set("title", title)
	obj.Set("query", func(call goja.FunctionCall) goja.Value {
		return resolved(vm, func() (goja.Value, error) {
			sql, args, err := dbCallArgs(call)
			if err != nil {
				return nil, err
			}
			h, err := dbs.get(ctx, title)
			if err != nil {
				return nil, err
			}
			cols, rows, err := h.Query(ctx, sql, args...)
			if err != nil {
				return nil, err
			}
			return dbRowsValue(vm, cols, rows), nil
		})
	})
	obj.Set("exec", func(call goja.FunctionCall) goja.Value {
		return resolved(vm, func() (goja.Value, error) {
			sql, args, err := dbCallArgs(call)
			if err != nil {
				return nil, err
			}
			h, err := dbs.get(ctx, title)
			if err != nil {
				return nil, err
			}
			n, err := h.Exec(ctx, sql, args...)
			if err != nil {
				return nil, err
			}
			return vm.ToValue(n), nil
		})
	})
	return obj
}

// dbCallArgs splits a query/exec call into the SQL string and its bind
// parameters.
func dbCallArgs(call goja.FunctionCall) (string, []any, error) {
	first := call.Argument(0)
	if goja.IsUndefined(first) || goja.IsNull(first) || strings.TrimSpace(first.String()) == "" {
		return "", nil, errors.New("db: the SQL string is required")
	}
	args := make([]any, 0, len(call.Arguments))
	for _, a := range call.Arguments[1:] {
		v, err := dbArg(a)
		if err != nil {
			return "", nil, err
		}
		args = append(args, v)
	}
	return first.String(), args, nil
}

// dbArg converts one JS bind parameter to something a driver understands:
// strings, numbers, booleans, null and Dates pass through; objects and arrays
// are JSON-encoded, so they bind to json/jsonb columns.
func dbArg(v goja.Value) (any, error) {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil, nil
	}
	switch ex := v.Export().(type) {
	case string, bool, int64, float64, time.Time:
		return ex, nil
	default:
		b, err := json.Marshal(ex)
		if err != nil {
			return nil, fmt.Errorf("db: argument cannot be used as a parameter: %w", err)
		}
		return string(b), nil
	}
}

// dbRowsValue builds the JS array of row objects. The keys are Set in column
// order (never via a Go map, whose iteration order would scramble them), so
// Object.keys(row) reads like the SELECT list.
func dbRowsValue(vm *goja.Runtime, cols []string, rows [][]any) goja.Value {
	out := make([]any, len(rows))
	for i, row := range rows {
		obj := vm.NewObject()
		for j, c := range cols {
			if j < len(row) {
				obj.Set(c, vm.ToValue(row[j]))
			}
		}
		out[i] = obj
	}
	return vm.ToValue(out)
}
