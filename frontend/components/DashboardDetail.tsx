import { useEffect, useRef, useState } from "preact/hooks"
import type { Dashboard } from "../types"
import { DashboardSidebar } from "./DashboardSidebar"
import { DashboardView, useDashboardRun } from "./DashboardView"
import {
	EditToggle,
	NewEntityNotice,
	SidebarPage,
	useConfirmDiscard,
} from "./EditSidebar"
import {
	CHANGED_EVENT,
	dashboardAction,
	exportDashboard,
	getDashboard,
	runDashboard,
} from "./lib/api"
import { titleSlug } from "./lib/slug"
import { usePageTitle } from "./lib/title"

// A dashboard's routes: /d/{id}/{title-slug} is the view, and /edit on the end
// is the same view with the sidebar (agent, schema, form) open beside it. The
// id is the key; the slug is presentational.
export function detailRoute(id: number, title: string): string {
	return `/d/${id}/${titleSlug(title)}`
}

export function editRoute(id: number, title: string): string {
	return `/d/${id}/${titleSlug(title)}/edit`
}

interface DashboardDetailProps {
	// Absent on /d/new, where there is nothing to view yet.
	id?: string
	// Whether the sidebar is open: the URL says so (/edit), so a plain link to
	// a dashboard always opens it clean.
	editing: boolean
}

// The dashboard page: the live, saved dashboard, and — while editing — the
// sidebar beside it (EditSidebar.tsx has the shape). The row is reloaded on
// every CHANGED_EVENT (an agent turn, a save from the Form tab) and the view
// shows the new version; it stays mounted when the sidebar opens or closes,
// so param values survive. What the view shows — the applied params, each
// table's sort and page — is also in the URL (see useDashboardRun), so a
// reload or a shared link shows the same thing.
export function DashboardDetail({ id, editing }: DashboardDetailProps) {
	const [dashboard, setDashboard] = useState<Dashboard | null>(null)
	const [loading, setLoading] = useState(id !== undefined)
	const [error, setError] = useState("")
	const [version, setVersion] = useState(0)
	const [setFormDirty, confirmClose] = useConfirmDiscard()
	usePageTitle(id === undefined ? "New dashboard" : (dashboard?.title ?? null))

	useEffect(() => {
		const bump = () => setVersion((v) => v + 1)
		window.addEventListener(CHANGED_EVENT, bump)
		return () => window.removeEventListener(CHANGED_EVENT, bump)
	}, [])

	useEffect(() => {
		if (id === undefined) return
		let cancelled = false
		getDashboard(id)
			.then((d) => {
				if (cancelled) return
				setDashboard(d)
				setError("")
				setLoading(false)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(
					err instanceof Error ? err.message : "Failed to load dashboard",
				)
				setLoading(false)
			})
		return () => {
			cancelled = true
		}
	}, [id, version])

	if (loading) {
		return (
			<div class="h-100 d-flex align-items-center justify-content-center bg-body">
				<div class="spinner-border text-primary" role="status" />
			</div>
		)
	}

	if (id !== undefined && !dashboard) {
		return (
			<div class="h-100 overflow-auto">
				<div class="container py-5 vstack gap-3">
					<div class="alert alert-danger py-2 mb-0">{error}</div>
					<a
						role="button"
						class="btn-outline-secondary align-self-start"
						href="/dashboards"
					>
						<i class="bi bi-arrow-left" />
						Back to dashboards
					</a>
				</div>
			</div>
		)
	}

	return (
		<SidebarPage
			editing={editing}
			closeHref={
				dashboard ? detailRoute(dashboard.id, dashboard.title) : "/dashboards"
			}
			onClose={confirmClose}
			main={
				<>
					{error && <div class="alert alert-danger py-2 m-3 mb-0">{error}</div>}
					{dashboard ? (
						<LiveDashboard
							dashboard={dashboard}
							editing={editing}
							onClose={confirmClose}
						/>
					) : (
						<NewEntityNotice title="New dashboard">
							Tell the agent what this dashboard should show, or write it in the
							Form tab. It appears here once it's saved.
						</NewEntityNotice>
					)}
				</>
			}
			sidebar={
				<DashboardSidebar dashboard={dashboard} onDirty={setFormDirty} />
			}
		/>
	)
}

// The live dashboard: a fixed header + parameter form on top and a scrolling
// pane of widgets beneath (the shared DashboardView), run against the saved
// dashboard. A reload that changed the row reruns every table from its first
// page.
function LiveDashboard({
	dashboard,
	editing,
	onClose,
}: {
	dashboard: Dashboard
	editing: boolean
	onClose: (e: Event) => void
}) {
	const params = dashboard.params ?? []
	const widgets = dashboard.widgets ?? []
	const run = useDashboardRun(params)
	const { setValues } = run

	// Params a new version declares start at their default; values already
	// set are kept.
	useEffect(() => {
		setValues((prev) => {
			let next = prev
			for (const p of params) {
				if (!(p.name in prev)) {
					next = { ...next, [p.name]: p.type === "bool" ? "false" : "" }
				}
			}
			return next
		})
	}, [params])

	const shownVersion = useRef(dashboard.updatedAt)
	useEffect(() => {
		if (dashboard.updatedAt === shownVersion.current) return
		shownVersion.current = dashboard.updatedAt
		run.restart()
	}, [dashboard.updatedAt])

	return (
		<DashboardView
			run={run}
			params={params}
			widgets={widgets}
			runWidget={(widget, opts, body) =>
				runDashboard(dashboard.id, {
					widget,
					params: body,
					sort: opts.sort,
					limit: opts.limit,
					offset: opts.offset,
				})
			}
			actOnWidget={(widget, action, rows) =>
				dashboardAction(dashboard.id, { widget, action, rows })
			}
			exportWidget={(widget, sort, body) =>
				exportDashboard(dashboard.id, { widget, params: body, sort })
			}
			title={dashboard.title}
			header={
				<header class="vstack flex-grow-0 gap-1 m-3">
					<div class="hstack flex-wrap gap-2">
						<h1 class="h3 mb-0">{dashboard.title}</h1>
						<span class="flex-grow-1" />
						<div class="hstack gap-2 d-print-none">
							<button
								type="button"
								class="btn btn-outline-primary small"
								disabled={run.running}
								onClick={run.refresh}
							>
								<i class="bi bi-arrow-clockwise" />
								{run.running ? "Refreshing…" : "Refresh"}
							</button>
							<button
								type="button"
								class="btn btn-outline-secondary small"
								onClick={() => window.print()}
							>
								<i class="bi bi-printer" />
								Print
							</button>
							<EditToggle
								editing={editing}
								viewHref={detailRoute(dashboard.id, dashboard.title)}
								editHref={editRoute(dashboard.id, dashboard.title)}
								onClose={onClose}
							/>
						</div>
					</div>
					{dashboard.description && (
						<p class="text-body-secondary mb-0 text-break">
							{dashboard.description}
						</p>
					)}
				</header>
			}
			notice={
				widgets.length === 0 ? (
					<p class="text-body-secondary px-3 mb-0">
						This dashboard has no widgets.
					</p>
				) : null
			}
		/>
	)
}
