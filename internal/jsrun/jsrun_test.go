package jsrun

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testLimits() Limits {
	l := DefaultLimits
	l.Timeout = 5 * time.Second
	return l
}

func TestConsoleAndAwait(t *testing.T) {
	r := Run(context.Background(), `
		console.log("hello", 42, {a: [1, "x"]}, null, undefined)
		const v = await Promise.resolve(7)
		console.warn("v is", v)
	`, testLimits())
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
	`, testLimits())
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
boom()`, testLimits())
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
	r := Run(context.Background(), `await fetch("http://127.0.0.1:1/nope")`, testLimits())
	if r.Err == nil || !strings.Contains(r.Err.Error(), "fetch:") {
		t.Fatalf("expected a fetch error, got %v", r.Err)
	}
}

func TestSyntaxError(t *testing.T) {
	r := Run(context.Background(), `const = 1`, testLimits())
	if r.Err == nil || !strings.HasPrefix(r.Err.Error(), "syntax error:") {
		t.Fatalf("expected syntax error, got %v", r.Err)
	}
}

func TestTimeoutInterruptsLoop(t *testing.T) {
	l := testLimits()
	l.Timeout = 200 * time.Millisecond
	start := time.Now()
	r := Run(context.Background(), `while (true) {}`, l)
	if !errors.Is(r.Err, ErrTimeout) {
		t.Fatalf("expected timeout, got %v", r.Err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("interrupt took too long")
	}
}

func TestTimeoutInterruptsSleep(t *testing.T) {
	l := testLimits()
	l.Timeout = 200 * time.Millisecond
	r := Run(context.Background(), `await sleep(60000); console.log("late")`, l)
	if !errors.Is(r.Err, ErrTimeout) {
		t.Fatalf("expected timeout, got %v", r.Err)
	}
	if r.Log != "" {
		t.Fatalf("nothing should run after the timeout: %q", r.Log)
	}
}

func TestNoHostAccess(t *testing.T) {
	for _, name := range []string{"require", "process", "Deno", "Bun", "XMLHttpRequest", "WebSocket", "eval_fs"} {
		r := Run(context.Background(), `console.log(typeof `+name+`)`, testLimits())
		if r.Err != nil || r.Log != "undefined\n" {
			t.Fatalf("%s should be undefined: err=%v log=%q", name, r.Err, r.Log)
		}
	}
}

func TestLogCap(t *testing.T) {
	l := testLimits()
	l.MaxLogBytes = 40
	r := Run(context.Background(), `for (let i = 0; i < 100; i++) console.log("0123456789")`, l)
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
	l := testLimits()
	l.MaxResponseBytes = 50
	r := Run(context.Background(), `await fetch("`+srv.URL+`")`, l)
	if r.Err == nil || !strings.Contains(r.Err.Error(), "larger than") {
		t.Fatalf("expected size error, got %v", r.Err)
	}
}
