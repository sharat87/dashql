package jsrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testOpts() Options {
	l := DefaultLimits
	l.Timeout = 5 * time.Second
	return Options{Limits: l}
}

func TestConsoleAndAwait(t *testing.T) {
	r := Run(context.Background(), `
		console.log("hello", 42, {a: [1, "x"]}, null, undefined)
		const v = await Promise.resolve(7)
		console.warn("v is", v)
	`, testOpts())
	if r.Err != nil {
		t.Fatalf("unexpected error: %v", r.Err)
	}
	want := "hello 42 {\"a\":[1,\"x\"]} null undefined\nWARN: v is 7\n"
	if r.Log != want {
		t.Fatalf("log = %q, want %q", r.Log, want)
	}
}

func TestFetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Echo-Auth", req.Header.Get("Authorization"))
		if req.Method == http.MethodPost {
			w.WriteHeader(201)
		}
		b := strings.TrimSpace(string(body))
		if b == "" {
			b = "0"
		}
		w.Write([]byte(`{"method":"` + req.Method + `","body":` + b + `}`))
	}))
	defer srv.Close()

	r := Run(context.Background(), `
		const res = await fetch("`+srv.URL+`/x", {
			method: "POST",
			headers: {"Authorization": "Bearer " + btoa("k")},
			body: JSON.stringify({n: 1}),
		})
		console.log(res.status, res.ok, res.headers["x-echo-auth"])
		const data = await res.json()
		console.log(data.method, data.body.n)
		// Promise chains work too, without await.
		return fetch("`+srv.URL+`/y").then(r => r.text()).then(t => console.log(t))
	`, testOpts())
	if r.Err != nil {
		t.Fatalf("unexpected error: %v\nlog:\n%s", r.Err, r.Log)
	}
	want := "201 true Bearer aw==\nPOST 1\n{\"method\":\"GET\",\"body\":0}\n"
	if r.Log != want {
		t.Fatalf("log = %q, want %q", r.Log, want)
	}
}

func TestThrownErrorHasStack(t *testing.T) {
	r := Run(context.Background(), `console.log("before")
function boom() { throw new Error("kaboom") }
boom()`, testOpts())
	if r.Err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(r.Err.Error(), "kaboom") || !strings.Contains(r.Err.Error(), "script.js:2") {
		t.Fatalf("error should carry message and line: %v", r.Err)
	}
	if r.Log != "before\n" {
		t.Fatalf("log before the throw should be kept: %q", r.Log)
	}
}

func TestRejectedAwait(t *testing.T) {
	r := Run(context.Background(), `await fetch("http://127.0.0.1:1/nope")`, testOpts())
	if r.Err == nil || !strings.Contains(r.Err.Error(), "fetch:") {
		t.Fatalf("expected a fetch error, got %v", r.Err)
	}
}

// TestReturnValue verifies a top-level `return` in the wrapped code is
// exported to Go via Result.Value — the plumbing the dashboard runtime relies
// on to get its widgets back.
func TestReturnValue(t *testing.T) {
	r := Run(context.Background(), `return {a: 1}`, testOpts())
	if r.Err != nil {
		t.Fatalf("unexpected error: %v", r.Err)
	}
	m, ok := r.Value.(map[string]any)
	if !ok {
		t.Fatalf("Value = %#v (%T), want a map", r.Value, r.Value)
	}
	if len(m) != 1 || fmt.Sprint(m["a"]) != "1" {
		t.Fatalf("Value = %#v, want {a: 1}", r.Value)
	}
}

// TestReturnValueAwaited verifies an awaited value settles before it becomes
// Result.Value — the dashboard trailer does `return await main()`.
func TestReturnValueAwaited(t *testing.T) {
	r := Run(context.Background(), `return await Promise.resolve({b: "x"})`, testOpts())
	if r.Err != nil {
		t.Fatalf("unexpected error: %v", r.Err)
	}
	m, ok := r.Value.(map[string]any)
	if !ok || fmt.Sprint(m["b"]) != "x" {
		t.Fatalf("Value = %#v, want {b: x}", r.Value)
	}
}

// TestNoReturnValueIsNil verifies code with no top-level return yields a nil
// Value — scripts (which never return anything) must see nil, not some zero
// value that could be mistaken for a real result.
func TestNoReturnValueIsNil(t *testing.T) {
	r := Run(context.Background(), `console.log("no return here")`, testOpts())
	if r.Err != nil {
		t.Fatalf("unexpected error: %v", r.Err)
	}
	if r.Value != nil {
		t.Fatalf("Value = %#v, want nil", r.Value)
	}
}

func TestSyntaxError(t *testing.T) {
	r := Run(context.Background(), `const = 1`, testOpts())
	if r.Err == nil || !strings.HasPrefix(r.Err.Error(), "syntax error:") {
		t.Fatalf("expected syntax error, got %v", r.Err)
	}
}

func TestTimeoutInterruptsLoop(t *testing.T) {
	o := testOpts()
	o.Limits.Timeout = 200 * time.Millisecond
	start := time.Now()
	r := Run(context.Background(), `while (true) {}`, o)
	if !errors.Is(r.Err, ErrTimeout) {
		t.Fatalf("expected timeout, got %v", r.Err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("interrupt took too long")
	}
}

func TestTimeoutInterruptsSleep(t *testing.T) {
	o := testOpts()
	o.Limits.Timeout = 200 * time.Millisecond
	r := Run(context.Background(), `await sleep(60000); console.log("late")`, o)
	if !errors.Is(r.Err, ErrTimeout) {
		t.Fatalf("expected timeout, got %v", r.Err)
	}
	if r.Log != "" {
		t.Fatalf("nothing should run after the timeout: %q", r.Log)
	}
}

func TestNoHostAccess(t *testing.T) {
	for _, name := range []string{"require", "process", "Deno", "Bun", "XMLHttpRequest", "WebSocket", "eval_fs"} {
		r := Run(context.Background(), `console.log(typeof `+name+`)`, testOpts())
		if r.Err != nil || r.Log != "undefined\n" {
			t.Fatalf("%s should be undefined: err=%v log=%q", name, r.Err, r.Log)
		}
	}
}

func TestLogCap(t *testing.T) {
	o := testOpts()
	o.Limits.MaxLogBytes = 40
	r := Run(context.Background(), `for (let i = 0; i < 100; i++) console.log("0123456789")`, o)
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	if !strings.HasSuffix(r.Log, "… log truncated\n") || len(r.Log) > 80 {
		t.Fatalf("log not capped: %q", r.Log)
	}
}

func TestResponseCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Write(make([]byte, 100))
	}))
	defer srv.Close()
	o := testOpts()
	o.Limits.MaxResponseBytes = 50
	r := Run(context.Background(), `await fetch("`+srv.URL+`")`, o)
	if r.Err == nil || !strings.Contains(r.Err.Error(), "larger than") {
		t.Fatalf("expected size error, got %v", r.Err)
	}
}

// --- db ----------------------------------------------------------------------

// fakeDB is a DBProvider that records what the sandbox asked for and answers
// with canned rows, so the JS-facing contract can be tested without Postgres.
type fakeDB struct {
	cols    []string
	rows    [][]any
	openErr map[string]string
	// opened counts Open calls per name; closed counts Close calls.
	opened map[string]int
	closed int
	lastSQL,
	lastName string
	lastArgs []any
}

func (f *fakeDB) Open(ctx context.Context, name string) (DBHandle, error) {
	if f.opened == nil {
		f.opened = map[string]int{}
	}
	f.opened[name]++
	if msg, ok := f.openErr[name]; ok {
		return nil, errors.New(msg)
	}
	f.lastName = name
	return &fakeHandle{db: f}, nil
}

type fakeHandle struct{ db *fakeDB }

func (h *fakeHandle) Query(ctx context.Context, sql string, args ...any) ([]string, [][]any, error) {
	h.db.lastSQL, h.db.lastArgs = sql, args
	if strings.Contains(sql, "boom") {
		return nil, nil, errors.New(`ERROR: relation "boom" does not exist (SQLSTATE 42P01)`)
	}
	return h.db.cols, h.db.rows, nil
}

func (h *fakeHandle) Exec(ctx context.Context, sql string, args ...any) (int64, error) {
	h.db.lastSQL, h.db.lastArgs = sql, args
	return 3, nil
}

func (h *fakeHandle) Close() { h.db.closed++ }

func dbOpts(f *fakeDB) Options {
	o := testOpts()
	o.DB = f
	return o
}

// TestDBQueryRowsAreObjects is the shape a script sees: an array of plain
// objects whose keys are in column order (not a Go map's random order).
func TestDBQueryRowsAreObjects(t *testing.T) {
	f := &fakeDB{
		cols: []string{"id", "title", "ok", "meta", "gone"},
		rows: [][]any{
			{int64(6), "six", true, map[string]any{"a": 1}, nil},
			{int64(7), "seven", false, nil, nil},
		},
	}
	r := Run(context.Background(), "const d = db`Local`\n"+`
		const rows = await d.query("select id, title from scripts where id > $1", 5)
		console.log(JSON.stringify(rows))
		console.log(Object.keys(rows[0]).join(","))
		console.log(rows[0].id + 1, rows[1].title, rows[0].meta.a, rows[0].gone === null)
	`, dbOpts(f))
	if r.Err != nil {
		t.Fatalf("unexpected error: %v\nlog:\n%s", r.Err, r.Log)
	}
	want := `[{"id":6,"title":"six","ok":true,"meta":{"a":1},"gone":null},` +
		`{"id":7,"title":"seven","ok":false,"meta":null,"gone":null}]` + "\n" +
		"id,title,ok,meta,gone\n7 seven 1 true\n"
	if r.Log != want {
		t.Fatalf("log = %q\nwant %q", r.Log, want)
	}
	if f.lastName != "Local" {
		t.Fatalf("opened %q, want Local", f.lastName)
	}
	if f.lastSQL != "select id, title from scripts where id > $1" || len(f.lastArgs) != 1 || f.lastArgs[0] != int64(5) {
		t.Fatalf("sql/args = %q %#v", f.lastSQL, f.lastArgs)
	}
	if f.closed != 1 {
		t.Fatalf("handle should be closed once at the end of the run, closed=%d", f.closed)
	}
}

// TestDBExecAndArgs covers exec's row count, the handle cache (one Open for
// repeated uses of the same title), and JSON-encoding of object arguments so
// they bind to json/jsonb.
func TestDBExecAndArgs(t *testing.T) {
	f := &fakeDB{}
	r := Run(context.Background(), "const d = db`Local`\n"+`
		const n = await d.exec("insert into t (a, b) values ($1, $2)", "x", 2)
		console.log(n, typeof n)
		await db`+"`Local`"+`.exec("update t set meta = $1, tags = $2 where a = $3", {k: [1, 2]}, ["p", "q"], null)
	`, dbOpts(f))
	if r.Err != nil {
		t.Fatalf("unexpected error: %v\nlog:\n%s", r.Err, r.Log)
	}
	if r.Log != "3 number\n" {
		t.Fatalf("log = %q", r.Log)
	}
	if f.opened["Local"] != 1 {
		t.Fatalf("the same title should open one handle, got %d", f.opened["Local"])
	}
	want := []any{`{"k":[1,2]}`, `["p","q"]`, nil}
	if len(f.lastArgs) != 3 || f.lastArgs[0] != want[0] || f.lastArgs[1] != want[1] || f.lastArgs[2] != nil {
		t.Fatalf("args = %#v, want %#v", f.lastArgs, want)
	}
}

// TestDBErrorsAreCatchable: every failure is a plain JS Error carrying the
// underlying message, so a script can try/catch it.
func TestDBErrorsAreCatchable(t *testing.T) {
	f := &fakeDB{openErr: map[string]string{"Nope": `unknown database "Nope" (configured: Local)`}}
	r := Run(context.Background(), "try { await db`Nope`.query('select 1') } catch (e) {\n"+`
			console.log(e instanceof Error, e.message)
		}
		try { await db`+"`Local`"+`.query("select * from boom") } catch (e) {
			console.log(e.message)
		}
	`, dbOpts(f))
	if r.Err != nil {
		t.Fatalf("unexpected error: %v\nlog:\n%s", r.Err, r.Log)
	}
	want := "true unknown database \"Nope\" (configured: Local)\n" +
		"ERROR: relation \"boom\" does not exist (SQLSTATE 42P01)\n"
	if r.Log != want {
		t.Fatalf("log = %q\nwant %q", r.Log, want)
	}
}

// TestDBHandlesClosedOnTimeout: an interrupted run still gives its connections
// back.
func TestDBHandlesClosedOnTimeout(t *testing.T) {
	f := &fakeDB{}
	o := dbOpts(f)
	o.Limits.Timeout = 200 * time.Millisecond
	r := Run(context.Background(), "await db`Local`.exec('select 1')\nwhile (true) {}", o)
	if !errors.Is(r.Err, ErrTimeout) {
		t.Fatalf("expected timeout, got %v", r.Err)
	}
	if f.closed != 1 {
		t.Fatalf("handle should be closed after a timeout, closed=%d", f.closed)
	}
}

// TestDBMustBeATagWithALiteralTitle: the tag form is what makes the databases
// a script uses readable from its source, so nothing else is accepted.
func TestDBMustBeATagWithALiteralTitle(t *testing.T) {
	cases := []string{
		"db(\"Local\")",
		"const x = 'Lo'; db`${x}cal`",
		"db``",
		"db`Local`.query`select 1`",
	}
	for _, code := range cases {
		r := Run(context.Background(), "try { "+code+"; console.log('no throw') } catch (e) { console.log(e.message) }", dbOpts(&fakeDB{}))
		if r.Err != nil {
			t.Fatalf("%s: unexpected error: %v", code, r.Err)
		}
		if code == "db`Local`.query`select 1`" {
			// query is a normal function; a tagged call reaches it as an
			// array, which is not a SQL string.
			if !strings.Contains(r.Log, "SQL string is required") && !strings.Contains(r.Log, "no throw") {
				t.Fatalf("%s: log = %q", code, r.Log)
			}
			continue
		}
		if !strings.Contains(r.Log, "db must be used as db`Title`") {
			t.Fatalf("%s: log = %q", code, r.Log)
		}
	}
}

// TestDBUnavailableWithoutProvider: places that don't grant database access
// (there are none today, but the option is nil-able) fail loudly.
func TestDBUnavailableWithoutProvider(t *testing.T) {
	r := Run(context.Background(), "try { db`Local` } catch (e) { console.log(e.message) }", testOpts())
	if r.Err != nil {
		t.Fatalf("unexpected error: %v", r.Err)
	}
	if r.Log != "database access is not available here\n" {
		t.Fatalf("log = %q", r.Log)
	}
}

// --- RunScript (the script entry point: function main(event)) -----------------

func TestRunScriptPassesEvent(t *testing.T) {
	o := testOpts()
	o.Event = &Event{Type: "schedule"}
	r := RunScript(context.Background(), `
		function main(event) {
			console.log("type=" + event.type, "keys=" + Object.keys(event).join(","))
		}
	`, o)
	if r.Err != nil {
		t.Fatalf("unexpected error: %v", r.Err)
	}
	if r.Log != "type=schedule keys=type\n" {
		t.Fatalf("log = %q", r.Log)
	}
}

func TestRunScriptEmailEventShape(t *testing.T) {
	o := testOpts()
	o.Event = &Event{
		Type:             "email",
		EmailFrom:        "a@b.c",
		EmailTo:          []string{"x@y.z"},
		EmailSubject:     "hi",
		EmailText:        "body",
		EmailHTML:        "<p>body</p>",
		EmailAttachments: []EmailAttachment{{Filename: "f.txt", ContentType: "text/plain"}},
	}
	r := RunScript(context.Background(), `
		async function main(event) {
			console.log(event.type, event.from, event.subject, event.text, event.html)
			console.log(event.to[0], event.attachments[0].filename + ":" + event.attachments[0].contentType)
		}
	`, o)
	if r.Err != nil {
		t.Fatalf("unexpected error: %v", r.Err)
	}
	want := "email a@b.c hi body <p>body</p>\nx@y.z f.txt:text/plain\n"
	if r.Log != want {
		t.Fatalf("log = %q, want %q", r.Log, want)
	}
}

// TestFetchBinary pins that bytes survive fetch in both directions: a
// Uint8Array, a view over part of a buffer and an ArrayBuffer are sent as
// they are, and bytes()/base64() return a response that is not UTF-8
// unaltered. An attachment's bytes() goes straight into a request body.
func TestFetchBinary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(body)
	}))
	defer srv.Close()

	o := testOpts()
	o.Event = &Event{
		Type: "email",
		EmailAttachments: []EmailAttachment{{
			Filename: "a.bin", ContentType: "application/octet-stream", Size: 3,
			Content: func(context.Context) ([]byte, error) { return []byte{0xff, 0x00, 0xfe}, nil },
		}},
	}
	r := RunScript(context.Background(), `
		async function echo(body) {
			const res = await fetch("`+srv.URL+`", {method: "POST", body})
			return res
		}
		async function main(event) {
			const u = new Uint8Array([0, 255, 128, 10, 200])
			let res = await echo(u)
			const back = await res.bytes()
			console.log(back instanceof Uint8Array, Array.from(back).join(","))
			console.log(await res.base64())
			console.log(Array.from(await (await echo(u.subarray(1, 3))).bytes()).join(","))
			console.log(Array.from(await (await echo(u.buffer)).bytes()).join(","))
			console.log(await (await echo(await event.attachments[0].bytes())).base64())
			try {
				await echo({a: 1})
			} catch (e) {
				console.log("caught:", e.message)
			}
		}
	`, o)
	if r.Err != nil {
		t.Fatalf("unexpected error: %v\nlog:\n%s", r.Err, r.Log)
	}
	want := "true 0,255,128,10,200\nAP+ACsg=\n255,128\n0,255,128,10,200\n/wD+\n" +
		"caught: fetch: body must be a string or bytes (a Uint8Array or ArrayBuffer) — JSON.stringify an object first\n"
	if r.Log != want {
		t.Fatalf("log = %q, want %q", r.Log, want)
	}
}

// TestRunScriptEmailAttachmentContent covers an attachment whose Content is
// set: text() and base64() each fetch it (once, then cached — Content is
// called exactly once even though both accessors and a repeat call to
// text() all read it), and size is exposed alongside filename/contentType.
func TestRunScriptEmailAttachmentContent(t *testing.T) {
	o := testOpts()
	var calls int
	o.Event = &Event{
		Type:         "email",
		EmailFrom:    "a@b.c",
		EmailSubject: "hi",
		EmailAttachments: []EmailAttachment{{
			Filename: "report.csv", ContentType: "text/csv", Size: 15,
			Content: func(context.Context) ([]byte, error) {
				calls++
				return []byte("id,amount\n1,42\n"), nil
			},
		}},
	}
	r := RunScript(context.Background(), `
		async function main(event) {
			const a = event.attachments[0]
			console.log("size=" + a.size)
			console.log(await a.text())
			console.log(await a.text())
			console.log(await a.base64())
		}
	`, o)
	if r.Err != nil {
		t.Fatalf("unexpected error: %v", r.Err)
	}
	want := "size=15\nid,amount\n1,42\n\nid,amount\n1,42\n\naWQsYW1vdW50CjEsNDIK\n"
	if r.Log != want {
		t.Fatalf("log = %q, want %q", r.Log, want)
	}
	if calls != 1 {
		t.Fatalf("Content should be called once (cached), got %d calls", calls)
	}
}

// TestRunScriptEmailAttachmentNoContent covers a synthetic event (the
// agent's run_script without `text` on the attachment) whose attachment has
// no Content: text()/base64() reject with a clear Error rather than
// panicking or hanging.
func TestRunScriptEmailAttachmentNoContent(t *testing.T) {
	o := testOpts()
	o.Event = &Event{
		Type:             "email",
		EmailFrom:        "a@b.c",
		EmailAttachments: []EmailAttachment{{Filename: "report.csv", ContentType: "text/csv"}},
	}
	r := RunScript(context.Background(), `
		async function main(event) {
			try {
				await event.attachments[0].text()
				console.log("should not get here")
			} catch (e) {
				console.log("caught:", e.message)
			}
		}
	`, o)
	if r.Err != nil {
		t.Fatalf("unexpected error: %v", r.Err)
	}
	want := "caught: attachment report.csv: content is not available in this run\n"
	if r.Log != want {
		t.Fatalf("log = %q, want %q", r.Log, want)
	}
}

func TestRunScriptTopLevelAwaitInMain(t *testing.T) {
	o := testOpts()
	o.Event = &Event{Type: "manual"}
	r := RunScript(context.Background(), `
		async function main(event) {
			const v = await Promise.resolve(9)
			console.log("v=" + v, "type=" + event.type)
		}
	`, o)
	if r.Err != nil {
		t.Fatalf("unexpected error: %v", r.Err)
	}
	if r.Log != "v=9 type=manual\n" {
		t.Fatalf("log = %q", r.Log)
	}
}

func TestRunScriptMissingMainFails(t *testing.T) {
	r := RunScript(context.Background(), `console.log("no main here")`, testOpts())
	if r.Err == nil || !strings.Contains(r.Err.Error(), "main") {
		t.Fatalf("expected a ReferenceError about main, got %v", r.Err)
	}
}

func TestRunScriptNilEvent(t *testing.T) {
	// A nil Options.Event still calls main with exactly one (undefined) arg.
	r := RunScript(context.Background(), `
		function main(event) {
			console.log("argc=" + arguments.length)
		}
	`, testOpts())
	if r.Err != nil {
		t.Fatalf("unexpected error: %v", r.Err)
	}
	if r.Log != "argc=1\n" {
		t.Fatalf("log = %q", r.Log)
	}
}

type fakeConnections map[string]string

func (f fakeConnections) Token(_ context.Context, name string) (string, error) {
	tok, ok := f[name]
	if !ok {
		return "", errors.New("no connection titled " + name)
	}
	return tok, nil
}

// TestConnectionTag pins the tag's shape and the scrub: connection`Title`
// only, a secret is usable in the run (its length, a fetch header) but what
// the run leaves behind names the connection instead, and without a
// provider the global refuses.
func TestConnectionTag(t *testing.T) {
	o := testOpts()
	o.Connections = fakeConnections{"Drive": "tok-abcdef-123456"}
	r := Run(context.Background(), `
		const c = connection`+"`Drive`"+`
		const tok = await c.token()
		console.log(c.title, tok.length, "Bearer " + tok)
		for (const bad of [() => connection("Drive"), () => connection`+"`${'Dr'}ive`"+`]) {
			try { bad() } catch (e) { console.log("caught:", e.message.slice(0, 44)) }
		}
		try { await connection`+"`Nope`"+`.token() } catch (e) { console.log("caught:", e.message) }
		return {tok, nested: [{tok}]}
	`, o)
	if r.Err != nil {
		t.Fatalf("unexpected error: %v\nlog:\n%s", r.Err, r.Log)
	}
	want := "Drive 17 Bearer [connection Drive]\n" +
		"caught: connection must be used as connection`Title`\n" +
		"caught: connection must be used as connection`Title`\n" +
		"caught: no connection titled Nope\n"
	if r.Log != want {
		t.Fatalf("log = %q, want %q", r.Log, want)
	}
	if got, _ := json.Marshal(r.Value); string(got) != `{"nested":[{"tok":"[connection Drive]"}],"tok":"[connection Drive]"}` {
		t.Fatalf("value = %s", got)
	}

	r = Run(context.Background(), "connection`Drive`", testOpts())
	if r.Err == nil || !strings.Contains(r.Err.Error(), "connections are not available here") {
		t.Fatalf("nil provider: %v", r.Err)
	}
}

// TestCheckAwaitHint: await in a plain function is a syntax error goja
// reports as an unexpected identifier; the message names the cause.
func TestCheckAwaitHint(t *testing.T) {
	err := Check("function main() {\n  const r = await fetch(\"https://example.com\")\n}")
	if err == nil || !strings.Contains(err.Error(), "declare async function main") {
		t.Fatalf("got %v, want the async hint", err)
	}
	if err := Check("async function main() {\n  const r = await fetch(\"https://example.com\")\n}"); err != nil {
		t.Fatalf("async main: %v", err)
	}
	// A syntax error with nothing to do with await gets no hint.
	if err := Check("function main() { return ) }"); err == nil || strings.Contains(err.Error(), "async") {
		t.Fatalf("got %v, want a plain syntax error", err)
	}
}

// TestFetchJSONKeepsKeyOrder: res.json() parses with JSON.parse, so an
// object's keys come back in the response's order (a Go map would shuffle
// them, and rowsToTable's columns follow it).
func TestFetchJSONKeepsKeyOrder(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Write([]byte(`{"repo":"x","stars":3,"description":"d","language":"Go","archived":false}`))
	}))
	defer srv.Close()
	for i := 0; i < 5; i++ {
		r := Run(context.Background(), `
			const data = await (await fetch("`+srv.URL+`")).json()
			console.log(Object.keys(data).join(","))
		`, testOpts())
		if r.Err != nil {
			t.Fatalf("run: %v", r.Err)
		}
		if want := "repo,stars,description,language,archived\n"; r.Log != want {
			t.Fatalf("keys = %q, want %q", r.Log, want)
		}
	}
}

// TestNumberToLocaleString: goja has no Intl, so the sandbox's own
// toLocaleString groups digits the en-US way and accepts a locale.
func TestNumberToLocaleString(t *testing.T) {
	r := Run(context.Background(), `return [
		(1234567.891).toLocaleString(),
		(1234567).toLocaleString("en-US"),
		(-9876.5).toLocaleString("en-IN", {minimumFractionDigits: 2}),
		(0.125).toLocaleString(undefined, {maximumFractionDigits: 2}),
		(42).toLocaleString(),
	].join("|")`, testOpts())
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	if want := "1,234,567.891|1,234,567|-9,876.50|0.13|42"; r.Value != want {
		t.Fatalf("got %v, want %s", r.Value, want)
	}
}
