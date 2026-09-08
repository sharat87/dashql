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
	// Schedules are UTC regardless of the process's local zone.
	from := time.Date(2026, 8, 25, 10, 30, 0, 0, time.UTC)
	cases := []struct {
		schedule string
		want     time.Time
	}{
		{"", time.Time{}},
		{"0 19 * * *", time.Date(2026, 8, 25, 19, 0, 0, 0, time.UTC)},
		{"*/15 * * * *", time.Date(2026, 8, 25, 10, 45, 0, 0, time.UTC)},
		{"@hourly", time.Date(2026, 8, 25, 11, 0, 0, 0, time.UTC)},
		{"0 9 * * 1", time.Date(2026, 8, 31, 9, 0, 0, 0, time.UTC)}, // next Monday
	}
	for _, c := range cases {
		got, err := nextRun(c.schedule, from)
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
		if _, err := nextRun(bad, from); err == nil {
			t.Errorf("%q: expected an error", bad)
		}
	}
	// UTC even when `from` is in another zone: 19:00 UTC, not 19:00 local.
	ist := time.FixedZone("IST", 5*3600+1800)
	got, err := nextRun("0 19 * * *", time.Date(2026, 8, 25, 10, 0, 0, 0, ist))
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 8, 25, 19, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("schedule must be UTC: got %v, want %v", got.UTC(), want)
	}
	// nextRuns lists the upcoming fire times in order.
	runs, err := nextRuns("0 19 * * *", from, 3)
	if err != nil || len(runs) != 3 {
		t.Fatalf("nextRuns: %v %v", runs, err)
	}
	for i, r := range runs {
		if want := time.Date(2026, 8, 25+i, 19, 0, 0, 0, time.UTC); !r.Equal(want) || r.Location() != time.UTC {
			t.Fatalf("run %d: got %v, want %v", i, r, want)
		}
	}
	if runs, err := nextRuns("", from, 3); err != nil || runs != nil {
		t.Fatalf("empty schedule should yield nothing: %v %v", runs, err)
	}
}

func TestValidateScriptSpec(t *testing.T) {
	ok := &Script{Title: " T ", Code: "1", Schedule: " @daily "}
	if err := validateScriptSpec(ok); err != nil {
		t.Fatal(err)
	}
	if ok.Title != "T" || ok.Schedule != "@daily" {
		t.Fatalf("spec not trimmed: %+v", ok)
	}
	for _, bad := range []*Script{
		{Title: "", Code: "1"},
		{Title: "T", Code: "  "},
		{Title: "T", Code: "1", Schedule: "nope"},
	} {
		if err := validateScriptSpec(bad); err == nil {
			t.Errorf("%+v: expected an error", bad)
		}
	}
	// A disabled script has no next fire time; an unscheduled one neither.
	if n, _ := computeNextRunAt(&Script{Enabled: false, Schedule: "@daily"}, time.Now()); n != nil {
		t.Fatal("disabled script must not schedule")
	}
	if n, _ := computeNextRunAt(&Script{Enabled: true, Schedule: ""}, time.Now()); n != nil {
		t.Fatal("unscheduled script must not schedule")
	}
	if n, _ := computeNextRunAt(&Script{Enabled: true, Schedule: "@daily"}, time.Now()); n == nil {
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
	body := `{"title":"Hello","description":"d","code":"function main(event){ console.log('hi', 1+1) }","schedule":"0 19 * * *","enabled":true}`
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
	if len(sc.NextRuns) != nextRunsShown || !sc.NextRuns[0].Equal(*sc.NextRunAt) || sc.NextRuns[0].Hour() != 19 {
		t.Fatalf("nextRuns should list the upcoming UTC fire times: %v", sc.NextRuns)
	}
	path := "/api/scripts/" + strconv.FormatInt(sc.ID, 10)

	// Validation: bad schedule and empty code are 400s.
	do(http.MethodPost, "/api/scripts", `{"title":"x","code":"1","schedule":"bogus"}`, alice, 400)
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
	body = `{"title":"Hello","code":"throw new Error('nope')","schedule":"0 19 * * *","enabled":false}`
	var updated struct {
		Script Script `json:"script"`
	}
	if err := json.Unmarshal(do(http.MethodPut, path, body, alice, 200), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Script.NextRunAt != nil || updated.Script.Enabled || updated.Script.NextRuns != nil {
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

	// A script whose main returns a value records it as `result`, surfaced in
	// the runs list.
	run, err := s.startScriptRun(context.Background(), sc.ID, "manual")
	if err != nil {
		t.Fatal(err)
	}
	s.finishScriptRun(context.Background(), run,
		`function main(event) { return { count: 7, note: "hi", ok: true } }`,
		s.scriptOptions(alice, sc.ID, jsrun.DefaultLimits, &jsrun.Event{Type: "manual"}))
	if err := json.Unmarshal(do(http.MethodGet, path+"/runs", "", alice, 200), &runs); err != nil {
		t.Fatal(err)
	}
	top := runs.Runs[0]
	if top.Status != "ok" || !json.Valid(top.Result) {
		t.Fatalf("expected an ok run with a JSON result: %+v", top)
	}
	var res map[string]any
	if err := json.Unmarshal(top.Result, &res); err != nil || res["count"] != float64(7) || res["note"] != "hi" || res["ok"] != true {
		t.Fatalf("bad result value: %v (%s)", res, top.Result)
	}

	// Test endpoint runs unsaved code synchronously. A script now declares
	// main(event); the test runs it with a "manual" event.
	var tested struct {
		Log   string `json:"log"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(do(http.MethodPost, "/api/scripts/test", `{"code":"async function main(event){ console.log(40+2, event.type); await sleep(1) }"}`, alice, 200), &tested); err != nil {
		t.Fatal(err)
	}
	if tested.Log != "42 manual\n" || tested.Error != "" {
		t.Fatalf("bad test result: %+v", tested)
	}
	if err := json.Unmarshal(do(http.MethodPost, "/api/scripts/test", `{"code":"function main(){ undefinedFn() }"}`, alice, 200), &tested); err != nil {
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

// TestRepairScriptRuns: a run row left 'running' by a process that died
// mid-run is closed out at boot, and a finished run is untouched.
func TestRepairScriptRuns(t *testing.T) {
	dbURL := os.Getenv("DB_URL")
	if dbURL == "" {
		t.Skip("DB_URL not set; skipping DB-backed test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := migrations.Run(pool); err != nil {
		t.Fatalf("migrations: %v", err)
	}
	var uid int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO users (email, password_hash) VALUES ($1, 'x') RETURNING id`,
		fmt.Sprintf("rep-%d@dashql.local", time.Now().UnixNano()),
	).Scan(&uid); err != nil {
		t.Fatalf("create user: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, uid) })

	var scriptID int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO scripts (title, code, user_id) VALUES ('Orphan', '1', $1) RETURNING id`, uid,
	).Scan(&scriptID); err != nil {
		t.Fatalf("create script: %v", err)
	}

	s := New(pool)
	// One run the process never finalized, one that ended normally.
	stuck, err := s.startScriptRun(ctx, scriptID, "schedule")
	if err != nil {
		t.Fatal(err)
	}
	done, err := s.startScriptRun(ctx, scriptID, "manual")
	if err != nil {
		t.Fatal(err)
	}
	s.recordScriptRun(done, jsrun.Result{Log: "kept"})

	if err := s.RepairScriptRuns(ctx); err != nil {
		t.Fatal(err)
	}
	read := func(id int64) ScriptRun {
		t.Helper()
		run, err := scanScriptRun(pool.QueryRow(ctx,
			`SELECT `+scriptRunColumns+` FROM script_runs WHERE id = $1`, id))
		if err != nil {
			t.Fatal(err)
		}
		return *run
	}
	if r := read(stuck.ID); r.Status != "error" || r.FinishedAt == nil || !strings.Contains(r.Error, "restarted") {
		t.Fatalf("the orphaned run should be closed out: %+v", r)
	}
	if r := read(done.ID); r.Status != "ok" || r.Log != "kept" {
		t.Fatalf("a finished run must be untouched: %+v", r)
	}
	// Idempotent: nothing is left unfinished, so a second boot changes nothing.
	before := read(stuck.ID)
	if err := s.RepairScriptRuns(ctx); err != nil {
		t.Fatal(err)
	}
	if after := read(stuck.ID); !after.FinishedAt.Equal(*before.FinishedAt) {
		t.Fatalf("repair must not re-touch an already closed run: %v -> %v", before.FinishedAt, after.FinishedAt)
	}
}

// TestListScriptEmailsEndpoint covers GET /api/scripts/{id}/emails: a
// script's receipts newest first (one linked to a real run carrying
// run.id/run.status, one skipped with no run), ownership (another user's
// script id is a 404 JSON error), and that GET .../runs decorates the linked
// run with its receipt's email.id/email.subject.
func TestListScriptEmailsEndpoint(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()

	var scriptID int64
	if err := s.db.QueryRow(ctx,
		`INSERT INTO scripts (title, code, user_id) VALUES ($1, $2, $3) RETURNING id`,
		"Mail box", "function main(event){ console.log('ran') }", uid).Scan(&scriptID); err != nil {
		t.Fatalf("create script: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(context.Background(), `DELETE FROM scripts WHERE id = $1`, scriptID) })

	path := "/api/scripts/" + strconv.FormatInt(scriptID, 10)
	req := func(method, p string, uid int64) *http.Request {
		return withTestUser(httptest.NewRequest(method, p, nil), uid)
	}
	do := func(method, p string, uid int64, want int) []byte {
		t.Helper()
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req(method, p, uid))
		if rec.Code != want {
			t.Fatalf("%s %s: %d (want %d) %s", method, p, rec.Code, want, rec.Body.String())
		}
		return rec.Body.Bytes()
	}

	// A manual run to link a receipt to.
	var started struct {
		Run ScriptRun `json:"run"`
	}
	if err := json.Unmarshal(do(http.MethodPost, path+"/run", uid, 200), &started); err != nil {
		t.Fatal(err)
	}
	runID := started.Run.ID
	deadline := time.Now().Add(10 * time.Second)
	for {
		var status string
		if err := s.db.QueryRow(ctx, `SELECT status FROM script_runs WHERE id = $1`, runID).Scan(&status); err != nil {
			t.Fatalf("poll run: %v", err)
		}
		if status != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("run did not finish in time")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Older receipt: linked to the real run above.
	linkedEmailID := fmt.Sprintf("em_test_linked_%d", time.Now().UnixNano())
	if _, err := s.db.Exec(ctx,
		`INSERT INTO inbound_emails (email_id, script_id, run_id, sender, recipients, subject) VALUES ($1, $2, $3, $4, $5, $6)`,
		linkedEmailID, scriptID, runID, "buyer@example.com", []string{"a@in.sharats.me"}, "Order 9"); err != nil {
		t.Fatalf("insert linked receipt: %v", err)
	}
	// Newer receipt: skipped because the script was disabled at the time.
	skippedEmailID := fmt.Sprintf("em_test_skipped_%d", time.Now().UnixNano())
	if _, err := s.db.Exec(ctx,
		`INSERT INTO inbound_emails (email_id, script_id, sender, recipients, subject, skipped) VALUES ($1, $2, $3, $4, $5, $6)`,
		skippedEmailID, scriptID, "buyer2@example.com", []string{"a@in.sharats.me"}, "Order 10", skippedDisabled); err != nil {
		t.Fatalf("insert skipped receipt: %v", err)
	}

	var got struct {
		Emails []InboundEmail `json:"emails"`
	}
	if err := json.Unmarshal(do(http.MethodGet, path+"/emails", uid, 200), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Emails) != 2 {
		t.Fatalf("emails = %+v, want 2", got.Emails)
	}
	if got.Emails[0].ID != skippedEmailID || got.Emails[0].Skipped != skippedDisabled || got.Emails[0].Run != nil {
		t.Fatalf("newest (skipped) email = %+v", got.Emails[0])
	}
	if got.Emails[1].ID != linkedEmailID || got.Emails[1].Skipped != "" || got.Emails[1].Run == nil || got.Emails[1].Run.ID != runID {
		t.Fatalf("older (linked) email = %+v", got.Emails[1])
	}

	// Ownership: another user's script id is a 404 JSON error.
	var uid2 int64
	if err := s.db.QueryRow(ctx, `INSERT INTO users (email, password_hash) VALUES ($1, 'x') RETURNING id`,
		fmt.Sprintf("test-other-%d@dashql.local", time.Now().UnixNano())).Scan(&uid2); err != nil {
		t.Fatalf("create other user: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid2) })
	body := do(http.MethodGet, path+"/emails", uid2, 404)
	var errResp map[string]string
	if err := json.Unmarshal(body, &errResp); err != nil || errResp["error"] == "" {
		t.Fatalf("404 body not a JSON error: %q (%v)", body, err)
	}

	// GET .../runs carries the receipt on the run it links to.
	var runs struct {
		Runs []ScriptRun `json:"runs"`
	}
	if err := json.Unmarshal(do(http.MethodGet, path+"/runs", uid, 200), &runs); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range runs.Runs {
		if r.ID != runID {
			continue
		}
		found = true
		if r.Email == nil || r.Email.ID != linkedEmailID || r.Email.Subject != "Order 9" {
			t.Fatalf("run %d email = %+v", runID, r.Email)
		}
	}
	if !found {
		t.Fatalf("run %d not found in runs list: %+v", runID, runs.Runs)
	}
}
