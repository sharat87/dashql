import { useEffect, useRef } from "preact/hooks"
import type { Dashboard } from "../types"
import { DashboardSidebar } from "./DashboardSidebar"
import { DashboardView, defaultValues, useDashboardRun } from "./DashboardView"
import {
	EditToggle,
	EntityLoadError,
	EntityLoading,
	NewEntityNotice,
	SidebarPage,
	StaleNotice,
	useConfirmDiscard,
} from "./EditSidebar"
import { getDashboard } from "./lib/api"
import { detailRoute, editRoute } from "./lib/slug"
import { usePageTitle } from "./lib/title"
import { useLoad } from "./lib/useLoad"

interface DashboardDetailProps {
	// Absent on /d/new, where there is nothing to view yet.
	id?: number
	// Whether the sidebar is open: the URL says so (/edit), so a plain link to
	// a dashboard always opens it clean.
	editing: boolean
}

// The dashboard page: the live, saved dashboard, and — while editing — the
// sidebar beside it (EditSidebar.tsx has the shape). The row is reloaded on
// every CHANGED_EVENT (an agent turn, a save from the Form tab — useLoad) and the view
// shows the new version — or, when the row is the same, re-runs its tables
// as they stand, since a turn may have changed the data instead (`loads`).
// It stays mounted when the sidebar opens or closes,
// so param values survive. What the view shows — the applied params, each
// table's sort and page — is also in the URL (see useDashboardRun), so a
// reload or a shared link shows the same thing.
export function DashboardDetail({ id, editing }: DashboardDetailProps) {
	const {
		data: dashboard,
		loaded,
		error,
		stale,
		loads,
	} = useLoad(
		id === undefined ? null : () => getDashboard(id),
		"Failed to load dashboard",
		id ?? "",
	)
	const [setFormDirty, confirmClose] = useConfirmDiscard()
	usePageTitle(id === undefined ? "New dashboard" : (dashboard?.title ?? null))

	if (!loaded) return <EntityLoading />

	if (id !== undefined && !dashboard) {
		return (
			<EntityLoadError
				error={error}
				backHref="/dashboards"
				backLabel="Back to dashboards"
			/>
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
					<StaleNotice stale={stale} class="m-3" />
					{dashboard ? (
						<LiveDashboard
							dashboard={dashboard}
							loads={loads}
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
// page; one that did not reruns each as it stands (same params, sort and
// page), which is how data an agent turn changed reaches the screen.
function LiveDashboard({
	dashboard,
	loads,
	editing,
	onClose,
}: {
	dashboard: Dashboard
	loads: number
	editing: boolean
	onClose: (e: Event) => void
}) {
	const params = dashboard.params ?? []
	const run = useDashboardRun(params)
	const { setValues } = run

	// Params a new version declares start at their default; values already
	// set are kept.
	useEffect(() => {
		setValues((prev) =>
			params.every((p) => p.name in prev)
				? prev
				: { ...defaultValues(params), ...prev },
		)
	}, [params])

	const shown = useRef({ loads, updatedAt: dashboard.updatedAt })
	useEffect(() => {
		if (loads === shown.current.loads) return
		const changed = dashboard.updatedAt !== shown.current.updatedAt
		shown.current = { loads, updatedAt: dashboard.updatedAt }
		if (changed) run.restart()
		else run.refresh()
	}, [loads])

	return (
		<DashboardView
			dashboard={dashboard}
			run={run}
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
		/>
	)
}
