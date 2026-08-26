import { useEffect, useState } from "preact/hooks"
import type { Dashboard, Database } from "../types"
import { listDashboards, listDatabases } from "./lib/api"
import { titleSlug } from "./lib/slug"
import { formatDateTime, relativeTime } from "./lib/time"

// The Dashboards page: every read-only SELECT view in one table, same shape as
// the Scripts and APIs pages. Rows link to the dashboard itself; creation and
// editing happen on the form pages.
//
// Databases are fetched alongside so a row can name the connection it runs
// against — the list endpoint returns only the id.
export function DashboardsPage() {
	const [dashboards, setDashboards] = useState<Dashboard[]>([])
	const [databases, setDatabases] = useState<Database[]>([])
	const [loaded, setLoaded] = useState(false)
	const [error, setError] = useState("")

	useEffect(() => {
		let cancelled = false
		Promise.all([listDashboards(), listDatabases()])
			.then(([ds, dbs]) => {
				if (cancelled) return
				setDashboards(ds)
				setDatabases(dbs)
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

	const dbTitle = (id?: number) =>
		databases.find((db) => db.id === id)?.title ?? ""

	return (
		<div class="container px-4 py-4 vstack gap-3">
			<header class="d-flex flex-wrap align-items-center gap-2">
				<div class="vstack gap-1 flex-grow-1">
					<h1 class="h3 mb-0">Dashboards</h1>
					<p class="text-body-secondary mb-0 small">
						Saved SELECTs you run against a database and read as a table.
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
					No dashboards yet. <a href="/d/new">Write your first SELECT</a>.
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
										{dbTitle(d.databaseId) || (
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
