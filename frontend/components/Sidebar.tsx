import type { ComponentChildren } from "preact"
import { useEffect, useState } from "preact/hooks"
import type { Api, Dashboard, Script, User } from "../types"
import { listApis, listDashboards, listScripts, logout } from "./lib/api"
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
//   - Dashboards  → each dashboard listed inline (SidebarSection), clickable
//                   to view, plus a "New dashboard" action.
//   - Scripts     → each script listed inline (SidebarSection, with a marker
//                   when its last run failed), plus a "New script" action.
//   - APIs        → each API listed inline (SidebarSection, with a marker
//                   when it has no key yet), plus a "New API" action.
//   - Email + logout, pinned to the bottom
//
// Dashboards, Scripts and APIs all follow the same shape — a heading (linking
// to the section's list page, where one exists), a "new" action, and the
// items themselves — via the shared SidebarSection/SidebarItem below. Only
// Databases stays a single top-level link: there's no per-database page worth
// surfacing inline.
//
// `path` is the current route pathname; the nav row whose href matches the
// current section gets an active highlight.
export function Sidebar({ path, user, onLoggedOut }: SidebarProps) {
	const [dashboards, setDashboards] = useState<Dashboard[]>([])
	const [loaded, setLoaded] = useState(false)
	const [scripts, setScripts] = useState<Script[]>([])
	const [scriptsLoaded, setScriptsLoaded] = useState(false)
	const [apis, setApis] = useState<Api[]>([])
	const [apisLoaded, setApisLoaded] = useState(false)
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
		listApis()
			.then((as) => {
				if (cancelled) return
				setApis(as)
				setApisLoaded(true)
			})
			.catch(() => {
				if (cancelled) return
				setApisLoaded(true)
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

				{/* Dashboards, Scripts and APIs each get the same inline-list
				    treatment via SidebarSection. flex-shrink-0 (inside
				    SidebarSection) keeps every section at natural height so the
				    scroll container shows a scrollbar instead of compressing rows. */}
				<SidebarSection
					title="Dashboards"
					newHref="/d/new"
					newLabel="New dashboard"
					loaded={loaded}
					emptyText="No dashboards yet."
					items={dashboards.map((q) => ({
						key: q.id,
						href: `/d/${q.id}/${titleSlug(q.title)}`,
						icon: "bi-table",
						label: q.title,
						active: path === `/d/${q.id}` || path.startsWith(`/d/${q.id}/`),
					}))}
				/>

				<SidebarSection
					title="Scripts"
					titleHref="/scripts"
					newHref="/scripts/new"
					newLabel="New script"
					loaded={scriptsLoaded}
					emptyText="No scripts yet."
					items={scripts.map((sc) => ({
						key: sc.id,
						href: `/scripts/${sc.id}`,
						icon: "bi-code-slash",
						label: sc.title,
						active:
							path === `/scripts/${sc.id}` ||
							path.startsWith(`/scripts/${sc.id}/`),
						muted: !sc.enabled,
						trailing: sc.lastRun?.status === "error" && (
							<i
								class="bi bi-x-circle-fill text-danger ms-auto ps-2"
								title="Last run failed"
							/>
						),
					}))}
				/>

				<SidebarSection
					title="APIs"
					titleHref="/apis"
					newHref="/apis/new"
					newLabel="New API"
					loaded={apisLoaded}
					emptyText="No APIs yet."
					items={apis.map((a) => ({
						key: a.id,
						href: `/apis/${a.id}`,
						icon: "bi-hdd-network",
						label: a.title,
						active:
							path === `/apis/${a.id}` || path.startsWith(`/apis/${a.id}/`),
						trailing: !a.hasApiKey && (
							<i
								class="bi bi-exclamation-triangle-fill text-warning ms-auto ps-2"
								title="No API key"
							/>
						),
					}))}
				/>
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

// A small icon-only "+" link for creating an item inline.
function LinkButton({ href, label }: { href: string; label: string }) {
	return (
		<a class="nav-link p-0 text-body-tertiary" href={href} aria-label={label}>
			<i class="bi bi-plus-lg" />
		</a>
	)
}

interface SidebarItem {
	key: string | number
	href: string
	icon: string
	label: string
	active: boolean
	// Dims the row (e.g. a disabled script).
	muted?: boolean
	// Rendered after the label, pushed to the row's end (e.g. a failed-run or
	// missing-key marker). Falsy values (from an inline `cond && <i .../>`)
	// render nothing.
	trailing?: ComponentChildren
}

// One collapsible-free section of the sidebar's inline item lists: a heading
// (optionally itself a link to the section's list page — omitted where none
// exists, as for Dashboards), a "new" action, and the items themselves once
// loaded. Dashboards, Scripts and APIs all render through this — see the
// Sidebar doc comment above for why Databases doesn't.
function SidebarSection({
	title,
	titleHref,
	newHref,
	newLabel,
	loaded,
	emptyText,
	items,
}: {
	title: string
	titleHref?: string
	newHref: string
	newLabel: string
	loaded: boolean
	emptyText: string
	items: SidebarItem[]
}) {
	return (
		<div class="vstack gap-1 mt-2 flex-shrink-0">
			<div class="d-flex align-items-center">
				{titleHref ? (
					<a
						class="small text-uppercase text-body-secondary text-decoration-none me-1"
						href={titleHref}
					>
						{title}
					</a>
				) : (
					<span class="small text-uppercase text-body-secondary me-1">
						{title}
					</span>
				)}
				<span class="flex-grow-1" />
				<LinkButton href={newHref} label={newLabel} />
			</div>
			{!loaded ? (
				<span class="small text-body-tertiary ps-2">Loading…</span>
			) : items.length === 0 ? (
				<p class="small text-body-tertiary ps-2 mb-0">{emptyText}</p>
			) : (
				items.map((item) => (
					<a
						key={item.key}
						class={`nav-link py-1 ps-2 rounded d-flex align-items-center${
							item.active ? " bg-primary-subtle text-primary-emphasis" : ""
						}${item.muted ? " text-body-tertiary" : ""}`}
						href={item.href}
					>
						<i class={`bi ${item.icon} me-2`} />
						<span class="text-truncate">{item.label}</span>
						{item.trailing}
					</a>
				))
			)}
		</div>
	)
}
