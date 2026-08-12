import type { Query, QueryKind } from "../types"

// The kind badge per AGENTS.md: a small, adaptive (bg-body-tertiary) pill with
// a concise label mapping select → dashboard and write → API.
export function KindBadge({ kind }: { kind: QueryKind }) {
	return (
		<span class="badge bg-body-tertiary text-body-secondary border">
			{kind === "select" ? "dashboard" : "API"}
		</span>
	)
}

interface ListProps {
	queries: Query[]
	loaded: boolean
}

// The rows of the queries index. Rendered on Home (/) and /queries. Rendered
// only once a list fetch has resolved.
export function QueriesList({ queries, loaded }: ListProps) {
	if (!loaded) return null

	if (queries.length === 0) {
		return (
			<div class="vstack gap-3 align-items-start">
				<p class="text-body-secondary mb-0">
					No queries yet — create your first one.
				</p>
				<a class="btn btn-primary" href="/queries/new">
					New query
				</a>
			</div>
		)
	}

	return (
		<ul class="list-group list-group-flush">
			{queries.map((q) => (
				<li key={q.id} class="list-group-item px-0">
					<a
						class="d-flex flex-wrap align-items-center gap-2 text-decoration-none"
						href={`/queries/${q.id}`}
					>
						<KindBadge kind={q.kind} />
						<span class="fw-semibold">{q.title}</span>
						<span class="small text-body-secondary">{q.name}</span>
					</a>
					{q.description ? (
						<p class="text-body-secondary small mb-0 mt-1 text-break">
							{q.description}
						</p>
					) : null}
				</li>
			))}
		</ul>
	)
}
