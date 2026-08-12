import { useEffect, useState } from "preact/hooks"
import type { Query } from "../types"
import { deleteQuery, listQueries } from "./lib/api"

// The APIs page: lists every write query (API endpoint) with CRUD. Rows link
// to the API detail page (endpoint, key, params). Distinct from dashboards —
// a query's kind decides which side it lives on.
export function ApisPage() {
	const [apis, setApis] = useState<Query[]>([])
	const [loaded, setLoaded] = useState(false)
	const [error, setError] = useState("")
	const [deleting, setDeleting] = useState<number | null>(null)

	useEffect(() => {
		let cancelled = false
		listQueries("write")
			.then((qs) => {
				if (cancelled) return
				setApis(qs)
				setLoaded(true)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(err instanceof Error ? err.message : "Failed to load APIs")
				setLoaded(true)
			})
		return () => {
			cancelled = true
		}
	}, [])

	async function handleDelete(q: Query) {
		if (!window.confirm(`Delete API "${q.title}"?`)) return
		setDeleting(q.id)
		try {
			await deleteQuery(q.id)
			setApis((prev) => prev.filter((x) => x.id !== q.id))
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
					<h1 class="h3 mb-0">APIs</h1>
					<p class="text-body-secondary mb-0 small">
						Write endpoints your other apps can call.
					</p>
				</div>
				<a class="btn btn-primary btn-sm" href="/apis/new">
					New API
				</a>
			</header>

			{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}

			{!loaded ? (
				<div class="d-flex justify-content-center py-5">
					<div class="spinner-border text-primary" role="status" />
				</div>
			) : apis.length === 0 ? (
				<div class="vstack gap-3 align-items-start border rounded p-4 bg-body-secondary">
					<p class="text-body-secondary mb-0">
						No APIs yet — create your first write endpoint.
					</p>
					<a class="btn btn-primary" href="/apis/new">
						New API
					</a>
				</div>
			) : (
				<ul class="list-group list-group-flush">
					{apis.map((q) => (
						<li key={q.id} class="list-group-item px-0">
							<div class="d-flex flex-wrap align-items-center gap-2">
								<a
									class="d-inline-flex align-items-center gap-2 text-decoration-none flex-grow-1"
									style={{ minWidth: 0 }}
									href={`/apis/${q.id}`}
								>
									<i class="bi bi-hdd-network text-body-tertiary" />
									<span class="fw-semibold text-truncate">{q.title}</span>
									<span class="small text-body-secondary text-truncate">
										{q.name}
									</span>
								</a>
								{q.hasApiKey ? (
									<span
										class="badge bg-body-tertiary text-body-secondary border"
										title="API key configured"
									>
										<i class="bi bi-key me-1" />
										key
									</span>
								) : null}
								{deleting === q.id ? (
									<span class="spinner-border spinner-border-sm text-primary" />
								) : (
									<button
										type="button"
										class="btn btn-outline-danger btn-sm"
										aria-label={`Delete ${q.title}`}
										onClick={() => void handleDelete(q)}
									>
										Delete
									</button>
								)}
							</div>
							{q.description ? (
								<p class="text-body-secondary small mb-0 mt-1 text-break">
									{q.description}
								</p>
							) : null}
						</li>
					))}
				</ul>
			)}
		</div>
	)
}
