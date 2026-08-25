package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"dashql/internal/jsrun"
)

// The script editor's coding agent. Same loop as the dashboard agent (see
// agent_loop.go); the tools edit a script row instead of a dashboard and the
// consent-gated tool runs the script instead of a SELECT.

const (
	toolRunScript = "run_script"
	// toolDatabaseSchema dumps a configured database's DDL. It reads nothing
	// but schema, changes nothing, and so needs no approval.
	toolDatabaseSchema = "database_schema"
	// scriptAgentLogMax bounds how much of a run's log goes back to the model.
	scriptAgentLogMax = 4000
)

// scriptAgentForm is the script form as sent by the client and returned by
// the agent chat endpoint.
type scriptAgentForm struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Schedule    string `json:"schedule"`
	Timezone    string `json:"timezone"`
	Code        string `json:"code"`
	// ClientTimezone is the browser's zone, sent by the client so the agent
	// can interpret "my time". Never stored.
	ClientTimezone string `json:"clientTimezone,omitempty"`
}

type scriptAgentChatRequest struct {
	Messages  []ChatMessage    `json:"messages"`
	Form      *scriptAgentForm `json:"form"`
	ScriptID  int64            `json:"scriptId"`
	Approvals []agentApproval  `json:"approvals,omitempty"`
}

func scriptSystemPrompt() string {
	var b strings.Builder
	b.WriteString("You are a coding agent embedded in the dashql script editor. A script is a piece of JavaScript ")
	b.WriteString("that runs on a cron schedule (or by hand) on the server. You write and fix the code and keep the ")
	b.WriteString("script's title, description and schedule accurate, via tool calls. Be concise.\n\n")

	b.WriteString("RUNTIME (goja, plain ECMAScript; no Node, no browser)\n")
	b.WriteString("- Globals available: console.log/info/warn/error, fetch, sleep, btoa, atob — and nothing else. ")
	b.WriteString("No require/import, no filesystem, no process/env, no setTimeout/setInterval (use `await sleep(ms)`).\n")
	b.WriteString("- Top-level `await` works. `await fetch(url, {method, headers, body})` returns ")
	b.WriteString("{status, ok, statusText, url, headers} with `await res.text()` / `await res.json()`. ")
	b.WriteString("The request body must be a string (JSON.stringify it). Limits: 60s per request, 10 MB response.\n")
	b.WriteString("- console output is the run's log (objects are printed as JSON). An uncaught throw fails the run; ")
	b.WriteString("the log up to that point is kept. Runs are capped at 5 minutes.\n")
	b.WriteString("- db`Title` opens one of the user's configured databases BY TITLE — a template tag with a literal ")
	b.WriteString("title, never db(\"Title\") and never `${...}` interpolation (the title has to be readable from the ")
	b.WriteString("source). It returns {query, exec}: `await d.query(sql, ...args)` → an array of plain row objects ")
	b.WriteString("(keys in column order), `await d.exec(sql, ...args)` → the number of rows affected. Parameters are ")
	b.WriteString("$1, $2, … and are always bound, never interpolated into the SQL. Reads and writes are both allowed. ")
	b.WriteString("Failures (unknown title, connect error, SQL error) throw a normal Error, so try/catch works. ")
	b.WriteString("Limits: 30s per statement, and a query returning more than 10000 rows is an error — add a LIMIT or ")
	b.WriteString("aggregate in SQL.\n")
	b.WriteString("- The databases available are listed under # DATABASES below. Scripts never hold credentials: a ")
	b.WriteString("database is referenced by title only.\n")
	b.WriteString("- Credentials must come from the user (ask); never invent API keys or URLs.\n\n")

	b.WriteString("RULES\n")
	b.WriteString("- The title, description and schedule must match what the code does. Whenever you write or change ")
	b.WriteString("code, fix any of them that are empty, stale or wrong: a short descriptive title, a one- or two-sentence ")
	b.WriteString("description of what the script does and why, and a schedule when the user wants it to run on its own.\n")
	b.WriteString("- The schedule is a 5-field cron expression (minute hour day-of-month month day-of-week), or ")
	b.WriteString("@hourly/@daily/@weekly; an empty schedule means run-by-hand only. It is evaluated in the script's ")
	b.WriteString("time zone (an IANA name, shown under # CURRENT SCRIPT as `timezone`), never the server's. When the ")
	b.WriteString("user speaks of \"my time\", \"evening\", \"9am\" etc. they mean the client's time zone (shown as ")
	b.WriteString("`clientTimezone`): set the script's timezone to it with set_schedule unless they say otherwise, and ")
	b.WriteString("write the hour in that zone. State the zone when you confirm a schedule. Ask when the intended ")
	b.WriteString("cadence is unclear.\n")
	b.WriteString("- Log something useful with console.log so a run's outcome is readable from its log.\n")
	b.WriteString("- Before writing any SQL against a database, call database_schema for it and write the SQL only ")
	b.WriteString("against the tables and columns it shows. Never invent a table or a column. If the user names a ")
	b.WriteString("database you can't see in # DATABASES, say so instead of guessing.\n\n")

	b.WriteString("TOOL GUIDANCE\n")
	b.WriteString("- Prefer replace_in_code for small edits: `old` must be an exact substring of the current code that ")
	b.WriteString("occurs exactly once. Several replace_in_code calls in one message are applied together and checked as one change.\n")
	b.WriteString("- Use set_code for a brand-new script or a full rewrite.\n")
	b.WriteString("- Every code change is syntax-checked before it is applied; on failure it is NOT applied and the tool reports the error.\n")
	b.WriteString("- After writing or changing code, call run_script to verify it actually works, then fix what the log shows. ")
	b.WriteString("run_script always needs the user's approval before it runs (the script may call external APIs); if they deny ")
	b.WriteString("it, adjust and don't retry the same run.\n")
	return b.String()
}

func scriptAgentTools() []chatTool {
	return []chatTool{
		{Type: "function", Function: chatToolFunc{
			Name:        "set_title",
			Description: "Set the script's title.",
			Parameters:  rawJSON(`{"type":"object","properties":{"title":{"type":"string"}},"required":["title"]}`),
		}},
		{Type: "function", Function: chatToolFunc{
			Name:        "set_description",
			Description: "Set the script's description (what it does and why). May be empty to clear it.",
			Parameters:  rawJSON(`{"type":"object","properties":{"description":{"type":"string"}},"required":["description"]}`),
		}},
		{Type: "function", Function: chatToolFunc{
			Name:        "set_schedule",
			Description: "Set the cron schedule (5 fields or @hourly/@daily/@weekly; empty string = run by hand only) and, optionally, the IANA time zone it is evaluated in.",
			Parameters: rawJSON(`{"type":"object","properties":` +
				`{"schedule":{"type":"string","description":"e.g. \"0 19 * * *\" for every day at 19:00 in the script's time zone"},` +
				`"timezone":{"type":"string","description":"IANA zone, e.g. \"Asia/Kolkata\". Omit to keep the script's current zone."}},"required":["schedule"]}`),
		}},
		{Type: "function", Function: chatToolFunc{
			Name:        "set_code",
			Description: "Replace the entire script code. Use for a brand-new script or a full rewrite.",
			Parameters:  rawJSON(`{"type":"object","properties":{"code":{"type":"string","description":"The complete new JavaScript source."}},"required":["code"]}`),
		}},
		{Type: "function", Function: chatToolFunc{
			Name:        "replace_in_code",
			Description: "Replace the single exact occurrence of `old` in the current code with `new`. `old` must occur exactly once; fails otherwise. Use for small, targeted edits.",
			Parameters: rawJSON(`{"type":"object","properties":` +
				`{"old":{"type":"string","description":"Exact substring of the current code to replace (must occur exactly once)."},` +
				`"new":{"type":"string","description":"The replacement text."}},"required":["old","new"]}`),
		}},
		{Type: "function", Function: chatToolFunc{
			Name:        toolDatabaseSchema,
			Description: "Show the CREATE TABLE DDL of one of the user's configured databases, by title. Call this before writing SQL against a database.",
			Parameters:  rawJSON(`{"type":"object","properties":{"database":{"type":"string","description":"The database's title, exactly as listed under # DATABASES."}},"required":["database"]}`),
		}},
		{Type: "function", Function: chatToolFunc{
			Name:        toolRunScript,
			Description: "Run the script's current code now and return its log and outcome. Use it to verify code you wrote or changed. Never runs without the user's approval.",
			Parameters:  rawJSON(`{"type":"object","properties":{},"required":[]}`),
		}},
	}
}

// scriptTarget adapts a Script row to the agent loop.
type scriptTarget struct {
	s      *Server
	userID int64
	sc     *Script
	// lastRun is the most recent run (for the ephemeral context), loaded once.
	lastRun *ScriptRun
	// clientTZ is the browser's IANA zone from the request (may be "").
	clientTZ string
}

func (t *scriptTarget) systemPrompt() string { return scriptSystemPrompt() }
func (t *scriptTarget) tools() []chatTool    { return scriptAgentTools() }
func (t *scriptTarget) approvalTool() string { return toolRunScript }
func (t *scriptTarget) batchTool() string    { return "replace_in_code" }
func (t *scriptTarget) idKey() string        { return "scriptId" }
func (t *scriptTarget) id() int64            { return t.sc.ID }
func (t *scriptTarget) form() any {
	return scriptAgentForm{Title: t.sc.Title, Description: t.sc.Description, Schedule: t.sc.Schedule, Timezone: t.sc.Timezone, Code: t.sc.Code}
}
func (t *scriptTarget) describePending(call ChatToolCall) agentPendingQuery {
	return agentPendingQuery{ToolCallID: call.ID, Label: "Run the script's current code"}
}

func (t *scriptTarget) ephemeral(ctx context.Context) string {
	var b strings.Builder
	b.WriteString("\n\n# CURRENT SCRIPT\n")
	b.WriteString("The saved state of the script. Effects of tool calls earlier in this turn are already applied and persisted.\n")
	state := map[string]any{
		"title":          t.sc.Title,
		"description":    t.sc.Description,
		"schedule":       t.sc.Schedule,
		"timezone":       t.sc.Timezone,
		"clientTimezone": t.clientTZ,
		"enabled":        t.sc.Enabled,
		"code":           t.sc.Code,
	}
	if bs, err := json.Marshal(state); err == nil {
		b.Write(bs)
	}
	now := time.Now()
	b.WriteString("\nTime now: " + now.UTC().Format("2006-01-02 15:04 MST"))
	if loc, err := time.LoadLocation(t.sc.Timezone); err == nil {
		b.WriteString(" = " + now.In(loc).Format("2006-01-02 15:04 MST") + " in the script's zone (" + t.sc.Timezone + ")")
	}
	if loc, err := time.LoadLocation(t.clientTZ); err == nil && t.clientTZ != "" {
		b.WriteString(" = " + now.In(loc).Format("2006-01-02 15:04 MST") + " for the client (" + t.clientTZ + ")")
	}
	if t.sc.NextRunAt != nil {
		b.WriteString("\nNext scheduled run: " + t.sc.NextRunAt.UTC().Format(time.RFC3339))
	}
	b.WriteString("\n")

	b.WriteString("\n# DATABASES\n")
	b.WriteString("Configured databases this script may open with db`Title`. Use database_schema before writing SQL.\n")
	titles, err := scriptDBProvider{s: t.s, userID: t.userID}.titles(ctx)
	if err != nil {
		b.WriteString("(lookup failed: " + err.Error() + ")\n")
	} else if len(titles) == 0 {
		b.WriteString("(none configured)\n")
	} else {
		for _, title := range titles {
			b.WriteString("- " + title + "\n")
		}
	}
	if t.lastRun != nil {
		b.WriteString("\n# LAST RUN\n")
		b.WriteString(fmt.Sprintf("%s run at %s: %s\n", t.lastRun.Trigger, t.lastRun.StartedAt.Format(time.RFC3339), t.lastRun.Status))
		if t.lastRun.Error != "" {
			b.WriteString("error: " + t.lastRun.Error + "\n")
		}
		if t.lastRun.Log != "" {
			b.WriteString("log:\n" + tailString(t.lastRun.Log, scriptAgentLogMax))
		}
	}
	return b.String()
}

// tailString keeps the last max bytes of s (the end of a log is what matters).
func tailString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return "…" + s[len(s)-max:]
}

func (t *scriptTarget) persist(ctx context.Context) error {
	if strings.TrimSpace(t.sc.Title) == "" {
		t.sc.Title = "Untitled script"
	}
	next, err := computeNextRunAt(t.sc, time.Now())
	if err != nil {
		return err
	}
	if t.sc.ID == 0 {
		saved, err := scanScript(t.s.db.QueryRow(ctx, `
			INSERT INTO scripts (title, description, code, schedule, timezone, enabled, next_run_at, user_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			RETURNING `+scriptColumns,
			t.sc.Title, t.sc.Description, t.sc.Code, t.sc.Schedule, t.sc.Timezone, t.sc.Enabled, next, t.userID))
		if err != nil {
			return err
		}
		*t.sc = *saved
		return syncScriptDatabases(ctx, t.s.db, t.userID, t.sc.ID, t.sc.Code)
	}
	saved, err := scanScript(t.s.db.QueryRow(ctx, `
		UPDATE scripts
		SET title = $1, description = $2, code = $3, schedule = $4, timezone = $5, enabled = $6, next_run_at = $7
		WHERE id = $8 AND user_id = $9
		RETURNING `+scriptColumns,
		t.sc.Title, t.sc.Description, t.sc.Code, t.sc.Schedule, t.sc.Timezone, t.sc.Enabled, next, t.sc.ID, t.userID))
	if err != nil {
		return err
	}
	*t.sc = *saved
	return syncScriptDatabases(ctx, t.s.db, t.userID, t.sc.ID, t.sc.Code)
}

func (t *scriptTarget) execute(ctx context.Context, call ChatToolCall) (string, bool) {
	var args map[string]any
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return "error: invalid arguments", false
	}
	str := func(k string) (string, bool) {
		v, ok := args[k].(string)
		return v, ok
	}
	switch call.Function.Name {
	case "set_title":
		v, ok := str("title")
		if !ok || strings.TrimSpace(v) == "" {
			return "error: missing title", false
		}
		t.sc.Title = strings.TrimSpace(v)
		return "ok", true
	case "set_description":
		v, ok := str("description")
		if !ok {
			return "error: missing description", false
		}
		t.sc.Description = strings.TrimSpace(v)
		return "ok", true
	case "set_schedule":
		v, ok := str("schedule")
		if !ok {
			return "error: missing schedule", false
		}
		v = strings.TrimSpace(v)
		tz := t.sc.Timezone
		if z, ok := str("timezone"); ok && strings.TrimSpace(z) != "" {
			tz = strings.TrimSpace(z)
		}
		next, err := nextRun(v, tz, time.Now())
		if err != nil {
			return "error: " + err.Error(), false
		}
		t.sc.Schedule = v
		t.sc.Timezone = tz
		if next != nil {
			loc, _ := time.LoadLocation(tz)
			return "ok, next run " + next.In(loc).Format("2006-01-02 15:04 MST") + " (" + tz + ")", true
		}
		return "ok, manual only (time zone " + tz + ")", true
	case "set_code":
		code, ok := str("code")
		if !ok || strings.TrimSpace(code) == "" {
			return "error: missing code", false
		}
		if err := jsrun.Check(code); err != nil {
			return "error: " + err.Error(), false
		}
		t.sc.Code = code
		return "ok", true
	case "replace_in_code":
		results, changed := t.executeBatch(ctx, []ChatToolCall{call})
		return results[0], changed
	case toolDatabaseSchema:
		title, ok := str("database")
		if !ok || strings.TrimSpace(title) == "" {
			return "error: missing database", false
		}
		return t.databaseSchema(ctx, strings.TrimSpace(title)), false
	case toolRunScript:
		return "error: running requires user approval and cannot happen autonomously", false
	default:
		return "error: unknown tool", false
	}
}

// executeBatch applies consecutive replace_in_code calls to a working copy in
// order, then syntax-checks the result once. All-or-nothing.
func (t *scriptTarget) executeBatch(ctx context.Context, calls []ChatToolCall) ([]string, bool) {
	results := make([]string, len(calls))
	fail := func(i int, msg string) ([]string, bool) {
		results[i] = msg
		for j := i + 1; j < len(results); j++ {
			results[j] = "error: not applied (an earlier replace_in_code failed)"
		}
		return results, false
	}
	work := t.sc.Code
	for i, call := range calls {
		var args map[string]any
		if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
			return fail(i, "error: invalid arguments")
		}
		old, ok1 := args["old"].(string)
		new, ok2 := args["new"].(string)
		if !ok1 || !ok2 {
			return fail(i, "error: missing old/new")
		}
		count, idx := countReplacements(old, work)
		switch count {
		case 0:
			return fail(i, "error: old not found")
		case 1:
			work = work[:idx] + new + work[idx+len(old):]
		default:
			return fail(i, "error: old appears more than once")
		}
	}
	if err := jsrun.Check(work); err != nil {
		for i := range results {
			results[i] = "error: " + err.Error()
		}
		return results, false
	}
	t.sc.Code = work
	for i := range results {
		results[i] = "ok"
	}
	return results, true
}

// databaseSchema renders the DDL of one of the owner's databases, looked up by
// the same title a script would use. It never changes the script, so the agent
// may call it freely.
func (t *scriptTarget) databaseSchema(ctx context.Context, title string) string {
	p := scriptDBProvider{s: t.s, userID: t.userID}
	ids, err := p.idsByTitle(ctx, title)
	if err != nil {
		return "error: " + err.Error()
	}
	if len(ids) == 0 {
		titles, err := p.titles(ctx)
		if err != nil {
			return "error: " + err.Error()
		}
		if len(titles) == 0 {
			return "error: no databases are configured"
		}
		return "error: unknown database " + strconv.Quote(title) + " (configured: " + strings.Join(titles, ", ") + ")"
	}
	tables, err := t.s.fetchSchemaDDL(ctx, t.userID, ids[0])
	if err != nil {
		return "error: " + err.Error()
	}
	if len(tables) == 0 {
		return "(no user tables in " + title + ")"
	}
	var b strings.Builder
	b.WriteString("# " + title + "\n")
	for _, tb := range tables {
		b.WriteString(tb.DDL)
		b.WriteString("\n\n")
	}
	return b.String()
}

// runApproved runs the saved code (interactive limits) as a recorded manual
// run, so it shows up in the script's history like any other, and renders
// the outcome for the model.
func (t *scriptTarget) runApproved(ctx context.Context, call ChatToolCall) string {
	if t.sc.ID == 0 {
		// Nothing persisted yet — the agent asked to run before writing code.
		if strings.TrimSpace(t.sc.Code) == "" {
			return "error: there is no code to run yet"
		}
		if err := t.persist(ctx); err != nil {
			return "error: " + err.Error()
		}
	}
	run, err := t.s.startScriptRun(ctx, t.sc.ID, "manual")
	if err != nil {
		return "error: " + err.Error()
	}
	lim := jsrun.DefaultLimits
	lim.Timeout = scriptTestTimeout
	res := jsrun.Run(ctx, t.sc.Code, t.s.scriptOptions(t.userID, lim))
	t.s.recordScriptRun(run, res)

	var b strings.Builder
	if res.Err != nil {
		b.WriteString("status: error\n")
		b.WriteString("error: " + res.Err.Error() + "\n")
	} else {
		b.WriteString("status: ok\n")
	}
	b.WriteString("duration: " + res.Duration.Round(time.Millisecond).String() + "\n")
	if res.Log == "" {
		b.WriteString("log: (empty)\n")
	} else {
		b.WriteString("log:\n" + tailString(res.Log, scriptAgentLogMax))
	}
	return b.String()
}

// scriptAgentChat handles POST /api/scripts/agent/chat.
func (s *Server) scriptAgentChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	var req scriptAgentChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if len(req.Messages) == 0 {
		http.Error(w, `{"error":"messages must not be empty"}`, http.StatusBadRequest)
		return
	}
	if err := validateTranscript(req.Messages); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if req.Form == nil {
		http.Error(w, `{"error":"form is required"}`, http.StatusBadRequest)
		return
	}
	apiKey := os.Getenv("DEEPINFRA_API_KEY")
	if apiKey == "" {
		http.Error(w, `{"error":"DEEPINFRA_API_KEY is not set"}`, http.StatusInternalServerError)
		return
	}
	uid := currentUser(r).ID

	// Edit mode: the persisted row is authoritative (the client form is a
	// view of it). Create mode: the agent builds a new script from the form
	// and creates the row on its first change.
	t := &scriptTarget{s: s, userID: uid, clientTZ: strings.TrimSpace(req.Form.ClientTimezone)}
	if req.ScriptID > 0 {
		sc, err := s.fetchScript(r.Context(), uid, req.ScriptID)
		if err != nil {
			if errors.Is(err, errNotFound) {
				http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
				return
			}
			writeErr(w, err)
			return
		}
		t.sc = sc
		last, err := scanScriptRun(s.db.QueryRow(r.Context(),
			`SELECT `+scriptRunColumns+` FROM script_runs WHERE script_id = $1 ORDER BY id DESC LIMIT 1`, sc.ID))
		if err != nil && !errors.Is(err, errNotFound) {
			writeErr(w, err)
			return
		}
		t.lastRun = last
	} else {
		t.sc = &Script{
			Title:       strings.TrimSpace(req.Form.Title),
			Description: strings.TrimSpace(req.Form.Description),
			Schedule:    strings.TrimSpace(req.Form.Schedule),
			Timezone:    strings.TrimSpace(req.Form.Timezone),
			Code:        req.Form.Code,
			Enabled:     true,
		}
		if t.sc.Timezone == "" {
			t.sc.Timezone = t.clientTZ
		}
		if t.sc.Timezone == "" {
			t.sc.Timezone = "UTC"
		}
	}
	s.runAgentLoop(w, r, apiKey, t, req.Messages, req.Approvals)
}

// scriptExists reports whether a script row exists for the owning user.
func (s *Server) scriptExists(ctx context.Context, userID, id int64) (bool, error) {
	var exists bool
	err := s.db.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM scripts WHERE id = $1 AND user_id = $2)`, id, userID).Scan(&exists)
	return exists, err
}

// routeScriptChat handles GET/PUT /api/scripts/{id}/chat — the stored agent
// transcript, same storage as dashboards (llm_messages.script_id).
func (s *Server) routeScriptChat(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/scripts/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	exists, err := s.scriptExists(r.Context(), currentUser(r).ID, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !exists {
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.getChat(w, r, "script_id", id)
	case http.MethodPut:
		var req struct {
			Messages []ChatMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, jsonError(err), http.StatusBadRequest)
			return
		}
		if err := validateTranscript(req.Messages); err != nil {
			http.Error(w, jsonError(err), http.StatusBadRequest)
			return
		}
		s.putChat(w, r, "script_id", id, req.Messages)
	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}
