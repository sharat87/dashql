// Package jsrun executes a user's JavaScript in a goja sandbox.
//
// goja is a pure-Go ECMAScript interpreter with NO host access of its own: no
// filesystem, no network, no process, no require/import. The only way a script
// can touch the outside world is through the handful of globals installed here
// (console, fetch, sleep, btoa, atob, db, $storage, connection) — so the sandbox is
// exactly that list, and nothing else needs blocking. Everything a script can
// do is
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
// $storage is the script's private key/value store for state that outlives a
// run ({set({key: value, …}), get(key)}), backed by a StorageProvider supplied
// by the caller — the server binds it to the script's own rows. Like db, it
// is not always usable: a nil provider still installs the object but every
// call throws "not available".
//
// connection is the third provider-backed global, and a template tag for the
// reason db is one: connection`Dropbox` names one of the owner's connections
// by a literal title, and `await c.token()` resolves to its secret — a pasted
// API key, or a current OAuth access token. Every secret handed out is
// remembered for the run and cut out of what the run leaves behind (its log,
// its error, its returned value), so a script that prints a token stores
// "[connection Dropbox]" instead.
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
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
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

// StorageProvider backs the $storage global: a per-script key/value store a
// script uses to carry state across runs. It is supplied by the caller (the
// server) so this package stays free of any database driver. The store is
// already scoped to one script by whatever supplied it (the server binds the
// provider to a script id), so these calls take no identity. Values are JSON-natural (string, number, boolean,
// null, object, array), mirroring what dbArg accepts.
type StorageProvider interface {
	// Get returns the stored value, or nil when the key is absent. There is
	// deliberately no distinction between "missing" and "explicitly null":
	// both come back nil, so Set(name, nil) is how a script clears a key.
	Get(ctx context.Context, name string) (any, error)
	// Set writes value under name; a nil value clears the key. When values
	// is a map, every present key is written (nil values cleared) and absent
	// keys are left untouched — one atomic write for the whole batch.
	Set(ctx context.Context, values map[string]any) error
}

// ConnectionProvider backs the connection global: it resolves a connection
// the code names — by title, owner-scoped — to the secret to authenticate
// with right now. Supplied by the caller, like DBProvider; when it is nil the
// global refuses every call.
type ConnectionProvider interface {
	Token(ctx context.Context, name string) (string, error)
}

// Options configure one run: the limits it is bounded by, the optional
// database access granted, and — for Script runs — the event that caused it.
type Options struct {
	Limits Limits
	DB     DBProvider
	// Storage backs $storage. When nil (a dashboard evaluation), calls throw
	// "storage is not available here".
	Storage StorageProvider
	// Connections backs the connection tag; nil means none are available.
	Connections ConnectionProvider
	Event       *Event
}

// Event is the reason a script ran, from the Go side. It is flattened into
// the growable JSON format a script's main(event) receives: key "type" plus
// the per-type keys (EmailFrom, EmailTo, …). The pointer form keeps Options
// zero-valued for plain Run calls; Event carries the fields, and the wire
// object each concrete event becomes is assembled in Event.toValue.
type Event struct {
	Type string

	EmailFrom        string
	EmailTo          []string
	EmailSubject     string
	EmailText        string
	EmailHTML        string
	EmailAttachments []EmailAttachment
}

// EmailAttachment is one attachment: its metadata, and its bytes on demand.
// Content is called at most once, from the script's `await a.text()` or
// `await a.base64()`, so a run that never looks at an attachment never pays
// for it; nil means the content is not available (a synthetic event).
type EmailAttachment struct {
	Filename    string
	ContentType string
	Size        int64
	Content     func(ctx context.Context) ([]byte, error)
}

// toValue flattens the event into the object handed to main(event). The
// contract — a strict, discriminated union on "type" — is a floor, not a
// wall: this is a growable JSON format, and existing scripts keep working as
// new events (or new keys on existing events) are added. goja marshals maps
// through encoding/json, so a map[string]any nests cleanly as JSON.
func (e *Event) toValue() map[string]any {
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
			atts = append(atts, map[string]any{"filename": a.Filename, "contentType": a.ContentType, "size": a.Size})
		}
		m["attachments"] = atts
	}
	return m
}

// Result is the outcome of one run. Err is nil on success; otherwise it is
// the thrown JS error, a timeout, or a failure to compile. Value is what a
// top-level `return` in the code returned (an awaited value settles first),
// exported to plain Go values — nil when the code returns nothing. A script's
// return value is stored on its run and shown beside the log (migration 029);
// the dashboard runtime returns its widgets this way.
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
	secrets := &runSecrets{}
	installGlobals(ctx, vm, logBuf, client, lim, dbs, opts, secrets)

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
	res.Value = secrets.scrubValue(res.Value)
	if res.Err != nil {
		res.Err = errors.New(secrets.scrub(res.Err.Error()))
	}
	res.Log = secrets.scrub(logBuf.String())
	res.Duration = time.Since(start)
	// A timeout surfaces from goja as an InterruptedError; ctx also tells us
	// unambiguously. Prefer the plain sentinel so callers can errors.Is it.
	if ctx.Err() != nil {
		res.Err = fmt.Errorf("%w after %s", ErrTimeout, lim.Timeout)
	}
	return res
}

// RunScript runs a user script: code declaring `function main(event) {}`,
// called with the event from opts.Event (nil means no event). The return
// value of main is captured as Result.Value (stored as script_runs.result);
// the rest of a script's outcome is its side effects, read from Result.Log. This is what the scheduler, "run now", the agent's run_script and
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
	_, err := compile(code)
	return err
}

// compile wraps code as Run does and compiles it. The wrapper is on the
// script's first line so its own line numbers are preserved in error stacks;
// the trailing newline guards against a final `//` comment swallowing the
// closing brace.
func compile(code string) (*goja.Program, error) {
	prog, err := goja.Compile("script.js", "(async () => {"+code+"\n})()", false)
	if err != nil {
		msg := cleanCompileError(err)
		// await in a plain function compiles as an unexpected identifier,
		// which says nothing of the cause.
		if awaitWord.MatchString(code) && !asyncFunction.MatchString(code) {
			msg += " — await is only allowed inside an async function: declare async function main(…)"
		}
		return nil, fmt.Errorf("syntax error: %s", msg)
	}
	return prog, nil
}

// run compiles and executes the wrapped script, returning the JS error (if
// any) as a Go error with the goja stack included.
func run(vm *goja.Runtime, code string) (any, error) {
	prog, err := compile(code)
	if err != nil {
		return nil, err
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
		return nil, errors.New(formatThrown(p.Result()))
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
func formatThrown(v goja.Value) string {
	if obj, ok := v.(*goja.Object); ok {
		if stack := obj.Get("stack"); stack != nil && !goja.IsUndefined(stack) {
			return stack.String()
		}
	}
	return "Uncaught " + v.String()
}

// cleanCompileError strips goja's "SyntaxError: script.js: " prefix noise so
// the message reads as "Line 3:5 Unexpected token".
var (
	awaitWord     = regexp.MustCompile(`\bawait\b`)
	asyncFunction = regexp.MustCompile(`\basync\s+function\b|\basync\s*\(|\basync\s+\w+\s*=>`)
)

func cleanCompileError(err error) string {
	msg := err.Error()
	msg = strings.TrimPrefix(msg, "SyntaxError: ")
	msg = strings.TrimPrefix(msg, "script.js: ")
	return msg
}

// --- host globals ------------------------------------------------------------

// numberLocaleString replaces Number.prototype.toLocaleString (see
// installGlobals): 1234567.891 → "1,234,567.891", at most 3 decimals by
// default, minimumFractionDigits / maximumFractionDigits honoured.
const numberLocaleString = `Object.defineProperty(Number.prototype, "toLocaleString", {
  writable: true, configurable: true,
  value: function (locales, options) {
    const n = Number(this)
    if (!isFinite(n)) return String(n)
    const o = options || {}
    const min = o.minimumFractionDigits === undefined ? 0 : o.minimumFractionDigits
    const max = o.maximumFractionDigits === undefined ? Math.max(min, 3) : o.maximumFractionDigits
    let s = Math.abs(n).toFixed(max)
    let [whole, frac] = s.split(".")
    frac = (frac || "").replace(/0+$/, "")
    while (frac.length < min) frac += "0"
    whole = whole.replace(/\B(?=(\d{3})+(?!\d))/g, ",")
    return (n < 0 && Number(s) !== 0 ? "-" : "") + whole + (frac ? "." + frac : "")
  },
})`

func installGlobals(ctx context.Context, vm *goja.Runtime, logBuf *logBuffer, client *http.Client, lim Limits, dbs *dbSession, opts Options, secrets *runSecrets) {
	storage, event := opts.Storage, opts.Event
	// goja has no Intl: toLocaleString() leaves digits ungrouped and
	// toLocaleString("en-US") throws, reading the locale as a radix. Code
	// formatting a count or an amount writes exactly that, so numbers get
	// the en-US grouping it expects; a locale argument is accepted and
	// ignored, as is every option but the fraction digits.
	if _, err := vm.RunString(numberLocaleString); err != nil {
		panic(fmt.Sprintf("jsrun: installing toLocaleString: %v", err))
	}
	vm.Set("connection", func(call goja.FunctionCall) goja.Value {
		return connectionObject(ctx, vm, opts.Connections, secrets, call)
	})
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
		return resolved(ctx, vm, func() (goja.Value, error) {
			return doFetch(ctx, vm, client, lim, call)
		})
	})

	vm.Set("sleep", func(call goja.FunctionCall) goja.Value {
		return resolved(ctx, vm, func() (goja.Value, error) {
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

	vm.Set("$storage", storageObject(ctx, vm, storage))

	// __dashql_event carries the event that caused this run (nil when there is
	// none). It is not part of the script-visible API: the Script trailer reads
	// it and passes its value to main(event). Plain Run callers ignore it.
	if event != nil {
		vm.Set("__dashql_event", eventObject(ctx, vm, event))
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

// eventObject is the event as main(event) sees it: toValue's plain data,
// plus `text()`, `base64()` and `bytes()` on every email attachment, each a
// promise of the content fetched through EmailAttachment.Content (once, then
// cached).
func eventObject(ctx context.Context, vm *goja.Runtime, event *Event) goja.Value {
	obj := vm.ToValue(event.toValue()).(*goja.Object)
	if event.Type != "email" {
		return obj
	}
	atts := obj.Get("attachments").(*goja.Object)
	for i := range event.EmailAttachments {
		a := event.EmailAttachments[i]
		ao := atts.Get(strconv.Itoa(i)).(*goja.Object)
		var once sync.Once
		var content []byte
		var loadErr error
		load := func() ([]byte, error) {
			once.Do(func() {
				if a.Content == nil {
					loadErr = errors.New("attachment " + a.Filename + ": content is not available in this run")
					return
				}
				content, loadErr = a.Content(ctx)
			})
			return content, loadErr
		}
		ao.Set("text", func(call goja.FunctionCall) goja.Value {
			return resolved(ctx, vm, func() (goja.Value, error) {
				b, err := load()
				if err != nil {
					return nil, err
				}
				return vm.ToValue(string(b)), nil
			})
		})
		ao.Set("base64", func(call goja.FunctionCall) goja.Value {
			return resolved(ctx, vm, func() (goja.Value, error) {
				b, err := load()
				if err != nil {
					return nil, err
				}
				return vm.ToValue(base64.StdEncoding.EncodeToString(b)), nil
			})
		})
		ao.Set("bytes", func(call goja.FunctionCall) goja.Value {
			return resolved(ctx, vm, func() (goja.Value, error) {
				b, err := load()
				if err != nil {
					return nil, err
				}
				return newUint8Array(vm, b)
			})
		})
	}
	return obj
}

// newUint8Array hands bytes to a script as a Uint8Array over its own copy,
// so what the script does to it never reaches the Go side's slice.
func newUint8Array(vm *goja.Runtime, b []byte) (goja.Value, error) {
	return vm.New(vm.Get("Uint8Array"), vm.ToValue(vm.NewArrayBuffer(append([]byte(nil), b...))))
}

// binaryBody reads a fetch body given as bytes: an ArrayBuffer, or a view
// over one (a typed array, a DataView), of which only the viewed range is
// sent. ok is false for anything else.
func binaryBody(v goja.Value) (b []byte, ok bool) {
	if ab, isBuf := v.Export().(goja.ArrayBuffer); isBuf {
		return ab.Bytes(), true
	}
	obj, isObj := v.(*goja.Object)
	if !isObj {
		return nil, false
	}
	buf := obj.Get("buffer")
	if buf == nil {
		return nil, false
	}
	ab, isBuf := buf.Export().(goja.ArrayBuffer)
	if !isBuf {
		return nil, false
	}
	all := ab.Bytes()
	off, n := obj.Get("byteOffset").ToInteger(), obj.Get("byteLength").ToInteger()
	if off < 0 || n < 0 || off+n > int64(len(all)) {
		return nil, false
	}
	return all[off : off+n], true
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
//
// A blocking fn (sleep, fetch, db…) returns early when ctx is done. Run's
// watcher goroutine interrupts the VM then too, but it may not have been
// scheduled yet, and the script would carry on past its deadline. So
// interrupt here, on the VM's own goroutine, before handing control back.
func resolved(ctx context.Context, vm *goja.Runtime, fn func() (goja.Value, error)) goja.Value {
	p, resolve, reject := vm.NewPromise()
	v, err := fn()
	if ctx.Err() != nil {
		vm.Interrupt(ErrTimeout)
	}
	if err != nil {
		reject(newError(vm, err.Error()))
	} else {
		resolve(v)
	}
	return vm.ToValue(p)
}

// doFetch implements the subset of WHATWG fetch a script plausibly needs:
// fetch(url, {method, headers, body}) → {status, ok, statusText, url,
// headers, text(), json(), bytes(), base64()}. A request body is a string
// (sent as UTF-8) or bytes (binaryBody), sent as they are. The response is
// read eagerly (up to the cap) so its accessors are instant promises;
// bytes() and base64() give it unaltered, where text() would mangle anything
// that is not UTF-8.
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
			if raw, ok := binaryBody(b); ok {
				body = bytes.NewReader(raw)
			} else if _, isObj := b.(*goja.Object); isObj {
				return nil, errors.New("fetch: body must be a string or bytes (a Uint8Array or ArrayBuffer) — JSON.stringify an object first")
			} else {
				body = strings.NewReader(b.String())
			}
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
		return resolved(ctx, vm, func() (goja.Value, error) { return vm.ToValue(text), nil })
	})
	// json() parses with the runtime's own JSON.parse, not through a Go
	// map, so an object's keys keep the order the response had them in
	// (rowsToTable's columns follow it).
	res.Set("json", func(goja.FunctionCall) goja.Value {
		return resolved(ctx, vm, func() (goja.Value, error) {
			parse, ok := goja.AssertFunction(vm.Get("JSON").ToObject(vm).Get("parse"))
			if !ok {
				return nil, errors.New("json: JSON.parse is not available")
			}
			v, err := parse(goja.Undefined(), vm.ToValue(string(data)))
			if err != nil {
				return nil, fmt.Errorf("json: %w", err)
			}
			return v, nil
		})
	})
	res.Set("bytes", func(goja.FunctionCall) goja.Value {
		return resolved(ctx, vm, func() (goja.Value, error) { return newUint8Array(vm, data) })
	})
	res.Set("base64", func(goja.FunctionCall) goja.Value {
		return resolved(ctx, vm, func() (goja.Value, error) {
			return vm.ToValue(base64.StdEncoding.EncodeToString(data)), nil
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

// dbTagUsage is the error a wrong call shape gets. The literal-title rule is
// not stylistic: the server scans script and dashboard source for db`Title` to record which
// databases a script uses, and an interpolated title would be invisible to it.
const dbTagUsage = "db must be used as db`Title` with a literal title (no ${} interpolation), " +
	"so the code that uses a database can be found"

// tagTitle enforces the tag shape: exactly one string piece, no
// interpolations. A template tag is called with (stringsArray, ...values),
// where the array carries a `raw` property — that is what distinguishes
// db`Local` from db("Local").
func tagTitle(call goja.FunctionCall) (string, bool) {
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
	title, ok := tagTitle(call)
	if !ok {
		panic(newError(vm, dbTagUsage))
	}
	obj := vm.NewObject()
	obj.Set("title", title)
	obj.Set("query", func(call goja.FunctionCall) goja.Value {
		return resolved(ctx, vm, func() (goja.Value, error) {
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
		return resolved(ctx, vm, func() (goja.Value, error) {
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

// --- connections -------------------------------------------------------------

// connectionTagUsage is the error for any call that is not the tag form.
const connectionTagUsage = "connection must be used as connection`Title` with a literal title (no ${} interpolation), " +
	"so the code that uses a connection can be found"

// connectionObject implements the connection tag: {title, token()}. Nothing
// is resolved here — the provider is asked on each token() call, so a token
// read late in a long run is one that is still valid.
func connectionObject(ctx context.Context, vm *goja.Runtime, p ConnectionProvider, secrets *runSecrets, call goja.FunctionCall) goja.Value {
	if p == nil {
		panic(newError(vm, "connections are not available here"))
	}
	title, ok := tagTitle(call)
	if !ok {
		panic(newError(vm, connectionTagUsage))
	}
	obj := vm.NewObject()
	obj.Set("title", title)
	obj.Set("token", func(goja.FunctionCall) goja.Value {
		return resolved(ctx, vm, func() (goja.Value, error) {
			tok, err := p.Token(ctx, title)
			if err != nil {
				return nil, err
			}
			secrets.add(title, tok)
			return vm.ToValue(tok), nil
		})
	})
	return obj
}

// runSecrets is every connection secret one run was handed, so they can be
// cut out of what the run leaves behind. It matches the secret verbatim: a
// script that encodes one (base64 for a Basic header, say) and prints that
// is not caught.
type runSecrets struct {
	list []runSecret
}

type runSecret struct{ title, value string }

func (r *runSecrets) add(title, value string) {
	if value == "" {
		return
	}
	for _, s := range r.list {
		if s.value == value {
			return
		}
	}
	r.list = append(r.list, runSecret{title, value})
}

func (r *runSecrets) scrub(text string) string {
	for _, s := range r.list {
		text = strings.ReplaceAll(text, s.value, "[connection "+s.title+"]")
	}
	return text
}

// scrubValue scrubs every string inside a run's returned value — the plain
// maps and slices goja exports — keys included.
func (r *runSecrets) scrubValue(v any) any {
	if len(r.list) == 0 {
		return v
	}
	switch t := v.(type) {
	case string:
		return r.scrub(t)
	case []any:
		for i := range t {
			t[i] = r.scrubValue(t[i])
		}
	case map[string]any:
		for k, e := range t {
			delete(t, k)
			t[r.scrub(k)] = r.scrubValue(e)
		}
	}
	return v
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

// storageObject builds the {set, get} object a script reaches as $storage.
// It is a plain object (not a callable): set takes exactly one argument, an
// object of {name: value}; get takes one name.
func storageObject(ctx context.Context, vm *goja.Runtime, p StorageProvider) goja.Value {
	obj := vm.NewObject()
	obj.Set("set", func(call goja.FunctionCall) goja.Value {
		return resolved(ctx, vm, func() (goja.Value, error) {
			if p == nil {
				return nil, errors.New("storage is not available here")
			}
			values, err := storageSetArgs(call)
			if err != nil {
				return nil, err
			}
			if err := p.Set(ctx, values); err != nil {
				return nil, err
			}
			return goja.Undefined(), nil
		})
	})
	obj.Set("get", func(call goja.FunctionCall) goja.Value {
		return resolved(ctx, vm, func() (goja.Value, error) {
			if p == nil {
				return nil, errors.New("storage is not available here")
			}
			name, ok := storageName(call)
			if !ok {
				return nil, errors.New("$storage.get(key): key must be a non-empty string")
			}
			v, err := p.Get(ctx, name)
			if err != nil {
				return nil, err
			}
			return vm.ToValue(v), nil
		})
	})
	return obj
}

// storageSetArgs turns the single object argument of set into a Go map.
// Exactly one argument, which must be a plain object; an array/function/
// string is rejected. null/undefined values become Go nil (→ JSON null, the
// "cleared" state); every other value is exported through goja.
func storageSetArgs(call goja.FunctionCall) (map[string]any, error) {
	if len(call.Arguments) != 1 {
		return nil, errors.New("$storage.set({key: value, …}): pass one object of {key: value}")
	}
	arg := call.Argument(0)
	obj, ok := arg.(*goja.Object)
	if !ok {
		return nil, errors.New("$storage.set({key: value, …}): argument must be an object of {key: value}")
	}
	// An array is an *Object in goja; reject it so the contract stays "a plain
	// object of key/value pairs". A plain object exports as map[string]any, an
	// array as []any — that is the discriminator.
	if _, isArr := arg.Export().([]any); isArr {
		return nil, errors.New("$storage.set({key: value, …}): argument must be an object of {key: value}, not an array")
	}
	values := make(map[string]any, len(obj.Keys()))
	for _, k := range obj.Keys() {
		v := obj.Get(k)
		var out any
		switch {
		case v == nil || goja.IsUndefined(v) || goja.IsNull(v):
			out = nil
		default:
			out = v.Export()
			// A function/symbol can't round-trip to JSON; let the provider's
			// marshal fail loudly rather than silently storing "<undefined>".
			if _, isFn := out.(func(goja.FunctionCall) goja.Value); isFn {
				return nil, fmt.Errorf("$storage.set: value for %q cannot be stored (not JSON)", k)
			}
		}
		values[k] = out
	}
	return values, nil
}

// storageName extracts the single string key for get.
func storageName(call goja.FunctionCall) (string, bool) {
	if len(call.Arguments) != 1 {
		return "", false
	}
	a := call.Argument(0)
	if goja.IsUndefined(a) || goja.IsNull(a) {
		return "", false
	}
	name := strings.TrimSpace(a.String())
	if name == "" {
		return "", false
	}
	return name, true
}
