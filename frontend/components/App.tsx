import { useEffect, useRef, useState } from "preact/hooks"
import type { AgentThread, Me } from "../types"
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
import { InvitePage } from "./InvitePage"
import { isLegalPath, LandingPage, LegalPage } from "./PublicPages"
import { DatabasesPage } from "./DatabasesPage"
import { ForgotPassword } from "./ForgotPassword"
import { Login } from "./Login"
import { useAgentWatch } from "./lib/agentWatch"
import { fetchMe } from "./lib/api"
import { navigate, usePath } from "./lib/router"
import { MeContext } from "./lib/session"
import { usePageTitle } from "./lib/title"
import { ResetPassword } from "./ResetPassword"
import { ScriptDetail } from "./ScriptDetail"
import { ScriptsPage } from "./ScriptsPage"
import { Sidebar } from "./Sidebar"
import { TeamPage } from "./TeamPage"
import { VerifyEmail, VerifyPending } from "./VerifyEmail"

const DEFAULT_SIDEBAR_WIDTH = 256 // 16rem
const MIN_SIDEBAR_WIDTH = 180
const MAX_SIDEBAR_WIDTH = 480
const SIDEBAR_WIDTH_KEY = "dashql:sidebar-width"

function clamp(n: number, min: number, max: number) {
	return Math.max(min, Math.min(max, n))
}

export function App() {
	const path = usePath()
	// "loading" until the initial GET /api/auth/me resolves.
	const [me, setMe] = useState<Me | null | "loading">("loading")
	const user = me === "loading" ? "loading" : (me?.user ?? null)
	// Mobile drawer state.
	const [navOpen, setNavOpen] = useState(false)

	// Reads the session again: on load, and after anything that starts one
	// or changes the user (a login, a reset, a verified email).
	function refreshMe(): Promise<void> {
		return fetchMe()
			.then(setMe)
			.catch(() => setMe(null))
	}

	useEffect(() => {
		refreshMe()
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
			navigate(url.pathname + url.search + url.hash)
		}

		document.body.addEventListener("click", handler)
		return () => document.body.removeEventListener("click", handler)
	}, [])

	// Close the mobile drawer whenever the route changes (a nav link was hit).
	useEffect(() => {
		setNavOpen(false)
	}, [path])

	// Keep the URL and auth state in sync: bounce signed-out visitors to
	// /login (except from the landing and policy pages), and signed-in
	// visitors away from the auth pages. The pages
	// reached from an emailed link (/reset, /verify, /invite) are exempt both ways —
	// whoever clicks the link may or may not be signed in, and the page has to
	// render either way.
	const authPage = path === "/login" || path === "/signup" || path === "/forgot"
	const linkPage = path === "/reset" || path === "/verify" || path === "/invite"
	// The policy pages read the same signed in or out; a signed-out `/` is the
	// landing page.
	const legalPage = isLegalPath(path)
	useEffect(() => {
		if (user === "loading") return
		if (user === null && !authPage && !linkPage && !legalPage && path !== "/") {
			navigate("/login")
		} else if (user !== null && authPage) {
			navigate("/")
		}
	}, [user, authPage, linkPage, legalPage, path])

	if (me === "loading") {
		return (
			<div class="h-100 d-flex align-items-center justify-content-center bg-body">
				<div class="spinner-border text-primary" role="status" />
			</div>
		)
	}

	if (legalPage) {
		return <LegalPage path={path} signedIn={me !== null} />
	}

	if (me === null && path === "/") {
		return <LandingPage />
	}

	if (authPage) {
		if (path === "/forgot") {
			return <ForgotPassword />
		}
		const mode = path === "/signup" ? "signup" : "login"
		// Keyed by mode so switching pages resets form state and errors.
		return <Login key={mode} mode={mode} onAuthenticated={refreshMe} />
	}

	if (path === "/reset") {
		// A successful reset also starts a session server-side, so the user
		// lands straight in the app, exactly like a login.
		return (
			<ResetPassword
				onAuthenticated={() => refreshMe().then(() => navigate("/"))}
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
				signedIn={me !== null}
				onVerified={() => refreshMe().then(() => navigate("/"))}
			/>
		)
	}

	if (path === "/invite") {
		// An invite link works signed out (sign in or up first), signed in,
		// and signed in but unverified: accepting proves the inbox too.
		return (
			<InvitePage user={me?.user ?? null} onLoggedOut={() => setMe(null)} />
		)
	}

	if (me === null) {
		// The effect above is about to navigate to /login; render nothing for
		// this one frame rather than a flash of protected content.
		return null
	}

	if (!me.user.emailVerified) {
		// Signed in but not yet verified: the server refuses every other /api
		// call until the emailed link is opened, so there's no app to show.
		// The gate page replaces the whole shell (no sidebar, no pages).
		return <VerifyPending user={me.user} onLoggedOut={() => setMe(null)} />
	}

	return (
		<Shell
			path={path}
			me={me}
			onLoggedOut={() => setMe(null)}
			navOpen={navOpen}
			setNavOpen={setNavOpen}
		/>
	)
}

// The signed-in shell: sidebar (a column, or a drawer on phones), the
// content pane, and the agent's notices over both. It watches the agent's
// turns for the whole session, whichever page is open.
function Shell({
	path,
	me,
	onLoggedOut,
	navOpen,
	setNavOpen,
}: {
	path: string
	me: Me
	onLoggedOut: () => void
	navOpen: boolean
	setNavOpen: (open: boolean) => void
}) {
	const agent = useAgentWatch()
	const agentRunning = agent.running
	// Desktop sidebar width, remembered in the browser.
	const [sidebarWidth, setSidebarWidth] = useState(() => {
		const saved = parseInt(localStorage.getItem(SIDEBAR_WIDTH_KEY) ?? "", 10)
		return Number.isNaN(saved)
			? DEFAULT_SIDEBAR_WIDTH
			: clamp(saved, MIN_SIDEBAR_WIDTH, MAX_SIDEBAR_WIDTH)
	})
	const sidebarRef = useRef<HTMLDivElement>(null)

	// Dragging the handle: it captures the pointer, so the moves and the
	// release come to it wherever the pointer goes (mouse or touch alike).
	function resizeStart(e: PointerEvent) {
		e.preventDefault()
		;(e.currentTarget as Element).setPointerCapture(e.pointerId)
		document.body.style.cursor = "col-resize"
		document.body.style.userSelect = "none"
	}
	function resizeMove(e: PointerEvent) {
		if (!(e.currentTarget as Element).hasPointerCapture(e.pointerId)) return
		if (!sidebarRef.current) return
		const left = sidebarRef.current.getBoundingClientRect().left
		setSidebarWidth(
			clamp(e.clientX - left, MIN_SIDEBAR_WIDTH, MAX_SIDEBAR_WIDTH),
		)
	}
	function resizeEnd(e: PointerEvent) {
		if (!(e.currentTarget as Element).hasPointerCapture(e.pointerId)) return
		;(e.currentTarget as Element).releasePointerCapture(e.pointerId)
		document.body.style.cursor = ""
		document.body.style.userSelect = ""
		localStorage.setItem(SIDEBAR_WIDTH_KEY, String(sidebarWidth))
	}

	return (
		<MeContext.Provider value={me}>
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
							me={me}
							onLoggedOut={onLoggedOut}
							agentRunning={agentRunning}
						/>
						<div
							class="resize-handle position-absolute top-0 end-0 h-100"
							style={{ touchAction: "none" }}
							onPointerDown={resizeStart}
							onPointerMove={resizeMove}
							onPointerUp={resizeEnd}
							onPointerCancel={resizeEnd}
							role="separator"
							aria-label="Resize sidebar"
						/>
					</div>
					{/* Mobile: sliding drawer with backdrop */}
					<MobileDrawer
						open={navOpen}
						onClose={() => setNavOpen(false)}
						path={path}
						me={me}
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
							<ProtectedContent path={path} me={me} />
						</div>
					</div>
				</div>
				<AgentNotices notices={agent.notices} onDismiss={agent.dismiss} />
			</div>
		</MeContext.Provider>
	)
}

// A lightweight off-canvas drawer for phones/tablets where a persistent
// sidebar would steal horizontal room. Backdrop closes on tap; the panel
// slides in from the left and the body is pinned so it can't scroll under.
function MobileDrawer({
	open,
	onClose,
	path,
	me,
	onLoggedOut,
	agentRunning,
}: {
	open: boolean
	onClose: () => void
	path: string
	me: Me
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
					me={me}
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
// public ones (the signed-out `/` landing, /privacy, /terms, /security),
// the signed-out ones (/login, /signup, /forgot), the emailed-link ones that
// work in either auth state (/reset, /verify, /invite), and the
// verify-pending gate.
function ProtectedContent({ path, me }: { path: string; me: Me }) {
	// A viewer can't create anything: the create pages say so instead.
	const canEdit = me.team.role === "editor"

	// Account page (change password).
	if (path === "/account") {
		return <AccountPage user={me.user} />
	}

	// The current team: its members, invites and settings.
	if (path === "/team") {
		return <TeamPage me={me} />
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
		if (!canEdit) return <EditorsOnly noun="database" backHref="/databases" />
		return <DatabaseForm key="/databases/new" />
	}
	m = path.match(/^\/databases\/(\d+)\/edit$/)
	if (m) {
		return <DatabaseForm key={path} editId={Number(m[1])} />
	}

	// APIs (read and write endpoints)
	if (path === "/apis") {
		return <ApisPage />
	}
	// An API's page, with /edit opening the sidebar beside it; keyed by id
	// so opening or closing the sidebar keeps the page mounted.
	if (path === "/apis/new") {
		if (!canEdit) return <EditorsOnly noun="API" backHref="/apis" />
		return <ApiDetail key="/apis/new" editing />
	}
	m = path.match(/^\/apis\/(\d+)\/edit$/)
	if (m) {
		return <ApiDetail key={`/apis/${m[1]}`} id={Number(m[1])} editing />
	}
	m = path.match(/^\/apis\/(\d+)$/)
	if (m) {
		return <ApiDetail key={`/apis/${m[1]}`} id={Number(m[1])} editing={false} />
	}

	// Scripts (scheduled JavaScript).
	if (path === "/scripts") {
		return <ScriptsPage />
	}
	// Same shape as APIs.
	if (path === "/scripts/new") {
		if (!canEdit) return <EditorsOnly noun="script" backHref="/scripts" />
		return <ScriptDetail key="/scripts/new" editing />
	}
	m = path.match(/^\/scripts\/(\d+)\/edit$/)
	if (m) {
		return <ScriptDetail key={`/scripts/${m[1]}`} id={Number(m[1])} editing />
	}
	m = path.match(/^\/scripts\/(\d+)$/)
	if (m) {
		return (
			<ScriptDetail
				key={`/scripts/${m[1]}`}
				id={Number(m[1])}
				editing={false}
			/>
		)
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
		if (!canEdit) return <EditorsOnly noun="dashboard" backHref="/dashboards" />
		return <DashboardDetail key="/d/new" editing />
	}
	m = path.match(/^\/d\/(\d+)(?:\/[^/]+)?\/edit$/)
	if (m) {
		return <DashboardDetail key={`/d/${m[1]}`} id={Number(m[1])} editing />
	}
	m = path.match(/^\/d\/(\d+)(?:\/[^/]+)?$/)
	if (m) {
		return (
			<DashboardDetail key={`/d/${m[1]}`} id={Number(m[1])} editing={false} />
		)
	}

	// Unknown path — a plain not-found within the app shell.
	return <NotFound />
}

// EditorsOnly stands in for a create page when the user is a viewer.
function EditorsOnly({ noun, backHref }: { noun: string; backHref: string }) {
	usePageTitle(`New ${noun}`)
	return (
		<div class="h-100 d-flex flex-column align-items-center justify-content-center gap-3">
			<p class="text-body-secondary mb-0">
				Only an editor of this team can create a {noun}.
			</p>
			<a role="button" class="btn-outline-secondary" href={backHref}>
				<i class="bi bi-arrow-left" />
				Back
			</a>
		</div>
	)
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
