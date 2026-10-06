package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/robfig/cron/v3"

	"dashql/internal/jsrun"
)

// Script is a user-owned piece of JavaScript that runs in the goja sandbox on
// a cron schedule, or by hand. See migrations/014_create_scripts.sql.
type Script struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Code        string `json:"code,omitempty"` // only in single-script responses
	// Databases is the list of database titles this script's code names
	// (db`Title`), populated on single-script responses for the view page.
	Databases []string   `json:"databases,omitempty"`
	Schedule  string     `json:"schedule"`
	Enabled   bool       `json:"enabled"`
	NextRunAt *time.Time `json:"nextRunAt,omitempty"`
	// EmailAddress is this script's inbound address ({token}@in.sharats.me),
	// empty until one is generated. Present only in single-script responses,
	// never list responses.
	EmailAddress string `json:"emailAddress,omitempty"`
	// NextRuns is the next few fire times (UTC), computed on read for an
	// enabled, scheduled script — what the user actually wants to know.
	NextRuns []time.Time `json:"nextRuns,omitempty"`
	// LastRun is the most recent run (without its log), list responses only.
	LastRun *scriptLastRun `json:"lastRun,omitempty"`
}

// scriptLastRun is the slice of a run the scripts list shows: its outcome and
// when it happened.
type scriptLastRun struct {
	Status     string    `json:"status"`
	StartedAt  time.Time `json:"startedAt"`
	DurationMs *int64    `json:"durationMs,omitempty"`
}

// ScriptRun is one execution of a script.
type ScriptRun struct {
	ID         int64           `json:"id"`
	ScriptID   int64           `json:"-"`
	Trigger    string          `json:"trigger"` // "schedule" | "manual" | "email"
	Status     string          `json:"status"`  // "running" | "ok" | "error"
	StartedAt  time.Time       `json:"startedAt"`
	FinishedAt *time.Time      `json:"-"`
	DurationMs *int64          `json:"durationMs,omitempty"`
	Log        string          `json:"log"`
	Error      string          `json:"error"`
	Result     json.RawMessage `json:"result,omitempty"`
	// Email is the message an email-triggered run received, from its receipt
	// (runs-list responses only; absent for other triggers).
	Email *InboundEmail `json:"email,omitempty"`
}

// How many runs to keep per script; older ones are pruned after each run.
const scriptRunsRetained = 20

// scriptTestTimeout caps an interactive "run this unsaved code" request,
// which the browser waits on synchronously — shorter than a real run.
const scriptTestTimeout = 60 * time.Second

// scriptTestLimits is the sandbox's default limits with the interactive
// timeout: what the in-editor test and the agent's script run use.
func scriptTestLimits() jsrun.Limits {
	lim := jsrun.DefaultLimits
	lim.Timeout = scriptTestTimeout
	return lim
}

// cronParser accepts the standard 5-field expression plus @hourly/@daily/…
// descriptors. Times are always UTC.
var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// Schedules are always UTC: one rule, no per-script knob. The agent turns
// "7pm my time" into UTC, and the UI shows fire times in the browser's zone.
const scheduleTZ = "UTC"

// How many upcoming fire times a script reports (NextRuns).
const nextRunsShown = 3

// nextRun computes when a schedule next fires after `from` (UTC). An empty
// schedule never fires (nil, nil).
func nextRun(schedule string, from time.Time) (*time.Time, error) {
	runs, err := nextRuns(schedule, from, 1)
	if err != nil || len(runs) == 0 {
		return nil, err
	}
	return &runs[0], nil
}

// nextRuns computes the next n fire times after `from`, in UTC. An empty
// schedule yields none.
func nextRuns(schedule string, from time.Time, n int) ([]time.Time, error) {
	schedule = strings.TrimSpace(schedule)
	if schedule == "" {
		return nil, nil
	}
	// robfig/cron reads a leading CRON_TZ=<zone> and evaluates the fields
	// (and @daily & co.) in that zone.
	sched, err := cronParser.Parse("CRON_TZ=" + scheduleTZ + " " + schedule)
	if err != nil {
		return nil, fmt.Errorf("invalid schedule: %w", err)
	}
	out := make([]time.Time, 0, n)
	t := from
	for i := 0; i < n; i++ {
		t = sched.Next(t)
		if t.IsZero() {
			break
		}
		out = append(out, t.UTC())
	}
	if len(out) == 0 {
		return nil, errors.New("invalid schedule: it never fires")
	}
	return out, nil
}

// validateScriptSpec checks a create/update payload and normalizes it.
func validateScriptSpec(sc *Script) error {
	sc.Title = strings.TrimSpace(sc.Title)
	sc.Description = strings.TrimSpace(sc.Description)
	sc.Schedule = strings.TrimSpace(sc.Schedule)
	if sc.Title == "" {
		return errors.New("title is required")
	}
	if strings.TrimSpace(sc.Code) == "" {
		return errors.New("code is required")
	}
	if _, err := nextRun(sc.Schedule, time.Now()); err != nil {
		return err
	}
	return nil
}

// computeNextRunAt is the single rule for the next_run_at column: set only
// when the script is enabled and has a schedule, NULL otherwise.
func computeNextRunAt(sc *Script) (*time.Time, error) {
	if !sc.Enabled {
		return nil, nil
	}
	return nextRun(sc.Schedule, time.Now())
}

// --- persistence -----------------------------------------------------------

const scriptColumns = `id, title, description, code, schedule, enabled, next_run_at, email_token`

func scanScript(row pgx.Row) (*Script, error) {
	var sc Script
	var emailToken *string
	err := row.Scan(&sc.ID, &sc.Title, &sc.Description, &sc.Code, &sc.Schedule, &sc.Enabled, &sc.NextRunAt, &emailToken)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	if emailToken != nil {
		sc.EmailAddress = composeEmailAddress(*emailToken)
	}
	sc.fillNextRuns()
	return &sc, nil
}

// fillNextRuns computes NextRuns for an enabled, scheduled script. The stored
// schedule always parses (validated on save), so a failure here is ignored
// rather than failing a read.
func (sc *Script) fillNextRuns() {
	if !sc.Enabled || sc.Schedule == "" {
		return
	}
	sc.NextRuns, _ = nextRuns(sc.Schedule, time.Now(), nextRunsShown)
}

// fetchScript loads a script scoped to its owner; another user's row is
// indistinguishable from a missing one.
func (s *Server) fetchScript(ctx context.Context, userID, id int64) (*Script, error) {
	return scanScript(s.db.QueryRow(ctx,
		`SELECT `+scriptColumns+` FROM scripts WHERE id = $1 AND user_id = $2`, id, userID))
}

const scriptRunColumns = `id, script_id, trigger, status, started_at, finished_at, log, error, result`

func scanScriptRun(row pgx.Row) (*ScriptRun, error) {
	var r ScriptRun
	err := row.Scan(&r.ID, &r.ScriptID, &r.Trigger, &r.Status, &r.StartedAt, &r.FinishedAt, &r.Log, &r.Error, &r.Result)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	if r.FinishedAt != nil {
		ms := r.FinishedAt.Sub(r.StartedAt).Milliseconds()
		r.DurationMs = &ms
	}
	return &r, nil
}

// --- routes ----------------------------------------------------------------

// routeScripts handles /api/scripts (the collection) and /api/scripts/test.
func (s *Server) routeScripts(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.listScripts(w, r)
	case http.MethodPost:
		s.createScript(w, r)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// routeScriptDetail handles /api/scripts/{id} and its sub-resources:
// POST …/run (start a manual run), GET …/runs (recent runs with logs),
// GET …/emails (recent inbound mail receipts) and GET|PUT …/storage (the
// script's $storage keys).
func (s *Server) routeScriptDetail(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/run") && r.Method == http.MethodPost:
		s.runScriptNow(w, r)
	case strings.HasSuffix(r.URL.Path, "/runs") && r.Method == http.MethodGet:
		s.listScriptRuns(w, r)
	case strings.HasSuffix(r.URL.Path, "/emails") && r.Method == http.MethodGet:
		s.listScriptEmails(w, r)
	case strings.HasSuffix(r.URL.Path, "/storage") && r.Method == http.MethodGet:
		s.getScriptStorage(w, r)
	case strings.HasSuffix(r.URL.Path, "/storage") && r.Method == http.MethodPut:
		s.putScriptStorage(w, r)
	case strings.HasSuffix(r.URL.Path, "/regenerate-email") && r.Method == http.MethodPost:
		s.regenerateEmailToken(w, r)
	default:
		switch r.Method {
		case http.MethodGet:
			s.getScript(w, r)
		case http.MethodPut:
			s.updateScript(w, r)
		case http.MethodDelete:
			s.deleteScript(w, r)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	}
}

// listScripts handles GET /api/scripts. Each script carries its latest run
// (status + timing, no log) so the list can show health at a glance.
func (s *Server) listScripts(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(), `
		SELECT sc.id, sc.title, sc.description, sc.schedule, sc.enabled, sc.next_run_at,
		       lr.status, lr.started_at, lr.finished_at
		FROM scripts sc
		LEFT JOIN LATERAL (
			SELECT status, started_at, finished_at
			FROM script_runs WHERE script_id = sc.id ORDER BY id DESC LIMIT 1
		) lr ON true
		WHERE sc.user_id = $1
		ORDER BY sc.title
	`, currentUser(r).ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rows.Close()

	list := []Script{}
	for rows.Next() {
		var sc Script
		var lrStatus *string
		var lrStarted, lrFinished *time.Time
		if err := rows.Scan(&sc.ID, &sc.Title, &sc.Description, &sc.Schedule, &sc.Enabled, &sc.NextRunAt,
			&lrStatus, &lrStarted, &lrFinished); err != nil {
			writeErr(w, err)
			return
		}
		if lrStatus != nil {
			lr := scriptLastRun{Status: *lrStatus, StartedAt: *lrStarted}
			if lrFinished != nil {
				ms := lrFinished.Sub(lr.StartedAt).Milliseconds()
				lr.DurationMs = &ms
			}
			sc.LastRun = &lr
		}
		list = append(list, sc)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"scripts": list})
}

// createScript handles POST /api/scripts.
func (s *Server) createScript(w http.ResponseWriter, r *http.Request) {
	var spec struct {
		Title       string `json:"title"`
		Description string `json:"description"`
		Code        string `json:"code"`
		Schedule    string `json:"schedule"`
		Enabled     bool   `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	sc := Script{Title: spec.Title, Description: spec.Description, Code: spec.Code, Schedule: spec.Schedule, Enabled: spec.Enabled}
	if err := validateScriptSpec(&sc); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	saved, err := s.insertScriptRow(r.Context(), currentUser(r).ID, &sc)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"script": saved})
}

// insertScriptRow creates a script for userID from sc (already validated or
// agent-built), minting its inbound email token, computing next_run_at and
// syncing script_databases from the code. It returns the stored row.
func (s *Server) insertScriptRow(ctx context.Context, userID int64, sc *Script) (*Script, error) {
	next, err := computeNextRunAt(sc)
	if err != nil {
		return nil, err
	}
	emailToken, err := newEmailToken()
	if err != nil {
		return nil, err
	}
	saved, err := scanScript(s.db.QueryRow(ctx, `
		INSERT INTO scripts (title, description, code, schedule, enabled, next_run_at, email_token, user_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING `+scriptColumns,
		sc.Title, sc.Description, sc.Code, sc.Schedule, sc.Enabled, next, emailToken, userID))
	if err != nil {
		return nil, err
	}
	if err := recordCodeVersion(ctx, s.db, "script", saved.ID, saved.Code); err != nil {
		return nil, err
	}
	if err := syncCodeDatabases(ctx, s.db, scriptDBLink, userID, saved.ID, saved.Code); err != nil {
		return nil, err
	}
	return saved, nil
}

// updateScriptRow writes every editable field of sc (by sc.ID, scoped to
// userID), recomputes next_run_at and syncs script_databases. It returns the
// stored row; a row of another user's is errNotFound.
func (s *Server) updateScriptRow(ctx context.Context, userID int64, sc *Script) (*Script, error) {
	next, err := computeNextRunAt(sc)
	if err != nil {
		return nil, err
	}
	saved, err := scanScript(s.db.QueryRow(ctx, `
		UPDATE scripts
		SET title = $1, description = $2, code = $3, schedule = $4, enabled = $5, next_run_at = $6
		WHERE id = $7 AND user_id = $8
		RETURNING `+scriptColumns,
		sc.Title, sc.Description, sc.Code, sc.Schedule, sc.Enabled, next, sc.ID, userID))
	if err != nil {
		return nil, err
	}
	if err := syncCodeDatabases(ctx, s.db, scriptDBLink, userID, saved.ID, saved.Code); err != nil {
		return nil, err
	}
	if err := recordCodeVersion(ctx, s.db, "script", saved.ID, saved.Code); err != nil {
		return nil, err
	}
	return saved, nil
}

// getScript handles GET /api/scripts/{id}.
func (s *Server) getScript(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/scripts/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	sc, err := s.fetchScript(r.Context(), currentUser(r).ID, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	// Name the databases this script's code references, for the view page.
	rows, err := s.db.Query(r.Context(), `
		SELECT db.title
		FROM script_databases sd JOIN databases db ON db.id = sd.database_id
		WHERE sd.script_id = $1
		ORDER BY db.title`, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var title string
		if err := rows.Scan(&title); err != nil {
			writeErr(w, err)
			return
		}
		sc.Databases = append(sc.Databases, title)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"script": sc})
}

// updateScript handles PUT /api/scripts/{id}. The next fire time is
// recomputed from now, so changing the schedule takes effect immediately.
func (s *Server) updateScript(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/scripts/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	uid := currentUser(r).ID
	if _, err := s.fetchScript(r.Context(), uid, id); err != nil {
		writeErr(w, err)
		return
	}
	var in Script
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateScriptSpec(&in); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	in.ID = id
	saved, err := s.updateScriptRow(r.Context(), uid, &in)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"script": saved})
}

// regenerateEmailToken handles POST /api/scripts/{id}/regenerate-email. It
// mints a fresh inbound address local-part; the old one stops matching the
// moment this returns. Like the API key, the new token is returned once and
// never shown as plaintext again by any other read.
func (s *Server) regenerateEmailToken(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/scripts/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	uid := currentUser(r).ID
	if _, err := s.fetchScript(r.Context(), uid, id); err != nil {
		writeErr(w, err)
		return
	}
	token, err := newEmailToken()
	if err != nil {
		writeErr(w, err)
		return
	}
	if _, err := s.db.Exec(r.Context(),
		`UPDATE scripts SET email_token = $1 WHERE id = $2 AND user_id = $3`, token, id, uid,
	); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"emailAddress": composeEmailAddress(token)})
}

// deleteScript handles DELETE /api/scripts/{id}. Runs cascade.
func (s *Server) deleteScript(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/scripts/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	tag, err := s.db.Exec(r.Context(), `DELETE FROM scripts WHERE id = $1 AND user_id = $2`, id, currentUser(r).ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// runScriptNow handles POST /api/scripts/{id}/run: starts a manual run in the
// background and returns its 'running' row at once. The client polls
// GET …/runs to watch it finish, so a long script never ties up the browser.
func (s *Server) runScriptNow(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/scripts/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	sc, err := s.fetchScript(r.Context(), currentUser(r).ID, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	run, err := s.startScriptRun(r.Context(), sc.ID, "manual")
	if err != nil {
		writeErr(w, err)
		return
	}
	// Detached from the request: the run outlives the HTTP call.
	go s.recordScriptRun(run, jsrun.RunScript(context.Background(), sc.Code, s.scriptOptions(currentUser(r).ID, sc.ID, jsrun.DefaultLimits, nil)))
	writeJSON(w, http.StatusOK, map[string]any{"run": run})
}

// listScriptRuns handles GET /api/scripts/{id}/runs — the retained runs,
// newest first, logs included.
func (s *Server) listScriptRuns(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/scripts/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if _, err := s.fetchScript(r.Context(), currentUser(r).ID, id); err != nil {
		writeErr(w, err)
		return
	}
	rows, err := s.db.Query(r.Context(),
		`SELECT `+scriptRunColumns+` FROM script_runs WHERE script_id = $1 ORDER BY id DESC LIMIT $2`,
		id, scriptRunsRetained)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rows.Close()
	runs := []ScriptRun{}
	var ids []int64
	for rows.Next() {
		run, err := scanScriptRun(rows)
		if err != nil {
			writeErr(w, err)
			return
		}
		runs = append(runs, *run)
		ids = append(ids, run.ID)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, err)
		return
	}
	rows.Close()
	emails, err := s.inboundEmailsForRuns(r.Context(), ids)
	if err != nil {
		writeErr(w, err)
		return
	}
	for i := range runs {
		runs[i].Email = emails[runs[i].ID]
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

// listScriptEmails handles GET /api/scripts/{id}/emails — the script's
// recent inbound mail receipts, newest first, including mail that arrived
// while it was disabled.
func (s *Server) listScriptEmails(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/scripts/")
	if !ok {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.fetchScript(r.Context(), currentUser(r).ID, id); err != nil {
		writeErr(w, err)
		return
	}
	emails, err := s.listInboundEmails(r.Context(), &id, scriptRunsRetained)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"emails": emails})
}

// testScript handles POST /api/scripts/test {code}: runs unsaved code from
// the editor synchronously (with the shorter interactive timeout) and returns
// the log/error. Nothing is persisted — this is the edit form's "Run" button.
func (s *Server) testScript(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var in struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(in.Code) == "" {
		writeJSONError(w, http.StatusBadRequest, "code is required")
		return
	}
	res := jsrun.RunScript(r.Context(), in.Code, s.scriptOptions(currentUser(r).ID, 0, scriptTestLimits(), nil))
	out := map[string]any{
		"log":        res.Log,
		"durationMs": res.Duration.Milliseconds(),
		"error":      "",
	}
	if res.Err != nil {
		out["error"] = res.Err.Error()
	}
	writeJSON(w, http.StatusOK, out)
}
