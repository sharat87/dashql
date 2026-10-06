import { useEffect, useState } from "preact/hooks"
import type { Dashboard } from "../types"
import { dashboardAction, getDashboard, runDashboard } from "./lib/api"
import { titleSlug } from "./lib/slug"
import { DashboardView, useDashboardRun } from "./DashboardView"

interface DashboardDetailProps {
	id: string
}

// Renders a single dashboard as a live view: a header + parameter form on
// top, and a scrolling pane of widgets beneath — the controls never scroll
// out from under the fingers (AGENTS.md).
export function DashboardDetail({ id }: DashboardDetailProps) {
	const [dashboard, setDashboard] = useState<Dashboard | null>(null)
	const [loading, setLoading] = useState(true)
	const [error, setError] = useState("")

	useEffect(() => {
		let cancelled = false
		setDashboard(null)
		setLoading(true)
		setError("")
		getDashboard(id)
			.then((d) => {
				if (cancelled) return
				setDashboard(d)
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
	}, [id])

	if (loading) {
		return (
			<div class="h-100 d-flex align-items-center justify-content-center bg-body">
				<div class="spinner-border text-primary" role="status" />
			</div>
		)
	}

	if (error || !dashboard) {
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

	return <LiveDashboard dashboard={dashboard} />
}

// The live dashboard: a fixed header + parameter form on top and a scrolling
// pane of widgets beneath (the shared DashboardView), run against the saved
// dashboard.
function LiveDashboard({ dashboard }: { dashboard: Dashboard }) {
	const params = dashboard.params ?? []
	const widgets = dashboard.widgets ?? []
	const run = useDashboardRun(params)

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
				<Header
					dashboard={dashboard}
					onRefresh={run.refresh}
					running={run.running}
				/>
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

function Header({
	dashboard,
	onRefresh,
	running,
}: {
	dashboard: Dashboard
	onRefresh: () => void
	running: boolean
}) {
	return (
		<header class="vstack flex-grow-0 gap-1 m-3">
			<div class="hstack flex-wrap gap-2">
				<h1 class="h3 mb-0">{dashboard.title}</h1>
				<span class="flex-grow-1" />
				<button
					type="button"
					class="btn btn-outline-primary small"
					disabled={running}
					onClick={onRefresh}
				>
					<i class="bi bi-arrow-clockwise" />
					{running ? "Refreshing…" : "Refresh"}
				</button>
				<a
					role="button"
					class="btn-outline-secondary small"
					href={`/d/${dashboard.id}/${titleSlug(dashboard.title)}/edit`}
				>
					<i class="bi bi-pencil" />
					Edit
				</a>
			</div>
			{dashboard.description && (
				<p class="text-body-secondary mb-0 text-break">
					{dashboard.description}
				</p>
			)}
		</header>
	)
}
