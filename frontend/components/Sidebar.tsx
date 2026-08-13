import type { ComponentChildren } from "preact"
import { useEffect, useState } from "preact/hooks"
import type { Query } from "../types"
import { listQueries } from "./lib/api"
import { titleSlug } from "./lib/slug"

// The persistent navigation column (Linear-style sidebar). Rendered both as a
// fixed desktop column and inside the mobile drawer — the content is the same.
//
// Structure:
//   - Databases   → Databases page (CRUD)
//   - APIs        → APIs page (CRUD)
//   - Dashboards  → each select query listed inline, clickable to view, plus
//                   a "New dashboard" action.
//
// `path` is the current route pathname; the nav row whose href matches the
// current section gets an active highlight.
export function Sidebar({ path }: { path: string }) {
	const [dashboards, setDashboards] = useState<Query[]>([])
	const [loaded, setLoaded] = useState(false)

	useEffect(() => {
		let cancelled = false
		listQueries("select")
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

	return (
		<nav class="vstack gap-3 p-3 h-100" style={{ minWidth: 0 }}>
			{/* Primary navigation */}
			<div class="vstack gap-1">
				<span class="sidebar-label small text-uppercase text-body-tertiary">
					Workspace
				</span>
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
			</div>

			{/* Dashboards listed inline */}
			<div
				class="vstack gap-1 flex-fill overflow-auto"
				style={{ minHeight: 0 }}
			>
				<div class="d-flex align-items-center">
					<span class="sidebar-label small text-uppercase text-body-tertiary me-1">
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
					<>
						{dashboards.map((q) => (
							<a
								key={q.id}
								class={`sidebar-link nav-link py-1 ps-2 text-truncate${
									path === `/dashboards/${q.id}` ||
									path.startsWith(`/dashboards/${q.id}/`)
										? " active"
										: ""
								}`}
								href={`/dashboards/${q.id}/${titleSlug(q.title)}`}
							>
								<i class="bi bi-bar-chart me-2 text-body-tertiary" />
								{q.title}
							</a>
						))}
						<span class="flex-grow-1" />
					</>
				)}
			</div>

			<div class="small text-body-tertiary">
				<a class="nav-link p-0" href="/databases/new">
					<i class="bi bi-plus-circle me-2" />
					Add database
				</a>
			</div>
		</nav>
	)
}

// A nav row. Rows are simple <a href>s per AGENTS.md; when `active`, the
// `.sidebar-link.active` highlight paints the current section.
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
			class={`sidebar-link nav-link py-1${active ? " active" : ""}`}
			href={href}
		>
			<i class={`bi ${icon} me-2`} />
			{children}
		</a>
	)
}

// A small icon-only "+" link for creating a dashboard inline.
function LinkButton({ href, label }: { href: string; label: string }) {
	return (
		<a class="nav-link p-0 text-body-secondary" href={href} aria-label={label}>
			<i class="bi bi-plus-lg" />
		</a>
	)
}
