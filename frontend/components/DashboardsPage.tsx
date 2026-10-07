import { useEffect, useState } from "preact/hooks"
import type { Dashboard } from "../types"
import { listDashboards } from "./lib/api"
import { titleSlug } from "./lib/slug"
import { formatDateTime, relativeTime } from "./lib/time"
import { usePageTitle } from "./lib/title"

// The Dashboards page: every saved dashboard in one table, same shape as the
// Scripts and APIs pages. Rows link to the dashboard itself; creation and
// editing happen on the form pages.
//
// A dashboard names its database(s) in its code (db`Title`), and the list
// endpoint already resolves those to titles, so no separate databases fetch
// is needed here.
export function DashboardsPage() {
	usePageTitle("Dashboards")
	const [dashboards, setDashboards] = useState<Dashboard[]>([])
	const [loaded, setLoaded] = useState(false)
	const [error, setError] = useState("")

	useEffect(() => {
		let cancelled = false
		listDashboards()
			.then((ds) => {
				if (cancelled) return
				setDashboards(ds)
				setLoaded(true)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(
					err instanceof Error ? err.message : "Failed to load dashboards",
				)
				setLoaded(true)
			})
		return () => {
			cancelled = true
		}
	}, [])

	return (
		<div class="container px-4 py-4 vstack gap-3">
			<header class="d-flex flex-wrap align-items-center gap-2">
				<div class="vstack gap-1 flex-grow-1">
					<h1 class="h3 mb-0">Dashboards</h1>
					<p class="text-body-secondary mb-0 small">
						Saved JS dashboards that currently render one SQL-backed table.
					</p>
				</div>
				<a role="button" class="btn-primary small" href="/d/new">
					<i class="bi bi-plus-lg" />
					New dashboard
				</a>
			</header>

			{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}

			{!loaded ? (
				<p class="text-body-tertiary small mb-0">Loading…</p>
			) : dashboards.length === 0 ? (
				<p class="text-body-secondary mb-0">
					No dashboards yet. <a href="/d/new">Write your first dashboard</a>.
				</p>
			) : (
				<div class="table-responsive">
					<table class="table table-sm table-hover align-middle mb-0">
						<thead>
							<tr class="small text-body-secondary">
								<th scope="col">Dashboard</th>
								<th scope="col">Database</th>
								<th scope="col" class="text-nowrap">
									Updated
								</th>
							</tr>
						</thead>
						<tbody>
							{dashboards.map((d) => (
								<tr key={d.id}>
									<td>
										<a
											class="text-decoration-none fw-bold"
											href={`/d/${d.id}/${titleSlug(d.title)}`}
										>
											{d.title}
										</a>
										{d.description ? (
											<div class="small text-body-secondary text-break">
												{d.description}
											</div>
										) : null}
									</td>
									<td class="small text-body-secondary text-break">
										{d.databases.length > 0 ? (
											d.databases.join(", ")
										) : (
											<span class="text-body-tertiary">—</span>
										)}
									</td>
									<td class="small text-nowrap text-body-secondary">
										<span title={formatDateTime(d.updatedAt)}>
											{relativeTime(d.updatedAt)}
										</span>
									</td>
								</tr>
							))}
						</tbody>
					</table>
				</div>
			)}
		</div>
	)
}
