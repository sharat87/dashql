package server

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestShouldEmailFailure(t *testing.T) {
	cases := []struct {
		trigger, status, prev string
		want                  bool
	}{
		{"schedule", "error", "", true},       // first ever run failed
		{"schedule", "error", "ok", true},     // a streak starts
		{"schedule", "error", "error", false}, // still failing: already told
		{"email", "error", "ok", true},
		{"email", "error", "error", false},
		{"manual", "error", "ok", false}, // whoever ran it is watching
		{"manual", "error", "", false},
		{"schedule", "ok", "error", false},
		{"email", "ok", "", false},
		{"schedule", "running", "", false},
	}
	for _, c := range cases {
		if got := shouldEmailFailure(c.trigger, c.status, c.prev); got != c.want {
			t.Errorf("shouldEmailFailure(%q, %q, %q) = %v, want %v", c.trigger, c.status, c.prev, got, c.want)
		}
	}
}

func TestFailureEmail(t *testing.T) {
	run := &ScriptRun{
		ID: 42, ScriptID: 7, Trigger: "schedule",
		StartedAt: time.Date(2026, 10, 8, 19, 0, 5, 0, time.FixedZone("IST", 5*3600+1800)),
	}
	long := strings.Repeat("x", 5000) + "THE END"
	subject, body := failureEmail("https://dash.example", "Nightly sync", run, "TypeError: boom", long)
	if subject != "Script “Nightly sync” failed" {
		t.Errorf("subject = %q", subject)
	}
	for _, want := range []string{
		"Trigger: schedule",
		"Started: 2026-10-08 13:30:05 UTC",
		"TypeError: boom",
		"THE END",
		"https://dash.example/scripts/7\n",
		"https://dash.example/scripts/7/edit?fix=42",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}
	if strings.Count(body, "x") > failureEmailLogMax {
		t.Errorf("log not cut to its last %d bytes", failureEmailLogMax)
	}
	if _, body := failureEmail("https://d", "T", run, "e", ""); !strings.Contains(body, "Log: (empty)") {
		t.Errorf("empty log not called out:\n%s", body)
	}
}

// previousAutomaticStatus is the streak rule's input: the newest finished
// non-manual run before this one. DB-backed: skips without DB_URL.
func TestPreviousAutomaticStatus(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	var sid int64
	if err := s.db.QueryRow(ctx, `INSERT INTO scripts (title, code, user_id) VALUES ('Streak', 'function main() {}', $1) RETURNING id`, uid).Scan(&sid); err != nil {
		t.Fatal(err)
	}
	add := func(trigger, status string, finished bool) int64 {
		t.Helper()
		var id int64
		if err := s.db.QueryRow(ctx, `
			INSERT INTO script_runs (script_id, trigger, status, finished_at)
			VALUES ($1, $2, $3, CASE WHEN $4 THEN NOW() END) RETURNING id
		`, sid, trigger, status, finished).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	check := func(before int64, want string) {
		t.Helper()
		got, err := s.previousAutomaticStatus(ctx, sid, before)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("before run %d: got %q, want %q", before, got, want)
		}
	}

	first := add("schedule", "error", true)
	check(first, "") // nothing before it
	add("schedule", "ok", true)
	add("manual", "error", true) // manual runs don't count
	r := add("email", "error", true)
	check(r, "ok")
	add("schedule", "running", false) // unfinished runs don't count
	r2 := add("schedule", "error", true)
	check(r2, "error")
}
