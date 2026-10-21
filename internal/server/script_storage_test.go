package server

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dashql/internal/jsrun"
	"dashql/migrations"
)

// TestScriptStorage exercises $storage end to end against the real database:
// a saved script's set/get round-trip, JSON-natural values, JSON null as the
// clear sentinel, cross-run persistence, and per-script key isolation.
func TestScriptStorage(t *testing.T) {
	dbURL := os.Getenv("DB_URL")
	if dbURL == "" {
		t.Skip("DB_URL not set; skipping DB-backed test")
	}
	pool, err := pgxpool.New(context.Background(), dbURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := migrations.Run(pool); err != nil {
		t.Fatalf("migrations: %v", err)
	}
	s := New(pool)

	mkUser := func() int64 {
		t.Helper()
		seq := atomic.AddInt64(&testUserSeq, 1)
		var id int64
		if err := pool.QueryRow(context.Background(),
			`INSERT INTO users (email, password_hash) VALUES ($1, 'x') RETURNING id`,
			fmt.Sprintf("stor-%d-%d@dashql.local", time.Now().UnixNano(), seq),
		).Scan(&id); err != nil {
			t.Fatalf("create user: %v", err)
		}
		t.Cleanup(func() {
			if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id); err != nil {
				t.Errorf("deleting test user %d: %v", id, err)
			}
		})
		return id
	}
	mkScript := func(uid int64) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(context.Background(),
			`INSERT INTO scripts (title, code, user_id) VALUES ($1, '', $2) RETURNING id`,
			fmt.Sprintf("s-%d", time.Now().UnixNano()), uid,
		).Scan(&id); err != nil {
			t.Fatalf("create script: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM scripts WHERE id = $1`, id)
		})
		return id
	}
	uid := mkUser()
	a, b := mkScript(uid), mkScript(uid)

	lim := jsrun.DefaultLimits
	lim.Timeout = 30 * time.Second

	// RunScript runs function main(event); a body that awaits storage works at
	// the top level of main. The trailer awaits main's return, so an async main
	// resolves fully before Result is produced.
	runCode := func(scriptID int64, body string) jsrun.Result {
		t.Helper()
		code := "async function main(event) { " + body + " }"
		return jsrun.RunScript(context.Background(), code,
			s.scriptOptions(uid, scriptID, lim, nil))
	}

	// Run 1: write JSON-natural values.
	res := runCode(a, `await $storage.set({ count: 41, note: "hi", nested: { x: [1, 2] } });`)
	if res.Err != nil {
		t.Fatalf("run 1 set: %v\nlog:\n%s", res.Err, res.Log)
	}

	// Run 2 reads back the cross-run state.
	res = runCode(a, `
		console.log(await $storage.get("count"));
		console.log(await $storage.get("note"));
		console.log((await $storage.get("nested")).x[1]);
		console.log(await $storage.get("absent"));
	`)
	if res.Err != nil {
		t.Fatalf("run 2 get: %v\nlog:\n%s", res.Err, res.Log)
	}
	if want := "41\nhi\n2\nnull\n"; res.Log != want {
		t.Fatalf("run 2 log = %q, want %q", res.Log, want)
	}

	// Run 3: null clears a key; an untouched key stays.
	res = runCode(a, `await $storage.set({ count: null });`)
	if res.Err != nil {
		t.Fatalf("run 3 clear: %v", res.Err)
	}
	res = runCode(a, `console.log(await $storage.get("count")); console.log(await $storage.get("note"));`)
	if res.Err != nil {
		t.Fatalf("run 4 read: %v", res.Err)
	}
	if res.Log != "null\nhi\n" {
		t.Fatalf("after null-clear: log = %q, want %q", res.Log, "null\nhi\n")
	}

	// Per-script isolation: script b sees nothing script a wrote.
	res = runCode(b, `console.log(await $storage.get("count"))`)
	if res.Err != nil {
		t.Fatalf("script b read: %v", res.Err)
	}
	if res.Log != "null\n" {
		t.Fatalf("script b should see null, got %q", res.Log)
	}

	// The stored value is JSONB; a string round-trips as a quoted string, and
	// the cleared key's row carries JSON null (not a deleted row — there is no
	// absent state, null is the single "cleared" state).
	var raw []byte
	if err := pool.QueryRow(context.Background(),
		`SELECT value FROM script_storage WHERE script_id = $1 AND name = 'note'`, a).Scan(&raw); err != nil {
		t.Fatalf("read stored value: %v", err)
	}
	if strings.Trim(string(raw), "\n ") != `"hi"` {
		t.Fatalf("stored note = %s, want \"hi\"", raw)
	}
	var countNull bool
	if err := pool.QueryRow(context.Background(),
		`SELECT value = 'null'::jsonb FROM script_storage WHERE script_id = $1 AND name = 'count'`, a).Scan(&countNull); err != nil {
		t.Fatalf("read cleared value: %v", err)
	}
	if !countNull {
		t.Fatalf("cleared key should be JSON null")
	}
}
