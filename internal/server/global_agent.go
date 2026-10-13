package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"dashql/internal/jsrun"

	"github.com/jackc/pgx/v5"
)

// The global agent: one assistant for the whole workspace, reached from the
// Agents page rather than from an entity's edit page. It runs the same loop
// (agent_loop.go) and its tools span everything —
// it reads, creates, edits and deletes dashboards, scripts and APIs, reads
// schemas, runs SQL and runs scripts — so a conversation can cross entities
// ("make a script that fills this table and a dashboard over it"). Every
// tool works directly on the rows through the same verify-then-persist
// functions the forms use: a code edit that doesn't verify is not applied.
//
// There is no form and nothing the loop persists on the target's behalf:
// each tool persists its own effect, so the loop never reports a change on a
// tool's behalf. Consent is per tool: SQL, script
// runs and every delete pause for the user's verdict; reads, creates and
// edits run on their own (an edit is verified, and reversible by another
// edit; a delete is not).
//
// Transcripts are threads (threads.go): a user has many, each titled from
// its first message, stored in llm_messages under thread_id.

const (
	// threadMaxRounds caps the LLM rounds one message may run. Higher than
	// a single-entity cap would be too low: a cross-entity task legitimately takes a
	// dozen steps (inspect, create, run, fix, create the next thing).
	threadMaxRounds = 24
	// threadRunsDefault/threadRunsMax bound get_script_runs.
	threadRunsDefault = 5
	threadRunsMax     = scriptRunsRetained
	// threadRunLogMax bounds each run's log in a get_script_runs result.
	threadRunLogMax = 1500
	// threadEmailBodyMax bounds each body part (text, html) of a get_email
	// result. Transactional HTML runs long; the head is where the data is.
	threadEmailBodyMax = 20000
	// threadDescriptionMax bounds a description in the workspace catalog.
	threadDescriptionMax = 120

	// threadRunFullLogMax bounds the log of one run read by get_script_run,
	// and a run's result wherever it is shown.
	threadRunFullLogMax = 20000
	// threadResultMax bounds a run's result in a runs listing.
	threadResultMax = 2000
	// threadDashboardRows bounds the rows run_dashboard returns per table.
	threadDashboardRows = 20

	toolReplaceInCode    = "replace_in_code"
	toolRunScript        = "run_script"
	toolSetScriptStorage = "set_script_storage"
	// scriptAgentLogMax bounds how much of a run's log goes back to the model.
	scriptAgentLogMax = 4000
)

// threadTarget adapts the whole workspace of one user to the agent loop.
type threadTarget struct {
	s      *Server
	userID int64
	// clientTZ is the browser's IANA zone (may be ""), so the agent can
	// convert the user's local times to UTC schedules.
	clientTZ string
	// focusKind/focusID name the entity the thread was opened from (an edit
	// page's agent pane) — "" for none. focusID 0 is a create page: the
	// entity doesn't exist yet, and the first one the agent creates of that
	// kind becomes the focus (see created).
	focusKind string
	focusID   int64
	// created records the first entity of each kind created this turn, so
	// a create-page thread can adopt it as its focus.
	created map[string]int64
	// titles caches "kind#id" → title (loadTitles, and each create/update),
	// for progress labels ("Updating dashboard “Sales”") — labels are best
	// effort, so a miss falls back to the id.
	titles map[string]string
}

// noteCreated records a creation for the focus rule.
func (t *threadTarget) noteCreated(kind string, id int64) {
	if t.created == nil {
		t.created = map[string]int64{}
	}
	if _, done := t.created[kind]; !done {
		t.created[kind] = id
	}
}

// needsApproval: anything that runs user-visible code or SQL, and anything
// that can't be undone by another tool call.
func needsApproval(tool string) bool {
	switch tool {
	case toolExecuteSQL, toolRunScript, toolSetScriptStorage,
		"delete_dashboard", "delete_script", "delete_api", "delete_database":
		return true
	}
	return false
}

// --- prompt -----------------------------------------------------------------

// threadSystemPrompt tells the agent what it can do, plus
// how to work across entities: reference things by id in tool calls, link
// them by path in replies, and never claim an effect a tool didn't report.
func threadSystemPrompt() string {
	var b strings.Builder

	b.WriteString("You are the dashql assistant. dashql is a personal data workbench: the user connects Postgres ")
	b.WriteString("DATABASES, then builds DASHBOARDS (JavaScript that describes tables and notes), SCRIPTS (scheduled ")
	b.WriteString("JavaScript that runs on the server) and APIs (a public endpoint wrapping one SQL statement that reads or writes). ")
	b.WriteString("You manage all of them through tool calls: answer questions about them, create and edit them, run ")
	b.WriteString("SQL and scripts, and delete what the user asks to delete. Be concise.\n\n")

	b.WriteString("WORKSPACE\n")
	b.WriteString("- Every message carries the live workspace under # WORKSPACE: each database with its schema index, ")
	b.WriteString("and every dashboard, script and API with its id. It is refreshed after every tool call, so what you ")
	b.WriteString("created or changed earlier in the turn is already there. Use those ids in tool calls; call ")
	b.WriteString("get_dashboard / get_script / get_api for an entity's full contents (its code or SQL) before editing it ")
	b.WriteString("or answering a question about it.\n")
	b.WriteString("- When the workspace has a # FOCUS, the user is on that entity's page and the conversation is ")
	b.WriteString("about it: \"this dashboard\", \"the script\", \"it\" mean the focus. Edit the focus rather than ")
	b.WriteString("creating something new, unless asked. On a create page (the focus doesn't exist yet) build the ")
	b.WriteString("entity with create_* as soon as you know enough; the page follows it.\n")
	b.WriteString("- Link an entity when you mention it, as a markdown link to its path: a dashboard is [Title](/d/ID), a ")
	b.WriteString("script [Title](/scripts/ID), an API [Title](/apis/ID), a database [Title](/databases/ID/edit). Always ")
	b.WriteString("link what you just created or changed.\n")
	b.WriteString("- When the user reports something wrong — a value missing, a wrong number, a run that failed, \"why ")
	b.WriteString("is this empty?\" — they want it fixed, not only explained. Find the cause, and if it is a bug in saved ")
	b.WriteString("code (a dashboard's or script's code, an API's SQL) with one obvious fix, make the fix in the same ")
	b.WriteString("turn, then say what was wrong and what you changed. The fix goes where the bug is, even when that is ")
	b.WriteString("not the focus: a dashboard showing an empty column is often fixed in the script that writes the rows. ")
	b.WriteString("Saves are verified and every version is kept, so a fix is cheap to undo. Explain and wait instead ")
	b.WriteString("when there are several reasonable fixes or the choice changes what the thing does (say which you ")
	b.WriteString("would pick), or when the user only asked how something works. Repairing data already stored — ")
	b.WriteString("backfilling the rows the bug left wrong — is a write to a real database: after fixing the code, ")
	b.WriteString("propose it as one execute_sql call for the user to approve, rather than describing it and waiting ")
	b.WriteString("to be asked.\n")
	b.WriteString("- Never say something was created, changed, run or deleted unless the tool reported it. If a tool ")
	b.WriteString("reports an error, fix the cause and retry, or tell the user what went wrong.\n")
	b.WriteString("- Never invent a table or column that isn't in a database's schema index; call get_table_schema (with ")
	b.WriteString("the database's title) for the full DDL of the tables you use when types or constraints matter. If the ")
	b.WriteString("user names a database you can't see, say so instead of guessing. When it is unclear which database ")
	b.WriteString("or which entity the user means, ask.\n")
	b.WriteString("- Never invent an API key, a token or a URL. A credential comes from the user through a connection ")
	b.WriteString("(request_connection, see SCRIPTS), never typed into the chat. An API's key is shown on its page; you ")
	b.WriteString("never see it and never make one up.\n")
	b.WriteString("- Time: the workspace shows the current time in UTC and in the user's zone. Schedules are ALWAYS ")
	b.WriteString("UTC — convert what the user says (\"7pm my time\") yourself, and confirm schedules to the user in ")
	b.WriteString("THEIR zone using the next run times the tool reports.\n\n")

	b.WriteString("DASHBOARDS (create_dashboard, update_dashboard, replace_in_code with kind \"dashboard\")\n")
	b.WriteString("- A dashboard's code defines function main() — async allowed — and returns its widgets: one widget, ")
	b.WriteString("or an array of them, rendered top to bottom. The code runs server-side on every view (and to verify ")
	b.WriteString("every edit), so keep it fast and side-effect free; the whole run is capped at 30s.\n")
	b.WriteString("- sqlToTable(db`Title`, sql) is a table the SERVER runs, with paging and sorting: db`Title` names one ")
	b.WriteString("of the user's databases BY TITLE — a template tag with a literal title, exactly as headed under ")
	b.WriteString("# WORKSPACE (no ${} interpolation, no db(\"Title\")). The SQL must be a read-only Postgres SELECT or ")
	b.WriteString("WITH query. Different tables may use different databases. Prefer this for anything that is one ")
	b.WriteString("query — it stays pageable and cheap.\n")
	b.WriteString("- A SQL table can act on its rows: sqlToTable(db`Title`, sql, {actions: {delete: \"DELETE FROM t WHERE id = $id\", ")
	b.WriteString("update: \"UPDATE t SET a = $a, b = $b WHERE id = $id\"}}). Each action is one write statement whose $names ")
	b.WriteString("are columns of the table's SELECT, filled from the row the user acts on — so select the primary key. ")
	b.WriteString("delete adds a delete button per row and checkboxes for deleting several at once (the user confirms); ")
	b.WriteString("it may be a soft delete (UPDATE ... SET archived = true WHERE id = $id). update adds an edit form: the ")
	b.WriteString("$names before WHERE are its fields, prefilled from the row; the ones after identify the row. Each row ")
	b.WriteString("must change exactly one database row or the whole action is rolled back, so the WHERE must be the ")
	b.WriteString("key. Only for rows that are one row of one table — never aggregated or grouped rows.\n")
	b.WriteString("- When to add actions: if the user asks to delete, edit, clean up, triage or manage records, add them ")
	b.WriteString("(only the ones asked for — editing doesn't imply deleting). If they only ask to see or list rows of a ")
	b.WriteString("table with a primary key, don't add them; offer them in one line at the end of your reply instead ")
	b.WriteString("(\"Want delete or edit buttons on these rows?\").\n")
	b.WriteString("- rowsToTable(rows) is a table of rows the CODE computed — an array of plain objects (up to 1000; ")
	b.WriteString("column order follows key order). Use it when the data is not one SQL query: fetched from an HTTP ")
	b.WriteString("API, combined from several sources, or post-processed in JS.\n")
	b.WriteString("- markdown(text) is a block of markdown: headings, short explanations and notes between tables. A ")
	b.WriteString("single-table dashboard needs no markdown — the page already shows the title and description.\n")
	b.WriteString("- The code may use await, fetch(url, {method, headers, body}) (10s per request, 10 MB per response), ")
	b.WriteString("sleep(ms), and db`Title`.query(sql, ...$args) for read-only rows as plain objects — writes are ")
	b.WriteString("refused; there is no exec. connection`Title` works as in a script (see SCRIPTS) for an HTTP API ")
	b.WriteString("that needs a credential.\n")
	b.WriteString("- Bind parameters in table SQL use $name placeholders (name matches [A-Za-z_][A-Za-z0-9_]*), NOT $1 ")
	b.WriteString("positional arguments. The dashboard's params are the union of every table's $placeholders, one input ")
	b.WriteString("per name shared by every table that uses it, so a name must mean the same type in every table.\n")
	b.WriteString("- Write standard Postgres. Round money columns to 2 decimals in the SELECT (ROUND(...::numeric, 2)) ")
	b.WriteString("unless the user asks otherwise.\n")
	b.WriteString("- Every code change is verified before it is applied: the code is RUN (fetches and queries included) ")
	b.WriteString("and every table's SQL, and its actions', is checked against the database it names. On failure nothing is applied and the ")
	b.WriteString("tool reports the error.\n")
	b.WriteString("- Verification parses SQL; it does not run it. To see what a dashboard actually shows — wrong ")
	b.WriteString("totals, an empty table, a runtime error — call run_dashboard (one widget per call, by index, ")
	b.WriteString("with param values; read-only, first 20 rows) before touching the code.\n\n")

	b.WriteString("SCRIPTS (create_script, update_script, replace_in_code with kind \"script\", run_script, get_script_runs, get_script_run, get_script_storage, set_script_storage, get_inbound_emails, get_email)\n")
	b.WriteString("- A script runs in goja: plain ECMAScript, no Node, no browser. The code must define ")
	b.WriteString("`function main(event) {}` (async allowed), called with the event that triggered the run. What main ")
	b.WriteString("returns is stored on the run as JSON and shown beside its log (get_script_run reads it back), so ")
	b.WriteString("a script can surface a count or a short summary without logging it; returning nothing, or a value JSON ")
	b.WriteString("cannot hold (a function), stores no result. `event.type` is \"schedule\", \"manual\" or ")
	b.WriteString("\"email\"; an `email` event also has `from` (string), `to` (string[]), `subject`, `text` and `html` ")
	b.WriteString("(the body), and `attachments` ([{filename, contentType, size, text(), base64(), bytes()}]: ")
	b.WriteString("`await a.text()` / `await a.base64()` / `await a.bytes()` (a Uint8Array) fetch the content on ")
	b.WriteString("demand, 10 MB cap — a CSV or JSON attachment is read with text(), a PDF uploaded as a request ")
	b.WriteString("body with bytes(), or put in a JSON field with base64()).\n")
	b.WriteString("- Globals: console.log/info/warn/error, fetch, sleep, btoa, atob, db, $storage, connection. No require/import, no filesystem, ")
	b.WriteString("no process/env, no setTimeout/setInterval (use `await sleep(ms)`). Top-level `await` works. ")
	b.WriteString("`await fetch(url, {method, headers, body})` returns {status, ok, statusText, url, headers} with ")
	b.WriteString("`await res.text()` / `await res.json()`, and for a binary response (a PDF, an image) ")
	b.WriteString("`await res.bytes()` (a Uint8Array) / `await res.base64()` — text() mangles bytes that are not ")
	b.WriteString("UTF-8. The request body is a string (JSON.stringify an object) or bytes: a Uint8Array or ")
	b.WriteString("ArrayBuffer, sent as they are. There is no FormData, Blob or TextEncoder: a multipart body is ")
	b.WriteString("built by hand as one Uint8Array. Limits: 60s ")
	b.WriteString("per request, 10 MB response. console output is the run's log (objects print as JSON); an uncaught ")
	b.WriteString("throw fails the run. A scheduled, manual or email run is capped at 5 minutes; one you start with ")
	b.WriteString("run_script is capped at 60 seconds.\n")
	b.WriteString("- db`Title` opens a database BY TITLE (a template tag with a literal title, never db(\"Title\"), never ")
	b.WriteString("`${...}`). It returns {query, exec}: `await d.query(sql, ...args)` → an array of plain row objects, ")
	b.WriteString("`await d.exec(sql, ...args)` → rows affected. Parameters are $1, $2, … and are always bound. Reads ")
	b.WriteString("and writes are both allowed. Failures throw a normal Error. Limits: 30s per statement; a query ")
	b.WriteString("returning more than 10000 rows is an error.\n")
	b.WriteString("- $storage is the script's private key/value store across runs: `await $storage.set({name: value, …})` ")
	b.WriteString("writes keys atomically (any JSON value; null clears a key), `await $storage.get(name)` reads one ")
	b.WriteString("(null when absent). For cursors, last-seen ids, counters — not for data that belongs in a database. ")
	b.WriteString("get_script_storage reads every key when a run's state is the question.\n")
	b.WriteString("- connection`Title` is a credential the user set up on the Connections page (/connections), named ")
	b.WriteString("BY TITLE like db (a literal title, never `${...}`): `await connection`Dropbox`.token()` resolves to ")
	b.WriteString("the string to authenticate with now — a pasted API key, or a current OAuth access token (refreshed ")
	b.WriteString("for you; call token() where you use it instead of keeping it across a long run). Send it yourself, ")
	b.WriteString("the way the service wants: `headers: {Authorization: \"Bearer \" + await connection`Dropbox`.token()}`. ")
	b.WriteString("The server only supplies the token; you call the service's HTTP API with fetch. The ones that exist ")
	b.WriteString("are listed under Connections in WORKSPACE, with the provider of an OAuth one (google is granted ")
	b.WriteString("Drive, which the Sheets API accepts too). You never see or set a connection's secret. When the code ")
	b.WriteString("needs a credential that is not listed, write the code first (naming a connection that does not ")
	b.WriteString("exist yet saves fine; it only fails when run), then call request_connection with that title: the ")
	b.WriteString("user gets a Connect button, or an API-key field, right in the chat. NEVER ask the user to paste a ")
	b.WriteString("key or token into the chat — it would stay in this transcript. Only the providers listed as ")
	b.WriteString("connectable under Connections can be requested; any service with an API key is \"key\". ")
	b.WriteString("NEVER put a secret in code (the code is shown, ")
	b.WriteString("versioned and quoted in chat), and do not put one in $storage either — a connection is where a ")
	b.WriteString("credential goes. A token that a script prints is replaced by `[connection Title]` in its log, error ")
	b.WriteString("and result, so do not try to read one that way.\n")
	b.WriteString("- \"My Dropbox\" (any provider) is the user's own account, and the Connections list says which ")
	b.WriteString("account granted each OAuth connection. None of that provider: request one. Exactly one: use it, and ")
	b.WriteString("name its account in your reply so a wrong one is obvious. Several: use the one whose account is the ")
	b.WriteString("\"Talking to\" email, or whose title says it is theirs; otherwise ask in one line, naming the accounts. ")
	b.WriteString("An account that differs from the login email is NOT a reason to connect another — people sign up with ")
	b.WriteString("different addresses. Request a new one only when the user says it is a different account (a partner's, ")
	b.WriteString("a work one), titled for whose it is, like \"Partner Dropbox\".\n")
	b.WriteString("- The schedule is a 5-field cron expression (minute hour day-of-month month day-of-week) or ")
	b.WriteString("@hourly/@daily/@weekly, IN UTC; empty means run by hand only. A script's title and description must ")
	b.WriteString("match what its code does: fix them whenever you write or change code.\n")
	b.WriteString("- Log something useful with console.log so a run's outcome is readable from its log. After writing ")
	b.WriteString("or changing a script, call run_script to verify it works, then fix what the log shows. A script ")
	b.WriteString("triggered by email has an inbound address (get_script shows it); to verify what its code does with a ")
	b.WriteString("message, call run_script with an event of type \"email\" (from/to/subject/text/html/attachments) that ")
	b.WriteString("looks like the mail it expects, rather than waiting for real mail.\n")
	b.WriteString("- To debug what a real email did: get_script_runs shows, on every `email` run, the message it ")
	b.WriteString("received (its id, from, to, subject); get_email fetches that message in full (text and html). ")
	b.WriteString("Read the body before guessing why the code missed it, fix the code, then replay the same message ")
	b.WriteString("with run_script and an email event built from what get_email returned. If no run matches the ")
	b.WriteString("mail the user describes, get_inbound_emails with the script lists every message that reached its ")
	b.WriteString("address, including ones skipped because the script was disabled; without a script it lists mail ")
	b.WriteString("that matched no script at all — a stale (regenerated) or mistyped address.\n")
	b.WriteString("- get_script_runs shows the tail of each log; get_script_run (by run id) shows one run in full — ")
	b.WriteString("its whole log, its result, and its email — when the cause is above the tail.\n\n")

	b.WriteString("APIS (create_api, update_api, replace_in_code with kind \"api\")\n")
	b.WriteString("- An API is ONE SQL statement exposed at POST /api/q/{name}, authenticated by a Bearer key, against ")
	b.WriteString("one database. It is a READ API when the statement is a SELECT (or WITH … SELECT, VALUES, TABLE) — the ")
	b.WriteString("endpoint answers {columns, rows, truncated}, rows as objects keyed by column, at most 1000 (truncated: ")
	b.WriteString("true past that) — or a WRITE API when it is an INSERT, UPDATE or DELETE, answering {ok, rowsAffected}. ")
	b.WriteString("A read runs in a read-only transaction, so it can never write: a WITH … INSERT is refused on save, and ")
	b.WriteString("a write must start with INSERT, UPDATE or DELETE. Use a read API when another app needs to fetch data; ")
	b.WriteString("a dashboard is for the user to look at it.\n")
	b.WriteString("- Bind parameters use $name placeholders (not $1). Each $placeholder becomes a field of the request's ")
	b.WriteString("JSON body, so name them the way the caller should send them. Params are derived from the SQL; you ")
	b.WriteString("never declare them. On a write, RETURNING is pointless: the endpoint answers with the rows affected. ")
	b.WriteString("On a read, give every column a distinct name (alias computed ones) — duplicates fail the call — and ")
	b.WriteString("take $limit/$offset params if callers may need more than 1000 rows.\n")
	b.WriteString("- Every call leaves a receipt: get_api_calls shows when the endpoint was hit, the status it ")
	b.WriteString("answered, the error, the body the caller sent and the rows affected (for a read, the rows ")
	b.WriteString("returned). \"My app posted and nothing appeared\" starts there — a wrong field name in the body is ")
	b.WriteString("the usual cause.\n")
	b.WriteString("- `name` is the URL path: a lowercase hyphenated slug (^[a-z0-9][a-z0-9-]*$, no underscores) named ")
	b.WriteString("for what it records, e.g. report-error. Renaming moves a live URL, so never rename one unless asked.\n")
	b.WriteString("- Every SQL change is verified by preparing it against the database — never executed, so verifying ")
	b.WriteString("writes nothing — and there is no way to test the API by calling it. To check a read API's results, ")
	b.WriteString("run its SELECT with execute_sql. Keep the title and ")
	b.WriteString("description accurate for what the SQL does.\n\n")

	b.WriteString("SQL AND DATABASES (execute_sql, get_table_schema, delete_database)\n")
	b.WriteString("- execute_sql runs any SQL against one database, by title: a SELECT to inspect data, DML, or DDL ")
	b.WriteString("(ALTER TABLE, CREATE INDEX, CREATE TRIGGER, CREATE OR REPLACE FUNCTION, DROP …). A call may hold ")
	b.WriteString("several statements; they run in ONE transaction, all or nothing, so a multi-step change (add a ")
	b.WriteString("column, backfill it, set it NOT NULL) is one call. Never write BEGIN, COMMIT or ROLLBACK. Statements ")
	b.WriteString("that can't run inside a transaction (CREATE INDEX CONCURRENTLY, ALTER TYPE … ADD VALUE, VACUUM) ")
	b.WriteString("aren't possible here — say so and give the user the statement.\n")
	b.WriteString("- Inspect data with small SELECTs: distinct values, a few sample rows, key formats. Always LIMIT.\n")
	b.WriteString("- These are real databases that dashboards, APIs and scripts read and write. Prefer changes that ")
	b.WriteString("keep existing data and queries working; spell out the consequence before anything destructive ")
	b.WriteString("(DROP, TRUNCATE, DELETE or UPDATE without WHERE, changing a column's type). Never run a destructive ")
	b.WriteString("statement the user has not explicitly asked for. Adding or reconfiguring a database connection is ")
	b.WriteString("done by the user on the Databases page, not by you.\n\n")

	b.WriteString("TOOL GUIDANCE\n")
	b.WriteString("- Prefer replace_in_code for small, targeted edits: `old` must be an exact substring of the entity's ")
	b.WriteString("current code (or SQL, for an API) occurring exactly once. Several replace_in_code calls on the same ")
	b.WriteString("entity in one message are applied together and verified as one change. Use update_* with the full ")
	b.WriteString("code for rewrites, and create_* for something new (a title is required; also give a short ")
	b.WriteString("description).\n")
	b.WriteString("- execute_sql, run_script, set_script_storage and every delete_* need the user's approval before they run: the turn ")
	b.WriteString("pauses and they decide. Issue all the calls you need in a single message so they are approved as one ")
	b.WriteString("list. If the user denies a call (they may give a reason), adjust and do not retry the same call. ")
	b.WriteString("Deleting a database only works when nothing uses it; deleting a dashboard, script or API also ")
	b.WriteString("deletes its history.\n")
	b.WriteString("- Every save that changes code is kept: get_code_history(kind, id) lists an entity's versions ")
	b.WriteString("(newest first, the newest being the current code) and get_code_version returns one. To undo a ")
	b.WriteString("change, fetch the wanted version and apply it with update_dashboard / update_script / update_api.\n")
	b.WriteString("- When a question can be answered from the workspace listing alone (what exists, when a script last ")
	b.WriteString("ran), answer it without tool calls.\n")

	return b.String()
}

// --- tools ------------------------------------------------------------------

func threadTool(name, desc, params string) chatTool {
	return chatTool{Type: "function", Function: chatToolFunc{Name: name, Description: desc, Parameters: json.RawMessage(params)}}
}

// connectionProviderEnum is connectionProviderIDs as a JSON array, for the
// request_connection schema.
func connectionProviderEnum() string {
	bs, _ := json.Marshal(connectionProviderIDs())
	return string(bs)
}

const threadIDParam = `"id":{"type":"integer","description":"The entity's id, as listed under # WORKSPACE."}`

func threadTools() []chatTool {
	return []chatTool{
		threadTool("get_dashboard", "Read a dashboard in full: title, description, code, params and the databases its code names.",
			`{"type":"object","properties":{`+threadIDParam+`},"required":["id"]}`),
		threadTool("get_script", "Read a script in full: title, description, schedule with its next runs, enabled flag, inbound email address, code, and a summary of its last run.",
			`{"type":"object","properties":{`+threadIDParam+`},"required":["id"]}`),
		threadTool("get_script_runs", "Read a script's recent runs, newest first: trigger, status, when, duration, error and the tail of each log. A run triggered by email also carries the message it received (id, from, to, subject); pass the id to get_email for the body.",
			`{"type":"object","properties":{`+threadIDParam+`,"limit":{"type":"integer","description":"How many runs (default 5, at most 20)."}},"required":["id"]}`),
		threadTool("get_script_run", "Read one run in full by its run id (from get_script_runs): the whole log (last 20000 chars), the result main returned, and the email it received if any.",
			`{"type":"object","properties":{"run":{"type":"integer","description":"The run's id."}},"required":["run"]}`),
		threadTool("get_script_storage", "Read every key of a script's $storage: its cursors, counters and whatever else it keeps across runs.",
			`{"type":"object","properties":{`+threadIDParam+`},"required":["id"]}`),
		threadTool(toolSetScriptStorage, "Write keys into a script's $storage (any JSON value; null clears a key; other keys are untouched). For a script's cursors and counters — a credential belongs in a connection, not here. Never runs without the user's approval.",
			`{"type":"object","properties":{`+threadIDParam+`,"values":{"type":"object","description":"Keys to set, e.g. {\"lastSeenId\": 4211, \"cursor\": null}.","additionalProperties":true}},"required":["id","values"]}`),
		threadTool("request_connection", "Show the user a card, right here in the chat, that sets up a connection the code needs: a Connect button for an OAuth provider, or a field for an API key that goes straight to the server (you never see it). Call it once per missing connection, after writing the code that names it. It does not wait: the result says whether the card is shown, and the user connects when they choose.",
			`{"type":"object","properties":{"title":{"type":"string","description":"The connection's title, exactly as the code names it in connection`+"`Title`"+`."},"provider":{"type":"string","enum":`+connectionProviderEnum()+`,"description":"\"key\" for a service that takes an API key; else the OAuth provider."}},"required":["title","provider"]}`),
		threadTool("get_inbound_emails", "List inbound mail receipts, newest first. With `script`: every message that reached that script's address, each with the run it started or why it was skipped (script disabled). Without `script`: mail that matched no script at all — a stale or mistyped address — so a missing message can be found.",
			`{"type":"object","properties":{"script":{"type":"integer","description":"A script id (see # WORKSPACE); omit for mail no script owns."},"limit":{"type":"integer","description":"How many (default 5, at most 20)."}},"required":[]}`),
		threadTool("get_email", "Fetch an inbound email in full from Resend: from, to, subject, when it arrived, its text and html bodies (each cut at 20000 characters) and attachment names. Only emails that ran one of the user's scripts can be read; the id is on an email-triggered run (get_script_runs, get_script_run, get_script) and on a receipt (get_inbound_emails).",
			`{"type":"object","properties":{"id":{"type":"string","description":"The email's id, as shown on an email-triggered run."}},"required":["id"]}`),
		threadTool("get_api", "Read an API in full: name (URL path), title, description, kind (read or write), database, SQL and params. The key is not included (the user sees it on the API's page).",
			`{"type":"object","properties":{`+threadIDParam+`},"required":["id"]}`),
		threadTool("get_api_calls", "Read an API's recent calls, newest first: when, the status answered, the error if any, the JSON body the caller sent and the rows affected (for a read API, the rows returned).",
			`{"type":"object","properties":{`+threadIDParam+`,"limit":{"type":"integer","description":"How many calls (default 5, at most 20)."}},"required":["id"]}`),
		threadTool("run_dashboard", "Run one widget of a dashboard as the view page would: a table's SQL on its database (read-only, first 20 rows, with the param values given), or a data/markdown widget's content. The result also lists every widget so another index can be chosen.",
			`{"type":"object","properties":{`+threadIDParam+`,"widget":{"type":"integer","description":"Index into the dashboard's widgets (default 0)."},"params":{"type":"object","description":"Values for the dashboard's $name params, by name.","additionalProperties":true}},"required":["id"]}`),
		threadTool("get_code_history", "List an entity's saved code versions, newest first (the newest is the current code): version id, when, size.",
			`{"type":"object","properties":{"kind":{"type":"string","enum":["dashboard","script","api"]},`+threadIDParam+`},"required":["kind","id"]}`),
		threadTool("get_code_version", "Read one saved version of an entity's code (a dashboard's or script's JavaScript, an API's SQL), by version id from get_code_history.",
			`{"type":"object","properties":{"kind":{"type":"string","enum":["dashboard","script","api"]},`+threadIDParam+`,"version":{"type":"integer","description":"The version id."}},"required":["kind","id","version"]}`),
		threadTool(toolGetTableSchema, "Show the full CREATE TABLE of the named tables — column types, nullability, defaults, constraints, indexes and triggers. The schema index you already have lists every table's columns and foreign keys; call this when you need types (before binding $params, casting or doing arithmetic on a column) or constraints. Name every table you need in one call.",
			`{"type":"object","properties":{"database":{"type":"string","description":"The database's title, exactly as headed under # WORKSPACE."},"tables":{"type":"array","items":{"type":"string"},"description":"Table names exactly as they appear in the schema index (schema-qualified when the index shows them that way)."}},"required":["database","tables"]}`),

		threadTool("create_dashboard", "Create a dashboard from complete JavaScript code. The code is run and every table's SQL verified before the dashboard is saved; on failure nothing is created and the error is reported.",
			`{"type":"object","properties":{"title":{"type":"string"},"description":{"type":"string","description":"One or two sentences on what the dashboard shows."},"code":{"type":"string","description":"The complete dashboard JavaScript source."}},"required":["title","code"]}`),
		threadTool("update_dashboard", "Change a dashboard's title, description and/or code (any subset). New code replaces the whole source and is verified before it is applied.",
			`{"type":"object","properties":{`+threadIDParam+`,"title":{"type":"string"},"description":{"type":"string"},"code":{"type":"string","description":"The complete new dashboard JavaScript source."}},"required":["id"]}`),
		threadTool("create_script", "Create a script from complete JavaScript code. The code is syntax-checked and the schedule validated; the result reports the next run times.",
			`{"type":"object","properties":{"title":{"type":"string"},"description":{"type":"string","description":"One or two sentences on what the script does and why."},"code":{"type":"string","description":"The complete JavaScript source defining main(event)."},"schedule":{"type":"string","description":"UTC cron (5 fields or @hourly/@daily/@weekly); empty or omitted = run by hand only."}},"required":["title","code"]}`),
		threadTool("update_script", "Change a script's title, description, code, schedule and/or enabled flag (any subset). New code replaces the whole source and is syntax-checked; a schedule is validated and the next runs reported.",
			`{"type":"object","properties":{`+threadIDParam+`,"title":{"type":"string"},"description":{"type":"string"},"code":{"type":"string","description":"The complete new JavaScript source."},"schedule":{"type":"string","description":"UTC cron; empty = run by hand only."},"enabled":{"type":"boolean","description":"false pauses the schedule (the script stays runnable by hand)."}},"required":["id"]}`),
		threadTool("create_api", "Create an API: a public endpoint at POST /api/q/{name} running one statement against a database — a SELECT (read API: answers the rows, at most 1000) or an INSERT/UPDATE/DELETE (write API: answers the rows affected). The SQL is prepared against the database (never executed) before the API is saved.",
			`{"type":"object","properties":{"name":{"type":"string","description":"URL path slug matching ^[a-z0-9][a-z0-9-]*$, e.g. report-error."},"title":{"type":"string"},"description":{"type":"string","description":"What the endpoint returns or records and what its fields mean."},"database":{"type":"string","description":"The database's title, exactly as headed under # WORKSPACE."},"sql":{"type":"string","description":"One Postgres SELECT, INSERT, UPDATE or DELETE using $name bind parameters."}},"required":["name","title","database","sql"]}`),
		threadTool("update_api", "Change an API's name, title, description, database and/or SQL (any subset). New SQL replaces the statement and is prepared against the database before it is applied.",
			`{"type":"object","properties":{`+threadIDParam+`,"name":{"type":"string"},"title":{"type":"string"},"description":{"type":"string"},"database":{"type":"string","description":"The database's title."},"sql":{"type":"string","description":"The complete new statement (SELECT, INSERT, UPDATE or DELETE)."}},"required":["id"]}`),
		threadTool(toolReplaceInCode, "Replace the single exact occurrence of `old` in an entity's current code (a dashboard's or script's JavaScript, an API's SQL) with `new`. `old` must occur exactly once; it fails otherwise. Consecutive calls on the same entity in one message are applied and verified together.",
			`{"type":"object","properties":{"kind":{"type":"string","enum":["dashboard","script","api"]},`+threadIDParam+`,"old":{"type":"string","description":"Exact substring of the current code to replace (must occur exactly once)."},"new":{"type":"string","description":"The replacement text."}},"required":["kind","id","old","new"]}`),

		threadTool(toolExecuteSQL, "Run SQL against one of the user's databases, by title: a SELECT to inspect data (first 20 rows returned), DML, or DDL. May hold several statements; they run in one transaction, all or nothing. Never runs without the user's approval; if they deny it, adjust and do not retry the same SQL.",
			`{"type":"object","properties":{"database":{"type":"string","description":"The database's title, exactly as headed under # WORKSPACE."},"sql":{"type":"string","description":"One or more Postgres statements, without BEGIN/COMMIT. LIMIT any SELECT."}},"required":["database","sql"]}`),
		threadTool(toolRunScript, "Run a script's saved code now (recorded as a manual run) and return its log and outcome. Use it to verify code you wrote or changed. Pass event to hand main(event) a specific event instead of the default {type:\"manual\"} — that is how you exercise an email-triggered script's code without waiting for real mail. Never runs without the user's approval.",
			`{"type":"object","properties":{`+threadIDParam+`,`+
				`"event":{"type":"object","description":"The event main(event) receives. Omit for a plain manual run.","properties":{`+
				`"type":{"type":"string","enum":["manual","email"],"description":"Event type."},`+
				`"from":{"type":"string","description":"email: sender address."},`+
				`"to":{"type":"array","items":{"type":"string"},"description":"email: recipient addresses."},`+
				`"subject":{"type":"string","description":"email: subject line."},`+
				`"text":{"type":"string","description":"email: plain-text body."},`+
				`"html":{"type":"string","description":"email: HTML body."},`+
				`"attachments":{"type":"array","description":"email: attachments; give text to make its content readable by the script's a.text()/a.base64().","items":{"type":"object","properties":{"filename":{"type":"string"},"contentType":{"type":"string"},"text":{"type":"string","description":"The attachment's content as text (a CSV, JSON, …)."}},"required":["filename"]}}`+
				`},"required":["type"]}`+
				`},"required":["id"]}`),
		threadTool("delete_dashboard", "Delete a dashboard, permanently. Never runs without the user's approval.",
			`{"type":"object","properties":{`+threadIDParam+`},"required":["id"]}`),
		threadTool("delete_script", "Delete a script and its run history, permanently. Never runs without the user's approval.",
			`{"type":"object","properties":{`+threadIDParam+`},"required":["id"]}`),
		threadTool("delete_api", "Delete an API, permanently; its key stops working at once. Never runs without the user's approval.",
			`{"type":"object","properties":{`+threadIDParam+`},"required":["id"]}`),
		threadTool("delete_database", "Remove a database connection (the database itself is untouched). Only possible when no dashboard, script or API uses it. Never runs without the user's approval.",
			`{"type":"object","properties":{`+threadIDParam+`},"required":["id"]}`),
	}
}

// --- workspace context ------------------------------------------------------

func (t *threadTarget) remember(kind string, id int64, title string) {
	if t.titles == nil {
		t.titles = map[string]string{}
	}
	t.titles[kind+"#"+strconv.FormatInt(id, 10)] = title
}

// entityLabel renders `kind “Title”`, or `kind #id` when the title isn't
// known.
func (t *threadTarget) entityLabel(kind string, id int64) string {
	if title, ok := t.titles[kind+"#"+strconv.FormatInt(id, 10)]; ok && title != "" {
		return kind + " “" + title + "”"
	}
	return kind + " #" + strconv.FormatInt(id, 10)
}

func (t *threadTarget) describeTime(at time.Time) string {
	s := at.UTC().Format("2006-01-02 15:04 UTC")
	if loc, err := time.LoadLocation(t.clientTZ); err == nil && t.clientTZ != "" {
		s += " = " + at.In(loc).Format("2006-01-02 15:04 MST") + " (" + t.clientTZ + ")"
	}
	return s
}

func (t *threadTarget) describeRuns(runs []time.Time) string {
	parts := make([]string, len(runs))
	for i, r := range runs {
		parts[i] = t.describeTime(r)
	}
	return strings.Join(parts, "; ")
}

func clip(s string, max int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if n := len([]rune(s)); n > max {
		return string([]rune(s)[:max]) + "…"
	}
	return s
}

// ephemeral renders the live workspace: the time, every database with its
// schema index, and one line per dashboard, script and API. It also
// refreshes the title cache the progress labels use.
func (t *threadTarget) ephemeral(ctx context.Context) string {
	t.loadTitles(ctx)
	var b strings.Builder
	b.WriteString("\n\n# WORKSPACE\n")
	b.WriteString("Live, as of this message: everything your earlier tool calls did is already reflected. ")
	b.WriteString("Reference entities by id in tool calls and link them by path in replies.\n")
	b.WriteString("Time now: " + t.describeTime(time.Now()) + "\n")
	var email string
	if err := t.s.db.QueryRow(ctx, `SELECT email FROM users WHERE id = $1`, t.userID).Scan(&email); err != nil {
		b.WriteString("Talking to: (lookup failed: " + err.Error() + ")\n")
	} else {
		b.WriteString("Talking to: " + email + " (their DashQL login; an account they connected may use another address)\n")
	}
	if t.focusKind != "" {
		b.WriteString("\n# FOCUS\n")
		b.WriteString(t.focusContext(ctx))
	}

	b.WriteString("\n## Databases\n")
	dbs, err := t.s.databaseTitles(ctx, t.userID)
	switch {
	case err != nil:
		b.WriteString("(lookup failed: " + err.Error() + ")\n")
	case len(dbs) == 0:
		b.WriteString("(none configured — the user adds one on the Databases page; there is no SQL to write until then)\n")
	default:
		b.WriteString("Each with its schema index. Code names one with db`Title` exactly as headed; tools take the title. ")
		b.WriteString(schemaIndexGuide)
		for _, db := range dbs {
			fmt.Fprintf(&b, "\n### db`%s` (id %d, path /databases/%d/edit)\n", db.Title, db.ID, db.ID)
			b.WriteString(t.s.schemaIndexText(ctx, t.userID, db.ID))
		}
	}

	b.WriteString("\n## Connections\n")
	connectable := []string{"key (any API key)"}
	for _, p := range oauthProviders {
		if p.configured() {
			connectable = append(connectable, p.ID)
		}
	}
	b.WriteString("Connectable with request_connection: " + strings.Join(connectable, ", ") + ".\n")
	conns, err := t.s.userConnections(ctx, t.userID)
	switch {
	case err != nil:
		b.WriteString("(lookup failed: " + err.Error() + ")\n")
	case len(conns) == 0:
		b.WriteString("(none yet)\n")
	default:
		for _, c := range conns {
			what := "API key"
			if c.Kind == "oauth" {
				what = c.Provider + " OAuth, " + c.Account
			}
			fmt.Fprintf(&b, "- connection`%s` (%s)\n", c.Title, what)
		}
	}

	section := func(title string, lines []string, err error) {
		b.WriteString("\n## " + title + "\n")
		switch {
		case err != nil:
			b.WriteString("(lookup failed: " + err.Error() + ")\n")
		case len(lines) == 0:
			b.WriteString("(none)\n")
		default:
			for _, line := range lines {
				b.WriteString(line + "\n")
			}
		}
	}
	dashes, err := t.catalogDashboards(ctx)
	section("Dashboards (path /d/ID)", dashes, err)
	scripts, err := t.catalogScripts(ctx)
	section("Scripts (path /scripts/ID)", scripts, err)
	apis, err := t.catalogApis(ctx)
	section("APIs (path /apis/ID; endpoint POST /api/q/NAME)", apis, err)
	return b.String()
}

// focusContext renders the focused entity: which page the user is on, and
// the entity's full contents (what get_* would return) so the agent needn't
// fetch what the user is looking at. A create page has no entity yet; a
// deleted one is reported gone.
func (t *threadTarget) focusContext(ctx context.Context) string {
	kind := t.focusKind
	if t.focusID == 0 {
		return fmt.Sprintf("The user is on the new-%s page: the %s does not exist yet. Create it with create_%s once you know enough; from then on it is the focus.\n", kind, kind, kind)
	}
	var body string
	var err error
	switch kind {
	case "dashboard":
		body, err = jsonOf(t.dashboardForAgent(ctx, t.focusID))
	case "script":
		body, err = jsonOf(t.scriptForAgent(ctx, t.focusID))
	case "api":
		body, err = jsonOf(t.apiForAgent(ctx, t.focusID))
	case "database":
		var row *databaseRow
		if row, err = t.s.fetchDatabase(ctx, t.userID, t.focusID); err == nil {
			body = fmt.Sprintf("db`%s` (id %d) — %s@%s:%d/%s; its schema index is under # WORKSPACE.\n"+
				"This page has a SQL console where the user runs SQL themselves. When they want a query to run "+
				"or keep there, give it in a sql code block for them to paste; execute_sql only what they ask you to run.",
				row.Title, row.ID, row.User, row.Host, row.Port, row.Database.Database)
		}
	}
	switch {
	case errors.Is(err, errNotFound):
		return fmt.Sprintf("The user is on the page of %s %d, which no longer exists (it was deleted). Say so if they refer to it.\n", kind, t.focusID)
	case err != nil:
		body = "error: " + err.Error()
	}
	return fmt.Sprintf("The user is on the page of this %s; \"this %s\" and \"it\" mean it. Its current state (already reflecting your earlier tool calls):\n%s\n", kind, kind, body)
}

func (t *threadTarget) catalogDashboards(ctx context.Context) ([]string, error) {
	rows, err := t.s.db.Query(ctx, `SELECT id, title, description FROM dashboards WHERE user_id = $1 ORDER BY title`, t.userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id int64
		var title, desc string
		if err := rows.Scan(&id, &title, &desc); err != nil {
			return nil, err
		}
		line := fmt.Sprintf("- %d %q", id, title)
		if d := clip(desc, threadDescriptionMax); d != "" {
			line += " — " + d
		}
		out = append(out, line)
	}
	return out, rows.Err()
}

func (t *threadTarget) catalogScripts(ctx context.Context) ([]string, error) {
	rows, err := t.s.db.Query(ctx, `
		SELECT sc.id, sc.title, sc.description, sc.schedule, sc.enabled, lr.status, lr.started_at
		FROM scripts sc
		LEFT JOIN LATERAL (
			SELECT status, started_at FROM script_runs WHERE script_id = sc.id ORDER BY id DESC LIMIT 1
		) lr ON true
		WHERE sc.user_id = $1
		ORDER BY sc.title`, t.userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id int64
		var title, desc, schedule string
		var enabled bool
		var status *string
		var started *time.Time
		if err := rows.Scan(&id, &title, &desc, &schedule, &enabled, &status, &started); err != nil {
			return nil, err
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "- %d %q", id, title)
		if schedule == "" {
			sb.WriteString(" — manual only")
		} else {
			fmt.Fprintf(&sb, " — schedule %q UTC", schedule)
		}
		if !enabled {
			sb.WriteString(", disabled")
		}
		if status != nil && started != nil {
			fmt.Fprintf(&sb, "; last run %s at %s", *status, started.UTC().Format(time.RFC3339))
		} else {
			sb.WriteString("; never run")
		}
		if d := clip(desc, threadDescriptionMax); d != "" {
			sb.WriteString(" — " + d)
		}
		out = append(out, sb.String())
	}
	return out, rows.Err()
}

func (t *threadTarget) catalogApis(ctx context.Context) ([]string, error) {
	rows, err := t.s.db.Query(ctx, `
		SELECT a.id, a.name, a.title, a.description, a.sql, coalesce(db.title, ''), lc.status, lc.called_at
		FROM apis a LEFT JOIN databases db ON db.id = a.database_id
		LEFT JOIN LATERAL (SELECT status, called_at FROM api_calls c WHERE c.api_id = a.id ORDER BY c.id DESC LIMIT 1) lc ON true
		WHERE a.user_id = $1
		ORDER BY a.title`, t.userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id int64
		var name, title, desc, sql, dbTitle string
		var lastStatus *int
		var lastAt *time.Time
		if err := rows.Scan(&id, &name, &title, &desc, &sql, &dbTitle, &lastStatus, &lastAt); err != nil {
			return nil, err
		}
		line := fmt.Sprintf("- %d %q name %s, %s, on db`%s`", id, title, name, apiSQLKind(sql), dbTitle)
		if lastStatus != nil && lastAt != nil {
			line += fmt.Sprintf("; last call %d at %s", *lastStatus, lastAt.UTC().Format(time.RFC3339))
		}
		if d := clip(desc, threadDescriptionMax); d != "" {
			line += " — " + d
		}
		out = append(out, line)
	}
	return out, rows.Err()
}

// --- tool arguments -----------------------------------------------------------

// threadArgs is a parsed tool-call argument object with typed accessors; a
// missing or mistyped key reads as absent.
type threadArgs map[string]any

func parseThreadArgs(call ChatToolCall) (threadArgs, bool) {
	var args map[string]any
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return nil, false
	}
	return args, true
}

func (a threadArgs) str(key string) (string, bool) {
	v, ok := a[key].(string)
	return v, ok
}

func (a threadArgs) boolean(key string) (bool, bool) {
	v, ok := a[key].(bool)
	return v, ok
}

// integer reads a number (a JSON number, or a numeric string — models do
// both).
func (a threadArgs) integer(key string) (int64, bool) {
	switch v := a[key].(type) {
	case float64:
		return int64(v), true
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n, err == nil
	}
	return 0, false
}

// event reads the optional `event` argument of run_script into the event
// main(event) receives. Absent means the default manual event; anything
// present but malformed is an error the model must fix, never a silent
// fallback to manual.
func (a threadArgs) event() (*jsrun.Event, error) {
	raw, ok := a["event"]
	if !ok || raw == nil {
		return &jsrun.Event{Type: "manual"}, nil
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("event must be an object")
	}
	typ, _ := obj["type"].(string)
	switch typ {
	case "manual":
		return &jsrun.Event{Type: "manual"}, nil
	case "email":
	default:
		return nil, fmt.Errorf("event.type must be \"manual\" or \"email\", got %q", typ)
	}
	ev := &jsrun.Event{Type: "email"}
	ev.EmailFrom, _ = obj["from"].(string)
	ev.EmailSubject, _ = obj["subject"].(string)
	ev.EmailText, _ = obj["text"].(string)
	ev.EmailHTML, _ = obj["html"].(string)
	for _, to := range asList(obj["to"]) {
		s, ok := to.(string)
		if !ok {
			return nil, errors.New("event.to must be a list of addresses")
		}
		ev.EmailTo = append(ev.EmailTo, s)
	}
	for _, at := range asList(obj["attachments"]) {
		m, ok := at.(map[string]any)
		if !ok {
			return nil, errors.New("event.attachments must be a list of {filename, contentType}")
		}
		name, _ := m["filename"].(string)
		if name == "" {
			return nil, errors.New("every event attachment needs a filename")
		}
		ct, _ := m["contentType"].(string)
		att := jsrun.EmailAttachment{Filename: name, ContentType: ct}
		if text, ok := m["text"].(string); ok {
			content := []byte(text)
			att.Size = int64(len(content))
			att.Content = func(context.Context) ([]byte, error) { return content, nil }
		}
		ev.EmailAttachments = append(ev.EmailAttachments, att)
	}
	return ev, nil
}

// asList reads a JSON array argument, treating absent and null as empty.
func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func (a threadArgs) id() (int64, bool) {
	id, ok := a.integer("id")
	return id, ok && id > 0
}

// text is a string argument, "" when absent or mistyped.
func (a threadArgs) text(key string) string {
	v, _ := a.str(key)
	return v
}

// limit reads the optional `limit` argument of a listing tool: threadRunsDefault
// when absent or not positive, never more than max.
func (a threadArgs) limit(max int) int {
	n, ok := a.integer("limit")
	if !ok || n <= 0 {
		return threadRunsDefault
	}
	return int(min(n, int64(max)))
}

// strings reads a string-array argument, dropping non-strings and blanks.
func (a threadArgs) strings(key string) []string {
	var out []string
	for _, v := range asList(a[key]) {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

// --- execution --------------------------------------------------------------

// execute runs one tool call. Every write persists itself; the result is
// what the model reads.
func (t *threadTarget) execute(ctx context.Context, call ChatToolCall) string {
	args, ok := parseThreadArgs(call)
	if !ok {
		return "error: invalid arguments"
	}
	switch call.Function.Name {
	case "get_dashboard":
		return t.getDashboard(ctx, args)
	case "get_script":
		return t.getScript(ctx, args)
	case "get_script_runs":
		return t.getScriptRuns(ctx, args)
	case "get_inbound_emails":
		return t.getInboundEmails(ctx, args)
	case "get_email":
		return t.getEmail(ctx, args)
	case "get_script_run":
		return t.getScriptRun(ctx, args)
	case "get_script_storage":
		return t.getScriptStorage(ctx, args)
	case "request_connection":
		return t.requestConnection(ctx, args)
	case "get_api_calls":
		return t.getApiCalls(ctx, args)
	case "run_dashboard":
		return t.runDashboard(ctx, args)
	case "get_code_history":
		return t.getCodeHistory(ctx, args)
	case "get_code_version":
		return t.getCodeVersion(ctx, args)
	case "get_api":
		return t.getApi(ctx, args)
	case toolGetTableSchema:
		title, _ := args.str("database")
		dbID, err := t.resolveDatabase(ctx, title)
		if err != nil {
			return "error: " + err.Error()
		}
		return t.s.getTableSchemaResult(ctx, t.userID, dbID, args.strings("tables"))
	case "create_dashboard":
		return t.createDashboard(ctx, args)
	case "update_dashboard":
		return t.updateDashboard(ctx, args)
	case "create_script":
		return t.createScript(ctx, args)
	case "update_script":
		return t.updateScript(ctx, args)
	case "create_api":
		return t.createApi(ctx, args)
	case "update_api":
		return t.updateApi(ctx, args)
	case toolReplaceInCode:
		return t.executeBatch(ctx, []ChatToolCall{call})[0]
	default:
		if needsApproval(call.Function.Name) {
			// Never run here — the loop pauses before reaching execute and
			// the only resolution is an explicit user approval.
			return "error: this tool requires user approval and cannot run autonomously"
		}
		return "error: unknown tool"
	}
}

func (t *threadTarget) resolveDatabase(ctx context.Context, title string) (int64, error) {
	return scriptDBProvider{s: t.s, userID: t.userID}.resolve(ctx, title)
}

func jsonResult(v any) string {
	bs, err := json.Marshal(v)
	if err != nil {
		return "error: " + err.Error()
	}
	return string(bs)
}

// jsonOf renders a fetched entity as the JSON the model reads, passing a
// fetch error through.
func jsonOf(v map[string]any, err error) (string, error) {
	if err != nil {
		return "", err
	}
	return jsonResult(v), nil
}

func notFoundOr(err error, kind string) string {
	if errors.Is(err, errNotFound) {
		return "error: no " + kind + " with that id (see # WORKSPACE)"
	}
	return "error: " + err.Error()
}

// --- reads --

// dashboardForAgent is a dashboard as the model reads it: what get_dashboard
// answers and what # FOCUS carries.
func (t *threadTarget) dashboardForAgent(ctx context.Context, id int64) (map[string]any, error) {
	d, err := t.s.fetchDashboard(ctx, t.userID, id)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"id": d.ID, "title": d.Title, "description": d.Description, "code": d.Code,
		"params": d.Params, "databases": d.Databases, "path": fmt.Sprintf("/d/%d", d.ID),
	}, nil
}

func (t *threadTarget) getDashboard(ctx context.Context, args threadArgs) string {
	id, ok := args.id()
	if !ok {
		return "error: missing id"
	}
	out, err := jsonOf(t.dashboardForAgent(ctx, id))
	if err != nil {
		return notFoundOr(err, "dashboard")
	}
	return out
}

// scriptForAgent is a script as the model reads it, with a summary of its
// last run.
func (t *threadTarget) scriptForAgent(ctx context.Context, id int64) (map[string]any, error) {
	sc, err := t.s.fetchScript(ctx, t.userID, id)
	if err != nil {
		return nil, err
	}
	databases := []string{}
	rows, err := t.s.db.Query(ctx, `
		SELECT db.title FROM script_databases sd JOIN databases db ON db.id = sd.database_id
		WHERE sd.script_id = $1 ORDER BY db.title`, sc.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var title string
		if err := rows.Scan(&title); err != nil {
			return nil, err
		}
		databases = append(databases, title)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := map[string]any{
		"id": sc.ID, "title": sc.Title, "description": sc.Description,
		"schedule": sc.Schedule + " (UTC)", "enabled": sc.Enabled, "code": sc.Code,
		"databases": databases, "path": fmt.Sprintf("/scripts/%d", sc.ID),
	}
	if sc.Schedule == "" {
		out["schedule"] = "(manual only)"
	}
	if len(sc.NextRuns) > 0 {
		out["nextRuns"] = t.describeRuns(sc.NextRuns)
	}
	if sc.EmailAddress != "" {
		out["inboundEmail"] = sc.EmailAddress + " (mail here runs the script with an `email` event)"
	}
	last, err := scanScriptRun(t.s.db.QueryRow(ctx,
		`SELECT `+scriptRunColumns+` FROM script_runs WHERE script_id = $1 ORDER BY id DESC LIMIT 1`, sc.ID))
	switch {
	case errors.Is(err, errNotFound): // never run
	case err != nil:
		return nil, err
	default:
		summary := runSummary(last, threadRunLogMax)
		if err := t.attachReceipts(ctx, []int64{last.ID}, []map[string]any{summary}); err != nil {
			return nil, err
		}
		out["lastRun"] = summary
	}
	return out, nil
}

func (t *threadTarget) getScript(ctx context.Context, args threadArgs) string {
	id, ok := args.id()
	if !ok {
		return "error: missing id"
	}
	out, err := jsonOf(t.scriptForAgent(ctx, id))
	if err != nil {
		return notFoundOr(err, "script")
	}
	return out
}

// attachReceipts puts the inbound email behind each email-triggered run on
// its summary: runs[i] is the summary of run ids[i].
func (t *threadTarget) attachReceipts(ctx context.Context, ids []int64, runs []map[string]any) error {
	emails, err := t.s.inboundEmailsForRuns(ctx, ids)
	if err != nil {
		return err
	}
	for i, id := range ids {
		if email, ok := emails[id]; ok {
			runs[i]["email"] = receiptSummary(email)
		}
	}
	return nil
}

func runSummary(run *ScriptRun, logMax int) map[string]any {
	m := map[string]any{
		"id": run.ID, "trigger": run.Trigger, "status": run.Status,
		"startedAt": run.StartedAt.UTC().Format(time.RFC3339),
	}
	if len(run.Result) > 0 {
		m["result"] = headString(string(run.Result), threadResultMax)
	}
	if run.DurationMs != nil {
		m["duration"] = (time.Duration(*run.DurationMs) * time.Millisecond).String()
	}
	if run.Error != "" {
		m["error"] = run.Error
	}
	if run.Log != "" {
		m["log"] = tailString(run.Log, logMax)
	}
	return m
}

func (t *threadTarget) getScriptRuns(ctx context.Context, args threadArgs) string {
	id, ok := args.id()
	if !ok {
		return "error: missing id"
	}
	if _, err := t.s.fetchScript(ctx, t.userID, id); err != nil {
		return notFoundOr(err, "script")
	}
	rows, err := t.s.db.Query(ctx,
		`SELECT `+scriptRunColumns+` FROM script_runs WHERE script_id = $1 ORDER BY id DESC LIMIT $2`, id, args.limit(threadRunsMax))
	if err != nil {
		return "error: " + err.Error()
	}
	defer rows.Close()
	runs := []map[string]any{}
	var ids []int64
	for rows.Next() {
		run, err := scanScriptRun(rows)
		if err != nil {
			return "error: " + err.Error()
		}
		runs = append(runs, runSummary(run, threadRunLogMax))
		ids = append(ids, run.ID)
	}
	if err := rows.Err(); err != nil {
		return "error: " + err.Error()
	}
	if len(runs) == 0 {
		return "no runs yet"
	}
	if err := t.attachReceipts(ctx, ids, runs); err != nil {
		return "error: " + err.Error()
	}
	return jsonResult(runs)
}

// receiptSummary renders a receipt for the model: the id get_email takes,
// the envelope, and what the message did.
func receiptSummary(e *InboundEmail) map[string]any {
	m := map[string]any{
		"id": e.ID, "from": e.From, "to": e.To, "subject": e.Subject,
		"receivedAt": e.ReceivedAt.UTC().Format(time.RFC3339),
	}
	switch {
	case e.Skipped != "":
		m["skipped"] = e.Skipped
	case e.Run != nil:
		m["run"] = map[string]any{"id": e.Run.ID, "status": e.Run.Status}
	default:
		m["run"] = "pruned (only the last 20 runs are kept)"
	}
	return m
}

// getInboundEmails lists a script's receipts, or — without a script — the
// mail that matched no script at all (a stale or mistyped address).
func (t *threadTarget) getInboundEmails(ctx context.Context, args threadArgs) string {
	var scriptID *int64
	if id, ok := args.integer("script"); ok && id > 0 {
		if _, err := t.s.fetchScript(ctx, t.userID, id); err != nil {
			return notFoundOr(err, "script")
		}
		scriptID = &id
	}
	emails, err := t.s.listInboundEmails(ctx, scriptID, args.limit(threadRunsMax))
	if err != nil {
		return "error: " + err.Error()
	}
	if len(emails) == 0 {
		if scriptID == nil {
			return "no mail has arrived for an address no script owns"
		}
		return "no mail has arrived for this script"
	}
	out := make([]map[string]any, 0, len(emails))
	for i := range emails {
		out = append(out, receiptSummary(&emails[i]))
	}
	return jsonResult(out)
}

// textLikeAttachment says whether an attachment's content is worth showing
// the model as text.
func textLikeAttachment(contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	switch {
	case strings.HasPrefix(ct, "text/"):
		return true
	case ct == "application/json", ct == "application/xml", ct == "application/csv":
		return true
	}
	return false
}

// getScriptRun reads one run in full, scoped to the user's scripts.
func (t *threadTarget) getScriptRun(ctx context.Context, args threadArgs) string {
	runID, ok := args.integer("run")
	if !ok || runID <= 0 {
		return "error: missing run"
	}
	run, err := scanScriptRun(t.s.db.QueryRow(ctx,
		`SELECT `+scriptRunColumns+` FROM script_runs
		 WHERE id = $1 AND script_id IN (SELECT id FROM scripts WHERE user_id = $2)`, runID, t.userID))
	if err != nil {
		return notFoundOr(err, "run")
	}
	out := runSummary(run, threadRunFullLogMax)
	out["script"] = t.entityLabel("script", run.ScriptID)
	if len(run.Result) > 0 {
		out["result"] = headString(string(run.Result), threadRunFullLogMax)
	}
	if err := t.attachReceipts(ctx, []int64{run.ID}, []map[string]any{out}); err != nil {
		return "error: " + err.Error()
	}
	return jsonResult(out)
}

// getScriptStorage reads every key of a script's $storage.
func (t *threadTarget) getScriptStorage(ctx context.Context, args threadArgs) string {
	id, ok := args.id()
	if !ok {
		return "error: missing id"
	}
	if _, err := t.s.fetchScript(ctx, t.userID, id); err != nil {
		return notFoundOr(err, "script")
	}
	values, err := t.s.readScriptStorage(ctx, id)
	if err != nil {
		return "error: " + err.Error()
	}
	if len(values) == 0 {
		return "the script's storage is empty"
	}
	return jsonResult(values)
}

// setScriptStorage writes keys into a script's $storage; consent-gated,
// reached only through runApproved.
func (t *threadTarget) setScriptStorage(ctx context.Context, args threadArgs) string {
	id, ok := args.id()
	if !ok {
		return "error: missing id"
	}
	if _, err := t.s.fetchScript(ctx, t.userID, id); err != nil {
		return notFoundOr(err, "script")
	}
	values, ok := args["values"].(map[string]any)
	if !ok || len(values) == 0 {
		return "error: values must be a non-empty object"
	}
	if err := (scriptStorageProvider{s: t.s, scriptID: id}).Set(ctx, values); err != nil {
		return "error: " + err.Error()
	}
	return "ok: set " + storageKeys(values)
}

// storageKeys names the keys of a $storage write, sorted.
func storageKeys(values map[string]any) string {
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}

// requestConnection is the tool behind the chat's connect card. It writes
// nothing: the card is the client's rendering of this very call (by title
// and provider, against the live connections list), so all the tool has to
// do is refuse a card that could not work and tell the model what the user
// now sees.
func (t *threadTarget) requestConnection(ctx context.Context, args threadArgs) string {
	title, err := validateConnectionTitle(args.text("title"))
	if err != nil {
		return "error: " + err.Error()
	}
	provider := args.text("provider")
	name := "an API key"
	if provider != "key" {
		p := oauthProviderByID(provider)
		if p == nil {
			return "error: provider must be one of " + strings.Join(connectionProviderIDs(), ", ")
		}
		if !p.configured() {
			return fmt.Sprintf("error: %s is not configured on this server, so no card was shown. Tell the user it needs %s_CLIENT_ID and %s_CLIENT_SECRET set on the server.", p.Name, p.env, p.env)
		}
		name = p.Name
	}
	conns, err := t.s.userConnections(ctx, t.userID)
	if err != nil {
		return "error: " + err.Error()
	}
	for _, c := range conns {
		if c.Title == title {
			return fmt.Sprintf("connection`%s` already exists — nothing to set up.", title)
		}
	}
	return fmt.Sprintf("A card to set up connection`%s` (%s) is now shown to the user in the chat. It is NOT connected yet and you cannot wait for it: finish your reply, saying in one line that the code will work once they use the card.", title, name)
}

// connectionProviderIDs is what request_connection's provider may be: "key",
// or an OAuth provider's id.
func connectionProviderIDs() []string {
	ids := []string{"key"}
	for _, p := range oauthProviders {
		ids = append(ids, p.ID)
	}
	return ids
}

// getApiCalls reads an API's receipts.
func (t *threadTarget) getApiCalls(ctx context.Context, args threadArgs) string {
	id, ok := args.id()
	if !ok {
		return "error: missing id"
	}
	if _, err := t.s.fetchApi(ctx, t.userID, id); err != nil {
		return notFoundOr(err, "api")
	}
	calls, err := t.s.listApiCalls(ctx, id, args.limit(apiCallsRetained))
	if err != nil {
		return "error: " + err.Error()
	}
	if len(calls) == 0 {
		return "no calls yet"
	}
	out := make([]map[string]any, 0, len(calls))
	for _, c := range calls {
		m := map[string]any{"id": c.ID, "calledAt": c.CalledAt.UTC().Format(time.RFC3339), "status": c.Status}
		if c.Error != "" {
			m["error"] = c.Error
		}
		if c.Body != nil {
			m["body"] = c.Body
		} else {
			m["body"] = "(not kept: not JSON, or over 64 KB)"
		}
		if c.RowsAffected != nil {
			m["rowsAffected"] = *c.RowsAffected
		}
		out = append(out, m)
	}
	return jsonResult(out)
}

// runDashboard runs one widget the way the view page does.
func (t *threadTarget) runDashboard(ctx context.Context, args threadArgs) string {
	id, ok := args.id()
	if !ok {
		return "error: missing id"
	}
	d, err := t.s.fetchDashboard(ctx, t.userID, id)
	if err != nil {
		return notFoundOr(err, "dashboard")
	}
	res, err := t.s.evalDashboard(ctx, t.userID, d.Code)
	if err != nil {
		return "error: evaluating the dashboard's code: " + err.Error()
	}
	idx := 0
	if n, ok := args.integer("widget"); ok {
		idx = int(n)
	}
	if idx < 0 || idx >= len(res.Widgets) {
		return fmt.Sprintf("error: widget %d does not exist (the dashboard has %d)", idx, len(res.Widgets))
	}
	overview := make([]string, 0, len(res.Widgets))
	for i, w := range res.Widgets {
		switch w.Type {
		case "table":
			overview = append(overview, fmt.Sprintf("%d: table on db`%s`", i, w.DB))
		case "data":
			overview = append(overview, fmt.Sprintf("%d: data (%d rows)", i, len(w.Rows)))
		default:
			overview = append(overview, fmt.Sprintf("%d: %s", i, w.Type))
		}
	}
	w := res.Widgets[idx]
	out := map[string]any{"widget": idx, "type": w.Type, "widgets": overview}
	switch w.Type {
	case "markdown":
		out["text"] = w.Text
	case "data":
		rows := w.Rows
		if len(rows) > threadDashboardRows {
			rows = rows[:threadDashboardRows]
		}
		out["columns"] = w.Columns
		out["rows"] = rows
		out["total"] = len(w.Rows)
	case "table":
		values, _ := args["params"].(map[string]any)
		conn, err := t.s.connectWidgetDatabase(ctx, t.userID, w)
		if err != nil {
			return "error: " + err.Error()
		}
		defer conn.Close(ctx)
		resp, err := runPagedQuery(ctx, conn, w.SQL, values, nil, threadDashboardRows, 0)
		if err != nil {
			_, msg := runErrStatus(err)
			return "error: " + msg
		}
		out["db"] = w.DB
		for k, v := range resp {
			out[k] = v
		}
	}
	return jsonResult(out)
}

// ownsEntity checks that an entity of the given kind is the user's.
func (t *threadTarget) ownsEntity(ctx context.Context, kind string, id int64) string {
	var err error
	switch kind {
	case "dashboard":
		_, err = t.s.fetchDashboard(ctx, t.userID, id)
	case "script":
		_, err = t.s.fetchScript(ctx, t.userID, id)
	case "api":
		_, err = t.s.fetchApi(ctx, t.userID, id)
	default:
		return "error: kind must be dashboard, script or api"
	}
	if err != nil {
		return notFoundOr(err, kind)
	}
	return ""
}

// getCodeHistory lists an entity's saved code versions.
func (t *threadTarget) getCodeHistory(ctx context.Context, args threadArgs) string {
	kind, _ := args.str("kind")
	id, ok := args.id()
	if !ok {
		return "error: missing id"
	}
	if msg := t.ownsEntity(ctx, kind, id); msg != "" {
		return msg
	}
	versions, err := t.s.listCodeVersions(ctx, kind, id)
	if err != nil {
		return "error: " + err.Error()
	}
	if len(versions) == 0 {
		return "no versions recorded (the entity predates code history and has not been saved since)"
	}
	out := make([]map[string]any, 0, len(versions))
	for i, v := range versions {
		m := map[string]any{"version": v.ID, "savedAt": v.SavedAt.UTC().Format(time.RFC3339), "chars": v.Chars, "lines": v.Lines}
		if i == 0 {
			m["current"] = true
		}
		out = append(out, m)
	}
	return jsonResult(out)
}

// getCodeVersion reads one saved version's code.
func (t *threadTarget) getCodeVersion(ctx context.Context, args threadArgs) string {
	kind, _ := args.str("kind")
	id, ok := args.id()
	if !ok {
		return "error: missing id"
	}
	version, ok := args.integer("version")
	if !ok || version <= 0 {
		return "error: missing version"
	}
	if msg := t.ownsEntity(ctx, kind, id); msg != "" {
		return msg
	}
	v, err := t.s.fetchCodeVersion(ctx, kind, id, version)
	if err != nil {
		return notFoundOr(err, "version")
	}
	return jsonResult(map[string]any{"version": v.ID, "savedAt": v.SavedAt.UTC().Format(time.RFC3339), "code": v.Code})
}

// getEmail fetches one inbound message from Resend. Ownership is the
// receipt: an email is readable only if it ran one of this user's scripts,
// so an id from another user (or any id Resend happens to hold under this
// account) is "unknown" here, never fetched.
func (t *threadTarget) getEmail(ctx context.Context, args threadArgs) string {
	id, ok := args.str("id")
	id = strings.TrimSpace(id)
	if !ok || id == "" {
		return "error: missing id"
	}
	var scriptID int64
	var runID *int64
	var receivedAt time.Time
	err := t.s.db.QueryRow(ctx,
		`SELECT e.script_id, e.run_id, e.received_at FROM inbound_emails e
		 JOIN scripts s ON s.id = e.script_id
		 WHERE e.email_id = $1 AND s.user_id = $2`, id, t.userID).Scan(&scriptID, &runID, &receivedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "error: no inbound email with that id ran one of the user's scripts (ids are on email-triggered runs and on get_inbound_emails receipts)"
		}
		return "error: " + err.Error()
	}
	msg, err := t.s.fetchReceivedEmail(ctx, id)
	if err != nil {
		return "error: fetching the email from Resend: " + err.Error()
	}
	attachments := []map[string]any{}
	for _, a := range msg.Attachments {
		att := map[string]any{"filename": a.Filename, "contentType": a.ContentType, "size": a.Size}
		// Text-like attachments (a CSV, JSON, …) come along, cut like the
		// bodies; binary ones are named only — the script reads those.
		if textLikeAttachment(a.ContentType) {
			if content, err := t.s.fetchReceivedAttachment(ctx, id, a.ID); err != nil {
				att["error"] = err.Error()
			} else {
				att["text"] = headString(string(content), threadEmailBodyMax)
			}
		}
		attachments = append(attachments, att)
	}
	out := map[string]any{
		"id": id, "from": msg.From, "to": msg.To, "subject": msg.Subject,
		"receivedAt":  receivedAt.UTC().Format(time.RFC3339),
		"script":      t.entityLabel("script", scriptID),
		"text":        headString(msg.Text, threadEmailBodyMax),
		"html":        headString(msg.HTML, threadEmailBodyMax),
		"attachments": attachments,
	}
	if runID != nil {
		out["runId"] = *runID
	}
	return jsonResult(out)
}

// apiForAgent is an API as the model reads it. The key is left out.
func (t *threadTarget) apiForAgent(ctx context.Context, id int64) (map[string]any, error) {
	a, err := t.s.fetchApi(ctx, t.userID, id)
	if err != nil {
		return nil, err
	}
	db, err := t.s.fetchDatabase(ctx, t.userID, a.DatabaseID)
	if err != nil {
		return nil, fmt.Errorf("the API's database: %w", err)
	}
	return map[string]any{
		"id": a.ID, "name": a.Name, "endpoint": "POST /api/q/" + a.Name,
		"title": a.Title, "description": a.Description, "kind": a.Kind, "sql": a.SQL, "params": a.Params,
		"database": db.Title, "path": fmt.Sprintf("/apis/%d", a.ID),
	}, nil
}

func (t *threadTarget) getApi(ctx context.Context, args threadArgs) string {
	id, ok := args.id()
	if !ok {
		return "error: missing id"
	}
	out, err := jsonOf(t.apiForAgent(ctx, id))
	if err != nil {
		return notFoundOr(err, "api")
	}
	return out
}

// --- dashboards --

func (t *threadTarget) createDashboard(ctx context.Context, args threadArgs) string {
	title, _ := args.str("title")
	code, _ := args.str("code")
	desc, _ := args.str("description")
	if strings.TrimSpace(title) == "" {
		return "error: missing title"
	}
	if strings.TrimSpace(code) == "" {
		return "error: missing code"
	}
	params, msg := t.s.verifyDashboardCode(ctx, t.userID, code)
	if msg != "" {
		return "error: verification failed: " + msg
	}
	d := &Dashboard{Title: strings.TrimSpace(title), Description: strings.TrimSpace(desc), Code: code, Params: params}
	if err := t.s.createDashboardRow(ctx, t.userID, d); err != nil {
		return "error: " + err.Error()
	}
	t.remember("dashboard", d.ID, d.Title)
	t.noteCreated("dashboard", d.ID)
	return fmt.Sprintf("ok: created dashboard %d %q (path /d/%d)", d.ID, d.Title, d.ID)
}

func (t *threadTarget) updateDashboard(ctx context.Context, args threadArgs) string {
	id, ok := args.id()
	if !ok {
		return "error: missing id"
	}
	d, err := t.s.fetchDashboard(ctx, t.userID, id)
	if err != nil {
		return notFoundOr(err, "dashboard")
	}
	changed := false
	if v, ok := args.str("title"); ok {
		if strings.TrimSpace(v) == "" {
			return "error: title must not be empty"
		}
		d.Title = strings.TrimSpace(v)
		changed = true
	}
	if v, ok := args.str("description"); ok {
		d.Description = strings.TrimSpace(v)
		changed = true
	}
	if code, ok := args.str("code"); ok {
		if strings.TrimSpace(code) == "" {
			return "error: code must not be empty"
		}
		params, msg := t.s.verifyDashboardCode(ctx, t.userID, code)
		if msg != "" {
			return "error: verification failed: " + msg
		}
		d.Code = code
		d.Params = params
		changed = true
	}
	if !changed {
		return "error: nothing to change (give title, description and/or code)"
	}
	if err := t.s.updateDashboardRow(ctx, t.userID, d); err != nil {
		return "error: " + err.Error()
	}
	t.remember("dashboard", d.ID, d.Title)
	return fmt.Sprintf("ok: updated dashboard %d %q (path /d/%d)", d.ID, d.Title, d.ID)
}

// --- scripts --

// scheduleResult validates a schedule and describes its next runs.
func (t *threadTarget) scheduleResult(schedule string) (string, error) {
	runs, err := nextRuns(schedule, time.Now(), nextRunsShown)
	if err != nil {
		return "", err
	}
	if len(runs) == 0 {
		return "manual only", nil
	}
	return "next runs: " + t.describeRuns(runs), nil
}

func (t *threadTarget) createScript(ctx context.Context, args threadArgs) string {
	title, _ := args.str("title")
	code, _ := args.str("code")
	desc, _ := args.str("description")
	schedule, _ := args.str("schedule")
	if strings.TrimSpace(title) == "" {
		return "error: missing title"
	}
	if strings.TrimSpace(code) == "" {
		return "error: missing code"
	}
	if err := jsrun.Check(code); err != nil {
		return "error: " + err.Error()
	}
	schedule = strings.TrimSpace(schedule)
	when, err := t.scheduleResult(schedule)
	if err != nil {
		return "error: " + err.Error()
	}
	sc := &Script{Title: strings.TrimSpace(title), Description: strings.TrimSpace(desc), Code: code, Schedule: schedule, Enabled: true}
	saved, err := t.s.insertScriptRow(ctx, t.userID, sc)
	if err != nil {
		return "error: " + err.Error()
	}
	t.remember("script", saved.ID, saved.Title)
	t.noteCreated("script", saved.ID)
	return fmt.Sprintf("ok: created script %d %q (path /scripts/%d), %s", saved.ID, saved.Title, saved.ID, when)
}

func (t *threadTarget) updateScript(ctx context.Context, args threadArgs) string {
	id, ok := args.id()
	if !ok {
		return "error: missing id"
	}
	sc, err := t.s.fetchScript(ctx, t.userID, id)
	if err != nil {
		return notFoundOr(err, "script")
	}
	changed := false
	if v, ok := args.str("title"); ok {
		if strings.TrimSpace(v) == "" {
			return "error: title must not be empty"
		}
		sc.Title = strings.TrimSpace(v)
		changed = true
	}
	if v, ok := args.str("description"); ok {
		sc.Description = strings.TrimSpace(v)
		changed = true
	}
	if code, ok := args.str("code"); ok {
		if strings.TrimSpace(code) == "" {
			return "error: code must not be empty"
		}
		if err := jsrun.Check(code); err != nil {
			return "error: " + err.Error()
		}
		sc.Code = code
		changed = true
	}
	if v, ok := args.str("schedule"); ok {
		sc.Schedule = strings.TrimSpace(v)
		changed = true
	}
	if v, ok := args.boolean("enabled"); ok {
		sc.Enabled = v
		changed = true
	}
	if !changed {
		return "error: nothing to change (give title, description, code, schedule and/or enabled)"
	}
	when, err := t.scheduleResult(sc.Schedule)
	if err != nil {
		return "error: " + err.Error()
	}
	saved, err := t.s.updateScriptRow(ctx, t.userID, sc)
	if err != nil {
		return notFoundOr(err, "script")
	}
	t.remember("script", saved.ID, saved.Title)
	if !saved.Enabled {
		when = "disabled"
	}
	return fmt.Sprintf("ok: updated script %d %q (path /scripts/%d), %s", saved.ID, saved.Title, saved.ID, when)
}

// --- apis --

// verifyApiSQL checks a would-be statement is a single read or write that
// prepares cleanly against database dbID (inferApiParams, as the form's save
// does), and returns the inferred params.
func (t *threadTarget) verifyApiSQL(ctx context.Context, dbID int64, sql string) ([]BindParam, string) {
	if strings.TrimSpace(sql) == "" {
		return nil, "sql must not be empty"
	}
	params, err := t.s.inferApiParams(ctx, t.userID, dbID, sql)
	if err != nil {
		return nil, userQueryError(err)
	}
	return params, ""
}

func (t *threadTarget) createApi(ctx context.Context, args threadArgs) string {
	name, _ := args.str("name")
	title, _ := args.str("title")
	desc, _ := args.str("description")
	dbTitle, _ := args.str("database")
	sql, _ := args.str("sql")
	name = strings.TrimSpace(strings.ToLower(name))
	if !apiNameRe.MatchString(name) {
		return "error: name must match " + queryNamePattern + " — hyphens, not underscores"
	}
	if strings.TrimSpace(title) == "" {
		return "error: missing title"
	}
	dbID, err := t.resolveDatabase(ctx, dbTitle)
	if err != nil {
		return "error: " + err.Error()
	}
	params, msg := t.verifyApiSQL(ctx, dbID, sql)
	if msg != "" {
		return "error: verification failed: " + msg
	}
	a := &Api{Name: name, Title: strings.TrimSpace(title), Description: strings.TrimSpace(desc), SQL: sql, Params: params, DatabaseID: dbID}
	if err := t.s.insertApiRow(ctx, t.userID, a); err != nil {
		if isUniqueViolation(err) {
			return "error: an api with this name already exists"
		}
		return "error: " + err.Error()
	}
	t.remember("api", a.ID, a.Title)
	t.noteCreated("api", a.ID)
	return fmt.Sprintf("ok: created api %d %q at POST /api/q/%s (path /apis/%d); its key is shown on that page", a.ID, a.Title, a.Name, a.ID)
}

func (t *threadTarget) updateApi(ctx context.Context, args threadArgs) string {
	id, ok := args.id()
	if !ok {
		return "error: missing id"
	}
	a, err := t.s.fetchApi(ctx, t.userID, id)
	if err != nil {
		return notFoundOr(err, "api")
	}
	changed := false
	if v, ok := args.str("name"); ok {
		v = strings.TrimSpace(strings.ToLower(v))
		if !apiNameRe.MatchString(v) {
			return "error: name must match " + queryNamePattern + " — hyphens, not underscores"
		}
		a.Name = v
		changed = true
	}
	if v, ok := args.str("title"); ok {
		if strings.TrimSpace(v) == "" {
			return "error: title must not be empty"
		}
		a.Title = strings.TrimSpace(v)
		changed = true
	}
	if v, ok := args.str("description"); ok {
		a.Description = strings.TrimSpace(v)
		changed = true
	}
	if v, ok := args.str("database"); ok {
		dbID, err := t.resolveDatabase(ctx, v)
		if err != nil {
			return "error: " + err.Error()
		}
		a.DatabaseID = dbID
		changed = true
	}
	sql := a.SQL
	if v, ok := args.str("sql"); ok {
		sql = v
		changed = true
	}
	if !changed {
		return "error: nothing to change (give name, title, description, database and/or sql)"
	}
	// The SQL is re-verified whenever it or the database changed.
	params, msg := t.verifyApiSQL(ctx, a.DatabaseID, sql)
	if msg != "" {
		return "error: verification failed: " + msg
	}
	a.SQL = sql
	a.Params = params
	if err := t.s.updateApiRow(ctx, t.userID, a); err != nil {
		if isUniqueViolation(err) {
			return "error: an api with this name already exists"
		}
		return notFoundOr(err, "api")
	}
	t.remember("api", a.ID, a.Title)
	return fmt.Sprintf("ok: updated api %d %q at POST /api/q/%s (path /apis/%d)", a.ID, a.Title, a.Name, a.ID)
}

// --- replace_in_code --

// replaceKey identifies the entity a replace_in_code call targets.
func replaceKey(call ChatToolCall) (kind string, id int64) {
	args, ok := parseThreadArgs(call)
	if !ok {
		return "", 0
	}
	kind, _ = args.str("kind")
	id, _ = args.id()
	return strings.ToLower(strings.TrimSpace(kind)), id
}

// executeBatch applies consecutive replace_in_code calls. Calls on the same
// entity (consecutive, same kind and id) are one all-or-nothing change:
// applied to a working copy in order, verified once, persisted once. A run
// on a different entity is its own change.
func (t *threadTarget) executeBatch(ctx context.Context, calls []ChatToolCall) []string {
	results := make([]string, len(calls))
	for i := 0; i < len(calls); {
		kind, id := replaceKey(calls[i])
		j := i + 1
		for j < len(calls) {
			k, d := replaceKey(calls[j])
			if k != kind || d != id {
				break
			}
			j++
		}
		copy(results[i:j], t.replaceIn(ctx, kind, id, calls[i:j]))
		i = j
	}
	return results
}

func (t *threadTarget) replaceIn(ctx context.Context, kind string, id int64, calls []ChatToolCall) []string {
	if id <= 0 {
		return sameResult(len(calls), "error: missing id")
	}
	switch kind {
	case "dashboard":
		d, err := t.s.fetchDashboard(ctx, t.userID, id)
		if err != nil {
			return sameResult(len(calls), notFoundOr(err, "dashboard"))
		}
		work, failures, ok := applyReplacements(d.Code, calls)
		if !ok {
			return failures
		}
		params, msg := t.s.verifyDashboardCode(ctx, t.userID, work)
		if msg != "" {
			return sameResult(len(calls), "error: verification failed: "+msg)
		}
		d.Code, d.Params = work, params
		if err := t.s.updateDashboardRow(ctx, t.userID, d); err != nil {
			return sameResult(len(calls), "error: "+err.Error())
		}
		return sameResult(len(calls), "ok")
	case "script":
		sc, err := t.s.fetchScript(ctx, t.userID, id)
		if err != nil {
			return sameResult(len(calls), notFoundOr(err, "script"))
		}
		work, failures, ok := applyReplacements(sc.Code, calls)
		if !ok {
			return failures
		}
		if err := jsrun.Check(work); err != nil {
			return sameResult(len(calls), "error: "+err.Error())
		}
		sc.Code = work
		if _, err := t.s.updateScriptRow(ctx, t.userID, sc); err != nil {
			return sameResult(len(calls), "error: "+err.Error())
		}
		return sameResult(len(calls), "ok")
	case "api":
		a, err := t.s.fetchApi(ctx, t.userID, id)
		if err != nil {
			return sameResult(len(calls), notFoundOr(err, "api"))
		}
		work, failures, ok := applyReplacements(a.SQL, calls)
		if !ok {
			return failures
		}
		params, msg := t.verifyApiSQL(ctx, a.DatabaseID, work)
		if msg != "" {
			return sameResult(len(calls), "error: verification failed: "+msg)
		}
		a.SQL, a.Params = work, params
		if err := t.s.updateApiRow(ctx, t.userID, a); err != nil {
			return sameResult(len(calls), "error: "+err.Error())
		}
		return sameResult(len(calls), "ok")
	default:
		return sameResult(len(calls), `error: kind must be "dashboard", "script" or "api"`)
	}
}

// --- consent-gated tools ------------------------------------------------------

// runApproved runs a call the user approved — the only place these run.
func (t *threadTarget) runApproved(ctx context.Context, call ChatToolCall) string {
	args, ok := parseThreadArgs(call)
	if !ok {
		return "error: invalid arguments"
	}
	switch call.Function.Name {
	case toolExecuteSQL:
		title, _ := args.str("database")
		dbID, err := t.resolveDatabase(ctx, title)
		if err != nil {
			return "error: " + err.Error()
		}
		sql, _ := args.str("sql")
		return t.s.executeDatabaseSQL(ctx, t.userID, dbID, sql)
	case toolSetScriptStorage:
		return t.setScriptStorage(ctx, args)
	case toolRunScript:
		id, ok := args.id()
		if !ok {
			return "error: missing id"
		}
		sc, err := t.s.fetchScript(ctx, t.userID, id)
		if err != nil {
			return notFoundOr(err, "script")
		}
		ev, err := args.event()
		if err != nil {
			return "error: " + err.Error()
		}
		return t.s.runScriptForAgent(ctx, t.userID, sc, ev)
	case "delete_dashboard":
		return t.deleteRow(ctx, args, "dashboard", "dashboards")
	case "delete_script":
		return t.deleteRow(ctx, args, "script", "scripts")
	case "delete_api":
		return t.deleteRow(ctx, args, "api", "apis")
	case "delete_database":
		// A missing id falls through to deleteRow, which reports it.
		id, _ := args.id()
		n, err := t.s.databaseInUse(ctx, t.userID, id)
		if err != nil {
			return "error: " + err.Error()
		}
		if n > 0 {
			return fmt.Sprintf("error: this database is still used by %d dashboard(s), api(s) or script(s); move or delete them first", n)
		}
		return t.deleteRow(ctx, args, "database", "databases")
	default:
		return "error: unknown tool"
	}
}

// deleteRow deletes the user's row id from table, reporting a miss as such.
func (t *threadTarget) deleteRow(ctx context.Context, args threadArgs, kind, table string) string {
	id, ok := args.id()
	if !ok {
		return "error: missing id"
	}
	tag, err := t.s.db.Exec(ctx, `DELETE FROM `+table+` WHERE id = $1 AND user_id = $2`, id, t.userID)
	if err != nil {
		return "error: " + err.Error()
	}
	if tag.RowsAffected() == 0 {
		return "error: no " + kind + " with that id (see # WORKSPACE)"
	}
	return fmt.Sprintf("ok: deleted %s %d", kind, id)
}

// describePending renders a consent-gated call for the approval list: the
// SQL and its database, or a label for a run or a delete.
func (t *threadTarget) describePending(call ChatToolCall) agentPendingQuery {
	args, _ := parseThreadArgs(call)
	switch call.Function.Name {
	case toolExecuteSQL:
		return agentPendingQuery{ToolCallID: call.ID, SQL: args.text("sql"), Database: args.text("database")}
	case toolRunScript:
		id, _ := args.id()
		label := "Run " + t.entityLabel("script", id)
		if ev, err := args.event(); err == nil && ev.Type == "email" {
			label += " with an email event"
			if ev.EmailSubject != "" {
				label += " (" + ev.EmailSubject + ")"
			}
		}
		return agentPendingQuery{ToolCallID: call.ID, Label: label}
	default:
		return agentPendingQuery{ToolCallID: call.ID, Label: t.describeCall(call)}
	}
}

// describeCall labels a tool call for the progress stream and the rendered
// transcript, naming the entity when the title is known.
func (t *threadTarget) describeCall(call ChatToolCall) string {
	name := call.Function.Name
	args, _ := parseThreadArgs(call)
	id, _ := args.id()
	switch name {
	case "get_dashboard":
		return "Reading " + t.entityLabel("dashboard", id)
	case "get_script":
		return "Reading " + t.entityLabel("script", id)
	case "get_script_runs":
		return "Reading runs of " + t.entityLabel("script", id)
	case "get_inbound_emails":
		if sid, ok := args.integer("script"); ok && sid > 0 {
			return "Reading mail received by " + t.entityLabel("script", sid)
		}
		return "Reading mail no script owns"
	case "get_email":
		return "Reading inbound email " + args.text("id")
	case "get_script_run":
		run, _ := args.integer("run")
		return "Reading run #" + strconv.FormatInt(run, 10)
	case "get_script_storage":
		return "Reading storage of " + t.entityLabel("script", id)
	case "request_connection":
		return "Asking you to set up the connection “" + args.text("title") + "”"
	case toolSetScriptStorage:
		values, _ := args["values"].(map[string]any)
		return "Setting storage keys " + storageKeys(values) + " on " + t.entityLabel("script", id)
	case "get_api_calls":
		return "Reading calls of " + t.entityLabel("api", id)
	case "run_dashboard":
		return "Running " + t.entityLabel("dashboard", id)
	case "get_code_history":
		return "Reading history of " + t.entityLabel(args.text("kind"), id)
	case "get_code_version":
		return "Reading a version of " + t.entityLabel(args.text("kind"), id)
	case "get_api":
		return "Reading " + t.entityLabel("api", id)
	case toolGetTableSchema:
		return "Reading schema of " + args.text("database")
	case "create_dashboard":
		return "Creating dashboard “" + args.text("title") + "”"
	case "create_script":
		return "Creating script “" + args.text("title") + "”"
	case "create_api":
		return "Creating API “" + args.text("title") + "”"
	case "update_dashboard":
		return "Updating " + t.entityLabel("dashboard", id)
	case "update_script":
		return "Updating " + t.entityLabel("script", id)
	case "update_api":
		return "Updating " + t.entityLabel("api", id)
	case toolReplaceInCode:
		kind, id := replaceKey(call)
		return "Editing " + t.entityLabel(kind, id)
	case toolExecuteSQL:
		return "Running SQL on " + args.text("database")
	case toolRunScript:
		return "Running " + t.entityLabel("script", id)
	case "delete_dashboard":
		return "Deleting " + t.entityLabel("dashboard", id)
	case "delete_script":
		return "Deleting " + t.entityLabel("script", id)
	case "delete_api":
		return "Deleting " + t.entityLabel("api", id)
	case "delete_database":
		return "Deleting " + t.entityLabel("database", id)
	}
	return ""
}

// callLabel is describeCall with the tool's own name as the fallback: what a
// running turn shows as its current step.
func (t *threadTarget) callLabel(call ChatToolCall) string {
	if l := t.describeCall(call); l != "" {
		return l
	}
	return call.Function.Name
}

// callLabels labels every tool call in a transcript (see describeCall), for
// the client to show against the assistant's messages.
func (t *threadTarget) callLabels(ctx context.Context, transcript []ChatMessage) map[string]string {
	t.loadTitles(ctx)
	labels := map[string]string{}
	for _, m := range transcript {
		if m.Role != "assistant" {
			continue
		}
		for _, c := range m.ToolCalls {
			if l := t.describeCall(c); l != "" {
				labels[c.ID] = l
			}
		}
	}
	return labels
}

// loadTitles fills the title cache with every entity's title, in one query.
// Labels are best effort — a title that can't be read falls back to the id —
// so a failure is logged, not returned.
func (t *threadTarget) loadTitles(ctx context.Context) {
	rows, err := t.s.db.Query(ctx, `
		SELECT 'database', id, title FROM databases WHERE user_id = $1
		UNION ALL SELECT 'dashboard', id, title FROM dashboards WHERE user_id = $1
		UNION ALL SELECT 'script', id, title FROM scripts WHERE user_id = $1
		UNION ALL SELECT 'api', id, title FROM apis WHERE user_id = $1`, t.userID)
	if err != nil {
		log.Printf("agent: reading titles for labels: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var kind, title string
		var id int64
		if err := rows.Scan(&kind, &id, &title); err != nil {
			log.Printf("agent: reading titles for labels: %v", err)
			return
		}
		t.remember(kind, id, title)
	}
	if err := rows.Err(); err != nil {
		log.Printf("agent: reading titles for labels: %v", err)
	}
}

// --- script runs --------------------------------------------------------------

// runScriptForAgent runs a saved script's code now (interactive limits) as a
// recorded manual run, so it shows up in the script's history like any
// other, and renders the outcome for the model: status, duration, log tail.
// event is what main(event) receives — a manual event, or the synthetic email
// the model supplied to exercise an email-triggered path. The run's trigger
// stays "manual" either way: the trigger is what started the run, and this
// run was started by hand, whatever event the code was handed.
func (s *Server) runScriptForAgent(ctx context.Context, userID int64, sc *Script, event *jsrun.Event) string {
	run, err := s.startScriptRun(ctx, sc.ID, "manual")
	if err != nil {
		return "error: " + err.Error()
	}
	res := jsrun.RunScript(ctx, sc.Code, s.scriptOptions(userID, sc.ID, scriptTestLimits(), event))
	s.recordScriptRun(run, res)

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

// tailString keeps the last max bytes of s (the end of a log is what
// matters), moving forward to a rune boundary so the cut never splits one.
func tailString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	start := len(s) - max
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return "…" + s[start:]
}

// headString keeps the first max bytes of s (backing off to a rune
// boundary), saying how much was cut.
func headString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max] + fmt.Sprintf("… [cut: %d more characters]", len(s)-max)
}
