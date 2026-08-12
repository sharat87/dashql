import { useCallback, useEffect, useRef, useState } from "preact/hooks"
import type { User } from "../types"
import { Home } from "./Home"
import { Login } from "./Login"
import { QueryDetail } from "./QueryDetail"
import { QueryForm } from "./QueryForm"
import { fetchMe } from "./lib/api"
import { Navbar } from "./Navbar"

export function App() {
	const [path, setPath] = useState(window.location.pathname)
	// "loading" until the initial GET /api/auth/me resolves.
	const [user, setUser] = useState<User | null | "loading">("loading")

	const navigate = useCallback((to: string) => {
		window.history.pushState({}, "", to)
		// Route on the pathname only — query/hash live in the URL but must not
		// leak into route matching, which compares bare pathnames.
		setPath(new URL(to, window.location.href).pathname)
	}, [])

	// Keep a ref so the global click handler always calls the latest navigate.
	const navigateRef = useRef(navigate)
	navigateRef.current = navigate

	useEffect(() => {
		fetchMe()
			.then(setUser)
			.catch(() => setUser(null))
	}, [])

	// Global SPA link handler — intercepts same-origin <a> clicks so they
	// don't cause a full page reload.
	useEffect(() => {
		const handler = (event: MouseEvent) => {
			const a = (event.target as Element).closest("a")
			if (!a) return

			if (
				a.target ||
				a.hasAttribute("download") ||
				event.button !== 0 ||
				event.ctrlKey ||
				event.metaKey ||
				event.shiftKey ||
				event.altKey
			) {
				return
			}

			let url: URL
			try {
				url = new URL(a.href, window.location.href)
			} catch {
				return
			}
			if (url.origin !== window.location.origin) return
			if (url.protocol !== "http:" && url.protocol !== "https:") return

			if (
				url.pathname === window.location.pathname &&
				url.search === window.location.search &&
				url.hash !== ""
			) {
				return
			}

			event.preventDefault()
			navigateRef.current(url.pathname + url.search + url.hash)
		}

		document.body.addEventListener("click", handler)
		return () => document.body.removeEventListener("click", handler)
	}, [])

	useEffect(() => {
		const handler = () => setPath(window.location.pathname)
		window.addEventListener("popstate", handler)
		return () => window.removeEventListener("popstate", handler)
	}, [])

	// Keep the URL and auth state in sync: bounce signed-out visitors to
	// /login, and signed-in visitors away from the auth pages.
	const authPage = path === "/login" || path === "/signup"
	useEffect(() => {
		if (user === "loading") return
		if (user === null && !authPage) {
			navigate("/login")
		} else if (user !== null && authPage) {
			navigate("/")
		}
	}, [user, authPage, navigate])

	if (user === "loading") {
		return (
			<div class="h-100 d-flex align-items-center justify-content-center bg-body">
				<div class="spinner-border text-primary" role="status" />
			</div>
		)
	}

	if (authPage) {
		const mode = path === "/signup" ? "signup" : "login"
		// Keyed by mode so switching pages resets form state and errors.
		return <Login key={mode} mode={mode} onAuthenticated={(u) => setUser(u)} />
	}

	if (user === null) {
		// The effect above is about to navigate to /login; render nothing for
		// this one frame rather than a flash of protected content.
		return null
	}

	return (
		<div class="h-100 vstack bg-body">
			<Navbar user={user} onLoggedOut={() => setUser(null)} />
			<div class="flex-fill overflow-auto">
				<ProtectedContent user={user} path={path} />
			</div>
		</div>
	)
}

// Route matching for the signed-in area. The App shell holds the navbar; this
// decides which page renders beneath it from the bare pathname. There is no
// router library — just a handful of patterns.
function ProtectedContent({ user, path }: { user: User; path: string }) {
	// `/queries` is an alias for the home list.
	if (path === "/" || path === "/queries") {
		return <Home user={user} />
	}

	// /queries/new → create form
	if (path === "/queries/new") {
		return <QueryForm mode="create" />
	}

	// /queries/:id/edit → edit form (optional nicety)
	let m = path.match(/^\/queries\/([^/]+)\/edit$/)
	if (m) {
		return <QueryForm mode="edit" editId={m[1]} />
	}

	// /queries/:id → detail (dashboard or API page)
	m = path.match(/^\/queries\/([^/]+)$/)
	if (m) {
		return <QueryDetail id={m[1]} />
	}

	// Unknown path — a plain not-found within the app shell.
	return (
		<div class="h-100 d-flex flex-column align-items-center justify-content-center gap-3">
			<p class="text-body-secondary mb-0">That page doesn't exist.</p>
			<a class="btn btn-outline-secondary" href="/">
				Back home
			</a>
		</div>
	)
}
