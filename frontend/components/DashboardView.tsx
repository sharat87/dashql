import { useEffect, useRef, useState } from "preact/hooks"
import type { ComponentChildren } from "preact"
import type { Param, RunResult, SortSpec, Widget } from "../types"
import { localTimeZoneAbbr } from "./lib/time"
import { Markdown } from "./Markdown"

// The dashboard view shared by the live page (DashboardDetail) and the edit
// page's preview (PreviewDashboard): a shared param form above a scrolling
// pane of widgets, each SQL table running, sorting and paging on its own. The
// two differ only in the header they put on top and in how a table is run
// (runDashboard vs previewDashboard), so they pass those in.

// PAGE_SIZE is the rows requested per run — the server's maxDashboardRows.
const PAGE_SIZE = 100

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
interface RunEpoch {
	n: number
	reset: boolean
}

// renderWidget renders one widget of a dashboard's widget list: markdown
// prose, a data widget (rendered straight from the evaluated layout, no
// server call), or a SQL table widget (wired into the page's shared
// run-epoch machinery). Shared by the live dashboard view and the edit
// page's preview so the two stay identical.
function renderWidget(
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

// defaultValues is the param form's starting state: bools off, the rest empty.
export function defaultValues(params: Param[]): Record<string, string> {
	return Object.fromEntries(
		params.map((p) => [p.name, p.type === "bool" ? "false" : ""]),
	)
}

// useDashboardRun holds the state a dashboard view shares across its tables:
// the param form's values, the run epoch every TableWidget reacts to (starts
// at reset:false — on mount each TableWidget's effect fires regardless of
// `reset`, so this only matters for later bumps), and how many table widgets
// have a run in flight. The page owns it (rather than DashboardView) because
// the preview also bumps the epoch after a fresh layout and backfills values
// as the declared params change.
export function useDashboardRun(params: Param[]) {
	const [values, setValues] = useState<Record<string, string>>(() =>
		defaultValues(params),
	)
	const [epoch, setEpoch] = useState<RunEpoch>({ n: 0, reset: false })
	const [runningCount, setRunningCount] = useState(0)

	function setTableRunning(running: boolean) {
		setRunningCount((n) => n + (running ? 1 : -1))
	}

	return {
		values,
		setValues,
		epoch,
		// Re-run every table as it stands (same params, same page).
		refresh: () => setEpoch((e) => ({ n: e.n + 1, reset: false })),
		// Re-run every table from its first page (the params or code changed).
		restart: () => setEpoch((e) => ({ n: e.n + 1, reset: true })),
		running: runningCount > 0,
		setTableRunning,
	}
}

// Runs one table widget with the page's param values (already shaped by
// paramsBody) and its own sort/page.
export type RunWidget = (
	index: number,
	opts: { sort?: SortSpec; limit: number; offset: number },
	params: Record<string, unknown>,
) => Promise<RunResult>

// DashboardView lays out `header`, the shared param form, and the widgets
// pane. `notice` replaces the widgets when there is something to say instead
// (no widgets, a layout error); `paneClass` adds classes to the pane.
export function DashboardView({
	run,
	params,
	widgets,
	runWidget,
	header,
	notice,
	paneClass = "",
}: {
	run: ReturnType<typeof useDashboardRun>
	params: Param[]
	widgets: Widget[]
	runWidget: RunWidget
	header: ComponentChildren
	notice: ComponentChildren
	paneClass?: string
}) {
	const { values, setValues, epoch, running, setTableRunning } = run

	// Builds the runner a TableWidget calls for its own runs: the table's
	// index plus the shared param values (read fresh each call via the
	// closure, not baked in at render time).
	function runTable(index: number) {
		return (opts: { sort?: SortSpec; limit: number; offset: number }) =>
			runWidget(index, opts, paramsBody(params, values))
	}

	return (
		<div class="h-100 vstack">
			{/* Header + controls stay visible; only the widgets scroll beneath. */}
			{header}

			{params.length > 0 && (
				<form
					class="px-3"
					onSubmit={(e) => {
						e.preventDefault()
						run.restart()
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

			<div class={`flex-fill overflow-auto min-h-0${paneClass}`}>
				{notice ??
					widgets.map((w, i) =>
						renderWidget(w, i, epoch, runTable, setTableRunning),
					)}
			</div>
		</div>
	)
}

function ParamLabel({ param }: { param: Param }) {
	return (
		<label class="form-label m-0" for={`param-${param.name}`}>
			{param.name}
		</label>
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
	onRunningChange: (running: boolean) => void
}

// TableWidget owns one table widget's run/sort/page state and renders it
// in-flow in the page's single scrolling pane: it never scrolls on its own,
// and its column headers stay `position-sticky top-0`, sticking relative to
// that shared pane.
function TableWidget({ epoch, run, onRunningChange }: TableWidgetProps) {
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

	async function doRun(runSort: SortSpec | null, runOffset: number) {
		// Use the values passed in (rather than state) so we don't race on a
		// stale read when a header click both flips sort and resets offset in
		// the same render.
		setRunning(true)
		onRunningChange(true)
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
			onRunningChange(false)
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
			void doRun(null, 0)
		} else {
			void doRun(sort, offset)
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
		void doRun(next, 0)
	}

	function onPage(off: number) {
		setOffset(off)
		void doRun(sort, off)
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
	const tz = localTimeZoneAbbr()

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
function DataWidget({ widget }: { widget: Extract<Widget, { type: "data" }> }) {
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
function Pager({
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
