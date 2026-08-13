import { useEffect, useState } from "preact/hooks"
import type { Dashboard, Param, RunResult } from "../types"
import { deleteDashboard, getDashboard, runDashboard } from "./lib/api"
import { titleSlug } from "./lib/slug"

interface DashboardDetailProps {
	id: string
}

// Renders a single dashboard as a live view: a header + parameter form on
// top, and a scrolling results pane beneath — the controls never scroll out
// from under the fingers (AGENTS.md).
export function DashboardDetail({ id }: DashboardDetailProps) {
	const [dashboard, setDashboard] = useState<Dashboard | null>(null)
	const [loading, setLoading] = useState(true)
	const [error, setError] = useState("")

	useEffect(() => {
		let cancelled = false
		setDashboard(null)
		setLoading(true)
		setError("")
		getDashboard(id)
			.then((d) => {
				if (cancelled) return
				setDashboard(d)
				setLoading(false)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(
					err instanceof Error ? err.message : "Failed to load dashboard",
				)
				setLoading(false)
			})
		return () => {
			cancelled = true
		}
	}, [id])

	if (loading) {
		return (
			<div class="h-100 d-flex align-items-center justify-content-center bg-body">
				<div class="spinner-border text-primary" role="status" />
			</div>
		)
	}

	if (error || !dashboard) {
		return (
			<div class="h-100 overflow-auto">
				<div class="container py-5 vstack gap-3">
					<div class="alert alert-danger py-2 mb-0">{error}</div>
					<a class="btn btn-outline-secondary align-self-start" href="/">
						Back to databases
					</a>
				</div>
			</div>
		)
	}

	return <LiveDashboard dashboard={dashboard} />
}

// The live dashboard: a fixed header + parameter form on top and a scrolling
// results pane beneath. All run state lives here.
function LiveDashboard({ dashboard }: { dashboard: Dashboard }) {
	const params = dashboard.params ?? []
	const [values, setValues] = useState<Record<string, string>>(() =>
		Object.fromEntries(params.map((p) => [p.name, p.default ?? ""])),
	)
	const [result, setResult] = useState<RunResult | null>(null)
	const [running, setRunning] = useState(false)
	const [error, setError] = useState("")

	async function run() {
		setRunning(true)
		setError("")
		const body: Record<string, unknown> = {}
		for (const p of params) {
			if (p.type === "bool") {
				body[p.name] = values[p.name] === "true"
				continue
			}
			const v = values[p.name] ?? ""
			// Omit empty optional scalars so the server can apply its
			// declared default; a missing required param surfaces as a 400.
			if (p.type === "number") {
				if (v !== "") body[p.name] = Number(v)
				continue
			}
			if (v !== "" || p.required) body[p.name] = v
		}
		try {
			const r = await runDashboard(dashboard.id, body)
			setResult(r)
		} catch (err) {
			setError(err instanceof Error ? err.message : "Failed to run dashboard")
		} finally {
			setRunning(false)
		}
	}

	// Autorun on open: a dashboard runs as soon as it loads, with its declared
	// defaults. Refresh re-runs with the current parameter values.
	useEffect(() => {
		void run()
		// eslint-disable-next-line react-hooks/exhaustive-deps
	}, [dashboard.id])

	return (
		<div class="h-100 vstack">
			{/* Header + controls stay visible; only the results scroll beneath. */}
			<div class="flex-shrink-1 overflow-auto">
				<div class="container py-4 vstack gap-3" style={{ maxWidth: "48rem" }}>
					<Header
						dashboard={dashboard}
						onRefresh={() => void run()}
						running={running}
					/>
					{params.length > 0 && (
						<div class="d-flex flex-wrap gap-3">
							{params.map((p) => (
								<ParamInput
									key={p.name}
									param={p}
									values={values}
									setValues={setValues}
								/>
							))}
						</div>
					)}
				</div>
			</div>

			<div class="flex-fill overflow-auto pt-3" style={{ minHeight: 0 }}>
				<div class="container" style={{ maxWidth: "48rem" }}>
					{error && <div class="alert alert-danger py-2 mb-3">{error}</div>}
					<Results result={result} />
				</div>
			</div>
		</div>
	)
}

function Header({
	dashboard,
	onRefresh,
	running,
}: {
	dashboard: Dashboard
	onRefresh?: () => void
	running?: boolean
}) {
	return (
		<header class="vstack gap-1">
			<div class="d-flex flex-wrap align-items-center gap-2">
				<h1 class="h3 mb-0">{dashboard.title}</h1>
				<span class="flex-grow-1" />
				{onRefresh && (
					<button
						type="button"
						class="btn btn-outline-primary btn-sm"
						disabled={running}
						onClick={onRefresh}
					>
						<i class="bi bi-arrow-clockwise me-1" />
						{running ? "Refreshing…" : "Refresh"}
					</button>
				)}
				<a
					class="btn btn-outline-secondary btn-sm"
					href={`/dashboards/${dashboard.id}/${titleSlug(dashboard.title)}/edit`}
				>
					<i class="bi bi-pencil me-1" />
					Edit
				</a>
				<DeleteButton id={dashboard.id} />
			</div>
			{dashboard.description && (
				<p class="text-body-secondary mb-0 text-break">
					{dashboard.description}
				</p>
			)}
		</header>
	)
}

function DeleteButton({ id }: { id: number }) {
	const [busy, setBusy] = useState(false)

	return (
		<button
			type="button"
			class="btn btn-outline-danger btn-sm"
			disabled={busy}
			onClick={async () => {
				// Confirm via the native dialog (same as the Databases page),
				// rather than inline buttons — see AGENTS.md (no unsettling
				// inline confirm/cancel swaps).
				if (!window.confirm("Delete this dashboard?")) {
					return
				}
				setBusy(true)
				try {
					await deleteDashboard(id)
					// Dashboards live in the sidebar, so go home.
					window.location.assign("/databases")
				} catch (err) {
					// Surface the failure loudly rather than silently swallow it.
					window.alert(err instanceof Error ? err.message : "Delete failed")
					setBusy(false)
				}
			}}
		>
			<i class="bi bi-trash3 me-1" />
			{busy ? "Deleting…" : "Delete"}
		</button>
	)
}

function ParamInput({
	param,
	values,
	setValues,
}: {
	param: Param
	values: Record<string, string>
	setValues: (
		fn: (prev: Record<string, string>) => Record<string, string>,
	) => void
}) {
	const label = param.label || param.name
	const id = `param-${param.name}`

	if (param.type === "bool") {
		return (
			<label class="form-check" for={id}>
				<input
					id={id}
					class="form-check-input"
					type="checkbox"
					checked={values[param.name] === "true"}
					onChange={(e) =>
						setValues((prev) => ({
							...prev,
							[param.name]: (e.target as HTMLInputElement).checked
								? "true"
								: "false",
						}))
					}
				/>
				<span class="form-check-label">{label}</span>
			</label>
		)
	}

	return (
		<div class="vstack gap-1" style={{ flexBasis: "12rem" }}>
			<label class="form-label small mb-0" for={id}>
				{label}
				{param.required && (
					<span class="text-danger" aria-hidden>
						{" "}
						*
					</span>
				)}
			</label>
			<input
				id={id}
				class="form-control form-control-sm"
				type={param.type === "date" ? "date" : "text"}
				inputmode={param.type === "number" ? "numeric" : undefined}
				value={values[param.name]}
				onInput={(e) =>
					setValues((prev) => ({
						...prev,
						[param.name]: (e.target as HTMLInputElement).value,
					}))
				}
			/>
		</div>
	)
}

function Results({ result }: { result: RunResult | null }) {
	if (!result) {
		return (
			<p class="text-body-secondary small">
				This dashboard runs automatically; results appear here.
			</p>
		)
	}

	if (result.rows.length === 0) {
		return <p class="text-body-secondary mb-0">No rows returned.</p>
	}

	return (
		<div class="table-responsive">
			<table class="table table-sm table-striped mb-0">
				<thead>
					<tr>
						{result.columns.map((c, i) => (
							<th
								scope="col"
								key={c}
								class={result.types[i] === "number" ? "text-end" : undefined}
							>
								{c}
							</th>
						))}
					</tr>
				</thead>
				<tbody>
					{result.rows.map((row, i) => (
						<tr key={i}>
							{row.map((cell, j) => (
								<td
									key={j}
									class={
										result.types[j] === "number"
											? "text-end tabular-nums"
											: undefined
									}
								>
									{cellDisplay(cell, result.types[j])}
								</td>
							))}
						</tr>
					))}
				</tbody>
			</table>
		</div>
	)
}

// Render a DB cell as escaped plain text, formatted according to its column's
// Postgres type category. Temporal cells arrive as RFC3339 strings with an
// offset:
//
//   - "timestamp" (timestamptz/timetz) is a true instant — its RFC3339 string
//     carries the server's local offset, so `new Date()` recovers the instant
//     and we render it in the viewer's local timezone.
//   - "naive" (timestamp/time) and "date" have no timezone; the server emits
//     them at UTC (the literal stored value), so we render them as-is in UTC
//     so the wall-clock value never shifts.
//
// Everything else stringifies textually as a Preact expression
// (numbers/bools/strings all render via String()).
function cellDisplay(cell: unknown, type: string): string {
	if (cell === null || cell === undefined) return "∅"
	if (type === "timestamp" || type === "naive" || type === "date") {
		const t = new Date(String(cell))
		if (!Number.isNaN(t.getTime())) {
			if (type === "timestamp") {
				return t.toLocaleString()
			}
			// naive + date: show the literal wall-clock value (UTC source),
			// never shifted into the viewer's timezone.
			return type === "date"
				? t.toLocaleDateString(undefined, { timeZone: "UTC" })
				: t.toLocaleString(undefined, { timeZone: "UTC" })
		}
	}
	return String(cell)
}
