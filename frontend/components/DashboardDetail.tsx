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

			<div class="flex-fill overflow-auto pt-3" style={{ minHeight: 0 }}>
				{/* Full width: the results are wide tables, so don't constrict
				    them to a page-width column (AGENTS.md). */}
				<div class="container-fluid">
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
		<header class="vstack flex-grow-0 gap-1 m-3">
			<div class="hstack flex-wrap gap-2">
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

	// The viewer's local zone code (e.g. "IST"), shown once on timestamptz
	// column headers since the cells themselves are in that zone.
	const tz = tzAbbr()

	return (
		<div class="table-responsive">
			<table class="table table-sm table-striped table-hover">
				<thead>
					<tr>
						{result.columns.map((c, i) => (
							<th
								scope="col"
								key={c}
								class={tabular(result.types[i]) ? "text-end" : undefined}
							>
								{c}
								{result.types[i] === "timestamp" && (
									<span class="fw-normal text-body-secondary"> ({tz})</span>
								)}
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
										tabular(result.types[j])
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
// Postgres type category. Temporal cells are rendered in ISO-style
// `YYYY-MM-DD [HH:MM:SS]` (zero-padded, locale-independent):
//
//   - "timestamp" (timestamptz/timetz) is a true instant — shown in the
//     viewer's local timezone (the zone is labelled once on the column
//     header, not repeated per cell).
//   - "naive" (timestamp/time) and "date" have no timezone; the server emits
//     them at UTC (the literal stored value), so we render the literal
//     wall-clock value so it never shifts with the viewer's zone.
//
// Everything else stringifies textually as a Preact expression
// (numbers/bools/strings all render via String()).

// Columns whose digits should line up vertically under each other get
// `text-end tabular-nums` (numbers) or `tabular-nums` (temporal). Temporal
// cells are zero-padded `YYYY-MM-DD HH:MM:SS`, so their digits must use
// tabular figures too — otherwise Inter/Proportional digits (Inter's default)
// leave the columns misaligned.
function tabular(type: string): boolean {
	return (
		type === "number" ||
		type === "timestamp" ||
		type === "naive" ||
		type === "date"
	)
}

function cellDisplay(cell: unknown, type: string): string {
	if (cell === null || cell === undefined) return "∅"
	if (type === "timestamp" || type === "naive" || type === "date") {
		const t = new Date(String(cell))
		if (!Number.isNaN(t.getTime())) {
			if (type === "date") return dashed(t, { utc: true, time: false })
			// timestamp: wall-clock in the viewer's zone (offset is on the
			// header); naive: literal stored wall-clock (server emits at UTC).
			return dashed(t, { utc: type !== "timestamp", time: true })
		}
	}
	return String(cell)
}

function pad(n: number): string {
	return String(n).padStart(2, "0")
}

// dashed renders a Date as `YYYY-MM-DD HH:MM:SS` (with `HH:MM:SS` omitted for
// dates), reading the wall-clock from the Date's own fields or from UTC.
function dashed(t: Date, opts: { utc: boolean; time: boolean }): string {
	const y = opts.utc ? t.getUTCFullYear() : t.getFullYear()
	const mo = pad((opts.utc ? t.getUTCMonth() : t.getMonth()) + 1)
	const d = pad(opts.utc ? t.getUTCDate() : t.getDate())
	let s = `${y}-${mo}-${d}`
	if (opts.time) {
		const h = pad(opts.utc ? t.getUTCHours() : t.getHours())
		const mi = pad(opts.utc ? t.getUTCMinutes() : t.getMinutes())
		const sec = pad(opts.utc ? t.getUTCSeconds() : t.getSeconds())
		s += ` ${h}:${mi}:${sec}`
	}
	return s
}

// Timezone abbreviations for the viewer's local zone, shown once next to each
// timestamptz column header (e.g. `created_at (IST)`). Each IANA id maps to
// [offsetMinutesEastOfUTC, abbreviation] pairs — the entry whose offset matches
// the current wall-clock offset wins, so DST is handled (EST/EDT, GMT/BST, …).
// Unlisted zones fall back to an offset code like `GMT+5:30`.
const TZ_ABBR: Record<string, [number, string][]> = {
	// India
	"Asia/Kolkata": [[330, "IST"]],
	"Asia/Calcutta": [[330, "IST"]],
	"Asia/Delhi": [[330, "IST"]],
	"Asia/Mumbai": [[330, "IST"]],
	// North America
	"America/New_York": [
		[-300, "EST"],
		[-240, "EDT"],
	],
	"America/Detroit": [
		[-300, "EST"],
		[-240, "EDT"],
	],
	"America/Toronto": [
		[-300, "EST"],
		[-240, "EDT"],
	],
	"America/Chicago": [
		[-360, "CST"],
		[-300, "CDT"],
	],
	"America/Denver": [
		[-420, "MST"],
		[-360, "MDT"],
	],
	"America/Phoenix": [[-420, "MST"]],
	"America/Los_Angeles": [
		[-480, "PST"],
		[-420, "PDT"],
	],
	"America/Anchorage": [
		[-540, "AKST"],
		[-480, "AKDT"],
	],
	"Pacific/Honolulu": [[-600, "HST"]],
	// Europe
	"Europe/London": [
		[0, "GMT"],
		[60, "BST"],
	],
	"Europe/Dublin": [
		[0, "GMT"],
		[60, "IST"],
	],
	"Europe/Lisbon": [
		[0, "WET"],
		[60, "WEST"],
	],
	"Europe/Paris": [
		[60, "CET"],
		[120, "CEST"],
	],
	"Europe/Berlin": [
		[60, "CET"],
		[120, "CEST"],
	],
	"Europe/Madrid": [
		[60, "CET"],
		[120, "CEST"],
	],
	"Europe/Rome": [
		[60, "CET"],
		[120, "CEST"],
	],
	"Europe/Amsterdam": [
		[60, "CET"],
		[120, "CEST"],
	],
	"Europe/Brussels": [
		[60, "CET"],
		[120, "CEST"],
	],
	"Europe/Vienna": [
		[60, "CET"],
		[120, "CEST"],
	],
	"Europe/Prague": [
		[60, "CET"],
		[120, "CEST"],
	],
	"Europe/Warsaw": [
		[60, "CET"],
		[120, "CEST"],
	],
	"Europe/Stockholm": [
		[60, "CET"],
		[120, "CEST"],
	],
	"Europe/Athens": [
		[120, "EET"],
		[180, "EEST"],
	],
	"Europe/Helsinki": [
		[120, "EET"],
		[180, "EEST"],
	],
	"Europe/Bucharest": [
		[120, "EET"],
		[180, "EEST"],
	],
	"Europe/Moscow": [[180, "MSK"]],
	"Europe/Istanbul": [[180, "TRT"]],
	// Asia
	"Asia/Karachi": [[300, "PKT"]],
	"Asia/Dhaka": [[360, "BST"]],
	"Asia/Bangkok": [[420, "ICT"]],
	"Asia/Jakarta": [[420, "WIB"]],
	"Asia/Ho_Chi_Minh": [[420, "ICT"]],
	"Asia/Singapore": [[480, "SGT"]],
	"Asia/Kuala_Lumpur": [[480, "MYT"]],
	"Asia/Shanghai": [[480, "CST"]],
	"Asia/Hong_Kong": [[480, "HKT"]],
	"Asia/Taipei": [[480, "CST"]],
	"Asia/Manila": [[480, "PHT"]],
	"Asia/Tokyo": [[540, "JST"]],
	"Asia/Seoul": [[540, "KST"]],
	"Asia/Dubai": [[240, "GST"]],
	"Asia/Jerusalem": [
		[120, "IST"],
		[180, "IDT"],
	],
	"Asia/Tehran": [
		[210, "IRST"],
		[270, "IRDT"],
	],
	// Australia / Pacific
	"Australia/Sydney": [
		[600, "AEST"],
		[660, "AEDT"],
	],
	"Australia/Melbourne": [
		[600, "AEST"],
		[660, "AEDT"],
	],
	"Australia/Brisbane": [[600, "AEST"]],
	"Australia/Adelaide": [
		[570, "ACST"],
		[630, "ACDT"],
	],
	"Australia/Perth": [[480, "AWST"]],
	"Pacific/Auckland": [
		[720, "NZST"],
		[780, "NZDT"],
	],
	// UTC
	"Etc/UTC": [[0, "UTC"]],
	UTC: [[0, "UTC"]],
}

// tzAbbr returns a short code for the viewer's local timezone, e.g. `IST`,
// used to label timestamp columns. Falls back to an offset code like
// `GMT+5:30` when the zone isn't in the curated map.
function tzAbbr(): string {
	let id = ""
	try {
		id = Intl.DateTimeFormat().resolvedOptions().timeZone || ""
	} catch {
		/* ignore; no IANA id available */
	}
	const east = -new Date().getTimezoneOffset() // minutes east of UTC now
	if (TZ_ABBR[id]) {
		for (const [o, abbr] of TZ_ABBR[id]) {
			if (o === east) return abbr
		}
	}
	const sign = east >= 0 ? "+" : "-"
	const abs = Math.abs(east)
	return `GMT${sign}${pad(Math.floor(abs / 60))}:${pad(abs % 60)}`
}
