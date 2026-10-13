import { useEffect, useState } from "preact/hooks"

// The app's routing, by hand: the path lives in the address bar, `navigate`
// moves it without a page load, and `usePath` (App) re-renders on every move
// — ours, or the browser's back and forward. Pages match on the pathname
// only; query and hash ride along in the URL without taking part.

const listeners = new Set<() => void>()

// navigate goes to another page of the app. `replace` swaps the current
// history entry instead of adding one (a new thing settling onto its own URL).
// A link needs none of this: every same-origin <a href> click lands here
// through App's click handler.
export function navigate(to: string, opts: { replace?: boolean } = {}) {
	if (opts.replace) window.history.replaceState({}, "", to)
	else window.history.pushState({}, "", to)
	for (const l of listeners) l()
}

export function usePath(): string {
	const [path, setPath] = useState(window.location.pathname)
	useEffect(() => {
		const sync = () => setPath(window.location.pathname)
		listeners.add(sync)
		window.addEventListener("popstate", sync)
		return () => {
			listeners.delete(sync)
			window.removeEventListener("popstate", sync)
		}
	}, [])
	return path
}
