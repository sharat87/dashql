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
	Api,
	ApiCall,
	Connection,
	ConnectionProvider,
	Dashboard,
	Database,
	DatabaseCheck,
	InboundEmail,
	InvitePreview,
	Me,
	RunOptions,
	RunResult,
	SchemaTable,
	Script,
	ScriptRun,
	SortSpec,
	Team,
	TeamDetail,
	TeamInvite,
	TeamRole,
	ThreadEvent,
	ThreadFocus,
	ThreadState,
	User,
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

// fetchMe checks whether a session cookie is present, and answers who is
// signed in and their teams. Unlike `request`, a 401 here is a normal,
// expected outcome (not logged in yet) — it resolves to null instead of
// redirecting or throwing.
export async function fetchMe(): Promise<Me | null> {
	const res = await fetch("/api/auth/me")
	if (res.status === 401) return null
	const data = await res.json().catch(() => null)
	if (!res.ok) {
		throw new Error(data?.error || `Failed to load session (${res.status})`)
	}
	return data as Me
}

// signup creates an account. `invite` is the token of the team invite the
// visitor came from: when it was sent to this email, the account starts
// verified.
export function signup(
	email: string,
	password: string,
	invite?: string,
): Promise<User> {
	return authRequest<{ user: User }>("/api/auth/signup", {
		email,
		password,
		invite,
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

// fetchAgentUsage is what the signed-in user's agent has cost so far, against
// the account's lifetime budget (agent_budget.go); null on the paid plan.
export function fetchAgentUsage(): Promise<{
	spentUsd: number
	budgetUsd: number | null
}> {
	return request("/api/agent/usage")
}

export async function logout(): Promise<void> {
	await authRequest("/api/auth/logout")
}

// --- invites (raw fetch: reached from an emailed link) ----------------------

// previewInvite reads what an invite link offers. Public: the invitee is
// usually signed out. An invalid or expired link throws the server's message.
export function previewInvite(token: string): Promise<InvitePreview> {
	return authRequest<InvitePreview>("/api/invites/preview", { token })
}

// acceptInvite joins the invite's team as the signed-in user and switches
// to it. It is open to unverified accounts (the link proves the inbox), and
// a refusal — signed in as another address — is shown on the page, so it
// goes through `authRequest`, not `request`.
export function acceptInvite(token: string): Promise<Team> {
	return authRequest<{ team: Team }>("/api/invites/accept", { token }).then(
		(d) => d.team,
	)
}

// --- teams -----------------------------------------------------------------
//
// Switching, creating, deleting or leaving a team changes what every other
// request acts in (the server sets the `dashql_team` cookie), so the callers
// reload the whole page to `/` after one: no per-team state survives.

export async function createTeam(name: string): Promise<Team> {
	const d = await request<{ team: Team }>("/api/teams", {
		method: "POST",
		body: { name },
	})
	return d.team
}

export async function switchTeam(teamId: number): Promise<Team> {
	const d = await request<{ team: Team }>("/api/teams/switch", {
		method: "POST",
		body: { teamId },
	})
	return d.team
}

// getTeam is the current team with its members and pending invites.
export function getTeam(): Promise<TeamDetail> {
	return request<TeamDetail>("/api/team")
}

export async function renameTeam(name: string): Promise<Team> {
	const d = await request<{ team: Team }>("/api/team", {
		method: "PUT",
		body: { name },
	})
	return d.team
}

// deleteTeam deletes the current (shared) team; `confirm` is its name,
// typed by the user.
export async function deleteTeam(confirm: string): Promise<void> {
	await request("/api/team", { method: "DELETE", body: { confirm } })
}

export async function leaveTeam(): Promise<void> {
	await request("/api/team/leave", { method: "POST" })
}

export async function inviteMember(
	email: string,
	role: TeamRole,
): Promise<TeamInvite> {
	const d = await request<{ invite: TeamInvite }>("/api/team/invites", {
		method: "POST",
		body: { email, role },
	})
	return d.invite
}

export async function revokeInvite(id: number): Promise<void> {
	await request(`/api/team/invites/${id}`, { method: "DELETE" })
}

export async function setMemberRole(
	userId: number,
	role: TeamRole,
): Promise<void> {
	await request(`/api/team/members/${userId}`, {
		method: "PUT",
		body: { role },
	})
}

export async function removeMember(userId: number): Promise<void> {
	await request(`/api/team/members/${userId}`, { method: "DELETE" })
}

// --- dashboards ------------------------------------------------------------
//
// Dashboards and APIs are distinct entities with distinct endpoints and
// payloads. A dashboard is JavaScript returning widgets, shown live in the
// app; an API is one SQL statement, a read or a write, behind a name slug
// and an API key.
//
// These all require an existing session; App gates them behind /login. A 401
// here means the session died mid-use, so we bounce the whole page to /login
// rather than leave the caller rendering a half-authed view (see the `request`
// convention described at the top of this file). Everything else surfaces as a
// thrown Error with the server's {error} message, which callers show inline.

// A 412 is the server saying the page's copy of an entity is not the current
// one (a dashboard widget id from an older version of its code). Announcing
// a change makes every page refetch what it shows, so the stale copy is
// replaced at once; the error still reaches the caller.
//
// `send` is the one place a session-authed call is made: it sends `body` as
// JSON and answers the Response of a success, so a caller that wants
// something other than JSON (a file, a stream) reads it itself.
interface JsonInit {
	method?: string
	body?: unknown
}

async function send(url: string, init: JsonInit = {}): Promise<Response> {
	const res = await fetch(url, {
		method: init.method,
		headers:
			init.body === undefined
				? undefined
				: { "Content-Type": "application/json" },
		body: init.body === undefined ? undefined : JSON.stringify(init.body),
	})
	if (res.status === 401) {
		window.location.assign("/login")
		throw new Error("Session expired")
	}
	if (!res.ok) {
		const data = await res.json().catch(() => null)
		if (res.status === 412) announceChanged()
		throw new Error(data?.error || `request failed (${res.status})`)
	}
	return res
}

async function request<T>(url: string, init?: JsonInit): Promise<T> {
	const res = await send(url, init)
	return (await res.json().catch(() => null)) as T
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
}

export function createDashboard(
	spec: DashboardSpec,
): Promise<CreateDashboardResult> {
	return request<CreateDashboardResult>("/api/dashboards", {
		method: "POST",
		body: spec,
	})
}

export async function getDashboard(id: number): Promise<Dashboard> {
	const d = await request<{ dashboard: Dashboard }>(`/api/dashboards/${id}`)
	return d.dashboard
}

export async function updateDashboard(
	id: number,
	spec: DashboardSpec,
): Promise<Dashboard> {
	const d = await request<{ dashboard: Dashboard }>(`/api/dashboards/${id}`, {
		method: "PUT",
		body: spec,
	})
	return d.dashboard
}

export async function deleteDashboard(id: number): Promise<void> {
	await request<{ ok: true }>(`/api/dashboards/${id}`, { method: "DELETE" })
}

// runDashboard runs one table of a saved dashboard: the flat params object,
// an optional server-side sort, and the offset of the page wanted (the
// server sets the page size and reports it as the result's `limit`).
export function runDashboard(id: number, opts: RunOptions): Promise<RunResult> {
	return request<RunResult>(`/api/dashboards/${id}/run`, {
		method: "POST",
		body: opts,
	})
}

// exportDashboard downloads one SQL table of the saved dashboard as CSV —
// every row (up to the server's export cap), with the params and sort the
// table is shown with. The endpoint answers with a file, not JSON, so the
// body is saved through a blob URL; a refusal (too many rows, a bad query)
// is still a JSON error, thrown with its message.
export async function exportDashboard(
	id: number,
	body: {
		widget: string
		params: Record<string, unknown>
		sort?: SortSpec
	},
): Promise<void> {
	const res = await send(`/api/dashboards/${id}/export`, {
		method: "POST",
		body,
	})
	const disposition = res.headers.get("Content-Disposition") ?? ""
	const name = /filename="([^"]+)"/.exec(disposition)?.[1] ?? "export.csv"
	saveFile(await res.blob(), name)
}

// saveFile hands the browser a file to save, through a detached
// <a download> on a blob URL (detached, so the app's link interceptor never
// sees the click).
export function saveFile(blob: Blob, name: string) {
	const url = URL.createObjectURL(blob)
	const a = document.createElement("a")
	a.href = url
	a.download = name
	a.click()
	// Revoked later, not at once: some browsers start the save asynchronously.
	setTimeout(() => URL.revokeObjectURL(url), 60_000)
}

// dashboardAction runs one of a saved dashboard table's actions on rows as the
// table showed them (column → value; for update, one row with the edited
// fields replaced). The server takes the statement from the saved code, runs
// every row in one transaction, and refuses (changing nothing) if any row
// matches other than exactly one database row.
export function dashboardAction(
	id: number,
	body: {
		widget: string
		// "delete", "update", or a one-click action's label.
		action: string
		rows: Record<string, unknown>[]
	},
): Promise<{ affected: number }> {
	return request<{ affected: number }>(`/api/dashboards/${id}/action`, {
		method: "POST",
		body,
	})
}

// --- apis --------------------------------------------------------------------

// The spec payload shared by create and update — an update may rename the
// endpoint. The server infers the param set from the SQL's $placeholders, so
// the client sends no `params`.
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
}

export function createApi(spec: ApiSpec): Promise<CreateApiResult> {
	return request<CreateApiResult>("/api/apis", {
		method: "POST",
		body: spec,
	})
}

export async function getApi(id: number): Promise<Api> {
	const d = await request<{ api: Api }>(`/api/apis/${id}`)
	return d.api
}

export async function updateApi(id: number, spec: ApiSpec): Promise<Api> {
	const d = await request<{ api: Api }>(`/api/apis/${id}`, {
		method: "PUT",
		body: spec,
	})
	return d.api
}

export async function deleteApi(id: number): Promise<void> {
	await request<{ ok: true }>(`/api/apis/${id}`, { method: "DELETE" })
}

export async function regenerateApiKey(id: number): Promise<string> {
	const d = await request<{ apiKey: string }>(
		`/api/apis/${id}/regenerate-key`,
		{ method: "POST" },
	)
	return d.apiKey
}

// listApiCalls lists the endpoint's answered calls, newest first (at most
// 20).
export async function listApiCalls(id: number): Promise<ApiCall[]> {
	const d = await request<{ calls: ApiCall[] }>(`/api/apis/${id}/calls`)
	return d.calls
}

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

export async function createDatabase(spec: DatabaseSpec): Promise<void> {
	await request<{ database: Database }>("/api/databases", {
		method: "POST",
		body: spec,
	})
}

export async function getDatabase(id: number): Promise<Database> {
	const d = await request<{ database: Database }>(`/api/databases/${id}`)
	return d.database
}

export async function updateDatabase(
	id: number,
	spec: DatabaseSpec,
): Promise<Database> {
	const d = await request<{ database: Database }>(`/api/databases/${id}`, {
		method: "PUT",
		body: spec,
	})
	return d.database
}

export async function deleteDatabase(id: number): Promise<void> {
	await request<{ ok: true }>(`/api/databases/${id}`, { method: "DELETE" })
}

// testDatabase connects to a saved database now and records the outcome as
// its status. A connection that fails still resolves, with the error.
export async function testDatabase(id: number): Promise<DatabaseCheck> {
	const d = await request<{
		ok: boolean
		error: string | null
		checkedAt: string
	}>(`/api/databases/${id}/test`, { method: "POST" })
	return { at: d.checkedAt, error: d.error }
}

// --- connections -------------------------------------------------------------
// Named credentials. The secret goes in and never comes back: no response
// carries it, so the page can replace a key but not show one.

export interface ConnectionList {
	connections: Connection[]
	providers: ConnectionProvider[]
}

export async function listConnections(): Promise<ConnectionList> {
	return request<ConnectionList>("/api/connections")
}

// createConnection makes a key connection.
export async function createConnection(
	title: string,
	secret: string,
): Promise<Connection> {
	const d = await request<{ connection: Connection }>("/api/connections", {
		method: "POST",
		body: { title, secret },
	})
	return d.connection
}

// updateConnection renames and, given a secret, replaces the key. Without
// one the stored key is kept.
export async function updateConnection(
	id: number,
	title: string,
	secret?: string,
): Promise<Connection> {
	const d = await request<{ connection: Connection }>(
		`/api/connections/${id}`,
		{ method: "PUT", body: secret ? { title, secret } : { title } },
	)
	return d.connection
}

export async function deleteConnection(id: number): Promise<void> {
	await request<{ ok: true }>(`/api/connections/${id}`, { method: "DELETE" })
}

// startConnectionOAuth answers the provider's consent URL, for a new
// connection (`title`) or to grant an existing one again (`connectionId`).
// The caller navigates to it. `returnTo` is the path to land on once it is
// granted (default: the Connections page).
export async function startConnectionOAuth(
	provider: string,
	target: { title: string } | { connectionId: number },
	returnTo?: string,
): Promise<string> {
	const d = await request<{ url: string }>("/api/connections/oauth/start", {
		method: "POST",
		body: { provider, ...target, returnTo },
	})
	return d.url
}

// getSchema returns the reconstructed DDL of a saved database connection.
export async function getSchema(databaseId: number): Promise<SchemaTable[]> {
	const d = await request<{ schema: SchemaTable[] }>("/api/databases/schema", {
		method: "POST",
		body: { databaseId },
	})
	return d.schema
}

// ConsoleResult is POST /api/databases/:id/query — the last statement's
// result. `columns` is empty for a statement that returns no rows; cells are
// Postgres's text form, null for NULL; `truncated` means more rows existed
// than the 1000 returned.
export interface ConsoleResult {
	columns: string[]
	rows: (string | null)[][]
	truncated: boolean
	command: string
	rowsAffected: number
	statements: number
}

// queryDatabase runs SQL the owner typed against their own database (the
// database page's console): any statements, one transaction.
export async function queryDatabase(
	databaseId: number,
	sql: string,
): Promise<ConsoleResult> {
	return request<ConsoleResult>(`/api/databases/${databaseId}/query`, {
		method: "POST",
		body: { sql },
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

export async function getScript(id: number): Promise<Script> {
	const d = await request<{ script: Script }>(`/api/scripts/${id}`)
	return d.script
}

export async function updateScript(
	id: number,
	spec: ScriptSpec,
): Promise<Script> {
	const d = await request<{ script: Script }>(`/api/scripts/${id}`, {
		method: "PUT",
		body: spec,
	})
	return d.script
}

export async function deleteScript(id: number): Promise<void> {
	await request<{ ok: true }>(`/api/scripts/${id}`, { method: "DELETE" })
}

// runScript starts a manual run in the background and returns its "running"
// row; poll listScriptRuns to watch it finish.
export async function runScript(id: number): Promise<ScriptRun> {
	const d = await request<{ run: ScriptRun }>(`/api/scripts/${id}/run`, {
		method: "POST",
	})
	return d.run
}

export async function listScriptRuns(id: number): Promise<ScriptRun[]> {
	const d = await request<{ runs: ScriptRun[] }>(`/api/scripts/${id}/runs`)
	return d.runs
}

// listScriptEmails lists the script's inbound mail, newest first (at most
// 20), each with what it did — started a run, or why it didn't.
export async function listScriptEmails(id: number): Promise<InboundEmail[]> {
	const d = await request<{ emails: InboundEmail[] }>(
		`/api/scripts/${id}/emails`,
	)
	return d.emails
}

// regenerateEmailToken mints a new inbound address for the script and returns
// the full address once; the old one stops matching immediately.
export async function regenerateEmailToken(id: number): Promise<string> {
	const d = await request<{ emailAddress: string }>(
		`/api/scripts/${id}/regenerate-email`,
		{ method: "POST" },
	)
	return d.emailAddress
}

// getScriptStorage returns every $storage key the script has set, with its
// current JSON value.
export async function getScriptStorage(
	id: number,
): Promise<Record<string, unknown>> {
	const d = await request<{ storage: Record<string, unknown> }>(
		`/api/scripts/${id}/storage`,
	)
	return d.storage
}

// putScriptStorage sets the given keys (a null value clears that key; other
// keys are left untouched) and returns the whole store as it stands after.
export async function putScriptStorage(
	id: number,
	values: Record<string, unknown>,
): Promise<Record<string, unknown>> {
	const d = await request<{ storage: Record<string, unknown> }>(
		`/api/scripts/${id}/storage`,
		{ method: "PUT", body: { values } },
	)
	return d.storage
}

// --- the global agent's threads --------------------------------------------

// listThreads lists the user's threads, newest activity first — all of
// them, or only those opened from one entity's page (focus).
export async function listThreads(focus?: ThreadFocus): Promise<AgentThread[]> {
	const q = focus ? `?focusKind=${focus.kind}&focusId=${focus.id}` : ""
	const data = await request<{ threads: AgentThread[] }>(
		`/api/agent/threads${q}`,
	)
	return data.threads
}

export function getThread(id: number): Promise<ThreadState> {
	return request<ThreadState>(`/api/agent/threads/${id}`)
}

export async function deleteThread(id: number): Promise<void> {
	await request(`/api/agent/threads/${id}`, { method: "DELETE" })
}

// stopThread cancels the thread's running turn. It ends after its current
// step and the transcript is saved as it stands.
export async function stopThread(id: number): Promise<void> {
	await request(`/api/agent/threads/${id}/stop`, { method: "POST" })
}

// changed tells the rest of the app (the sidebar) that entities may have
// been created, renamed or deleted — after every agent turn.
export const CHANGED_EVENT = "dashql:changed"
export function announceChanged() {
	window.dispatchEvent(new Event(CHANGED_EVENT))
}

// threadChat runs one turn of the global agent and reports the stream's
// events as they arrive (see ThreadEvent). The browser's time zone rides
// along on every turn so the agent can convert "7pm my time" to UTC cron. A missing threadId starts a new
// thread with the message (about `focus`, when opened from an entity's
// page); approvals resume a paused turn. Resolves when the stream ends;
// rejects on a request the server refused before the turn began, or a
// stream cut short (a failed turn is not a rejection: its last state says
// so in thread.lastError).
export async function threadChat(
	body: {
		threadId?: number
		message?: string
		approvals?: AgentApproval[]
		focus?: ThreadFocus
	},
	onEvent: (ev: ThreadEvent) => void,
): Promise<void> {
	const res = await send("/api/agent/threads/chat", {
		method: "POST",
		body: {
			...body,
			clientTimezone: Intl.DateTimeFormat().resolvedOptions().timeZone,
		},
	})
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
