import type { ComponentChildren } from "preact"
import { useEffect, useState } from "preact/hooks"
import type { Dashboard, Script, User } from "../types"
import { listDashboards, listScripts, logout } from "./lib/api"
import { titleSlug } from "./lib/slug"

interface SidebarProps {
	path: string
	user: User
	onLoggedOut: () => void
}

// The persistent navigation column (Linear-style sidebar). Rendered both as a
// fixed desktop column and inside the mobile drawer — the content is the same.
//
// Structure (top to bottom):
//   - Brand (logo + wordmark), linking home
//   - Databases   → Databases page (CRUD)
//   - APIs        → APIs page (CRUD)
//   - Dashboards  → each dashboard listed inline, clickable to view, plus
//                   a "New dashboard" action.
//   - Scripts     → each script listed inline (with a marker when its last
//                   run failed), plus a "New script" action.
//   - Email + logout, pinned to the bottom
//
// `path` is the current route pathname; the nav row whose href matches the
// current section gets an active highlight.
export function Sidebar({ path, user, onLoggedOut }: SidebarProps) {
	const [dashboards, setDashboards] = useState<Dashboard[]>([])
	const [loaded, setLoaded] = useState(false)
	const [scripts, setScripts] = useState<Script[]>([])
	const [scriptsLoaded, setScriptsLoaded] = useState(false)
	const [loggingOut, setLoggingOut] = useState(false)

	useEffect(() => {
		let cancelled = false
		listDashboards()
			.then((qs) => {
				if (cancelled) return
				setDashboards(qs)
				setLoaded(true)
			})
			.catch(() => {
				if (cancelled) return
				setLoaded(true)
			})
		listScripts()
			.then((ss) => {
				if (cancelled) return
				setScripts(ss)
				setScriptsLoaded(true)
			})
			.catch(() => {
				if (cancelled) return
				setScriptsLoaded(true)
			})
		return () => {
			cancelled = true
		}
	}, [])

	async function handleLogout() {
		setLoggingOut(true)
		try {
			await logout()
		} finally {
			// Log the user out client-side even if the request failed — an
			// already-dead session shouldn't strand the user on the page.
			onLoggedOut()
		}
	}

	return (
		<nav class="vstack h-100" style={{ minWidth: 0 }}>
			{/* Brand pinned to the top */}
			<a
				class="d-flex align-items-center gap-2 text-decoration-none p-3 pb-2"
				href="/"
			>
				<img src="/static/brand/logo.svg" alt="" width="30" height="30" />
				<span class="fs-4 fw-bold">DashQL</span>
			</a>

			{/* Primary navigation — the only thing that scrolls in the sidebar */}
			<div
				class="vstack gap-3 p-3 pt-2 flex-fill overflow-auto"
				style={{ minHeight: 0 }}
			>
				<SidebarLink
					href="/databases"
					icon="bi-database"
					active={path === "/" || path.startsWith("/databases")}
				>
					Databases
				</SidebarLink>

				<SidebarLink
					href="/apis"
					icon="bi-hdd-network"
					active={path.startsWith("/apis")}
				>
					APIs
				</SidebarLink>

				{/* Dashboards listed inline. flex-shrink-0 keeps this section at natural height so the scroll container shows a scrollbar instead of compressing the dashboard rows. */}
				<div class="vstack gap-1 mt-2 flex-shrink-0">
					<div class="d-flex align-items-center">
						<span class="small text-uppercase text-body-secondary me-1">
							Dashboards
						</span>
						<span class="flex-grow-1" />
						<LinkButton href="/d/new" label="New dashboard" />
					</div>
					{!loaded ? (
						<span class="small text-body-tertiary ps-2">Loading…</span>
					) : dashboards.length === 0 ? (
						<p class="small text-body-tertiary ps-2 mb-0">No dashboards yet.</p>
					) : (
						dashboards.map((q) => {
							const active =
								path === `/d/${q.id}` || path.startsWith(`/d/${q.id}/`)
							return (
								<a
									key={q.id}
									class={`nav-link py-1 ps-2 text-truncate rounded${
										active ? " bg-primary-subtle text-primary-emphasis" : ""
									}`}
									href={`/d/${q.id}/${titleSlug(q.title)}`}
								>
									<i class="bi bi-table me-2" />
									{q.title}
								</a>
							)
						})
					)}
				</div>

				{/* Scripts listed inline, same shape as dashboards. The heading
				    links to the index page; a failed last run gets a red mark so
				    a broken script is visible without opening it. */}
				<div class="vstack gap-1 mt-2 flex-shrink-0">
					<div class="d-flex align-items-center">
						<a
							class="small text-uppercase text-body-secondary text-decoration-none me-1"
							href="/scripts"
						>
							Scripts
						</a>
						<span class="flex-grow-1" />
						<LinkButton href="/scripts/new" label="New script" />
					</div>
					{!scriptsLoaded ? (
						<span class="small text-body-tertiary ps-2">Loading…</span>
					) : scripts.length === 0 ? (
						<p class="small text-body-tertiary ps-2 mb-0">No scripts yet.</p>
					) : (
						scripts.map((sc) => {
							const active =
								path === `/scripts/${sc.id}` ||
								path.startsWith(`/scripts/${sc.id}/`)
							return (
								<a
									key={sc.id}
									class={`nav-link py-1 ps-2 rounded d-flex align-items-center${
										active ? " bg-primary-subtle text-primary-emphasis" : ""
									}${sc.enabled ? "" : " text-body-tertiary"}`}
									href={`/scripts/${sc.id}`}
								>
									<i class="bi bi-code-slash me-2" />
									<span class="text-truncate">{sc.title}</span>
									{sc.lastRun?.status === "error" && (
										<i
											class="bi bi-x-circle-fill text-danger ms-auto ps-2"
											title="Last run failed"
										/>
									)}
								</a>
							)
						})
					)}
				</div>
			</div>

			{/* Account + logout pinned to the bottom */}
			<div class="d-flex flex-wrap align-items-center justify-content-between gap-2 border-top p-3">
				<a
					class="small text-body-secondary text-truncate text-decoration-none"
					style={{ minWidth: 0 }}
					href="/account"
					title="Account settings"
				>
					<i class="bi bi-person-gear" />
					{user.email}
				</a>
				<button
					type="button"
					class="btn small btn-outline-secondary"
					onClick={handleLogout}
					disabled={loggingOut}
				>
					<i class="bi bi-door-closed" />
					Logout
				</button>
			</div>
		</nav>
	)
}

// A nav row. Rows are simple <a href>s per AGENTS.md. Styling is plain
// Bootstrap utilities: the active row gets a subtle primary background tint
// (`bg-primary-subtle`) plus primary text/icon (`text-primary`) — adaptive to
// light/dark — instead of a custom CSS class or bold weight.
function SidebarLink({
	href,
	icon,
	active,
	children,
}: {
	href: string
	icon: string
	active: boolean
	children: ComponentChildren
}) {
	return (
		<a
			class={`nav-link p-1 rounded flex-shrink-0${
				active ? " active bg-primary-subtle text-primary" : ""
			}`}
			href={href}
		>
			<i
				class={`bi ${icon} me-2 ${active ? "text-primary" : "text-body-tertiary"}`}
			/>
			{children}
		</a>
	)
}

// A small icon-only "+" link for creating a dashboard inline.
function LinkButton({ href, label }: { href: string; label: string }) {
	return (
		<a class="nav-link p-0 text-body-tertiary" href={href} aria-label={label}>
			<i class="bi bi-plus-lg" />
		</a>
	)
}
