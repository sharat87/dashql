package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dashql/internal/jsrun"
	"dashql/migrations"
)

func TestNextRun(t *testing.T) {
	from := time.Date(2026, 8, 25, 10, 30, 0, 0, time.Local)
	cases := []struct {
		schedule string
		want     time.Time
	}{
		{"", time.Time{}},
		{"0 19 * * *", time.Date(2026, 8, 25, 19, 0, 0, 0, time.Local)},
		{"*/15 * * * *", time.Date(2026, 8, 25, 10, 45, 0, 0, time.Local)},
		{"@hourly", time.Date(2026, 8, 25, 11, 0, 0, 0, time.Local)},
		{"0 9 * * 1", time.Date(2026, 8, 31, 9, 0, 0, 0, time.Local)}, // next Monday
	}
	for _, c := range cases {
		got, err := nextRun(c.schedule, "Local", from)
		if err != nil {
			t.Fatalf("%q: %v", c.schedule, err)
		}
		if c.want.IsZero() {
			if got != nil {
				t.Fatalf("%q: want nil, got %v", c.schedule, got)
			}
			continue
		}
		if got == nil || !got.Equal(c.want) {
			t.Fatalf("%q: got %v, want %v", c.schedule, got, c.want)
		}
	}
	for _, bad := range []string{"x", "* * * *", "60 * * * *", "0 0 * * * *", "@every"} {
		if _, err := nextRun(bad, "Local", from); err == nil {
			t.Errorf("%q: expected an error", bad)
		}
	}
	// The zone is the script's, not the server's: 19:00 in Kolkata is 13:30 UTC.
	utcFrom := time.Date(2026, 8, 25, 10, 0, 0, 0, time.UTC)
	got, err := nextRun("0 19 * * *", "Asia/Kolkata", utcFrom)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 8, 25, 13, 30, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("IST schedule: got %v, want %v", got.UTC(), want)
	}
	if got, _ := nextRun("@daily", "Asia/Kolkata", utcFrom); !got.Equal(time.Date(2026, 8, 25, 18, 30, 0, 0, time.UTC)) {
		t.Fatalf("@daily in IST should be 18:30 UTC, got %v", got.UTC())
	}
	for _, badTZ := range []string{"", "Mars/Olympus", "IST"} {
		if _, err := nextRun("0 19 * * *", badTZ, utcFrom); err == nil {
			t.Errorf("zone %q: expected an error", badTZ)
		}
	}
}

func TestValidateScriptSpec(t *testing.T) {
	ok := &Script{Title: " T ", Code: "1", Schedule: " @daily ", Timezone: " UTC "}
	if err := validateScriptSpec(ok); err != nil {
		t.Fatal(err)
	}
	if ok.Title != "T" || ok.Schedule != "@daily" || ok.Timezone != "UTC" {
		t.Fatalf("spec not trimmed: %+v", ok)
	}
	for _, bad := range []*Script{
		{Title: "", Code: "1"},
		{Title: "T", Code: "  "},
		{Title: "T", Code: "1", Schedule: "nope", Timezone: "UTC"},
		{Title: "T", Code: "1", Schedule: "@daily"},
		{Title: "T", Code: "1", Schedule: "@daily", Timezone: "Nowhere/Nope"},
	} {
		if err := validateScriptSpec(bad); err == nil {
			t.Errorf("%+v: expected an error", bad)
		}
	}
	// A disabled script has no next fire time; an unscheduled one neither.
	if n, _ := computeNextRunAt(&Script{Enabled: false, Schedule: "@daily", Timezone: "UTC"}, time.Now()); n != nil {
		t.Fatal("disabled script must not schedule")
	}
	if n, _ := computeNextRunAt(&Script{Enabled: true, Schedule: "", Timezone: "UTC"}, time.Now()); n != nil {
		t.Fatal("unscheduled script must not schedule")
	}
	if n, _ := computeNextRunAt(&Script{Enabled: true, Schedule: "@daily", Timezone: "UTC"}, time.Now()); n == nil {
		t.Fatal("enabled scheduled script must schedule")
	}
}

// TestScriptLifecycle exercises the handlers end to end against the real
// database: create, list (with lastRun), manual run → finished row with log,
// the scheduler claiming a due script, ownership isolation, and delete.
func TestScriptLifecycle(t *testing.T) {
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
	mkUser := func() int64 {
		t.Helper()
		seq := atomic.AddInt64(&testUserSeq, 1)
		var id int64
		if err := pool.QueryRow(context.Background(),
			`INSERT INTO users (email, password_hash) VALUES ($1, 'x') RETURNING id`,
			fmt.Sprintf("scr-%d-%d@dashql.local", time.Now().UnixNano(), seq),
		).Scan(&id); err != nil {
			t.Fatalf("create user: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
		})
		return id
	}
	alice, bob := mkUser(), mkUser()
	s := New(pool)
	req := func(method, path, body string, uid int64) *http.Request {
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		return withTestUser(httptest.NewRequest(method, path, rdr), uid)
	}
	do := func(method, path, body string, uid int64, want int) []byte {
		t.Helper()
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req(method, path, body, uid))
		if rec.Code != want {
			t.Fatalf("%s %s: %d (want %d) %s", method, path, rec.Code, want, rec.Body.String())
		}
		return rec.Body.Bytes()
	}

	// Create with a schedule: next_run_at is set and in the future.
	body := `{"title":"Hello","description":"d","code":"console.log('hi', 1+1)","schedule":"0 19 * * *","timezone":"Asia/Kolkata","enabled":true}`
	var created struct {
		Script Script `json:"script"`
	}
	if err := json.Unmarshal(do(http.MethodPost, "/api/scripts", body, alice, 200), &created); err != nil {
		t.Fatal(err)
	}
	sc := created.Script
	if sc.ID == 0 || sc.NextRunAt == nil || !sc.NextRunAt.After(time.Now()) {
		t.Fatalf("bad created script: %+v", sc)
	}
	path := "/api/scripts/" + strconv.FormatInt(sc.ID, 10)

	// Validation: bad schedule and empty code are 400s.
	do(http.MethodPost, "/api/scripts", `{"title":"x","code":"1","schedule":"bogus","timezone":"UTC"}`, alice, 400)
	do(http.MethodPost, "/api/scripts", `{"title":"x","code":"1","schedule":"@daily"}`, alice, 400)
	do(http.MethodPost, "/api/scripts", `{"title":"x","code":" "}`, alice, 400)

	// Ownership: bob sees nothing of alice's.
	do(http.MethodGet, path, "", bob, 404)
	do(http.MethodPut, path, body, bob, 404)
	do(http.MethodDelete, path, "", bob, 404)
	do(http.MethodPost, path+"/run", "", bob, 404)
	do(http.MethodGet, path+"/runs", "", bob, 404)

	// Manual run: returns a running row, then finishes with the log.
	var started struct {
		Run ScriptRun `json:"run"`
	}
	if err := json.Unmarshal(do(http.MethodPost, path+"/run", "", alice, 200), &started); err != nil {
		t.Fatal(err)
	}
	if started.Run.Status != "running" || started.Run.Trigger != "manual" {
		t.Fatalf("bad started run: %+v", started.Run)
	}
	var runs struct {
		Runs []ScriptRun `json:"runs"`
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if err := json.Unmarshal(do(http.MethodGet, path+"/runs", "", alice, 200), &runs); err != nil {
			t.Fatal(err)
		}
		if len(runs.Runs) == 1 && runs.Runs[0].Status != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run never finished: %+v", runs.Runs)
		}
		time.Sleep(50 * time.Millisecond)
	}
	got := runs.Runs[0]
	if got.Status != "ok" || got.Log != "hi 2\n" || got.DurationMs == nil {
		t.Fatalf("bad finished run: %+v", got)
	}

	// The list carries the last run (no log) and the next fire time.
	var listed struct {
		Scripts []Script `json:"scripts"`
	}
	if err := json.Unmarshal(do(http.MethodGet, "/api/scripts", "", alice, 200), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Scripts) != 1 || listed.Scripts[0].LastRun == nil || listed.Scripts[0].LastRun.Status != "ok" || listed.Scripts[0].Code != "" {
		t.Fatalf("bad list: %+v", listed.Scripts)
	}
	if err := json.Unmarshal(do(http.MethodGet, "/api/scripts", "", bob, 200), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Scripts) != 0 {
		t.Fatalf("bob should see no scripts: %+v", listed.Scripts)
	}

	// Update with a failing script and a disabled flag → next_run_at is NULL.
	body = `{"title":"Hello","code":"throw new Error('nope')","schedule":"0 19 * * *","timezone":"UTC","enabled":false}`
	var updated struct {
		Script Script `json:"script"`
	}
	if err := json.Unmarshal(do(http.MethodPut, path, body, alice, 200), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Script.NextRunAt != nil || updated.Script.Enabled {
		t.Fatalf("disabled script should have no next run: %+v", updated.Script)
	}

	// Scheduler: force the script due and let the poll claim it. A disabled
	// script must not be claimed; an enabled one must, exactly once.
	s.fireDueScripts(context.Background())
	if _, err := pool.Exec(context.Background(),
		`UPDATE scripts SET enabled = true, next_run_at = NOW() - interval '1 minute' WHERE id = $1`, sc.ID); err != nil {
		t.Fatal(err)
	}
	s.fireDueScripts(context.Background())
	s.fireDueScripts(context.Background()) // second tick: not due any more
	deadline = time.Now().Add(10 * time.Second)
	for {
		if err := json.Unmarshal(do(http.MethodGet, path+"/runs", "", alice, 200), &runs); err != nil {
			t.Fatal(err)
		}
		if len(runs.Runs) >= 2 && runs.Runs[0].Status != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("scheduled run never finished: %+v", runs.Runs)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(runs.Runs) != 2 {
		t.Fatalf("expected exactly one scheduled run, got %d runs", len(runs.Runs))
	}
	if r := runs.Runs[0]; r.Trigger != "schedule" || r.Status != "error" || !strings.Contains(r.Error, "nope") {
		t.Fatalf("bad scheduled run: %+v", r)
	}
	var next *time.Time
	if err := pool.QueryRow(context.Background(), `SELECT next_run_at FROM scripts WHERE id = $1`, sc.ID).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if next == nil || !next.After(time.Now()) {
		t.Fatalf("next_run_at should be advanced: %v", next)
	}

	// Pruning keeps only the retained count.
	for i := 0; i < scriptRunsRetained+5; i++ {
		run, err := s.startScriptRun(context.Background(), sc.ID, "manual")
		if err != nil {
			t.Fatal(err)
		}
		s.finishScriptRun(context.Background(), run, "1", jsrun.Options{Limits: jsrun.DefaultLimits})
	}
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM script_runs WHERE script_id = $1`, sc.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != scriptRunsRetained {
		t.Fatalf("retained %d runs, want %d", n, scriptRunsRetained)
	}

	// Test endpoint runs unsaved code synchronously.
	var tested struct {
		Log   string `json:"log"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(do(http.MethodPost, "/api/scripts/test", `{"code":"console.log(40+2); await sleep(1)"}`, alice, 200), &tested); err != nil {
		t.Fatal(err)
	}
	if tested.Log != "42\n" || tested.Error != "" {
		t.Fatalf("bad test result: %+v", tested)
	}
	if err := json.Unmarshal(do(http.MethodPost, "/api/scripts/test", `{"code":"undefinedFn()"}`, alice, 200), &tested); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tested.Error, "undefinedFn") {
		t.Fatalf("expected a ReferenceError: %+v", tested)
	}

	// Delete cascades the runs.
	do(http.MethodDelete, path, "", alice, 200)
	do(http.MethodGet, path, "", alice, 404)
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM script_runs WHERE script_id = $1`, sc.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("runs should cascade on delete, %d left", n)
	}
}
