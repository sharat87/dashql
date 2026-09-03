import { useEffect, useRef, useState } from "preact/hooks"
import type { Dashboard, Param, RunResult, SortSpec, Widget } from "../types"
import { getDashboard, runDashboard } from "./lib/api"
import { titleSlug } from "./lib/slug"
import { Markdown } from "./Markdown"

interface DashboardDetailProps {
	id: string
}

// Renders a single dashboard as a live view: a header + parameter form on
// top, and a scrolling pane of widgets beneath — the controls never scroll
// out from under the fingers (AGENTS.md).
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
					<a
						role="button"
						class="btn-outline-secondary align-self-start"
						href="/"
					>
						<i class="bi bi-arrow-left" />
						Back to databases
					</a>
				</div>
			</div>
		)
	}

	return <LiveDashboard dashboard={dashboard} />
}

// PAGE_SIZE is the rows requested per run — the server's maxDashboardRows.
export const PAGE_SIZE = 100

// paramsBody builds the run/preview bind-values object from the declared
// param specs and the form's string values: a bool sends a boolean, a number
// sends Number(v) when non-empty, anything else sends the text value. Empty
// optional values are omitted so the param is unbound (NULL) — the
// `WHERE ($p IS NULL OR col = $p)` idiom. (The server stringifies and
// Postgres coerces at bind, so the type only picks the widget; it never gates
// correctness.) The one place this is built — shared by the view page and the
// edit page's preview.
export function paramsBody(
	params: Param[],
	values: Record<string, string>,
): Record<string, unknown> {
	const body: Record<string, unknown> = {}
	for (const p of params) {
		if (p.type === "bool") {
			body[p.name] = values[p.name] === "true"
			continue
		}
		const v = values[p.name] ?? ""
		if (p.type === "number") {
			if (v !== "") body[p.name] = Number(v)
			continue
		}
		if (v !== "") body[p.name] = v
	}
	return body
}

// RunEpoch is how a page tells every TableWidget on it to re-run together,
// without reaching into any of their local sort/page state. Bumping `n`
// (identity is irrelevant, only change) fires each table's effect; `reset`
// says whether it should also reset that table's own sort/page to the first
// page (Apply — the shared params changed, so every table's data did) or
// keep them as they are (Refresh — same params, same page).
export interface RunEpoch {
	n: number
	reset: boolean
}

// renderWidget renders one widget of a dashboard's widget list: markdown
// prose, a data widget (rendered straight from the evaluated layout, no
// server call), or a SQL table widget (wired into the page's shared
// run-epoch machinery). Shared by the live dashboard view and the edit
// page's preview so the two stay identical.
export function renderWidget(
	w: Widget,
	i: number,
	epoch: RunEpoch,
	runTable: (
		index: number,
	) => (opts: {
		sort?: SortSpec
		limit: number
		offset: number
	}) => Promise<RunResult>,
	onRunningChange: (running: boolean) => void,
) {
	if (w.type === "markdown") {
		return (
			<div key={i} class="px-3 pb-3" style={{ maxWidth: "720px" }}>
				<Markdown text={w.text} class="markdown-doc" />
			</div>
		)
	}
	if (w.type === "data") {
		return <DataWidget key={i} widget={w} />
	}
	return (
		<TableWidget
			key={i}
			epoch={epoch}
			run={runTable(i)}
			onRunningChange={onRunningChange}
		/>
	)
}

// The live dashboard: a fixed header + parameter form on top and a scrolling
// pane of widgets beneath. Shared param state lives here; each TableWidget
// owns its own run/sort/page state and reacts to the shared `epoch`.
function LiveDashboard({ dashboard }: { dashboard: Dashboard }) {
	const params = dashboard.params ?? []
	const widgets = dashboard.widgets ?? []
	const [values, setValues] = useState<Record<string, string>>(() =>
		Object.fromEntries(
			params.map((p) => [p.name, p.type === "bool" ? "false" : ""]),
		),
	)
	// The run epoch every TableWidget reacts to. Starts at reset:false — on
	// mount each TableWidget's effect fires regardless of `reset`'s value, so
	// this only matters for later bumps (Refresh vs Apply).
	const [epoch, setEpoch] = useState<RunEpoch>({ n: 0, reset: false })
	// How many table widgets currently have a run in flight — drives the
	// header's Refresh button and the Apply button's disabled/label state,
	// same as the single shared `running` flag before there were multiple
	// tables to track.
	const [runningCount, setRunningCount] = useState(0)
	const running = runningCount > 0

	function setTableRunning(running: boolean) {
		setRunningCount((n) => n + (running ? 1 : -1))
	}

	// Builds the runner a TableWidget calls for its own runs: the table's
	// index plus the shared param values (read fresh each call via the
	// closure, not baked in at render time).
	function runTable(index: number) {
		return (opts: { sort?: SortSpec; limit: number; offset: number }) =>
			runDashboard(dashboard.id, {
				widget: index,
				params: paramsBody(params, values),
				sort: opts.sort,
				limit: opts.limit,
				offset: opts.offset,
			})
	}

	return (
		<div class="h-100 vstack">
			{/* Header + controls stay visible; only the widgets scroll beneath. */}
			<Header
				dashboard={dashboard}
				onRefresh={() => setEpoch((e) => ({ n: e.n + 1, reset: false }))}
				running={running}
			/>

			{params.length > 0 && (
				<form
					class="px-3"
					onSubmit={(e) => {
						e.preventDefault()
						setEpoch((prev) => ({ n: prev.n + 1, reset: true }))
					}}
					style={{ maxWidth: "360px" }}
				>
					<table class="table table-borderless align-middle mb-0">
						<tbody>
							{params.map((p) => (
								<tr key={p.name}>
									<td class="ps-0 w-auto">
										<ParamLabel param={p} />
									</td>
									<td class="w-100">
										<ParamInput
											param={p}
											values={values}
											setValues={setValues}
										/>
									</td>
								</tr>
							))}
							<tr>
								<td colspan="2">
									<button
										type="submit"
										class="btn btn-primary small"
										disabled={running}
									>
										<i class="bi bi-play-fill" />
										{running ? "Running…" : "Apply"}
									</button>
								</td>
							</tr>
						</tbody>
					</table>
				</form>
			)}

			<div class="flex-fill overflow-auto min-h-0 pt-3">
				{widgets.length === 0 ? (
					<p class="text-body-secondary px-3 mb-0">
						This dashboard has no widgets.
					</p>
				) : (
					widgets.map((w, i) =>
						renderWidget(w, i, epoch, runTable, setTableRunning),
					)
				)}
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
						class="btn btn-outline-primary small"
						disabled={running}
						onClick={onRefresh}
					>
						<i class="bi bi-arrow-clockwise" />
						{running ? "Refreshing…" : "Refresh"}
					</button>
				)}
				<a
					role="button"
					class="btn-outline-secondary small"
					href={`/d/${dashboard.id}/${titleSlug(dashboard.title)}/edit`}
				>
					<i class="bi bi-pencil" />
					Edit
				</a>
			</div>
			{dashboard.description && (
				<p class="text-body-secondary mb-0 text-break">
					{dashboard.description}
				</p>
			)}
		</header>
	)
}

export function ParamLabel({ param }: { param: Param }) {
	return (
		<label class="form-label m-0" for={`param-${param.name}`}>
			{param.name}
		</label>
	)
}

export function ParamInput({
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
	const id = `param-${param.name}`

	// The widget is chosen from the server-inferred type: bool→checkbox,
	// date→date picker, number→numeric input, else text. The type is a UI
	// hint only — the value is sent as-is and Postgres coerces at bind.
	if (param.type === "bool") {
		return (
			<label class="form-check mb-0" for={id}>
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
			</label>
		)
	}

	return (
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
	)
}

interface TableWidgetProps {
	// Bumped by the page to trigger a run in every table together (Refresh /
	// Apply); see RunEpoch.
	epoch: RunEpoch
	// Runs this one table with the given sort/page, returning its RunResult.
	// Built fresh by the parent every render (it closes over the current
	// shared param values), so it is read through a ref rather than made an
	// effect dependency — see the comment on `runRef` below.
	run: (opts: {
		sort?: SortSpec
		limit: number
		offset: number
	}) => Promise<RunResult>
	// Reports this table's running state to the parent, which aggregates
	// across every table for the Refresh/Apply buttons.
	onRunningChange?: (running: boolean) => void
}

// TableWidget owns one table widget's run/sort/page state and renders it
// in-flow in the page's single scrolling pane: it never scrolls on its own,
// and its column headers stay `position-sticky top-0`, sticking relative to
// that shared pane. Exported so the edit page's preview can render the same
// table with a preview-flavored `run`.
export function TableWidget({ epoch, run, onRunningChange }: TableWidgetProps) {
	const [result, setResult] = useState<RunResult | null>(null)
	const [running, setRunning] = useState(false)
	const [error, setError] = useState("")
	const [sort, setSort] = useState<SortSpec | null>(null)
	const [offset, setOffset] = useState(0)

	// The epoch bump is the only thing that should trigger a run from an
	// effect. `run` itself is rebuilt by the parent on every render (it
	// closes over the shared param values), so keeping the latest one in a
	// ref — rather than an effect dependency — means a param keystroke
	// doesn't refire every table's run; only an epoch bump (Refresh/Apply)
	// does.
	const runRef = useRef(run)
	runRef.current = run

	async function doRun(next?: { sort?: SortSpec | null; offset?: number }) {
		// Use the values passed in (rather than state) so we don't race on a
		// stale read when a header click both flips sort and resets offset in
		// the same render.
		const runSort = next && "sort" in next ? (next.sort ?? null) : sort
		const runOffset =
			(next && "offset" in next ? next.offset : offset) ?? offset
		setRunning(true)
		onRunningChange?.(true)
		setError("")
		try {
			const r = await runRef.current({
				sort: runSort ?? undefined,
				limit: PAGE_SIZE,
				offset: runOffset,
			})
			setResult(r)
		} catch (err) {
			setError(err instanceof Error ? err.message : "Failed to run dashboard")
		} finally {
			setRunning(false)
			onRunningChange?.(false)
		}
	}

	// Auto-run on open (the initial epoch fires this effect on mount too),
	// and again on every later bump: Apply (`reset: true`) also resets this
	// table's sort/page to the first page; Refresh (`reset: false`) reruns it
	// exactly as it stands.
	useEffect(() => {
		if (epoch.reset) {
			setSort(null)
			setOffset(0)
			void doRun({ sort: null, offset: 0 })
		} else {
			void doRun()
		}
		// eslint-disable-next-line react-hooks/exhaustive-deps
	}, [epoch.n])

	// Clicking a column header cycles the sort on that column: none → asc →
	// desc → none. Any sort change resets the page to the first row.
	function toggleSort(col: number) {
		let next: SortSpec | null
		if (sort && sort.col === col) {
			if (sort.dir === "asc") next = { col, dir: "desc" }
			else if (sort.dir === "desc") next = null
			else next = { col, dir: "asc" }
		} else {
			next = { col, dir: "asc" }
		}
		setSort(next)
		setOffset(0)
		void doRun({ sort: next, offset: 0 })
	}

	function onPage(off: number) {
		setOffset(off)
		void doRun({ offset: off })
	}

	return (
		<div class="pb-3">
			{error ? (
				<div class="alert alert-danger py-2 mx-3 mb-0">{error}</div>
			) : (
				<TableWidgetBody
					result={result}
					sort={sort}
					running={running}
					onToggleSort={toggleSort}
					onPage={onPage}
				/>
			)}
		</div>
	)
}

function TableWidgetBody({
	result,
	sort,
	running,
	onToggleSort,
	onPage,
}: {
	result: RunResult | null
	sort: SortSpec | null
	running: boolean
	onToggleSort: (col: number) => void
	onPage: (offset: number) => void
}) {
	if (!result) {
		return (
			<p class="text-body-secondary px-3 mb-0">
				This dashboard runs automatically; results appear here.
			</p>
		)
	}

	// Past the first page with no rows means we paged off the end (e.g. the
	// data shrank between pages) — invite the user back rather than the
	// generic empty state. Still show the pager so they can go back.
	if (result.rows.length === 0) {
		if (result.offset > 0) {
			return (
				<div class="vstack gap-2">
					<Pager result={result} running={running} onPage={onPage} />
					<p class="text-body-secondary px-3 mb-0">No more rows.</p>
				</div>
			)
		}
		return <p class="text-body-secondary px-3 mb-0">No rows returned.</p>
	}

	// The viewer's local zone code (e.g. "IST"), shown once on timestamptz
	// column headers since the cells themselves are in that zone.
	const tz = tzAbbr()

	// Per decimal column, the widest fractional precision seen in its cells.
	// formatNumber pads every value in that column to this many decimals so
	// the decimal points line up down the column (1.8 → 1.80 next to 5.45).
	const frac = decimalsPerColumn(result)

	return (
		<div>
			<table class="table table-sm table-striped table-hover mb-0">
				<thead>
					<tr>
						{result.columns.map((c, i) => (
							<th
								scope="col"
								key={`${c}-${i}`}
								class={`position-sticky top-0 bg-body text-nowrap ${isNumericType(result.types[i]) ? "text-end" : ""}`}
								style={{ zIndex: 2 }}
							>
								<button
									type="button"
									class="btn btn-link p-0 text-reset text-decoration-none fw-bold"
									disabled={running}
									aria-label={`Sort by ${c}`}
									onClick={() => onToggleSort(i + 1)}
								>
									{c}
									{sort && sort.col === i + 1 && (
										<i
											class={
												sort.dir === "asc"
													? "bi bi-sort-up ms-1"
													: "bi bi-sort-down ms-1"
											}
											aria-hidden
										/>
									)}
								</button>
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
										isNumericType(result.types[j]) ? "text-end" : undefined
									}
								>
									{cellDisplay(cell, result.types[j], frac[j])}
								</td>
							))}
						</tr>
					))}
				</tbody>
				<tfoot>
					<tr>
						<td colspan={result.columns.length} class="text-body-secondary">
							{rowCountText(result)}
						</td>
					</tr>
				</tfoot>
			</table>
			<Pager result={result} running={running} onPage={onPage} />
		</div>
	)
}

// rowCountText renders the footer underneath a SQL table: the range of rows on
// this page out of the (possibly clipped) total — "Showing 1–50 of 50" when
// everything fits, "Showing 1–100 of 900+" when the total exceeds what the
// server counts exactly.
function rowCountText(result: RunResult): string {
	const first = result.offset + 1
	const last = result.offset + result.rows.length
	const total = result.totalExact ? String(result.total) : `${result.total}+`
	return `Showing ${first}–${last} of ${total}`
}

// DataWidget renders a {type:"data"} widget — rows the dashboard code
// computed itself (`rowsToTable(rows)`, capped at 1000 server-side) straight
// from the evaluated layout: no server call, no pager. Sorting is entirely
// client-side (header click cycles asc → desc → none, same as TableWidget),
// and reuses the same cell formatting/alignment (`cellDisplay`,
// `isNumericType`) so a data widget looks identical to a SQL table widget.
// Exported so the edit page's preview renders the same thing.
export function DataWidget({
	widget,
}: {
	widget: Extract<Widget, { type: "data" }>
}) {
	const [sort, setSort] = useState<SortSpec | null>(null)

	if (widget.rows.length === 0) {
		return (
			<div class="pb-3">
				<p class="text-body-secondary px-3 mb-0">No rows returned.</p>
			</div>
		)
	}

	// A column displays as "number" when every non-null cell in it is a JS
	// number, else "text". Numeric columns are fed to cellDisplay as
	// "decimal" (not the server's "number") so fractional values keep their
	// digits — the server's "number" category is integers-only, but these are
	// plain JS numbers that may have a fractional part.
	const numeric = widget.columns.map((_, j) =>
		widget.rows.every((r) => {
			const v = r[j]
			return v === null || v === undefined || typeof v === "number"
		}),
	)
	const frac = widget.columns.map((_, j) => {
		if (!numeric[j]) return 0
		let max = 0
		for (const row of widget.rows) {
			const d = fracDigits(row[j])
			if (d > max) max = d
		}
		return max
	})

	const rows = sort
		? [...widget.rows].sort((a, b) => {
				const j = sort.col - 1
				const av = a[j]
				const bv = b[j]
				const dir = sort.dir === "asc" ? 1 : -1
				if (av === null || av === undefined) {
					return bv === null || bv === undefined ? 0 : 1
				}
				if (bv === null || bv === undefined) return -1
				if (numeric[j]) return dir * ((av as number) - (bv as number))
				return dir * String(av).localeCompare(String(bv))
			})
		: widget.rows

	// Same none → asc → desc → none cycle as TableWidget's toggleSort.
	function toggleSort(col: number) {
		let next: SortSpec | null
		if (sort && sort.col === col) {
			if (sort.dir === "asc") next = { col, dir: "desc" }
			else if (sort.dir === "desc") next = null
			else next = { col, dir: "asc" }
		} else {
			next = { col, dir: "asc" }
		}
		setSort(next)
	}

	return (
		<div class="pb-3">
			<table class="table table-sm table-striped table-hover mb-0">
				<thead>
					<tr>
						{widget.columns.map((c, i) => (
							<th
								scope="col"
								key={`${c}-${i}`}
								class={`position-sticky top-0 bg-body text-nowrap ${numeric[i] ? "text-end" : ""}`}
								style={{ zIndex: 2 }}
							>
								<button
									type="button"
									class="btn btn-link p-0 text-reset text-decoration-none fw-bold"
									aria-label={`Sort by ${c}`}
									onClick={() => toggleSort(i + 1)}
								>
									{c}
									{sort && sort.col === i + 1 && (
										<i
											class={
												sort.dir === "asc"
													? "bi bi-sort-up ms-1"
													: "bi bi-sort-down ms-1"
											}
											aria-hidden
										/>
									)}
								</button>
							</th>
						))}
					</tr>
				</thead>
				<tbody>
					{rows.map((row, i) => (
						<tr key={i}>
							{row.map((cell, j) => (
								<td key={j} class={numeric[j] ? "text-end" : undefined}>
									{cellDisplay(cell, numeric[j] ? "decimal" : "text", frac[j])}
								</td>
							))}
						</tr>
					))}
				</tbody>
			</table>
		</div>
	)
}

// Pager renders the prev/next toolbar BELOW the table (so it never covers
// rows). It is hidden entirely on a single page (offset 0 + no more) so
// simple dashboards look exactly as before.
export function Pager({
	result,
	running,
	onPage,
}: {
	result: RunResult
	running: boolean
	onPage: (offset: number) => void
}) {
	if (result.offset === 0 && !result.hasMore) return null

	const first = result.offset + 1
	const last = result.offset + result.rows.length

	return (
		<div class="hstack gap-2 flex-wrap p-3 pt-2">
			<button
				type="button"
				class="btn btn-outline-secondary small"
				disabled={running || result.offset === 0}
				onClick={() => onPage(Math.max(0, result.offset - result.limit))}
			>
				<i class="bi bi-chevron-left" />
				Prev
			</button>
			<span class="small text-body-secondary">
				Rows {first}–{last}
			</span>
			<button
				type="button"
				class="btn btn-outline-secondary small"
				disabled={running || !result.hasMore}
				onClick={() => onPage(result.offset + result.limit)}
			>
				Next
				<i class="bi bi-chevron-right" />
			</button>
		</div>
	)
}

// isNumericType reports whether a column is a numeric display category — the
// ones we right-align and format with locale grouping.
function isNumericType(type: string): boolean {
	return type === "number" || type === "decimal"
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
//   - "number"/"decimal" go through formatNumber: grouped with locale commas
//     (Indian grammar on an en-IN browser), and decimals padded to `frac`
//     digits so they line up down the column.
//
// Everything else stringifies textually as a Preact expression
// (numbers/bools/strings all render via String()).
function cellDisplay(cell: unknown, type: string, frac = 0): string {
	if (cell === null || cell === undefined) return "∅"
	if (type === "number" || type === "decimal") {
		return formatNumber(cell, type === "decimal" ? frac : 0)
	}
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

// decimalsPerColumn returns, per result column, the maximum fractional digit
// count across that column's non-empty cells. Only "decimal" columns matter
// (integer columns return 0); the value is used to pad decimals so they align.
function decimalsPerColumn(result: RunResult): number[] {
	const out = new Array(result.columns.length).fill(0)
	for (let j = 0; j < result.columns.length; j++) {
		if (result.types[j] !== "decimal") continue
		let max = 0
		for (const row of result.rows) {
			const d = fracDigits(row[j] as number)
			if (d > max) max = d
		}
		out[j] = max
	}
	return out
}

// fracDigits counts the fractional digits a value actually has (5 → 0,
// 1.8 → 1, 5.45 → 2), reading the shortest round-tripping JS representation so
// float noise isn't counted. Handles exponent notation (1e-7 → 7).
function fracDigits(v: unknown): number {
	const n = Number(v)
	if (!Number.isFinite(n) || n === 0) return 0
	const s = n.toString().toLowerCase()
	const e = s.indexOf("e")
	let frac: number
	let exp = 0
	if (e === -1) {
		const dot = s.indexOf(".")
		frac = dot === -1 ? 0 : s.length - dot - 1
	} else {
		frac = s.slice(0, e)
		exp = parseInt(s.slice(e + 1), 10)
		const dot = frac.indexOf(".")
		frac = dot === -1 ? 0 : frac.length - dot - 1
	}
	return Math.max(0, frac - exp)
}

// NumberFormat instances are cached by (frac) so we build each locale+precision
// combo once per dashboard view rather than once per cell.
const fmtCache = new Map<number, Intl.NumberFormat>()

// formatNumber renders a numeric cell with the viewer's locale (so the commas
// follow the browser — Indian grouping on an en-IN browser) and, for decimals,
// exactly `frac` fraction digits so decimal points line up down a column.
// A value that can't be parsed as a number (e.g. a money string like
// "$12,345.67") passes through unchanged rather than mis-formatting.
function formatNumber(cell: unknown, frac: number): string {
	const n = Number(cell)
	if (!Number.isFinite(n)) return String(cell)
	let fmt = fmtCache.get(frac)
	if (!fmt) {
		fmt = new Intl.NumberFormat(undefined, {
			minimumFractionDigits: frac,
			maximumFractionDigits: frac,
		})
		fmtCache.set(frac, fmt)
	}
	return fmt.format(n)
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
