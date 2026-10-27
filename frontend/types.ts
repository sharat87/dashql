// TypeScript mirrors of the JSON shapes served under /api. Keep these in
// sync with internal/server/*.go — see AGENTS.md for the authoritative source.

export interface User {
	id: number
	email: string
	// False until the signup verification link is opened; the account is gated
	// server-side (every other /api call 403s) until then.
	emailVerified: boolean
}

// A team the user is in. Everything (databases, dashboards, scripts, APIs,
// agent threads) belongs to a team; every user has a personal one, and may
// be in shared ones. `current` marks the team requests act in (the
// `dashql_team` cookie, set by switching).
export interface Team {
	id: number
	name: string
	role: TeamRole
	personal: boolean
	current: boolean
}

export type TeamRole = "editor" | "viewer"

// GET /api/auth/me: who is signed in, the team requests act in, and every
// team they are in (personal first).
export interface Me {
	user: User
	team: Team
	teams: Team[]
}

// One member of the current team (GET /api/team). `owner` marks the user
// whose personal team it is: they can't be removed or demoted, nor leave.
export interface TeamMember {
	userId: number
	email: string
	role: TeamRole
	joinedAt: string
	owner: boolean
}

// An invite to the current team not yet accepted. `invitedBy` is the
// inviter's email, null once their account is gone.
export interface TeamInvite {
	id: number
	email: string
	role: TeamRole
	invitedBy: string | null
	expiresAt: string
	createdAt: string
}

export interface TeamDetail {
	team: Team
	members: TeamMember[]
	invites: TeamInvite[]
}

// POST /api/invites/preview: what an invite link offers, readable signed out.
export interface InvitePreview {
	team: string
	email: string
	role: TeamRole
	invitedBy: string | null
}

// A bind parameter: the name of a $placeholder in a dashboard table's or an
// API's SQL, plus the display category of its inferred Postgres type. The set
// of params is always exactly the set of $placeholders (names derived from
// the SQL); the type is inferred by the server from the target schema at save
// time and cached — a UI hint for the run form's input widget, never
// affecting run correctness. "" / absent are both treated as "text".
export interface Param {
	name: string
	type?: "bool" | "date" | "number" | "text" | ""
}

// A configured Postgres connection that dashboards/APIs/scripts run against.
// dashboardCount/apiCount/scriptCount are populated only by the list endpoint;
// detail responses omit them (default to 0).
export interface Database {
	id: number
	title: string
	// Where it connects: absent for a viewer, who sees only the name and
	// status.
	host?: string
	port?: number
	database?: string
	user?: string
	dashboardCount: number
	apiCount: number
	scriptCount: number
	// The last attempt at connecting to it — by any dashboard, script, API,
	// console or a Test — null when there has been none.
	lastCheck: DatabaseCheck | null
}

// One recorded connection attempt: when (ISO), and the error it failed with
// (null when it connected).
export interface DatabaseCheck {
	at: string
	error: string | null
}

// A connection is a named credential code uses as connection`Title`: a pasted
// API key, or an OAuth grant from a provider. Its secret is write-only — no
// response carries it. `provider` and `account` are "" for a key.
export interface Connection {
	id: number
	title: string
	kind: "key" | "oauth"
	provider: string
	account: string
	scriptCount: number
	dashboardCount: number
}

// An OAuth provider the server knows. `configured` is false while the server
// lacks its client id and secret — the two variables in `env` — and then it
// cannot be connected.
export interface ConnectionProvider {
	id: string
	name: string
	configured: boolean
	env: string[]
}

// A widget is one item of a dashboard's rendered output, in order. A "table"
// widget is backed by a SQL query against a named database (`sqlToTable(db`Title`,
// sql)`), run server-side via /run; a "data" widget is rows the code computed
// itself (`rowsToTable(rows)`, capped at 1000) and renders straight from the
// evaluated layout — it never calls /run; a "markdown" widget is static prose
// (`markdown(text)`), sanitised and rendered with the Markdown component.
// `main()` may be async (it can `fetch`) and returns one widget or an array
// of them.
//
// Every widget has an `id`: a short hash of the dashboard's code and the
// widget's place in it, so it is stable for one saved version and gone with
// the next. /run, /export and /action name a table by it, and an id from a
// version the page no longer matches is refused (412) instead of reaching
// whatever table now sits in that position.
export type Widget =
	| {
			id: string
			type: "table"
			// Which actions the table's code declared; the statements, like
			// the table's database and SQL, stay on the server. `edit` is the
			// edit form's fields — the update's $names before WHERE. `buttons`
			// are the labels of its one-click actions.
			canDelete?: boolean
			canEdit?: boolean
			edit?: string[]
			buttons?: string[]
	  }
	| { id: string; type: "data"; columns: string[]; rows: unknown[][] }
	| { id: string; type: "markdown"; text: string }

// A dashboard is authored in JavaScript and returns one widget or an array of
// widgets from `main()`, rendered top to bottom. It has no name (and no API
// key) — its URL slug is derived from `title`. It also carries no database
// id: the code names its database(s) with a literal db`Title` template tag,
// exactly like scripts. `code`, `params` and `widgets` are present only in
// single-fetch (GET /api/dashboards/:id) responses; list items omit them.
// `params` is the union of every table widget's $params (one Param per name,
// shared by all tables). `databases` is the list of database titles the code
// resolves to (may be empty).
export interface Dashboard {
	id: number
	title: string
	description: string
	code?: string
	params?: Param[]
	widgets?: Widget[]
	// Why `widgets` is missing from a single fetch: the saved code threw. The
	// row still loads, so the Form tab or the agent can fix it.
	evalError?: string
	databases: string[]
	updatedAt: string
}

// An API is one SQL statement exposed publicly at POST /api/q/{name}: a read
// or a write, by `kind`. `name` is the public endpoint slug. `apiKey`, `sql`,
// `params` and `databaseId` are present only in single-fetch
// (GET /api/apis/:id) responses; list items carry `hasApiKey` instead, which
// only says whether one exists.
export interface Api {
	id: number
	name: string
	title: string
	description: string
	databaseId?: number
	databaseTitle?: string
	hasApiKey?: boolean
	apiKey?: string
	sql?: string
	params?: Param[]
	// Derived from the SQL on every read: a SELECT (or WITH/VALUES/TABLE) is
	// a read answering {columns, rows, truncated}; INSERT/UPDATE/DELETE a
	// write answering {ok, rowsAffected}.
	kind: "read" | "write" | ""
}

// A script is a piece of JavaScript run in the server's sandbox (goja) on a
// cron `schedule` ('' = manual only, always UTC) or
// by hand. `code` is present only in single-fetch responses; `lastRun` (no
// log) only in list responses. `nextRunAt` is absent when disabled/unscheduled.
export interface Script {
	id: number
	title: string
	description: string
	code?: string
	// The database titles this script's code names (db`Title`), single-script
	// responses only.
	databases?: string[]
	// A UTC cron expression ("" = run by hand only).
	schedule: string
	enabled: boolean
	nextRunAt?: string
	// Inbound address (single-script responses only): mail sent here triggers
	// a run. Absent until one is generated.
	emailAddress?: string
	// The next few fire times (ISO, UTC) for an enabled, scheduled script.
	nextRuns?: string[]
	// What the scripts list carries of the script's latest run.
	lastRun?: Pick<
		ScriptRun,
		"id" | "status" | "startedAt" | "durationMs" | "error"
	>
}

// One call answered by an API's public endpoint (POST /api/q/{name}), newest
// first, capped at 20 (GET /api/apis/:id/calls). `body` is the JSON body the
// caller sent — absent when it wasn't JSON or was over 64 KB. `rowsAffected`
// is present on success; `error` is "" on success.
export interface ApiCall {
	id: number
	calledAt: string
	status: number
	error: string
	body?: unknown
	// Rows affected by a write, or rows returned by a read.
	rowsAffected?: number
}

// One execution of a script. `log` is the captured console output. A run is
// inserted as "running" and finalized to "ok"/"error" when it ends. `result`
// is whatever main(event) returned, as already-marshalled JSON (absent when
// main returned nothing). `email` is present only on `trigger: "email"` runs
// that still have a receipt (the InboundEmail that started this run).
export interface ScriptRun {
	id: number
	trigger: "schedule" | "manual" | "email"
	status: "running" | "ok" | "error"
	startedAt: string
	durationMs?: number
	log: string
	error: string
	result?: unknown
	email?: {
		from: string
		subject: string
	}
}

// One message received at a script's inbound address, newest first, capped
// at 20 (GET /api/scripts/:id/emails). `skipped` is "" when the mail started
// a run; otherwise it says why it didn't (e.g. "script disabled"). `run` is
// the run it started, when that run still exists (runs are pruned over
// time, independent of the email receipt).
export interface InboundEmail {
	id: string
	from: string
	subject: string
	receivedAt: string
	skipped: string
	run?: { id: number; status: "running" | "ok" | "error" }
}

export interface RunResult {
	columns: string[]
	// types is one coarse display category per column, aligned with `columns`,
	// derived from the column's Postgres type OID server-side:
	// "number" | "decimal" | "timestamp" | "naive" | "date" | "bool" | "text"
	types: string[]
	// scales is, per numeric column, the most decimal places a value on the
	// page carries in Postgres (round(x, 2) → 2), which the JSON number
	// itself loses; null for every other column.
	scales: (number | null)[]
	rows: unknown[][]
	// offset/limit echo the effective paging of this run; hasMore reports
	// whether more rows exist past this page (the server fetched limit+1).
	offset: number
	limit: number
	hasMore: boolean
	// total is the (bounded) row count of the result set; totalExact is false
	// when total was clipped — i.e. there are more than `total` rows, so the
	// client renders it as "total+".
	total: number
	totalExact: boolean
}

// SortSpec requests server-side ordering of a dashboard run by a result
// column's 1-based ordinal.
export interface SortSpec {
	col: number
	dir: "asc" | "desc"
}

// RunOptions is the body shipped to POST /api/dashboards/{id}/run. `widget` is
// the id of the table to run, from `dashboard.widgets`; a markdown or data
// widget's id is a 400, and an id the saved code no longer produces a 412.
export interface RunOptions {
	params: Record<string, unknown>
	widget: string
	sort?: SortSpec
	offset?: number
}

// One schema object's reconstructed DDL, served by POST /api/databases/schema.
// Most entries are tables (a CREATE TABLE, possibly followed by its CREATE
// INDEX / CREATE TRIGGER statements); the rest are trigger functions, whose
// `ddl` is the full CREATE OR REPLACE FUNCTION body and whose `name` includes
// the parameter list, e.g. "update_updated_at()".
export interface SchemaTable {
	schema: string
	name: string
	ddl: string
}

// Chat messages of an agent thread. These mirror internal/server/agent.go —
// keep them in sync with the authoritative source.
// An assistant tool_call carries its `arguments` as a JSON string: the caller
// JSON.parses it before executing the tool.
interface ChatToolCall {
	id: string
	function: {
		name: string
		arguments: string
	}
}

export type ChatMessage =
	| { role: "user"; content: string }
	| {
			role: "assistant"
			content: string | null
			tool_calls?: ChatToolCall[]
	  }
	| { role: "tool"; tool_call_id: string; content: string }

// AgentPendingQuery is one consent-gated call the agent wants to run that is
// waiting on the user's verdict. The client renders each as a checkbox in a
// single approval list and answers them all with AgentApproval[] on the next
// request. The server pauses a turn and hands back every pending call
// together, so the user reviews and approves them at once.
export interface AgentPendingQuery {
	toolCallId: string
	// The SQL to show (execute_sql), or a label for a pending call with
	// nothing to show (a script run, a delete).
	sql?: string
	label?: string
	// The database title the SQL would run against. Shown as a small muted
	// "on Title" label next to the SQL.
	database?: string
}

// AgentApproval is a user's verdict on one pending call (mirrors
// internal/server agentApproval). Approved runs it server-side; denied
// records a denial the agent can read, with the user's optional reason. The
// client sends a verdict for EVERY call it was asked about — checked ones
// approved, the rest denied.
export interface AgentApproval {
	toolCallId: string
	approved: boolean
	reason?: string
}

// The entity a thread is about, when it was opened from an entity's page
// (its agent pane): id 0 on a create page, until the agent creates the row.
export interface ThreadFocus {
	kind: "dashboard" | "script" | "api" | "database"
	id: number
}

// A thread of the global agent: one conversation across the whole workspace,
// optionally focused on one entity. Titled from its first message; ordered
// by activity.
export interface AgentThread {
	id: number
	title: string
	focusKind?: ThreadFocus["kind"]
	focusId?: number
	// True while a turn is in flight on the server (it runs on even when no
	// client is watching; open the thread to follow it).
	running: boolean
	// How the latest turn ended when it did not end well (an upstream
	// failure, a stop, the round limit); absent after one that finished.
	lastError?: string
	updatedAt: string
	// The email of the member who started it; null once their account is
	// gone.
	startedBy: string | null
}

// Everything the chat shows of a thread (threadState in
// internal/server/threads.go). It is the ONLY description of a thread the
// server gives: GET /api/agent/threads/{id} answers it and every `state`
// line of the chat stream is it again, so a reload and a live turn hold the
// same thing.
export interface ThreadState {
	thread: AgentThread
	messages: ChatMessage[]
	// Who sent each message, index for index with `messages`: the member's
	// email for a user message, null for everything else.
	senders: (string | null)[]
	// Consent-gated calls still awaiting the user's verdict (a paused turn).
	pendingQueries: AgentPendingQuery[] | null
	// A human label per tool call, by tool_call id.
	labels: Record<string, string>
	// The step a running turn is on right now; empty when none runs.
	progress: string
}

// One line of the POST /api/agent/threads/chat stream (newline-delimited
// JSON, see threadChat in internal/server/threads.go). `state` comes first
// and again whenever what is saved changes; the last one has
// `thread.running` false. `progress` is the step the turn just started.
export type ThreadEvent =
	| ({ type: "state" } & ThreadState)
	| { type: "progress"; progress: string }
