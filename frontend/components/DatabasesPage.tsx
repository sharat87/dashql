import { useState } from "preact/hooks"
import type { Database } from "../types"
import { listDatabases, testDatabase } from "./lib/api"
import { errorMessage } from "./lib/errors"
import { useCanEdit } from "./lib/session"
import { formatDateTime, relativeTime } from "./lib/time"
import { usePageTitle } from "./lib/title"
import { useLoad } from "./lib/useLoad"

// How many databases Test all connects to at once.
const TEST_CONCURRENCY = 4

// The Databases page: a table of configured Postgres connections.
// Each row links to an edit form; rows also show how many dashboards and APIs
// reference the database, and its status: the last attempt at connecting to
// it, by anything (the server records each one), or by Test all. Deletion
// happens from the edit page, not here, so a row can only be removed after
// its references are resolved. A viewer sees names, status and usage only:
// the server sends them no connection details, and testing is an edit.
export function DatabasesPage() {
	usePageTitle("Databases")
	const list = useLoad(listDatabases, "Failed to load databases")
	const databases = list.data ?? []
	const { loaded, setData, reload } = list
	const canEdit = useCanEdit()
	const [testing, setTesting] = useState<ReadonlySet<number>>(new Set())
	const [testError, setTestError] = useState("")
	const error = list.error || list.stale || testError

	// Test all connects to every database, a few at a time, showing each
	// result as it lands; the server has recorded them all by the refetch.
	const testAll = async () => {
		const ids = databases.map((d) => d.id)
		setTestError("")
		setTesting(new Set(ids))
		const queue = [...ids]
		const worker = async () => {
			for (let id = queue.shift(); id !== undefined; id = queue.shift()) {
				try {
					const check = await testDatabase(id)
					setData((prev) =>
						prev.map((d) => (d.id === id ? { ...d, lastCheck: check } : d)),
					)
				} catch (err) {
					setTestError(errorMessage(err, "Failed to test a database"))
				}
				setTesting((prev) => {
					const next = new Set(prev)
					next.delete(id)
					return next
				})
			}
		}
		await Promise.all(Array.from({ length: TEST_CONCURRENCY }, worker))
		reload()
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
				{canEdit && databases.length > 0 && (
					<button
						type="button"
						class="btn-outline-secondary small"
						disabled={testing.size > 0}
						onClick={testAll}
					>
						<i class="bi bi-arrow-repeat" />
						Test all
					</button>
				)}
				{canEdit && (
					<a role="button" class="btn-primary small" href="/databases/new">
						<i class="bi bi-plus-lg" />
						New database
					</a>
				)}
			</header>

			{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}

			{!loaded ? (
				<p class="text-body-tertiary small mb-0">Loading…</p>
			) : databases.length === 0 ? (
				<p class="text-body-secondary mb-0">
					No databases yet.{" "}
					{canEdit && (
						<a href="/databases/new">Add your first Postgres connection</a>
					)}
				</p>
			) : (
				<div class="table-responsive">
					<table class="table table-sm table-hover align-middle mb-0">
						<thead>
							<tr class="small text-body-secondary">
								<th scope="col">Database</th>
								<th scope="col">Status</th>
								{canEdit && <th scope="col">Connection</th>}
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
									<td>
										<Status database={d} testing={testing.has(d.id)} />
									</td>
									{canEdit && (
										<td class="small text-body-secondary text-break">
											{d.user}@{d.host}:{d.port}/{d.database}
										</td>
									)}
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

// Status is a database's last connection attempt: Connected, Failing with
// the error (in full on hover, its first line beneath so a phone can read
// it), or Not checked; Testing… while Test all has it in hand.
function Status({
	database,
	testing,
}: {
	database: Database
	testing: boolean
}) {
	const check = database.lastCheck
	if (testing) {
		return (
			<span class="small text-body-secondary text-nowrap d-inline-flex align-items-center gap-2">
				<span class="spinner-border spinner-border-sm" role="status" />
				Testing…
			</span>
		)
	}
	if (!check) {
		return (
			<span class="small text-body-secondary text-nowrap">Not checked</span>
		)
	}
	const when = (
		<span class="text-body-secondary" title={formatDateTime(check.at)}>
			{relativeTime(check.at)}
		</span>
	)
	if (check.error === null) {
		return (
			<span class="small text-nowrap d-inline-flex align-items-center gap-2">
				<i class="bi bi-check-circle-fill text-success-emphasis" />
				Connected {when}
			</span>
		)
	}
	return (
		<div class="vstack gap-1" style={{ maxWidth: "24rem" }}>
			<span
				class="small text-nowrap d-inline-flex align-items-center gap-2"
				title={check.error}
			>
				<i class="bi bi-x-circle-fill text-danger" />
				Failing {when}
			</span>
			<code class="small text-danger text-truncate" title={check.error}>
				{check.error.split("\n", 1)[0]}
			</code>
		</div>
	)
}
