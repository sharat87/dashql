// Thin fetch wrapper for /api. `request` is used by every endpoint that
// requires an existing session: a 401 there means the session died mid-use,
// so it bounces the whole page to /login rather than leaving the caller to
// render a broken, half-authed view.
//
// Auth endpoints (login/signup/logout/me) go through raw `fetch` instead —
// for those, a 401 (or 400/403/409) is an expected, in-page result ("wrong
// password", "not logged in yet") to show inline, not a reason to redirect.

import type { User } from "../../types"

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
