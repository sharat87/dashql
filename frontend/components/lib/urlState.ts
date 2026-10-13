import { useEffect } from "preact/hooks"

// View state that belongs to the page's address: what a reload, a bookmark
// or a link sent to someone should show again (a dashboard's applied params,
// a table's sort and page). The query string is a projection of that state,
// rewritten in place with replaceState — the back button steps between
// pages, not between sorts.

export function readQuery(key: string): string | null {
	return new URLSearchParams(window.location.search).get(key)
}

// takeQuery reads a one-shot param — a token, an error a redirect landed
// with, an instruction from an emailed link — and drops it from the URL, so
// a reload or a copied link does not carry it again. null when absent.
export function takeQuery(key: string): string | null {
	const params = new URLSearchParams(window.location.search)
	const value = params.get(key)
	if (value === null) return null
	params.delete(key)
	const qs = params.toString()
	window.history.replaceState(
		window.history.state,
		"",
		window.location.pathname + (qs ? `?${qs}` : "") + window.location.hash,
	)
	return value
}

// useQueryProjection keeps `entries` in the query string: a string sets the
// key, null removes it; keys it is not given are left alone. It runs after
// every render — not only when the entries change — because an in-app
// navigation that keeps the page mounted (opening the edit sidebar) lands
// on a URL without them, and they must be put back.
export function useQueryProjection(entries: Record<string, string | null>) {
	useEffect(() => {
		const params = new URLSearchParams(window.location.search)
		for (const [k, v] of Object.entries(entries)) {
			if (v === null) params.delete(k)
			else params.set(k, v)
		}
		const qs = params.toString()
		const search = qs ? `?${qs}` : ""
		if (search === window.location.search) return
		window.history.replaceState(
			window.history.state,
			"",
			window.location.pathname + search + window.location.hash,
		)
	})
}
