// Thin fetch wrapper for /api. `request` is used by every endpoint that
// requires an existing session: a 401 there means the session died mid-use,
// so it bounces the whole page to /login rather than leaving the caller to
// render a broken, half-authed view.
//
// Auth endpoints (login/signup/logout/me) go through raw `fetch` instead —
// for those, a 401 (or 400/403/409) is an expected, in-page result ("wrong
// password", "not logged in yet") to show inline, not a reason to redirect.

import type {
	Database,
	Query,
	QueryKind,
	QueryParam,
	RunResult,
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

export async function logout(): Promise<void> {
	await authRequest("/api/auth/logout")
}

// --- admin query API (session-required) ------------------------------------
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

// The write/spec payload shared by create and update. `name` and `kind` are
// create-only; the server ignores them on update.
export interface QuerySpec {
	name?: string
	title: string
	description: string
	kind: QueryKind
	databaseId: number
	sql: string
	params: QueryParam[]
}

export async function listQueries(kind?: QueryKind): Promise<Query[]> {
	const qs = kind ? `?kind=${kind}` : ""
	const d = await request<{ queries: Query[] }>(`/api/queries${qs}`)
	return d.queries
}

export interface CreateQueryResult {
	query: Query
	created: true
	apiKey?: string
}

export function createQuery(spec: QuerySpec): Promise<CreateQueryResult> {
	return request<CreateQueryResult>("/api/queries", {
		method: "POST",
		body: spec,
	})
}

export async function getQuery(id: number | string): Promise<Query> {
	const d = await request<{ query: Query }>(`/api/queries/${id}`)
	return d.query
}

export async function updateQuery(
	id: number | string,
	spec: QuerySpec,
): Promise<Query> {
	const d = await request<{ query: Query }>(`/api/queries/${id}`, {
		method: "PUT",
		body: spec,
	})
	return d.query
}

export async function deleteQuery(id: number | string): Promise<void> {
	await request<{ ok: true }>(`/api/queries/${id}`, { method: "DELETE" })
}

// runQuery executes a select (dashboard) query with a flat params object.
export function runQuery(
	id: number | string,
	params: Record<string, unknown>,
): Promise<RunResult> {
	return request<RunResult>(`/api/queries/${id}/run`, {
		method: "POST",
		body: params,
	})
}

export async function regenerateKey(id: number | string): Promise<string> {
	const d = await request<{ apiKey: string }>(
		`/api/queries/${id}/regenerate-key`,
		{ method: "POST" },
	)
	return d.apiKey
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

// ScheduleTable is one table's reconstructed CREATE TABLE statement.
export interface SchemaTable {
	schema: string
	name: string
	ddl: string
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
