import type { RefObject } from "preact"
import { useCallback, useEffect, useRef, useState } from "preact/hooks"
import type { AgentThread, User } from "../types"
import { AccountPage } from "./AccountPage"
import { AgentNotices } from "./AgentNotices"
import { AgentPage } from "./AgentPage"
import { ApiDetail } from "./ApiDetail"
import { ApisPage } from "./ApisPage"
import { DashboardDetail } from "./DashboardDetail"
import { DashboardsPage } from "./DashboardsPage"
import { ConnectionsPage } from "./ConnectionsPage"
import { DatabaseForm } from "./DatabaseForm"
import { HomePage } from "./HomePage"
import { DatabasesPage } from "./DatabasesPage"
import { ForgotPassword } from "./ForgotPassword"
import { Login } from "./Login"
import { useAgentWatch } from "./lib/agentWatch"
import { fetchMe } from "./lib/api"
import { usePageTitle } from "./lib/title"
import { ResetPassword } from "./ResetPassword"
import { ScriptDetail } from "./ScriptDetail"
import { ScriptsPage } from "./ScriptsPage"
import { Sidebar } from "./Sidebar"
import { VerifyEmail, VerifyPending } from "./VerifyEmail"

const DEFAULT_SIDEBAR_WIDTH = 256 // 16rem
const MIN_SIDEBAR_WIDTH = 180
const MAX_SIDEBAR_WIDTH = 480
const SIDEBAR_WIDTH_KEY = "dashql:sidebar-width"

function clamp(n: number, min: number, max: number) {
	return Math.max(min, Math.min(max, n))
}

function ResizeHandle({ onStart }: { onStart: () => void }) {
	return (
		<div
			class="resize-handle position-absolute top-0 end-0 h-100"
			onMouseDown={(e: MouseEvent) => {
				e.preventDefault()
				onStart()
			}}
			onTouchStart={(e: TouchEvent) => {
				e.preventDefault()
				onStart()
			}}
			role="separator"
			aria-label="Resize sidebar"
		/>
	)
}

export function App() {
	const [path, setPath] = useState(window.location.pathname)
	// "loading" until the initial GET /api/auth/me resolves.
	const [user, setUser] = useState<User | null | "loading">("loading")
	// Mobile drawer state.
	const [navOpen, setNavOpen] = useState(false)
	// Desktop sidebar width, persisted in localStorage.
	const [sidebarWidth, setSidebarWidth] = useState(DEFAULT_SIDEBAR_WIDTH)
	const [resizing, setResizing] = useState(false)
	const sidebarRef = useRef<HTMLDivElement>(null)
	const sidebarWidthRef = useRef(sidebarWidth)

	useEffect(() => {
		const saved = localStorage.getItem(SIDEBAR_WIDTH_KEY)
		if (saved) {
			const n = parseInt(saved, 10)
			if (!isNaN(n)) {
				setSidebarWidth(clamp(n, MIN_SIDEBAR_WIDTH, MAX_SIDEBAR_WIDTH))
			}
		}
	}, [])

	useEffect(() => {
		sidebarWidthRef.current = sidebarWidth
	}, [sidebarWidth])

	useEffect(() => {
		if (!resizing) return
		document.body.style.cursor = "col-resize"
		document.body.style.userSelect = "none"

		const handleMove = (e: MouseEvent) => {
			if (!sidebarRef.current) return
			const rect = sidebarRef.current.getBoundingClientRect()
			setSidebarWidth(
				clamp(e.clientX - rect.left, MIN_SIDEBAR_WIDTH, MAX_SIDEBAR_WIDTH),
			)
		}

		const handleUp = () => {
			setResizing(false)
			localStorage.setItem(SIDEBAR_WIDTH_KEY, String(sidebarWidthRef.current))
		}

		const handleTouchMove = (e: TouchEvent) => {
			if (!sidebarRef.current) return
			const rect = sidebarRef.current.getBoundingClientRect()
			setSidebarWidth(
				clamp(
					e.touches[0].clientX - rect.left,
					MIN_SIDEBAR_WIDTH,
					MAX_SIDEBAR_WIDTH,
				),
			)
		}

		const handleTouchEnd = () => {
			setResizing(false)
			localStorage.setItem(SIDEBAR_WIDTH_KEY, String(sidebarWidthRef.current))
		}

		document.addEventListener("mousemove", handleMove)
		document.addEventListener("mouseup", handleUp)
		document.addEventListener("touchmove", handleTouchMove)
		document.addEventListener("touchend", handleTouchEnd)

		return () => {
			document.body.style.cursor = ""
			document.body.style.userSelect = ""
			document.removeEventListener("mousemove", handleMove)
			document.removeEventListener("mouseup", handleUp)
			document.removeEventListener("touchmove", handleTouchMove)
			document.removeEventListener("touchend", handleTouchEnd)
		}
	}, [resizing])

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
			// A link's own onClick may veto the navigation (a "discard your
			// changes?" confirm).
			if (event.defaultPrevented) return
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

	// Close the mobile drawer whenever the route changes (a nav link was hit).
	useEffect(() => {
		setNavOpen(false)
	}, [path])

	// Keep the URL and auth state in sync: bounce signed-out visitors to
	// /login, and signed-in visitors away from the auth pages. The pages
	// reached from an emailed link (/reset, /verify) are exempt both ways —
	// whoever clicks the link may or may not be signed in, and the page has to
	// render either way.
	const authPage = path === "/login" || path === "/signup" || path === "/forgot"
	const linkPage = path === "/reset" || path === "/verify"
	useEffect(() => {
		if (user === "loading") return
		if (user === null && !authPage && !linkPage) {
			navigate("/login")
		} else if (user !== null && authPage) {
			navigate("/")
		}
	}, [user, authPage, linkPage, navigate])

	if (user === "loading") {
		return (
			<div class="h-100 d-flex align-items-center justify-content-center bg-body">
				<div class="spinner-border text-primary" role="status" />
			</div>
		)
	}

	if (authPage) {
		if (path === "/forgot") {
			return <ForgotPassword />
		}
		const mode = path === "/signup" ? "signup" : "login"
		// Keyed by mode so switching pages resets form state and errors.
		return <Login key={mode} mode={mode} onAuthenticated={(u) => setUser(u)} />
	}

	if (path === "/reset") {
		// A successful reset also starts a session server-side, so the user
		// lands straight in the app, exactly like a login.
		return (
			<ResetPassword
				onAuthenticated={(u) => {
					setUser(u)
					navigate("/")
				}}
			/>
		)
	}

	if (path === "/verify") {
		// Verifying never starts a session. Signed in: refetch the user so
		// `emailVerified` flips (lifting the gate below) and land in the app.
		// Signed out: VerifyEmail shows its own "verified, log in" state and
		// never calls back — it is told there's no session via `signedIn`.
		return (
			<VerifyEmail
				signedIn={user !== null}
				onVerified={() => {
					fetchMe()
						.then((u) => {
							setUser(u)
							navigate("/")
						})
						.catch(() => setUser(null))
				}}
			/>
		)
	}

	if (user === null) {
		// The effect above is about to navigate to /login; render nothing for
		// this one frame rather than a flash of protected content.
		return null
	}

	if (!user.emailVerified) {
		// Signed in but not yet verified: the server refuses every other /api
		// call until the emailed link is opened, so there's no app to show.
		// The gate page replaces the whole shell (no sidebar, no pages).
		return <VerifyPending user={user} onLoggedOut={() => setUser(null)} />
	}

	return (
		<Shell
			path={path}
			user={user}
			onLoggedOut={() => setUser(null)}
			navOpen={navOpen}
			setNavOpen={setNavOpen}
			sidebarRef={sidebarRef}
			sidebarWidth={sidebarWidth}
			onResizeStart={() => setResizing(true)}
		/>
	)
}

// The signed-in shell: sidebar (a column, or a drawer on phones), the
// content pane, and the agent's notices over both. It watches the agent's
// turns for the whole session, whichever page is open.
function Shell({
	path,
	user,
	onLoggedOut,
	navOpen,
	setNavOpen,
	sidebarRef,
	sidebarWidth,
	onResizeStart,
}: {
	path: string
	user: User
	onLoggedOut: () => void
	navOpen: boolean
	setNavOpen: (open: boolean) => void
	sidebarRef: RefObject<HTMLDivElement>
	sidebarWidth: number
	onResizeStart: () => void
}) {
	const agent = useAgentWatch()
	const agentRunning = agent.running
	return (
		<div class="h-100 vstack bg-body">
			<div class="flex-fill d-flex overflow-hidden" style={{ minHeight: 0 }}>
				{/* Desktop: resizable sidebar column */}
				<div
					ref={sidebarRef}
					class="d-none d-lg-block position-relative border-end bg-body-tertiary overflow-hidden d-print-none"
					style={{ width: `${sidebarWidth}px`, flexShrink: 0 }}
				>
					<Sidebar
						path={path}
						user={user}
						onLoggedOut={onLoggedOut}
						agentRunning={agentRunning}
					/>
					<ResizeHandle onStart={onResizeStart} />
				</div>
				{/* Mobile: sliding drawer with backdrop */}
				<MobileDrawer
					open={navOpen}
					onClose={() => setNavOpen(false)}
					path={path}
					user={user}
					onLoggedOut={onLoggedOut}
					agentRunning={agentRunning}
				/>
				<div class="flex-fill vstack" style={{ minWidth: 0 }}>
					{/* Phone-only top strip with the drawer toggle. It is in the
					    flow (not floating) so page headers never sit under it. */}
					<div class="d-lg-none d-flex align-items-center gap-2 border-bottom bg-body-tertiary px-2 py-1 flex-shrink-0 d-print-none">
						<button
							type="button"
							class="btn-outline-secondary small"
							aria-label="Open navigation"
							onClick={() => setNavOpen(true)}
						>
							<i class="bi bi-list" />
						</button>
						<a class="fw-bold text-decoration-none text-reset" href="/">
							DashQL
						</a>
					</div>
					{/* Content pane — the only thing that scrolls on its own */}
					<div class="flex-fill overflow-auto position-relative min-h-0">
						<ProtectedContent path={path} user={user} />
					</div>
				</div>
			</div>
			<AgentNotices notices={agent.notices} onDismiss={agent.dismiss} />
		</div>
	)
}

// A lightweight off-canvas drawer for phones/tablets where a persistent
// sidebar would steal horizontal room. Backdrop closes on tap; the panel
// slides in from the left and the body is pinned so it can't scroll under.
function MobileDrawer({
	open,
	onClose,
	path,
	user,
	onLoggedOut,
	agentRunning,
}: {
	open: boolean
	onClose: () => void
	path: string
	user: User
	onLoggedOut: () => void
	agentRunning: AgentThread[]
}) {
	if (!open) return null
	return (
		<div
			class="position-fixed top-0 start-0 h-100 w-100 d-lg-none"
			style={{ zIndex: 1050 }}
		>
			<div
				class="position-absolute top-0 start-0 w-100 h-100 bg-black"
				style={{ opacity: 0.4 }}
				onClick={onClose}
				aria-hidden
			/>
			<aside
				class="position-absolute top-0 start-0 h-100 bg-body shadow-lg overflow-auto"
				style={{ width: "min(80vw, 18rem)", zIndex: 1 }}
			>
				<Sidebar
					path={path}
					user={user}
					onLoggedOut={onLoggedOut}
					agentRunning={agentRunning}
				/>
			</aside>
		</div>
	)
}

// Route matching for the signed-in area. The App shell holds the navbar and
// sidebar; this decides which page renders in the content pane from the bare
// pathname. There is no router library — just a handful of patterns. The
// pages outside the shell are matched in App itself, before it renders: the
// signed-out ones (/login, /signup, /forgot), the emailed-link ones that
// work in either auth state (/reset, /verify), and the verify-pending gate.
function ProtectedContent({ path, user }: { path: string; user: User }) {
	// Account page (change password).
	if (path === "/account") {
		return <AccountPage user={user} />
	}

	// The global agent: a thread list beside a chat. One constant key across
	// /agent and /agent/{id} — the page keeps its state (an in-flight turn,
	// the thread list) when a new thread lands on its own URL.
	if (path === "/agent") {
		return <AgentPage key="agent" />
	}
	let m = path.match(/^\/agent\/(\d+)$/)
	if (m) {
		return <AgentPage key="agent" threadId={Number(m[1])} />
	}

	// `/` is the post-login landing: what needs attention, then the
	// dashboards and scripts (HomePage).
	if (path === "/") {
		return <HomePage />
	}

	if (path === "/databases") {
		return <DatabasesPage />
	}

	if (path === "/connections") {
		return <ConnectionsPage />
	}

	// Databases. Form keyed by route so navigating between create and edit
	// (or between two edits) mounts a fresh component instead of reusing
	// stale state from the previous page.
	if (path === "/databases/new") {
		return <DatabaseForm key="/databases/new" mode="create" />
	}
	m = path.match(/^\/databases\/([^/]+)\/edit$/)
	if (m) {
		return <DatabaseForm key={path} mode="edit" editId={m[1]} />
	}

	// APIs (read and write endpoints)
	if (path === "/apis") {
		return <ApisPage />
	}
	// An API's page, with /edit opening the sidebar beside it; keyed by id
	// so opening or closing the sidebar keeps the page mounted.
	if (path === "/apis/new") {
		return <ApiDetail key="/apis/new" editing />
	}
	m = path.match(/^\/apis\/([^/]+)\/edit$/)
	if (m) {
		return <ApiDetail key={`/apis/${m[1]}`} id={m[1]} editing />
	}
	m = path.match(/^\/apis\/([^/]+)$/)
	if (m) {
		return <ApiDetail key={`/apis/${m[1]}`} id={m[1]} editing={false} />
	}

	// Scripts (scheduled JavaScript).
	if (path === "/scripts") {
		return <ScriptsPage />
	}
	// Same shape as APIs.
	if (path === "/scripts/new") {
		return <ScriptDetail key="/scripts/new" editing />
	}
	m = path.match(/^\/scripts\/([^/]+)\/edit$/)
	if (m) {
		return <ScriptDetail key={`/scripts/${m[1]}`} id={m[1]} editing />
	}
	m = path.match(/^\/scripts\/([^/]+)$/)
	if (m) {
		return <ScriptDetail key={`/scripts/${m[1]}`} id={m[1]} editing={false} />
	}

	// Dashboards. The list lives at /dashboards (what the sidebar heading links
	// to); a dashboard's own URL is /d/{id}/{title-slug}, and /edit on the end
	// opens the editing sidebar beside the same view. The optional slug is
	// presentational only and the numeric id is the key. The page is keyed by
	// id, not path, so opening or closing the sidebar keeps the view (and its
	// param values) mounted; /d/new gets its own instance so nothing leaks
	// into it from the dashboard you were on.
	if (path === "/dashboards") {
		return <DashboardsPage />
	}
	if (path === "/d/new") {
		return <DashboardDetail key="/d/new" editing />
	}
	m = path.match(/^\/d\/([^/]+)(?:\/[^/]+)?\/edit$/)
	if (m) {
		return <DashboardDetail key={`/d/${m[1]}`} id={m[1]} editing />
	}
	m = path.match(/^\/d\/([^/]+)(?:\/[^/]+)?$/)
	if (m) {
		return <DashboardDetail key={`/d/${m[1]}`} id={m[1]} editing={false} />
	}

	// Unknown path — a plain not-found within the app shell.
	return <NotFound />
}

function NotFound() {
	usePageTitle("Not found")
	return (
		<div class="h-100 d-flex flex-column align-items-center justify-content-center gap-3">
			<p class="text-body-secondary mb-0">That page doesn't exist.</p>
			<a role="button" class="btn-outline-secondary" href="/">
				<i class="bi bi-house" />
				Back home
			</a>
		</div>
	)
}
