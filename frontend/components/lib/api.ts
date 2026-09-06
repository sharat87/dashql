// Thin fetch wrapper for /api. `request` is used by every endpoint that
// requires an existing session: a 401 there means the session died mid-use,
// so it bounces the whole page to /login rather than leaving the caller to
// render a broken, half-authed view.
//
// Auth endpoints (login/signup/logout/me, forgot/reset/verify) go through raw
// `fetch` instead — for those, a 401 (or 400/403/409) is an expected, in-page
// result ("wrong password", "not logged in yet", "link expired") to show
// inline, not a reason to redirect.

import type {
	AgentApproval,
	AgentThread,
	AgentPendingQuery,
	Api,
	ChatMessage,
	Dashboard,
	Database,
	Param,
	RunOptions,
	RunResult,
	SchemaTable,
	Script,
	ScriptRun,
	SortSpec,
	ThreadEvent,
	User,
	Widget,
} from "../../types"

// --- auth (raw fetch, no auto-redirect) ------------------------------------

async function authRequest<T>(url: string, body?: unknown): Promise<T> {
	const res = await fetch(url, {
		method: "POST",
		headers:
			body === undefined ? undefined : { "Content-Type": "application/json" },
		body: body === undefined ? undefined : JSON.stringify(body),
	})
	const data = await res.json().catch(() => null)
	if (!res.ok) {
		throw new Error(data?.error || `request failed (${res.status})`)
	}
	return data as T
}

// fetchMe checks whether a session cookie is present. Unlike `request`, a
// 401 here is a normal, expected outcome (not logged in yet) — it resolves
// to null instead of redirecting or throwing.
export async function fetchMe(): Promise<User | null> {
	const res = await fetch("/api/auth/me")
	if (res.status === 401) return null
	const data = await res.json().catch(() => null)
	if (!res.ok) {
		throw new Error(data?.error || `Failed to load session (${res.status})`)
	}
	return (data as { user: User }).user
}

export function signup(email: string, password: string): Promise<User> {
	return authRequest<{ user: User }>("/api/auth/signup", {
		email,
		password,
	}).then((d) => d.user)
}

export function login(email: string, password: string): Promise<User> {
	return authRequest<{ user: User }>("/api/auth/login", {
		email,
		password,
	}).then((d) => d.user)
}

// forgotPassword asks the server to email a reset link. It resolves for any
// address, known or not, so the page can't be used to probe for accounts.
export function forgotPassword(email: string): Promise<void> {
	return authRequest<{ ok: true }>("/api/auth/forgot", { email }).then(
		() => undefined,
	)
}

// resetPassword sets a new password using the token from a reset email. The
// server also starts a session, so the caller is signed in on success. An
// invalid/expired link throws with the server's message.
export function resetPassword(token: string, password: string): Promise<User> {
	return authRequest<{ user: User }>("/api/auth/reset", {
		token,
		password,
	}).then((d) => d.user)
}

// verifyEmail confirms the address using the token from a verification email.
// It does not sign the user in. An invalid/expired link throws with the
// server's message.
export function verifyEmail(token: string): Promise<void> {
	return authRequest<{ ok: true }>("/api/auth/verify", { token }).then(
		() => undefined,
	)
}

// resendVerification emails a fresh verification link to the signed-in (but
// not yet verified) user. It goes through `authRequest` rather than `request`
// on purpose: the account is gated at this point, and a 401/403 should show
// inline on the verify-pending page, not bounce to /login.
export function resendVerification(): Promise<void> {
	return authRequest<{ ok: true }>("/api/auth/resend-verification").then(
		() => undefined,
	)
}

// changePassword updates the signed-in user's password. It requires a valid
// session (goes through session-aware `request`, so a dead session bounces to
// /login); the current password is verified server-side.
export function changePassword(
	currentPassword: string,
	newPassword: string,
): Promise<void> {
	return request<{ ok: true }>("/api/auth/change-password", {
		method: "POST",
		body: { currentPassword, newPassword },
	}).then(() => undefined)
}

export async function logout(): Promise<void> {
	await authRequest("/api/auth/logout")
}

// --- dashboards ------------------------------------------------------------
//
// Dashboards and APIs are distinct entities with distinct endpoints and
// payloads. Dashboards are read-only SELECT views run live in the app; APIs
// are write endpoints with a name slug and an API key.
//
// These all require an existing session; App gates them behind /login. A 401
// here means the session died mid-use, so we bounce the whole page to /login
// rather than leave the caller rendering a half-authed view (see the `request`
// convention described at the top of this file). Everything else surfaces as a
// thrown Error with the server's {error} message, which callers show inline.

async function request<T>(url: string, init?: RequestInit): Promise<T> {
	const res = await fetch(url, {
		...init,
		headers:
			init?.body === undefined
				? undefined
				: { "Content-Type": "application/json" },
		body: init?.body === undefined ? undefined : JSON.stringify(init.body),
	})
	if (res.status === 401) {
		window.location.assign("/login")
		throw new Error("Session expired")
	}
	const data = await res.json().catch(() => null)
	if (!res.ok) {
		throw new Error(data?.error || `request failed (${res.status})`)
	}
	return data as T
}

// The spec payload shared by create and update. Dashboards carry no name and
// no database id — they are authored as JS and their URL slug derives from
// `title`, and the code names its database with a literal db`Title` template
// tag. The server resolves that tag itself (400s with a clear message when it
// doesn't) and infers the param set from the table SQL the code returns, so
// the client sends no `params`.
export interface DashboardSpec {
	title: string
	description: string
	code: string
}

export async function listDashboards(): Promise<Dashboard[]> {
	const d = await request<{ dashboards: Dashboard[] }>("/api/dashboards")
	return d.dashboards
}

export interface CreateDashboardResult {
	dashboard: Dashboard
	created: true
}

export function createDashboard(
	spec: DashboardSpec,
): Promise<CreateDashboardResult> {
	return request<CreateDashboardResult>("/api/dashboards", {
		method: "POST",
		body: spec,
	})
}

export async function getDashboard(id: number | string): Promise<Dashboard> {
	const d = await request<{ dashboard: Dashboard }>(`/api/dashboards/${id}`)
	return d.dashboard
}

export async function updateDashboard(
	id: number | string,
	spec: DashboardSpec,
): Promise<Dashboard> {
	const d = await request<{ dashboard: Dashboard }>(`/api/dashboards/${id}`, {
		method: "PUT",
		body: spec,
	})
	return d.dashboard
}

export async function deleteDashboard(id: number | string): Promise<void> {
	await request<{ ok: true }>(`/api/dashboards/${id}`, { method: "DELETE" })
}

// runDashboard executes a dashboard's SELECT with the given options: the flat
// params object, an optional server-side sort, and an optional page
// (limit/offset, defaulting to the server's max page size / first page).
export function runDashboard(
	id: number | string,
	opts: RunOptions,
): Promise<RunResult> {
	return request<RunResult>(`/api/dashboards/${id}/run`, {
		method: "POST",
		body: opts,
	})
}

// PreviewOptions is the body shipped to POST /api/dashboards/preview — a live
// run of the edit page's CURRENT, unsaved dashboard code. The code names its
// own database with db`Title`, so there is no databaseId here. It carries the
// code being edited, the param specs (name + type, for the input widgets and
// binding), `widget` (the index of the table widget to run, default 0), and
// the same run options as a saved run so the preview renders exactly like the
// saved view.
export interface PreviewOptions {
	code: string
	params: Param[]
	values: Record<string, unknown>
	widget?: number
	sort?: SortSpec
	limit?: number
	offset?: number
}

// previewDashboard runs the current (unsaved) dashboard code and returns the
// same RunResult shape as runDashboard.
export function previewDashboard(opts: PreviewOptions): Promise<RunResult> {
	return request<RunResult>("/api/dashboards/preview", {
		method: "POST",
		body: opts,
	})
}

// layoutDashboard evaluates unsaved dashboard code (no database touched) and
// returns the widgets it describes plus the param specs derived from every
// table widget's SQL — the union of $placeholders across all tables, typed
// from `params` by name where given (unknown names come back type ""/text).
// A code error (syntax, a bad widget shape, misuse of `db`) throws with the
// server's message.
export function layoutDashboard(body: {
	code: string
	params: Param[]
}): Promise<{ widgets: Widget[]; params: Param[] }> {
	return request<{ widgets: Widget[]; params: Param[] }>(
		"/api/dashboards/layout",
		{
			method: "POST",
			body,
		},
	)
}

// --- agent chat ------------------------------------------------------------

// The Agent tab's view of the current form, sent to the backend alongside a
// chat transcript so the LLM always has the latest field values in context.
// There is no databaseId — the code names its own database(s) with db`Title`,
// and the agent may run on a brand-new, empty form (no "pick a database
// first" gate).
export interface AgentChatForm {
	title: string
	description: string
	code: string
	params: Param[]
}

// AgentChat runs one turn of the Agent conversation. The server owns the whole
// tool loop: it executes every tool call against the dashboard row it is
// editing (verify SQL edits before applying, persist after each tool) and
// returns the complete updated transcript plus the resulting form. When
// creating a dashboard the server has no row yet, so it creates one on the
// agent's first persisted edit and reports the new dashboardId so the client
// can swap the URL.
//
// dashboardId is the dashboard being edited: 0 means the agent is building a
// brand-new one.
// AgentChatResult carries the outcome of one agentChat request. When the server
// pauses for user consent on one or more execute_sql (the agent wants to read
// data but approval is required first), awaitingApproval is true and
// pendingQueries lists every query awaiting a verdict; the client shows one
// approval list and resumes with a verdict per query via `approvals` on a
// follow-up request.
export interface AgentChatResult {
	messages: ChatMessage[]
	form: AgentChatForm
	// dashboardId is the id of the dashboard the agent edited. When creating,
	// this is the row the server just created; otherwise it echoes the id sent
	// in (or 0 if the agent made no persisted change).
	dashboardId: number
	// stopped is true when the turn ended because the model stopped calling
	// tools; false means the server hit its tool-call cap.
	stopped: boolean
	// awaitingApproval is true when the turn paused on execute_sql that need
	// the user's consent before they run. pendingQueries lists those queries.
	awaitingApproval?: boolean
	pendingQueries?: AgentPendingQuery[]
}

export async function agentChat(body: {
	messages: ChatMessage[]
	form: AgentChatForm
	dashboardId: number
	approvals?: AgentApproval[]
}): Promise<AgentChatResult> {
	return request<AgentChatResult>("/api/agent/chat", {
		method: "POST",
		body: {
			messages: body.messages,
			form: {
				title: body.form.title,
				description: body.form.description,
				code: body.form.code,
				params: body.form.params,
			},
			dashboardId: body.dashboardId,
			approvals: body.approvals,
		},
	})
}

// getDashboardChat loads a dashboard's saved Agent chat transcript.
export async function getDashboardChat(
	id: number | string,
): Promise<ChatMessage[]> {
	const d = await request<{ messages: ChatMessage[] }>(
		`/api/dashboards/${id}/chat`,
	)
	return d.messages
}

// saveDashboardChat persists a dashboard's Agent chat transcript.
export async function saveDashboardChat(
	id: number | string,
	messages: ChatMessage[],
): Promise<void> {
	await request<{ ok: true }>(`/api/dashboards/${id}/chat`, {
		method: "PUT",
		body: { messages },
	})
}

// --- APIs ------------------------------------------------------------------

// The spec payload shared by create and update. `name` is create-only; the
// server ignores it on update. The server infers the param set from the SQL's
// $placeholders, so the client sends no `params`.
export interface ApiSpec {
	name: string
	title: string
	description: string
	databaseId: number
	sql: string
}

export async function listApis(): Promise<Api[]> {
	const d = await request<{ apis: Api[] }>("/api/apis")
	return d.apis
}

export interface CreateApiResult {
	api: Api
	created: true
	// apiKey is present only on the first successful create — it is never
	// shown again (regenerate a new one if lost).
	apiKey?: string
}

export function createApi(spec: ApiSpec): Promise<CreateApiResult> {
	return request<CreateApiResult>("/api/apis", {
		method: "POST",
		body: spec,
	})
}

export async function getApi(id: number | string): Promise<Api> {
	const d = await request<{ api: Api }>(`/api/apis/${id}`)
	return d.api
}

export async function updateApi(
	id: number | string,
	spec: ApiSpec,
): Promise<Api> {
	const d = await request<{ api: Api }>(`/api/apis/${id}`, {
		method: "PUT",
		body: spec,
	})
	return d.api
}

export async function deleteApi(id: number | string): Promise<void> {
	await request<{ ok: true }>(`/api/apis/${id}`, { method: "DELETE" })
}

export async function regenerateApiKey(id: number | string): Promise<string> {
	const d = await request<{ apiKey: string }>(
		`/api/apis/${id}/regenerate-key`,
		{ method: "POST" },
	)
	return d.apiKey
}

// The API agent's view of the form; mirrors internal/server apiAgentForm.
// `databaseId` is the user's alone — the agent never changes it — and `name`
// (the URL path) the agent may only fill in while it is empty. Both travel
// with the form so the server can build the endpoint's context and verify SQL
// against the right database.
export interface ApiAgentForm {
	name: string
	title: string
	description: string
	sql: string
	params: Param[]
	databaseId: number | ""
}

// One turn of the API agent (same protocol as agentChat: the server owns the
// tool loop and may pause for approval of an execute_sql). Unlike dashboards
// and scripts the agent never creates the row: creating an API mints its
// one-time key, which only the user's own submit may do, so in create mode
// `apiId` stays 0 and the edits live in the returned form until then.
export interface ApiAgentChatResult {
	messages: ChatMessage[]
	form: ApiAgentForm
	apiId: number
	stopped: boolean
	awaitingApproval?: boolean
	pendingQueries?: AgentPendingQuery[]
}

export function apiAgentChat(body: {
	messages: ChatMessage[]
	form: ApiAgentForm
	apiId: number
	approvals?: AgentApproval[]
}): Promise<ApiAgentChatResult> {
	return request<ApiAgentChatResult>("/api/apis/agent/chat", {
		method: "POST",
		body: {
			messages: body.messages,
			form: {
				...body.form,
				databaseId: body.form.databaseId === "" ? 0 : body.form.databaseId,
			},
			apiId: body.apiId,
			approvals: body.approvals,
		},
	})
}

// getApiChat loads an API's saved Agent chat transcript.
export async function getApiChat(id: number | string): Promise<ChatMessage[]> {
	const d = await request<{ messages: ChatMessage[] }>(`/api/apis/${id}/chat`)
	return d.messages
}

// saveApiChat persists an API's Agent chat transcript.
export async function saveApiChat(
	id: number | string,
	messages: ChatMessage[],
): Promise<void> {
	await request<{ ok: true }>(`/api/apis/${id}/chat`, {
		method: "PUT",
		body: { messages },
	})
}

// --- databases -------------------------------------------------------------

// The payload for creating/updating a configured database. `password` is
// accepted from the client but never returned; a blank password on update
// means "keep the stored one".
export interface DatabaseSpec {
	title: string
	host: string
	port: number
	database: string
	user: string
	password: string
}

export async function listDatabases(): Promise<Database[]> {
	const d = await request<{ databases: Database[] }>("/api/databases")
	return d.databases
}

export interface CreateDatabaseResult {
	database: Database
}

export function createDatabase(
	spec: DatabaseSpec,
): Promise<CreateDatabaseResult> {
	return request<CreateDatabaseResult>("/api/databases", {
		method: "POST",
		body: spec,
	})
}

export async function getDatabase(id: number | string): Promise<Database> {
	const d = await request<{ database: Database }>(`/api/databases/${id}`)
	return d.database
}

export async function updateDatabase(
	id: number | string,
	spec: DatabaseSpec,
): Promise<Database> {
	const d = await request<{ database: Database }>(`/api/databases/${id}`, {
		method: "PUT",
		body: spec,
	})
	return d.database
}

export async function deleteDatabase(id: number | string): Promise<void> {
	await request<{ ok: true }>(`/api/databases/${id}`, { method: "DELETE" })
}

// getSchema returns formatted CREATE TABLE statements for a database
// connection. It accepts either a saved databaseId (whose stored connection,
// including its password, is used) or explicit connection fields, or both —
// any fields present are overlaid onto the stored config. A blank password in
// create/preview mode can't connect; in edit mode it means "use the stored one".
export async function getSchema(
	payload: { databaseId?: number } & Partial<DatabaseSpec>,
): Promise<SchemaTable[]> {
	const d = await request<{ schema: SchemaTable[] }>("/api/databases/schema", {
		method: "POST",
		body: payload,
	})
	return d.schema
}

// One turn of the database agent (same protocol as agentChat: the server owns
// the tool loop and may pause for approval of an execute_sql, which here may
// be DDL — ALTER TABLE, CREATE INDEX, CREATE/REPLACE a trigger function —
// possibly several statements). The database has no form for the agent to
// edit, so `form` is always an empty object; the agent's edits land straight
// on the database's own schema via execute_sql.
export interface DatabaseAgentChatResult {
	messages: ChatMessage[]
	form: Record<string, never>
	databaseId: number
	stopped: boolean
	awaitingApproval?: boolean
	pendingQueries?: AgentPendingQuery[]
}

export function databaseAgentChat(body: {
	messages: ChatMessage[]
	databaseId: number
	approvals?: AgentApproval[]
}): Promise<DatabaseAgentChatResult> {
	return request<DatabaseAgentChatResult>("/api/databases/agent/chat", {
		method: "POST",
		body,
	})
}

// getDatabaseChat loads a database's saved Agent chat transcript.
export async function getDatabaseChat(
	id: number | string,
): Promise<ChatMessage[]> {
	const d = await request<{ messages: ChatMessage[] }>(
		`/api/databases/${id}/chat`,
	)
	return d.messages
}

// saveDatabaseChat persists a database's Agent chat transcript.
export async function saveDatabaseChat(
	id: number | string,
	messages: ChatMessage[],
): Promise<void> {
	await request<{ ok: true }>(`/api/databases/${id}/chat`, {
		method: "PUT",
		body: { messages },
	})
}

// --- scripts ---------------------------------------------------------------

// The script agent's view of the form; mirrors internal/server scriptAgentForm.
export interface ScriptAgentForm {
	title: string
	description: string
	schedule: string
	code: string
	// The browser's IANA zone, so the agent can turn "7pm my time" into the
	// UTC schedule. Sent only, never stored.
	clientTimezone?: string
}

// One turn of the script coding agent (same protocol as agentChat: the
// server owns the tool loop, persists each edit to the script row — creating
// it on the first edit when scriptId is 0 — and may pause for approval of a
// run_script call).
export interface ScriptAgentChatResult {
	messages: ChatMessage[]
	form: ScriptAgentForm
	scriptId: number
	stopped: boolean
	awaitingApproval?: boolean
	pendingQueries?: AgentPendingQuery[]
}

export function scriptAgentChat(body: {
	messages: ChatMessage[]
	form: ScriptAgentForm
	scriptId: number
	approvals?: AgentApproval[]
}): Promise<ScriptAgentChatResult> {
	return request<ScriptAgentChatResult>("/api/scripts/agent/chat", {
		method: "POST",
		body,
	})
}

export async function getScriptChat(
	id: number | string,
): Promise<ChatMessage[]> {
	const d = await request<{ messages: ChatMessage[] }>(
		`/api/scripts/${id}/chat`,
	)
	return d.messages
}

export async function saveScriptChat(
	id: number | string,
	messages: ChatMessage[],
): Promise<void> {
	await request<{ ok: true }>(`/api/scripts/${id}/chat`, {
		method: "PUT",
		body: { messages },
	})
}

// The spec payload shared by create and update.
export interface ScriptSpec {
	title: string
	description: string
	code: string
	schedule: string
	enabled: boolean
}

export async function listScripts(): Promise<Script[]> {
	const d = await request<{ scripts: Script[] }>("/api/scripts")
	return d.scripts
}

export async function createScript(spec: ScriptSpec): Promise<Script> {
	const d = await request<{ script: Script }>("/api/scripts", {
		method: "POST",
		body: spec,
	})
	return d.script
}

export async function getScript(id: number | string): Promise<Script> {
	const d = await request<{ script: Script }>(`/api/scripts/${id}`)
	return d.script
}

export async function updateScript(
	id: number | string,
	spec: ScriptSpec,
): Promise<Script> {
	const d = await request<{ script: Script }>(`/api/scripts/${id}`, {
		method: "PUT",
		body: spec,
	})
	return d.script
}

export async function deleteScript(id: number | string): Promise<void> {
	await request<{ ok: true }>(`/api/scripts/${id}`, { method: "DELETE" })
}

// runScript starts a manual run in the background and returns its "running"
// row; poll listScriptRuns to watch it finish.
export async function runScript(id: number | string): Promise<ScriptRun> {
	const d = await request<{ run: ScriptRun }>(`/api/scripts/${id}/run`, {
		method: "POST",
	})
	return d.run
}

export async function listScriptRuns(
	id: number | string,
): Promise<ScriptRun[]> {
	const d = await request<{ runs: ScriptRun[] }>(`/api/scripts/${id}/runs`)
	return d.runs
}

// regenerateEmailToken mints a new inbound address for the script and returns
// the full address once; the old one stops matching immediately.
export async function regenerateEmailToken(
	id: number | string,
): Promise<string> {
	const d = await request<{ emailAddress: string }>(
		`/api/scripts/${id}/regenerate-email`,
		{ method: "POST" },
	)
	return d.emailAddress
}

// TestRunResult is the outcome of running unsaved editor code synchronously.
export interface TestRunResult {
	log: string
	error: string
	durationMs: number
}

// testScript runs the given code right now (not persisted, shorter timeout)
// and returns its output — the edit form's Run button.
export function testScript(code: string): Promise<TestRunResult> {
	return request<TestRunResult>("/api/scripts/test", {
		method: "POST",
		body: { code },
	})
}

// --- the global agent's threads --------------------------------------------

export async function listThreads(): Promise<AgentThread[]> {
	const data = await request<{ threads: AgentThread[] }>("/api/agent/threads")
	return data.threads
}

export interface ThreadDetail {
	thread: AgentThread
	messages: ChatMessage[]
	// Consent-gated calls still awaiting the user's verdict (a paused turn).
	pendingQueries: AgentPendingQuery[] | null
	// A human label per tool call, by tool_call id.
	labels: Record<string, string>
}

export function getThread(id: number | string): Promise<ThreadDetail> {
	return request<ThreadDetail>(`/api/agent/threads/${id}`)
}

export async function deleteThread(id: number | string): Promise<void> {
	await request(`/api/agent/threads/${id}`, { method: "DELETE" })
}

// threadChat runs one turn of the global agent and reports the stream's
// events as they arrive (see ThreadEvent). A missing threadId starts a new
// thread with the message; approvals resume a paused turn. Resolves when the
// stream ends; rejects on a failed request (the events carry turn errors).
export async function threadChat(
	body: {
		threadId?: number
		message?: string
		approvals?: AgentApproval[]
		clientTimezone?: string
	},
	onEvent: (ev: ThreadEvent) => void,
): Promise<void> {
	const res = await fetch("/api/agent/threads/chat", {
		method: "POST",
		headers: { "Content-Type": "application/json" },
		body: JSON.stringify(body),
	})
	if (res.status === 401) {
		window.location.assign("/login")
		throw new Error("Session expired")
	}
	if (!res.ok) {
		const data = await res.json().catch(() => null)
		throw new Error(data?.error || `request failed (${res.status})`)
	}
	if (!res.body) throw new Error("no response body")
	const reader = res.body.getReader()
	const decoder = new TextDecoder()
	let buf = ""
	const emitLine = (line: string) => {
		const trimmed = line.trim()
		if (trimmed) onEvent(JSON.parse(trimmed) as ThreadEvent)
	}
	for (;;) {
		const { done, value } = await reader.read()
		if (done) break
		buf += decoder.decode(value, { stream: true })
		let nl = buf.indexOf("\n")
		while (nl >= 0) {
			emitLine(buf.slice(0, nl))
			buf = buf.slice(nl + 1)
			nl = buf.indexOf("\n")
		}
	}
	emitLine(buf)
}
