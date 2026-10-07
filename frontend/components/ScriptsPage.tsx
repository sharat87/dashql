import { useEffect, useState } from "preact/hooks"
import type { Script } from "../types"
import { listScripts } from "./lib/api"
import { formatDateTime, formatDuration, relativeTime } from "./lib/time"
import { usePageTitle } from "./lib/title"
import { RunStatus } from "./ScriptDetail"

// The Scripts page: every scheduled script with its schedule, next fire time
// and last outcome in one dense table. Rows link to the script's detail page
// (runs + logs); creation and editing happen on the form pages.
export function ScriptsPage() {
	usePageTitle("Scripts")
	const [scripts, setScripts] = useState<Script[]>([])
	const [loaded, setLoaded] = useState(false)
	const [error, setError] = useState("")

	useEffect(() => {
		let cancelled = false
		listScripts()
			.then((ss) => {
				if (cancelled) return
				setScripts(ss)
				setLoaded(true)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(err instanceof Error ? err.message : "Failed to load scripts")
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
					<h1 class="h3 mb-0">Scripts</h1>
					<p class="text-body-secondary mb-0 small">
						JavaScript that runs on a schedule and can call HTTP APIs.
					</p>
				</div>
				<a role="button" class="btn-primary small" href="/scripts/new">
					<i class="bi bi-plus-lg" />
					New script
				</a>
			</header>

			{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}

			{!loaded ? (
				<p class="text-body-tertiary small mb-0">Loading…</p>
			) : scripts.length === 0 ? (
				<p class="text-body-secondary mb-0">
					No scripts yet. <a href="/scripts/new">Write your first one</a> — it
					gets <code>fetch</code>, <code>console</code> and a cron schedule.
				</p>
			) : (
				<div class="table-responsive">
					<table class="table table-sm align-middle mb-0">
						<thead>
							<tr class="small text-body-secondary">
								<th scope="col">Script</th>
								<th scope="col">Schedule</th>
								<th scope="col" class="text-nowrap">
									Next run
								</th>
								<th scope="col" class="text-nowrap">
									Last run
								</th>
							</tr>
						</thead>
						<tbody>
							{scripts.map((s) => (
								<tr key={s.id}>
									<td>
										<a
											class="text-decoration-none fw-bold"
											href={`/scripts/${s.id}`}
										>
											{s.title}
										</a>
										{!s.enabled && (
											<span class="badge bg-body-secondary text-body-secondary ms-2">
												disabled
											</span>
										)}
									</td>
									<td class="small text-nowrap">
										{s.schedule ? (
											<>
												<span class="font-monospace">{s.schedule}</span>{" "}
												<span class="text-body-tertiary">UTC</span>
											</>
										) : (
											<span class="text-body-tertiary font-monospace">
												manual
											</span>
										)}
									</td>
									<td class="small text-nowrap text-body-secondary">
										{s.nextRunAt ? (
											<span title={formatDateTime(s.nextRunAt)}>
												{relativeTime(s.nextRunAt)}
											</span>
										) : (
											"—"
										)}
									</td>
									<td class="small text-nowrap">
										{s.lastRun ? (
											<span class="d-inline-flex align-items-center gap-2">
												<RunStatus status={s.lastRun.status} />
												<span
													class="text-body-secondary"
													title={formatDateTime(s.lastRun.startedAt)}
												>
													{relativeTime(s.lastRun.startedAt)}
												</span>
												{s.lastRun.durationMs !== undefined && (
													<span class="text-body-tertiary">
														{formatDuration(s.lastRun.durationMs)}
													</span>
												)}
											</span>
										) : (
											<span class="text-body-tertiary">never</span>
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
