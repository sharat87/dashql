import type { ComponentChildren } from "preact"
import { useEffect, useState } from "preact/hooks"
import type { Dashboard, User } from "../types"
import { listDashboards, logout } from "./lib/api"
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
//   - Email + logout, pinned to the bottom
//
// `path` is the current route pathname; the nav row whose href matches the
// current section gets an active highlight.
export function Sidebar({ path, user, onLoggedOut }: SidebarProps) {
	const [dashboards, setDashboards] = useState<Dashboard[]>([])
	const [loaded, setLoaded] = useState(false)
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

				{/* Dashboards listed inline */}
				<div class="vstack gap-1 mt-2" style={{ minHeight: 0 }}>
					<div class="d-flex align-items-center">
						<span class="sidebar-label small text-uppercase text-body-secondary me-1">
							Dashboards
						</span>
						<span class="flex-grow-1" />
						<LinkButton href="/dashboards/new" label="New dashboard" />
					</div>
					{!loaded ? (
						<span class="small text-body-tertiary ps-2">Loading…</span>
					) : dashboards.length === 0 ? (
						<p class="small text-body-tertiary ps-2 mb-0">No dashboards yet.</p>
					) : (
						dashboards.map((q) => {
							const active =
								path === `/dashboards/${q.id}` ||
								path.startsWith(`/dashboards/${q.id}/`)
							return (
								<a
									key={q.id}
									class={`nav-link py-1 ps-2 text-truncate rounded${
										active ? " active bg-primary-subtle text-primary" : ""
									}`}
									href={`/dashboards/${q.id}/${titleSlug(q.title)}`}
								>
									<i
										class={`bi bi-bar-chart me-2 ${
											active ? "text-primary" : "text-body-tertiary"
										}`}
									/>
									{q.title}
								</a>
							)
						})
					)}
				</div>
			</div>

			{/* Account + logout pinned to the bottom */}
			<div class="vstack flex-grow-0 gap-2 border-top p-3">
				<a
					class="small text-body-secondary text-truncate text-decoration-none"
					style={{ minWidth: 0 }}
					href="/account"
					title="Account settings"
				>
					<i class="bi bi-person-gear me-1" />
					{user.email}
				</a>
				<button
					type="button"
					class="btn btn-sm btn-outline-secondary d-block w-100"
					onClick={handleLogout}
					disabled={loggingOut}
				>
					<i class="bi bi-door-closed me-1" />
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
			class={`nav-link p-1 rounded${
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
