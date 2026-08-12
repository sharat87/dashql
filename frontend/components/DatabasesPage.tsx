import { useEffect, useState } from "preact/hooks"
import type { Database } from "../types"
import { deleteDatabase, listDatabases } from "./lib/api"

// The Databases page: a table of configured Postgres connections with CRUD.
// Each row links to an edit form; a delete row removes it (blocked server-side
// if queries still reference it).
export function DatabasesPage() {
	const [databases, setDatabases] = useState<Database[]>([])
	const [loaded, setLoaded] = useState(false)
	const [error, setError] = useState("")
	const [deleting, setDeleting] = useState<number | null>(null)

	async function load() {
		try {
			const ds = await listDatabases()
			setDatabases(ds)
			setLoaded(true)
		} catch (err) {
			setError(err instanceof Error ? err.message : "Failed to load databases")
		}
	}

	useEffect(() => {
		load()
	}, [])

	async function handleDelete(d: Database) {
		if (!window.confirm(`Delete database "${d.title}"?`)) return
		setDeleting(d.id)
		try {
			await deleteDatabase(d.id)
			setDatabases((prev) => prev.filter((x) => x.id !== d.id))
		} catch (err) {
			setError(err instanceof Error ? err.message : "Delete failed")
		} finally {
			setDeleting(null)
		}
	}

	return (
		<div class="container py-4 vstack gap-3" style={{ maxWidth: "48rem" }}>
			<header class="d-flex flex-wrap align-items-center gap-2">
				<div class="vstack gap-1 flex-grow-1">
					<h1 class="h3 mb-0">Databases</h1>
					<p class="text-body-secondary mb-0 small">
						The Postgres connections your dashboards and APIs run against.
					</p>
				</div>
				<a class="btn btn-primary btn-sm" href="/databases/new">
					New database
				</a>
			</header>

			{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}

			{!loaded ? (
				<div class="d-flex justify-content-center py-5">
					<div class="spinner-border text-primary" role="status" />
				</div>
			) : databases.length === 0 ? (
				<div class="vstack gap-3 align-items-start border rounded p-4 bg-body-secondary">
					<p class="text-body-secondary mb-0">
						No databases configured yet — add your first Postgres connection.
					</p>
					<a class="btn btn-primary" href="/databases/new">
						New database
					</a>
				</div>
			) : (
				<div class="list-group list-group-flush">
					{databases.map((d) => (
						<div key={d.id} class="list-group-item px-0">
							<div class="d-flex flex-wrap align-items-center gap-2">
								<a
									class="d-inline-flex align-items-center gap-2 text-decoration-none flex-grow-1"
									style={{ minWidth: 0 }}
									href={`/databases/${d.id}/edit`}
								>
									<i class="bi bi-database text-body-tertiary" />
									<span class="fw-semibold text-truncate">{d.title}</span>
									<span class="small text-body-secondary text-truncate">
										{d.name}
									</span>
								</a>
								<span class="small text-body-secondary text-nowrap">
									{d.user}@{d.host}:{d.port}/{d.database}
								</span>
								{deleting === d.id ? (
									<span class="spinner-border spinner-border-sm text-primary" />
								) : (
									<button
										type="button"
										class="btn btn-outline-danger btn-sm"
										aria-label={`Delete ${d.title}`}
										onClick={() => void handleDelete(d)}
									>
										Delete
									</button>
								)}
							</div>
						</div>
					))}
				</div>
			)}
		</div>
	)
}
