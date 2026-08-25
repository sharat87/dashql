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
	Schedule    string `json:"schedule"`
	// Timezone is the IANA zone the schedule is evaluated in.
	Timezone  string     `json:"timezone"`
	Enabled   bool       `json:"enabled"`
	NextRunAt *time.Time `json:"nextRunAt,omitempty"`
	// LastRun is the most recent run (without its log), list responses only.
	LastRun   *ScriptRun `json:"lastRun,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
}

// ScriptRun is one execution of a script.
type ScriptRun struct {
	ID         int64      `json:"id"`
	ScriptID   int64      `json:"scriptId"`
	Trigger    string     `json:"trigger"` // "schedule" | "manual"
	Status     string     `json:"status"`  // "running" | "ok" | "error"
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	DurationMs *int64     `json:"durationMs,omitempty"`
	Log        string     `json:"log"`
	Error      string     `json:"error"`
}

// How many runs to keep per script; older ones are pruned after each run.
const scriptRunsRetained = 20

// scriptTestTimeout caps an interactive "run this unsaved code" request,
// which the browser waits on synchronously — shorter than a real run.
const scriptTestTimeout = 60 * time.Second

// cronParser accepts the standard 5-field expression plus @hourly/@daily/…
// descriptors. Times are in the server's local zone.
var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// nextRun computes when a schedule next fires after `from`, evaluating the
// cron fields in the named IANA time zone. An empty schedule never fires
// (nil, nil).
func nextRun(schedule, timezone string, from time.Time) (*time.Time, error) {
	schedule = strings.TrimSpace(schedule)
	if schedule == "" {
		return nil, nil
	}
	if _, err := time.LoadLocation(timezone); err != nil || timezone == "" {
		return nil, fmt.Errorf("invalid time zone %q (use an IANA name like Asia/Kolkata)", timezone)
	}
	// robfig/cron reads a leading CRON_TZ=<zone> and evaluates the fields
	// (and @daily & co.) in that zone.
	sched, err := cronParser.Parse("CRON_TZ=" + timezone + " " + schedule)
	if err != nil {
		return nil, fmt.Errorf("invalid schedule: %w", err)
	}
	t := sched.Next(from)
	if t.IsZero() {
		return nil, errors.New("invalid schedule: it never fires")
	}
	return &t, nil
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
	sc.Timezone = strings.TrimSpace(sc.Timezone)
	if sc.Timezone == "" {
		return errors.New("timezone is required")
	}
	if _, err := time.LoadLocation(sc.Timezone); err != nil {
		return fmt.Errorf("invalid time zone %q (use an IANA name like Asia/Kolkata)", sc.Timezone)
	}
	if _, err := nextRun(sc.Schedule, sc.Timezone, time.Now()); err != nil {
		return err
	}
	return nil
}

// computeNextRunAt is the single rule for the next_run_at column: set only
// when the script is enabled and has a schedule, NULL otherwise.
func computeNextRunAt(sc *Script, from time.Time) (*time.Time, error) {
	if !sc.Enabled {
		return nil, nil
	}
	return nextRun(sc.Schedule, sc.Timezone, from)
}

// --- persistence -----------------------------------------------------------

const scriptColumns = `id, title, description, code, schedule, timezone, enabled, next_run_at, created_at, updated_at`

func scanScript(row pgx.Row) (*Script, error) {
	var sc Script
	err := row.Scan(&sc.ID, &sc.Title, &sc.Description, &sc.Code, &sc.Schedule, &sc.Timezone, &sc.Enabled, &sc.NextRunAt, &sc.CreatedAt, &sc.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	return &sc, nil
}

// fetchScript loads a script scoped to its owner; another user's row is
// indistinguishable from a missing one.
func (s *Server) fetchScript(ctx context.Context, userID, id int64) (*Script, error) {
	return scanScript(s.db.QueryRow(ctx,
		`SELECT `+scriptColumns+` FROM scripts WHERE id = $1 AND user_id = $2`, id, userID))
}

const scriptRunColumns = `id, script_id, trigger, status, started_at, finished_at, log, error`

func scanScriptRun(row pgx.Row) (*ScriptRun, error) {
	var r ScriptRun
	err := row.Scan(&r.ID, &r.ScriptID, &r.Trigger, &r.Status, &r.StartedAt, &r.FinishedAt, &r.Log, &r.Error)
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
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

// routeScriptDetail handles /api/scripts/{id} and its sub-resources:
// POST …/run (start a manual run) and GET …/runs (recent runs with logs).
func (s *Server) routeScriptDetail(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/run") && r.Method == http.MethodPost:
		s.runScriptNow(w, r)
	case strings.HasSuffix(r.URL.Path, "/runs") && r.Method == http.MethodGet:
		s.listScriptRuns(w, r)
	case strings.HasSuffix(r.URL.Path, "/chat"):
		s.routeScriptChat(w, r)
	default:
		switch r.Method {
		case http.MethodGet:
			s.getScript(w, r)
		case http.MethodPut:
			s.updateScript(w, r)
		case http.MethodDelete:
			s.deleteScript(w, r)
		default:
			http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		}
	}
}

// listScripts handles GET /api/scripts. Each script carries its latest run
// (status + timing, no log) so the list can show health at a glance.
func (s *Server) listScripts(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(), `
		SELECT sc.id, sc.title, sc.description, sc.schedule, sc.timezone, sc.enabled, sc.next_run_at,
		       sc.created_at, sc.updated_at,
		       lr.id, lr.trigger, lr.status, lr.started_at, lr.finished_at, lr.error
		FROM scripts sc
		LEFT JOIN LATERAL (
			SELECT id, trigger, status, started_at, finished_at, error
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
		var lr ScriptRun
		var lrID *int64
		var lrTrigger, lrStatus, lrError *string
		var lrStarted, lrFinished *time.Time
		if err := rows.Scan(&sc.ID, &sc.Title, &sc.Description, &sc.Schedule, &sc.Timezone, &sc.Enabled, &sc.NextRunAt,
			&sc.CreatedAt, &sc.UpdatedAt,
			&lrID, &lrTrigger, &lrStatus, &lrStarted, &lrFinished, &lrError); err != nil {
			writeErr(w, err)
			return
		}
		if lrID != nil {
			lr.ID, lr.ScriptID, lr.Trigger, lr.Status = *lrID, sc.ID, *lrTrigger, *lrStatus
			lr.StartedAt, lr.FinishedAt, lr.Error = *lrStarted, lrFinished, *lrError
			if lr.FinishedAt != nil {
				ms := lr.FinishedAt.Sub(lr.StartedAt).Milliseconds()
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
	var sc Script
	if err := json.NewDecoder(r.Body).Decode(&sc); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if err := validateScriptSpec(&sc); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	next, err := computeNextRunAt(&sc, time.Now())
	if err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	saved, err := scanScript(s.db.QueryRow(r.Context(), `
		INSERT INTO scripts (title, description, code, schedule, timezone, enabled, next_run_at, user_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING `+scriptColumns,
		sc.Title, sc.Description, sc.Code, sc.Schedule, sc.Timezone, sc.Enabled, next, currentUser(r).ID))
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := syncScriptDatabases(r.Context(), s.db, currentUser(r).ID, saved.ID, saved.Code); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"script": saved, "created": true})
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
		handleQueryErr(w, err)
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
		handleQueryErr(w, err)
		return
	}
	var in Script
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if err := validateScriptSpec(&in); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	next, err := computeNextRunAt(&in, time.Now())
	if err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	saved, err := scanScript(s.db.QueryRow(r.Context(), `
		UPDATE scripts
		SET title = $1, description = $2, code = $3, schedule = $4, timezone = $5, enabled = $6, next_run_at = $7
		WHERE id = $8 AND user_id = $9
		RETURNING `+scriptColumns,
		in.Title, in.Description, in.Code, in.Schedule, in.Timezone, in.Enabled, next, id, uid))
	if err != nil {
		handleQueryErr(w, err)
		return
	}
	if err := syncScriptDatabases(r.Context(), s.db, uid, saved.ID, saved.Code); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"script": saved})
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
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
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
		handleQueryErr(w, err)
		return
	}
	run, err := s.startScriptRun(r.Context(), sc.ID, "manual")
	if err != nil {
		writeErr(w, err)
		return
	}
	// Detached from the request: the run outlives the HTTP call.
	go s.finishScriptRun(context.Background(), run, sc.Code, s.scriptOptions(currentUser(r).ID, jsrun.DefaultLimits))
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
		handleQueryErr(w, err)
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
	for rows.Next() {
		run, err := scanScriptRun(rows)
		if err != nil {
			writeErr(w, err)
			return
		}
		runs = append(runs, *run)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

// testScript handles POST /api/scripts/test {code}: runs unsaved code from
// the editor synchronously (with the shorter interactive timeout) and returns
// the log/error. Nothing is persisted — this is the edit form's "Run" button.
func (s *Server) testScript(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	var in struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(in.Code) == "" {
		http.Error(w, `{"error":"code is required"}`, http.StatusBadRequest)
		return
	}
	lim := jsrun.DefaultLimits
	lim.Timeout = scriptTestTimeout
	res := jsrun.Run(r.Context(), in.Code, s.scriptOptions(currentUser(r).ID, lim))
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
