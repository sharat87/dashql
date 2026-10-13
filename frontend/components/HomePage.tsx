import type { ComponentChildren } from "preact"
import { useEffect, useState } from "preact/hooks"
import type { Dashboard, Script } from "../types"
import { CHANGED_EVENT, listDashboards, listScripts } from "./lib/api"
import { titleSlug } from "./lib/slug"
import { formatDateTime, relativeTime } from "./lib/time"
import { usePageTitle } from "./lib/title"
import { RunStatus } from "./ScriptDetail"

// The home page, where a login lands: what the owner usually came for.
//
//   - Needs attention: every enabled script whose latest run failed, with
//     the error and a link that sends that run to the agent (the failure
//     email's ?fix= link). A paused script is a choice, not an alarm, so it
//     is left out. When nothing failed it says so — that is the answer.
//   - Dashboards and Scripts, side by side on a wide screen, stacked on a
//     phone: each a short list linking to the entity's own page.
//
// One loader for the first load and every refresh (an agent turn ending
// raises CHANGED_EVENT). A refresh that fails keeps the lists but says so.
export function HomePage() {
	usePageTitle("Home")
	const [dashboards, setDashboards] = useState<Dashboard[]>([])
	const [scripts, setScripts] = useState<Script[]>([])
	const [loaded, setLoaded] = useState(false)
	const [error, setError] = useState("")
	const [version, setVersion] = useState(0)

	useEffect(() => {
		const bump = () => setVersion((v) => v + 1)
		window.addEventListener(CHANGED_EVENT, bump)
		return () => window.removeEventListener(CHANGED_EVENT, bump)
	}, [])

	useEffect(() => {
		let cancelled = false
		Promise.all([listDashboards(), listScripts()])
			.then(([ds, ss]) => {
				if (cancelled) return
				setDashboards(ds)
				setScripts(ss)
				setError("")
				setLoaded(true)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(err instanceof Error ? err.message : "Failed to load")
				setLoaded(true)
			})
		return () => {
			cancelled = true
		}
	}, [version])

	const failing = scripts.filter(
		(s) => s.enabled && s.lastRun?.status === "error",
	)

	return (
		<div class="container px-4 py-4 vstack gap-4">
			<h1 class="h3 mb-0">Home</h1>

			{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}

			{!loaded ? (
				<p class="text-body-tertiary small mb-0">Loading…</p>
			) : (
				<>
					<Section title="Needs attention">
						{failing.length === 0 ? (
							<p class="text-body-secondary small mb-0 d-flex align-items-center gap-2">
								<i class="bi bi-check-circle-fill text-success-emphasis" />
								Every enabled script's last run succeeded.
							</p>
						) : (
							<div class="vstack gap-2">
								{failing.map((s) => (
									<FailingScript key={s.id} script={s} />
								))}
							</div>
						)}
					</Section>

					<div class="d-flex flex-wrap gap-4">
						<Section
							title="Dashboards"
							href="/dashboards"
							newHref="/d/new"
							newLabel="New dashboard"
							inRow
						>
							{dashboards.length === 0 ? (
								<p class="text-body-secondary small mb-0">No dashboards yet.</p>
							) : (
								<table class="table table-sm table-hover align-middle mb-0">
									<tbody>
										{dashboards.map((d) => (
											<tr key={d.id}>
												<td style={{ maxWidth: 0, width: "100%" }}>
													<a
														class="text-decoration-none fw-bold d-block text-truncate"
														href={`/d/${d.id}/${titleSlug(d.title)}`}
													>
														{d.title}
													</a>
													{d.description ? (
														<div class="small text-body-secondary text-truncate">
															{d.description}
														</div>
													) : null}
												</td>
												<td class="small text-nowrap text-body-secondary text-end">
													<span title={formatDateTime(d.updatedAt)}>
														{relativeTime(d.updatedAt)}
													</span>
												</td>
											</tr>
										))}
									</tbody>
								</table>
							)}
						</Section>

						<Section
							title="Scripts"
							href="/scripts"
							newHref="/scripts/new"
							newLabel="New script"
							inRow
						>
							{scripts.length === 0 ? (
								<p class="text-body-secondary small mb-0">No scripts yet.</p>
							) : (
								<table class="table table-sm align-middle mb-0">
									<tbody>
										{scripts.map((s) => (
											<tr key={s.id}>
												<td style={{ maxWidth: 0, width: "100%" }}>
													<span class="d-flex align-items-center gap-2">
														{s.lastRun ? (
															<RunStatus status={s.lastRun.status} />
														) : (
															<i
																class="bi bi-dash-circle text-body-tertiary"
																title="never run"
															/>
														)}
														<a
															class="text-decoration-none fw-bold text-truncate"
															href={`/scripts/${s.id}`}
														>
															{s.title}
														</a>
														{!s.enabled && (
															<span class="badge bg-body-secondary text-body-secondary">
																disabled
															</span>
														)}
													</span>
												</td>
												<td class="small text-nowrap text-body-secondary text-end">
													{s.lastRun ? (
														<span title={formatDateTime(s.lastRun.startedAt)}>
															ran {relativeTime(s.lastRun.startedAt)}
														</span>
													) : (
														<span class="text-body-tertiary">never ran</span>
													)}
													{s.nextRunAt && (
														<div
															class="text-body-tertiary"
															title={formatDateTime(s.nextRunAt)}
														>
															next {relativeTime(s.nextRunAt)}
														</div>
													)}
												</td>
											</tr>
										))}
									</tbody>
								</table>
							)}
						</Section>
					</div>
				</>
			)}
		</div>
	)
}

// A document-style section: a heading (a link to the full list page when
// there is one), an optional "new" action, and the content beneath. Inside
// the side-by-side row (`inRow`) each section takes an equal share, wrapping
// below ~24rem.
function Section({
	title,
	href,
	newHref,
	newLabel,
	inRow,
	children,
}: {
	title: string
	href?: string
	newHref?: string
	newLabel?: string
	inRow?: boolean
	children: ComponentChildren
}) {
	return (
		<section
			class="vstack gap-2"
			style={inRow ? { flex: "1 1 24rem", minWidth: 0 } : undefined}
		>
			<header class="d-flex align-items-center gap-2">
				<h2 class="h5 mb-0 flex-grow-1">
					{href ? (
						<a class="text-decoration-none text-body" href={href}>
							{title}
						</a>
					) : (
						title
					)}
				</h2>
				{newHref && (
					<a role="button" class="btn-outline-secondary small" href={newHref}>
						<i class="bi bi-plus-lg" />
						{newLabel}
					</a>
				)}
			</header>
			{children}
		</section>
	)
}

// One failing script: its name, when the run failed, the run's error (first
// line), and the two ways forward — look at the runs, or hand the failed run
// to the agent to fix.
function FailingScript({ script }: { script: Script }) {
	const run = script.lastRun
	if (!run) return null
	const firstLine = run.error.split("\n", 1)[0]
	return (
		<div class="d-flex flex-wrap align-items-center gap-2 border rounded px-3 py-2">
			<div class="vstack gap-1 flex-grow-1" style={{ minWidth: 0 }}>
				<span class="d-flex align-items-center gap-2">
					<i class="bi bi-x-circle-fill text-danger" />
					<a
						class="text-decoration-none fw-bold text-truncate"
						href={`/scripts/${script.id}`}
					>
						{script.title}
					</a>
					<span
						class="small text-body-secondary text-nowrap"
						title={formatDateTime(run.startedAt)}
					>
						failed {relativeTime(run.startedAt)}
					</span>
				</span>
				{firstLine && (
					<code class="small text-danger text-truncate" title={run.error}>
						{firstLine}
					</code>
				)}
			</div>
			<a
				role="button"
				class="btn-outline-primary small"
				href={`/scripts/${script.id}/edit?fix=${run.id}`}
			>
				<i class="bi bi-stars" />
				Fix with agent
			</a>
		</div>
	)
}
