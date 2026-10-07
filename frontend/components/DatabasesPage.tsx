import { useEffect, useState } from "preact/hooks"
import type { Database } from "../types"
import { listDatabases } from "./lib/api"
import { usePageTitle } from "./lib/title"

// The Databases page: a table of configured Postgres connections.
// Each row links to an edit form; rows also show how many dashboards and APIs
// reference the database. Deletion happens from the edit page, not here, so a
// row can only be removed after its references are resolved.
export function DatabasesPage() {
	usePageTitle("Databases")
	const [databases, setDatabases] = useState<Database[]>([])
	const [loaded, setLoaded] = useState(false)
	const [error, setError] = useState("")

	useEffect(() => {
		load()
		// eslint-disable-next-line react-hooks/exhaustive-deps
	}, [])

	async function load() {
		try {
			const ds = await listDatabases()
			setDatabases(ds)
			setLoaded(true)
		} catch (err) {
			setError(err instanceof Error ? err.message : "Failed to load databases")
		}
	}

	return (
		<div class="container px-4 py-4 vstack gap-3">
			<header class="d-flex flex-wrap align-items-center gap-2">
				<div class="vstack gap-1 flex-grow-1">
					<h1 class="h3 mb-0">Databases</h1>
					<p class="text-body-secondary mb-0 small">
						The Postgres connections your dashboards and APIs run against.
					</p>
				</div>
				<a role="button" class="btn-primary small" href="/databases/new">
					<i class="bi bi-plus-lg" />
					New database
				</a>
			</header>

			{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}

			{!loaded ? (
				<p class="text-body-tertiary small mb-0">Loading…</p>
			) : databases.length === 0 ? (
				<p class="text-body-secondary mb-0">
					No databases yet.{" "}
					<a href="/databases/new">Add your first Postgres connection</a>.
				</p>
			) : (
				<div class="table-responsive">
					<table class="table table-sm table-hover align-middle mb-0">
						<thead>
							<tr class="small text-body-secondary">
								<th scope="col">Database</th>
								<th scope="col">Connection</th>
								<th scope="col" class="text-nowrap">
									Used by
								</th>
							</tr>
						</thead>
						<tbody>
							{databases.map((d) => (
								<tr key={d.id}>
									<td>
										<a
											class="text-decoration-none fw-bold d-inline-flex align-items-center gap-2"
											href={`/databases/${d.id}/edit`}
										>
											<i class="bi bi-database text-body-tertiary" />
											<span>{d.title}</span>
										</a>
									</td>
									<td class="small text-body-secondary text-break">
										{d.user}@{d.host}:{d.port}/{d.database}
									</td>
									<td class="small text-nowrap text-body-secondary">
										{d.dashboardCount} dash · {d.apiCount} api · {d.scriptCount}{" "}
										script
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
