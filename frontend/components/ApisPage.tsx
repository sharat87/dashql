import { listApis } from "./lib/api"
import { useCanEdit } from "./lib/session"
import { usePageTitle } from "./lib/title"
import { useLoad } from "./lib/useLoad"

// The APIs page: every endpoint (read or write) in one table, same shape as the
// Databases page. Rows link to the API detail page (endpoint, key, params),
// which is also where deletion lives.
export function ApisPage() {
	usePageTitle("APIs")
	const list = useLoad(listApis, "Failed to load APIs")
	const apis = list.data ?? []
	const { loaded } = list
	const canEdit = useCanEdit()
	const error = list.error || list.stale

	return (
		<div class="container px-4 py-4 vstack gap-3">
			<header class="d-flex flex-wrap align-items-center gap-2">
				<div class="vstack gap-1 flex-grow-1">
					<h1 class="h3 mb-0">APIs</h1>
					<p class="text-body-secondary mb-0 small">
						Endpoints your other apps can call to read or write data.
					</p>
				</div>
				{canEdit && (
					<a role="button" class="btn-primary small" href="/apis/new">
						<i class="bi bi-plus-lg" />
						New API
					</a>
				)}
			</header>

			{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}

			{!loaded ? (
				<p class="text-body-tertiary small mb-0">Loading…</p>
			) : apis.length === 0 ? (
				<p class="text-body-secondary mb-0">
					No APIs yet.{" "}
					{canEdit && <a href="/apis/new">Create your first endpoint</a>}
				</p>
			) : (
				<div class="table-responsive">
					<table class="table table-sm table-hover align-middle mb-0">
						<thead>
							<tr class="small text-body-secondary">
								<th scope="col">API</th>
								<th scope="col">Endpoint</th>
							</tr>
						</thead>
						<tbody>
							{apis.map((q) => (
								<tr key={q.id}>
									<td>
										<a
											class="text-decoration-none fw-bold"
											href={`/apis/${q.id}`}
										>
											{q.title}
										</a>
										{q.description ? (
											<div class="small text-body-secondary text-break">
												{q.description}
											</div>
										) : null}
									</td>
									<td class="font-monospace small text-nowrap">
										/api/q/{q.name}
										{q.kind && (
											<span class="text-body-secondary ms-2">{q.kind}</span>
										)}
										{!q.hasApiKey && (
											<span
												class="text-warning-emphasis ms-2"
												title={
													canEdit
														? "No API key — regenerate one on the API page"
														: "No API key"
												}
											>
												<i class="bi bi-exclamation-triangle" /> no key
											</span>
										)}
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
