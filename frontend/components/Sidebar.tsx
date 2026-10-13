import type { ComponentChildren } from "preact"
import { useEffect, useState } from "preact/hooks"
import type { AgentThread, ThreadFocus, User } from "../types"
import {
	CHANGED_EVENT,
	listApis,
	listDashboards,
	listScripts,
	logout,
} from "./lib/api"
import { titleSlug } from "./lib/slug"

interface SidebarProps {
	path: string
	user: User
	onLoggedOut: () => void
	// The agent's threads with a turn running (useAgentWatch).
	agentRunning: AgentThread[]
}

// The persistent navigation column (Linear-style sidebar). Rendered both as a
// fixed desktop column and inside the mobile drawer — the content is the same.
//
// Structure (top to bottom):
//   - Brand (logo + wordmark), linking home
//   - Agent       → the agent's threads (one assistant for everything),
//                   with a spinner while any turn is running
//   - Databases   → Databases page (CRUD)
//   - Connections → Connections page (named credentials for code)
//   - Dashboards  → each dashboard listed inline (SidebarSection), clickable
//                   to view, plus a "New dashboard" action. An item the
//                   agent is working on (a running turn's focus) spins,
//                   here and under Scripts and APIs.
//   - Scripts     → each script listed inline (SidebarSection, with a marker
//                   when its last run failed), plus a "New script" action.
//   - APIs        → each API listed inline (SidebarSection, with a marker
//                   when it has no key yet), plus a "New API" action.
//   - Email + logout, pinned to the bottom
//
// Dashboards, Scripts and APIs all follow the same shape — a heading (a link
// to the section's list page), a "new" action, and the items themselves — via
// the shared SidebarSection/SidebarItem below. Databases and Connections stay single
// top-level links: neither has a per-item page worth surfacing inline.
//
// `path` is the current route pathname; the nav row whose href matches the
// current section gets an active highlight.
export function Sidebar({
	path,
	user,
	onLoggedOut,
	agentRunning,
}: SidebarProps) {
	const dashboards = useList(listDashboards)
	const scripts = useList(listScripts)
	const apis = useList(listApis)
	const [loggingOut, setLoggingOut] = useState(false)
	// Whether a running turn's thread was opened from this entity's page.
	const working = (kind: ThreadFocus["kind"], id: number) =>
		agentRunning.some((t) => t.focusKind === kind && t.focusId === id)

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
					href="/agent"
					icon="bi-stars"
					active={path === "/agent" || path.startsWith("/agent/")}
				>
					Agent
					{agentRunning.length > 0 && (
						<span
							class="spinner-border spinner-border-sm text-primary ms-2"
							role="status"
							title={`${agentRunning.length} running`}
						/>
					)}
				</SidebarLink>

				<SidebarLink
					href="/databases"
					icon="bi-database"
					active={path.startsWith("/databases")}
				>
					Databases
				</SidebarLink>

				<SidebarLink
					href="/connections"
					icon="bi-plug"
					active={path.startsWith("/connections")}
				>
					Connections
				</SidebarLink>

				{/* Dashboards, Scripts and APIs each get the same inline-list
				    treatment via SidebarSection. flex-shrink-0 (inside
				    SidebarSection) keeps every section at natural height so the
				    scroll container shows a scrollbar instead of compressing rows. */}
				<SidebarSection
					title="Dashboards"
					titleHref="/dashboards"
					titleActive={path === "/dashboards"}
					newHref="/d/new"
					newLabel="New dashboard"
					loaded={dashboards.loaded}
					emptyText="No dashboards yet."
					items={dashboards.items.map((q) => ({
						key: q.id,
						href: `/d/${q.id}/${titleSlug(q.title)}`,
						icon: "bi-table",
						label: q.title,
						active: path === `/d/${q.id}` || path.startsWith(`/d/${q.id}/`),
						working: working("dashboard", q.id),
					}))}
				/>

				<SidebarSection
					title="Scripts"
					titleHref="/scripts"
					titleActive={path === "/scripts"}
					newHref="/scripts/new"
					newLabel="New script"
					loaded={scripts.loaded}
					emptyText="No scripts yet."
					items={scripts.items.map((sc) => ({
						key: sc.id,
						href: `/scripts/${sc.id}`,
						icon: "bi-code-slash",
						label: sc.title,
						active:
							path === `/scripts/${sc.id}` ||
							path.startsWith(`/scripts/${sc.id}/`),
						muted: !sc.enabled,
						working: working("script", sc.id),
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
					titleActive={path === "/apis"}
					newHref="/apis/new"
					newLabel="New API"
					loaded={apis.loaded}
					emptyText="No APIs yet."
					items={apis.items.map((a) => ({
						key: a.id,
						href: `/apis/${a.id}`,
						icon: "bi-hdd-network",
						label: a.title,
						active:
							path === `/apis/${a.id}` || path.startsWith(`/apis/${a.id}/`),
						working: working("api", a.id),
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

// Fetches a list for one of the sidebar sections: on mount, and again
// whenever the app announces a change (an agent turn that may have created,
// renamed or deleted things). A failed fetch leaves the list empty but still
// marks it loaded, so the section shows its empty text rather than
// "Loading…" forever — the sidebar is navigation, not the place to surface
// an error (the list pages do that).
function useList<T>(fetch: () => Promise<T[]>) {
	const [items, setItems] = useState<T[]>([])
	const [loaded, setLoaded] = useState(false)
	const [version, setVersion] = useState(0)
	useEffect(() => {
		const bump = () => setVersion((v) => v + 1)
		window.addEventListener(CHANGED_EVENT, bump)
		return () => window.removeEventListener(CHANGED_EVENT, bump)
	}, [])
	useEffect(() => {
		let cancelled = false
		fetch()
			.then((xs) => {
				if (cancelled) return
				setItems(xs)
				setLoaded(true)
			})
			.catch(() => {
				if (cancelled) return
				setLoaded(true)
			})
		return () => {
			cancelled = true
		}
	}, [fetch, version])
	return { items, loaded }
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
	// The agent is at work on it: a spinner takes the trailing marker's
	// place until the turn ends.
	working?: boolean
	// Rendered after the label, pushed to the row's end (e.g. a failed-run or
	// missing-key marker). Falsy values (from an inline `cond && <i .../>`)
	// render nothing.
	trailing?: ComponentChildren
}

// One of the sidebar's inline item lists: a heading (itself a link to the
// section's list page, carrying a chevron so it reads as clickable), a "new"
// action, and the items themselves once loaded. Dashboards, Scripts and APIs
// all render through this — see the Sidebar doc comment above for why
// Databases doesn't.
function SidebarSection({
	title,
	titleHref,
	titleActive,
	newHref,
	newLabel,
	loaded,
	emptyText,
	items,
}: {
	title: string
	titleHref: string
	titleActive: boolean
	newHref: string
	newLabel: string
	loaded: boolean
	emptyText: string
	items: SidebarItem[]
}) {
	return (
		<div class="vstack gap-1 mt-2 flex-shrink-0">
			<div class="d-flex align-items-center">
				<a
					class={`sidebar-section-link small text-uppercase d-inline-flex align-items-center gap-1 me-1${
						titleActive ? " active" : ""
					}`}
					href={titleHref}
					title={`All ${title.toLowerCase()}`}
				>
					{title}
					<i class="bi bi-chevron-right" />
				</a>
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
						{item.working ? (
							<span
								class="spinner-border spinner-border-sm text-primary ms-auto flex-shrink-0"
								role="status"
								title="The agent is working on this"
							/>
						) : (
							item.trailing
						)}
					</a>
				))
			)}
		</div>
	)
}
