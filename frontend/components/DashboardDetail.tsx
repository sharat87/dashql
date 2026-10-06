import { useEffect, useRef, useState } from "preact/hooks"
import type { Dashboard } from "../types"
import { DashboardSidebar } from "./DashboardSidebar"
import { dashboardAction, getDashboard, runDashboard } from "./lib/api"
import { titleSlug } from "./lib/slug"
import { DashboardView, useDashboardRun } from "./DashboardView"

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
// sidebar beside it. The agent writes straight to the saved row, so there is
// no separate edit mode: after every agent turn (or a save from the Form tab)
// the row is reloaded and the view shows the new version. The view stays
// mounted when the sidebar opens or closes, so param values survive.
export function DashboardDetail({ id, editing }: DashboardDetailProps) {
	const [dashboard, setDashboard] = useState<Dashboard | null>(null)
	const [loading, setLoading] = useState(id !== undefined)
	const [error, setError] = useState("")
	const [version, setVersion] = useState(0)
	// Whether the Form tab holds unsaved edits; closing the sidebar asks first.
	const [formDirty, setFormDirty] = useState(false)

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
						href="/"
					>
						<i class="bi bi-arrow-left" />
						Back to databases
					</a>
				</div>
			</div>
		)
	}

	// Where closing the sidebar goes: the plain view, or off a create page
	// that never made anything.
	const closeHref = dashboard
		? detailRoute(dashboard.id, dashboard.title)
		: "/dashboards"
	function confirmClose(e: Event) {
		if (
			formDirty &&
			!window.confirm("Discard the unsaved changes in the Form tab?")
		) {
			e.preventDefault()
		}
	}

	return (
		<div class="h-100 overflow-auto">
			<div class="query-form-split">
				<div class="query-form-pane d-flex flex-column">
					{error && <div class="alert alert-danger py-2 m-3 mb-0">{error}</div>}
					{dashboard ? (
						<LiveDashboard
							dashboard={dashboard}
							editing={editing}
							onToggleClick={confirmClose}
						/>
					) : (
						<div class="container py-4 vstack gap-2">
							<h1 class="h3 mb-0">New dashboard</h1>
							<p class="text-body-secondary mb-0">
								Tell the agent what this dashboard should show, or write it in
								the Form tab. It appears here once it's saved.
							</p>
						</div>
					)}
				</div>

				{editing && (
					<>
						<div class="query-form-divider" aria-hidden="true" />
						<div class="query-form-pane d-flex flex-column position-relative">
							<a
								class="btn-close agent-pane-close d-block"
								href={closeHref}
								aria-label="Close the sidebar"
								title="Close the sidebar"
								onClick={confirmClose}
							/>
							<DashboardSidebar
								dashboard={dashboard}
								onChanged={() => setVersion((v) => v + 1)}
								onDirty={setFormDirty}
							/>
						</div>
					</>
				)}
			</div>
		</div>
	)
}

// The live dashboard: a fixed header + parameter form on top and a scrolling
// pane of widgets beneath (the shared DashboardView), run against the saved
// dashboard. A reload that changed the row reruns every table from its first
// page.
function LiveDashboard({
	dashboard,
	editing,
	onToggleClick,
}: {
	dashboard: Dashboard
	editing: boolean
	onToggleClick: (e: Event) => void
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
			runWidget={(index, opts, body) =>
				runDashboard(dashboard.id, {
					widget: index,
					params: body,
					sort: opts.sort,
					limit: opts.limit,
					offset: opts.offset,
				})
			}
			actOnWidget={(index, action, rows) =>
				dashboardAction(dashboard.id, { widget: index, action, rows })
			}
			header={
				<header class="vstack flex-grow-0 gap-1 m-3">
					<div class="hstack flex-wrap gap-2">
						<h1 class="h3 mb-0">{dashboard.title}</h1>
						<span class="flex-grow-1" />
						<button
							type="button"
							class="btn btn-outline-primary small"
							disabled={run.running}
							onClick={run.refresh}
						>
							<i class="bi bi-arrow-clockwise" />
							{run.running ? "Refreshing…" : "Refresh"}
						</button>
						{editing ? (
							<a
								role="button"
								class="btn-primary small"
								href={detailRoute(dashboard.id, dashboard.title)}
								onClick={onToggleClick}
							>
								<i class="bi bi-check-lg" />
								Done
							</a>
						) : (
							<a
								role="button"
								class="btn-outline-secondary small"
								href={editRoute(dashboard.id, dashboard.title)}
							>
								<i class="bi bi-pencil" />
								Edit
							</a>
						)}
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
