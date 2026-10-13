import { useEffect, useRef, useState } from "preact/hooks"
import type { ComponentChildren } from "preact"
import type { Param, RunResult, SortSpec, Widget } from "../types"
import { saveFile } from "./lib/api"
import { titleSlug } from "./lib/slug"
import { readQuery, useQueryProjection } from "./lib/urlState"
import { localTimeZoneAbbr } from "./lib/time"
import { Markdown } from "./Markdown"
import { Modal } from "./Modal"

// The dashboard view (DashboardDetail puts its header on top and says how a
// table is run and acted on): a shared param form above a scrolling pane of
// widgets, each SQL table running, sorting and paging on its own.

// PAGE_SIZE is the rows requested per run — the server's maxDashboardRows.
const PAGE_SIZE = 100

// paramsBody builds the run bind-values object from the declared
// param specs and the form's string values: a bool sends a boolean, a number
// sends Number(v) when non-empty, anything else sends the text value. Empty
// optional values are omitted so the param is unbound (NULL) — the
// `WHERE ($p IS NULL OR col = $p)` idiom. (The server stringifies and
// Postgres coerces at bind, so the type only picks the widget; it never gates
// correctness.)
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
// run-epoch machinery).
function renderWidget(
	w: Widget,
	i: number,
	epoch: RunEpoch,
	runTable: (
		id: string,
	) => (opts: {
		sort?: SortSpec
		limit: number
		offset: number
	}) => Promise<RunResult>,
	onRunningChange: (running: boolean) => void,
	actOnWidget: ActWidget,
	exportTable: (id: string) => (sort: SortSpec | null) => Promise<void>,
	fileStem: string,
) {
	if (w.type === "markdown") {
		return (
			<div key={i} class="px-3 pb-3" style={{ maxWidth: "720px" }}>
				<Markdown text={w.text} class="markdown-doc" />
			</div>
		)
	}
	if (w.type === "data") {
		return (
			<DataWidget
				key={i}
				widget={w}
				fileName={`${fileStem}-${i}.csv`}
				urlKey={`t${i}`}
			/>
		)
	}
	return (
		<TableWidget
			key={i}
			widget={w}
			epoch={epoch}
			urlKey={`t${i}`}
			run={runTable(w.id)}
			onRunningChange={onRunningChange}
			act={(action, rows) => actOnWidget(w.id, action, rows)}
			exportCsv={exportTable(w.id)}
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
// the page restarts the runs when it reloads a new version of the dashboard.
//
// The values the tables last ran with (`applied` — set by every run, not by
// typing) are kept in the URL as `p.{name}`, and the form starts from them,
// so a reload or a link shows the dashboard as it was being viewed. Values
// typed but not yet applied are the form's own and are not kept.
export function useDashboardRun(params: Param[]) {
	const [values, setValues] = useState<Record<string, string>>(() => ({
		...defaultValues(params),
		...Object.fromEntries(
			params.flatMap((p) => {
				const v = readQuery(`p.${p.name}`)
				return v === null ? [] : [[p.name, v]]
			}),
		),
	}))
	const [applied, setApplied] = useState(values)
	const [epoch, setEpoch] = useState<RunEpoch>({ n: 0, reset: false })
	const [runningCount, setRunningCount] = useState(0)
	// A value still at its default stays out of the URL.
	const defaults = defaultValues(params)
	useQueryProjection(
		Object.fromEntries(
			params.map((p) => {
				const v = applied[p.name] ?? defaults[p.name]
				return [`p.${p.name}`, v === defaults[p.name] ? null : v]
			}),
		),
	)

	function setTableRunning(running: boolean) {
		setRunningCount((n) => n + (running ? 1 : -1))
	}

	return {
		values,
		setValues,
		epoch,
		// Re-run every table as it stands (same params, same page).
		refresh: () => {
			setApplied(values)
			setEpoch((e) => ({ n: e.n + 1, reset: false }))
		},
		// Re-run every table from its first page (the params or code changed).
		restart: () => {
			setApplied(values)
			setEpoch((e) => ({ n: e.n + 1, reset: true }))
		},
		running: runningCount > 0,
		setTableRunning,
	}
}

// Runs one table widget (by its id) with the page's param values (already
// shaped by paramsBody) and its own sort/page.
export type RunWidget = (
	id: string,
	opts: { sort?: SortSpec; limit: number; offset: number },
	params: Record<string, unknown>,
) => Promise<RunResult>

// Runs one of a table widget's actions on rows as the table showed them
// (column → value).
export type ActWidget = (
	id: string,
	action: "delete" | "update",
	rows: Record<string, unknown>[],
) => Promise<unknown>

// Downloads one table widget, every row, as CSV with the page's param values
// and the table's own sort.
export type ExportWidget = (
	id: string,
	sort: SortSpec | undefined,
	params: Record<string, unknown>,
) => Promise<void>

// DashboardView lays out `header`, the shared param form, and the widgets
// pane. `notice` replaces the widgets when there is something to say instead
// (no widgets, a load error).
export function DashboardView({
	run,
	params,
	widgets,
	runWidget,
	actOnWidget,
	exportWidget,
	title,
	header,
	notice,
}: {
	run: ReturnType<typeof useDashboardRun>
	params: Param[]
	widgets: Widget[]
	runWidget: RunWidget
	actOnWidget: ActWidget
	exportWidget: ExportWidget
	// The dashboard's title, which names its downloads.
	title: string
	header: ComponentChildren
	notice: ComponentChildren
}) {
	const { values, setValues, epoch, running, setTableRunning } = run

	// Builds the runner a TableWidget calls for its own runs: the table's
	// id plus the shared param values (read fresh each call via the
	// closure, not baked in at render time).
	function runTable(id: string) {
		return (opts: { sort?: SortSpec; limit: number; offset: number }) =>
			runWidget(id, opts, paramsBody(params, values))
	}

	// The same for a table's CSV download.
	function exportTable(id: string) {
		return (sort: SortSpec | null) =>
			exportWidget(id, sort ?? undefined, paramsBody(params, values))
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
							<tr class="d-print-none">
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

			<div class={"flex-fill overflow-auto min-h-0"}>
				{notice ??
					widgets.map((w, i) =>
						renderWidget(
							w,
							i,
							epoch,
							runTable,
							setTableRunning,
							actOnWidget,
							exportTable,
							titleSlug(title),
						),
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

// A table's sort and page as one query value, "{col}.{dir}.{offset}" (col
// and dir empty when unsorted), or null for the unsorted first page — which
// is then absent from the URL.
function encodeTableView(sort: SortSpec | null, offset: number): string | null {
	if (!sort && offset === 0) return null
	return `${sort ? sort.col : ""}.${sort ? sort.dir : ""}.${offset}`
}

function decodeTableView(v: string | null): {
	sort: SortSpec | null
	offset: number
} {
	const [col, dir, off] = (v ?? "").split(".")
	const c = Number(col)
	const o = Number(off)
	return {
		sort:
			Number.isInteger(c) && c >= 1 && (dir === "asc" || dir === "desc")
				? { col: c, dir }
				: null,
		offset: Number.isInteger(o) && o > 0 ? o : 0,
	}
}

interface TableWidgetProps {
	// The widget as the code described it — its actions, if any.
	widget: Extract<Widget, { type: "table" }>
	// The query-string key this table keeps its sort and page under.
	urlKey: string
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
	// Runs one of this table's actions.
	act: (
		action: "delete" | "update",
		rows: Record<string, unknown>[],
	) => Promise<unknown>
	// Downloads this table, every row, as CSV in the given sort.
	exportCsv: (sort: SortSpec | null) => Promise<void>
}

// TableWidget owns one table widget's run/sort/page state and renders it
// in-flow in the page's single scrolling pane, which owns vertical scrolling.
// The table itself sits in a `table-responsive` box that scrolls only
// sideways, so a wide table moves alone instead of dragging every other
// widget off-screen.
function TableWidget({
	widget,
	urlKey,
	epoch,
	run,
	onRunningChange,
	act,
	exportCsv,
}: TableWidgetProps) {
	const [result, setResult] = useState<RunResult | null>(null)
	const [running, setRunning] = useState(false)
	const [error, setError] = useState("")
	// Sort and page start from the URL and are kept there, so a reload shows
	// the page that was on screen.
	const [sort, setSort] = useState<SortSpec | null>(
		() => decodeTableView(readQuery(urlKey)).sort,
	)
	const [offset, setOffset] = useState(
		() => decodeTableView(readQuery(urlKey)).offset,
	)
	useQueryProjection({ [urlKey]: encodeTableView(sort, offset) })
	// Row indices into the current page, for the selection bar. Every run
	// replaces the page, so every run clears it.
	const [selected, setSelected] = useState<Set<number>>(new Set())
	// The rows a delete is waiting on the user to confirm, and the row the
	// edit form is open on.
	const [deleting, setDeleting] = useState<number[] | null>(null)
	const [editing, setEditing] = useState<number | null>(null)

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
			setSelected(new Set())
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
	function runEpoch() {
		if (epoch.reset) {
			setSort(null)
			setOffset(0)
			void doRun(null, 0)
		} else {
			void doRun(sort, offset)
		}
	}

	// A bump can arrive on its own (an agent turn ended) while the delete or
	// edit dialog is open. Those hold row indices into the page on screen, so
	// the run waits for the dialog to close rather than swap the rows under it.
	const epochPending = useRef(false)
	useEffect(() => {
		if (deleting || editing !== null) {
			epochPending.current = true
			return
		}
		runEpoch()
		// eslint-disable-next-line react-hooks/exhaustive-deps
	}, [epoch.n])

	function closeDialog() {
		setDeleting(null)
		setEditing(null)
		if (epochPending.current) {
			epochPending.current = false
			runEpoch()
		}
	}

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

	// Runs an action on rows of the current page, then re-runs this table as
	// it stands. Throws (for the dialog to show) when the server refuses.
	async function applyAction(
		action: "delete" | "update",
		rows: Record<string, unknown>[],
	) {
		await act(action, rows)
		setDeleting(null)
		setEditing(null)
		if (epochPending.current) {
			epochPending.current = false
			runEpoch()
			return
		}
		await doRun(sort, offset)
	}

	const actions: TableActions | null =
		widget.delete || widget.update
			? {
					enabled: !running,
					canDelete: !!widget.delete,
					canEdit: !!widget.update,
					selected,
					toggle: (i) =>
						setSelected((prev) => {
							const next = new Set(prev)
							if (next.has(i)) next.delete(i)
							else next.add(i)
							return next
						}),
					toggleAll: () =>
						setSelected((prev) =>
							result && prev.size < result.rows.length
								? new Set(result.rows.map((_, i) => i))
								: new Set(),
						),
					onDelete: (rows) => setDeleting(rows),
					onEdit: (i) => setEditing(i),
				}
			: null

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
					actions={actions}
					onExport={() => exportCsv(sort)}
				/>
			)}
			{actions && result && selected.size > 0 && (
				<SelectionBar
					actions={actions}
					onClear={() => setSelected(new Set())}
				/>
			)}
			{result && deleting && (
				<ConfirmDelete
					count={deleting.length}
					onClose={closeDialog}
					onConfirm={() =>
						applyAction(
							"delete",
							deleting.map((i) => rowObject(result, i)),
						)
					}
				/>
			)}
			{result && editing !== null && (
				<EditRow
					result={result}
					row={editing}
					fields={widget.edit ?? []}
					onClose={closeDialog}
					onSave={(row) => applyAction("update", [row])}
				/>
			)}
		</div>
	)
}

// TableActions is what a table with delete/update actions hands its body:
// the selection, and what each control does. `enabled` is false while the
// table runs.
interface TableActions {
	enabled: boolean
	canDelete: boolean
	canEdit: boolean
	selected: Set<number>
	toggle: (row: number) => void
	toggleAll: () => void
	onDelete: (rows: number[]) => void
	onEdit: (row: number) => void
}

// rowObject is one row of a run as column → value, the shape an action binds
// its $names from.
function rowObject(result: RunResult, i: number): Record<string, unknown> {
	return Object.fromEntries(
		result.columns.map((c, j) => [c, result.rows[i][j]]),
	)
}

// SelectionBar sticks to the bottom of the pane while rows are selected, so
// its buttons stay in reach however far the table scrolls. It is also the
// phone's only way to act on rows (the per-row buttons are desktop-only):
// select one to edit it, any number to delete them.
function SelectionBar({
	actions,
	onClear,
}: {
	actions: TableActions
	onClear: () => void
}) {
	const rows = [...actions.selected].sort((a, b) => a - b)
	return (
		<div
			class="position-sticky bottom-0 bg-body border-top hstack flex-wrap gap-2 px-3 py-2 d-print-none"
			style={{ zIndex: 2 }}
		>
			<span class="small">{rows.length} selected</span>
			<span class="flex-grow-1" />
			{actions.canEdit && rows.length === 1 && (
				<button
					type="button"
					class="btn btn-outline-secondary small"
					disabled={!actions.enabled}
					onClick={() => actions.onEdit(rows[0])}
				>
					<i class="bi bi-pencil" />
					Edit
				</button>
			)}
			{actions.canDelete && (
				<button
					type="button"
					class="btn btn-outline-danger small"
					disabled={!actions.enabled}
					onClick={() => actions.onDelete(rows)}
				>
					<i class="bi bi-trash3" />
					Delete
				</button>
			)}
			<button
				type="button"
				class="btn btn-outline-secondary small"
				onClick={onClear}
			>
				<i class="bi bi-x-lg" />
				Clear
			</button>
		</div>
	)
}

// ConfirmDelete is the one guard on a delete: there is no undo, so every
// delete — one row or many — is confirmed here first.
function ConfirmDelete({
	count,
	onClose,
	onConfirm,
}: {
	count: number
	onClose: () => void
	onConfirm: () => Promise<void>
}) {
	const [busy, setBusy] = useState(false)
	const [error, setError] = useState("")
	const noun = count === 1 ? "this row" : `these ${count} rows`
	return (
		<Modal
			title={count === 1 ? "Delete row?" : `Delete ${count} rows?`}
			onClose={onClose}
		>
			<p class="mb-0">
				This deletes {noun} from the database. It can't be undone.
			</p>
			{error && <div class="alert alert-danger py-2 mb-0">{error}</div>}
			<button
				type="button"
				class="btn btn-danger align-self-start"
				disabled={busy}
				onClick={async () => {
					setBusy(true)
					setError("")
					try {
						await onConfirm()
					} catch (err) {
						setError(err instanceof Error ? err.message : "Delete failed")
						setBusy(false)
					}
				}}
			>
				<i class="bi bi-trash3" />
				{busy ? "Deleting…" : "Delete"}
			</button>
		</Modal>
	)
}

// fieldText is a cell as the edit form's starting text: empty for NULL, JSON
// for a json value, the bare date for a date.
function fieldText(cell: unknown, type: string): string {
	if (cell === null || cell === undefined) return ""
	if (typeof cell === "object") return JSON.stringify(cell)
	if (type === "date") return String(cell).slice(0, 10)
	return String(cell)
}

// EditRow is the update action's form: one field per $name before the
// update's WHERE, prefilled from the row and typed from its column. Saving
// sends the whole row with those fields replaced — the rest fill the WHERE.
// A field left empty that was NULL stays NULL, and an empty number or date is
// NULL; an emptied text field is the empty string.
function EditRow({
	result,
	row,
	fields,
	onClose,
	onSave,
}: {
	result: RunResult
	row: number
	fields: string[]
	onClose: () => void
	onSave: (row: Record<string, unknown>) => Promise<void>
}) {
	const original = rowObject(result, row)
	const typeOf = (name: string) =>
		result.types[result.columns.indexOf(name)] ?? "text"
	const [values, setValues] = useState<Record<string, string>>(() =>
		Object.fromEntries(
			fields.map((f) => [f, fieldText(original[f], typeOf(f))]),
		),
	)
	const [busy, setBusy] = useState(false)
	const [error, setError] = useState("")

	function edited(): Record<string, unknown> {
		const out = { ...original }
		for (const f of fields) {
			const t = typeOf(f)
			const v = values[f]
			if (t === "bool") out[f] = v === "true"
			else if (v === "" && (original[f] === null || t !== "text")) out[f] = null
			else out[f] = v
		}
		return out
	}

	return (
		<Modal title="Edit row" onClose={onClose}>
			<form
				class="vstack gap-3"
				onSubmit={async (e) => {
					e.preventDefault()
					setBusy(true)
					setError("")
					try {
						await onSave(edited())
					} catch (err) {
						setError(err instanceof Error ? err.message : "Save failed")
						setBusy(false)
					}
				}}
			>
				{fields.map((f) => {
					const t = typeOf(f)
					const id = `edit-${f}`
					const set = (v: string) => setValues((prev) => ({ ...prev, [f]: v }))
					if (t === "bool") {
						return (
							<label key={f} class="form-check mb-0" for={id}>
								<input
									id={id}
									class="form-check-input"
									type="checkbox"
									checked={values[f] === "true"}
									onChange={(e) =>
										set(
											(e.target as HTMLInputElement).checked ? "true" : "false",
										)
									}
								/>{" "}
								{f}
							</label>
						)
					}
					return (
						<div key={f}>
							<label class="form-label" for={id}>
								{f}
							</label>
							{t === "text" ? (
								<textarea
									id={id}
									class="form-control"
									rows={3}
									value={values[f]}
									onInput={(e) => set((e.target as HTMLTextAreaElement).value)}
								/>
							) : (
								<input
									id={id}
									class="form-control"
									type={t === "date" ? "date" : "text"}
									inputmode={isNumericType(t) ? "decimal" : undefined}
									value={values[f]}
									onInput={(e) => set((e.target as HTMLInputElement).value)}
								/>
							)}
						</div>
					)
				})}
				{error && <div class="alert alert-danger py-2 mb-0">{error}</div>}
				<button
					type="submit"
					class="btn btn-primary align-self-start"
					disabled={busy}
				>
					<i class="bi bi-check-lg" />
					{busy ? "Saving…" : "Save"}
				</button>
			</form>
		</Modal>
	)
}

function TableWidgetBody({
	result,
	sort,
	running,
	onToggleSort,
	onPage,
	actions,
	onExport,
}: {
	result: RunResult | null
	sort: SortSpec | null
	running: boolean
	onToggleSort: (col: number) => void
	onPage: (offset: number) => void
	actions: TableActions | null
	onExport: () => Promise<void>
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

	// A table with actions gets a checkbox column first and, on a wide
	// screen, a column of per-row buttons last. Phones select instead.
	const allSelected = !!actions && actions.selected.size === result.rows.length

	return (
		<div>
			<div class="table-responsive">
				<table class="table table-sm table-striped table-hover mb-0">
					<thead>
						<tr>
							{actions && (
								<th
									scope="col"
									class="position-sticky top-0 bg-body d-print-none"
									style={{ zIndex: 2, width: "1px" }}
								>
									<input
										class="form-check-input"
										type="checkbox"
										aria-label="Select every row on this page"
										disabled={!actions.enabled}
										checked={allSelected}
										onChange={actions.toggleAll}
									/>
								</th>
							)}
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
							{actions && (
								<th
									scope="col"
									class="position-sticky top-0 bg-body d-none d-lg-table-cell d-print-none"
									style={{ zIndex: 2, width: "1px" }}
									aria-label="Actions"
								/>
							)}
						</tr>
					</thead>
					<tbody>
						{result.rows.map((row, i) => (
							<tr key={i}>
								{actions && (
									<td class="d-print-none">
										<input
											class="form-check-input"
											type="checkbox"
											aria-label={`Select row ${result.offset + i + 1}`}
											disabled={!actions.enabled}
											checked={actions.selected.has(i)}
											onChange={() => actions.toggle(i)}
										/>
									</td>
								)}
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
								{actions && (
									<td class="d-none d-lg-table-cell text-nowrap d-print-none">
										{actions.canEdit && (
											<button
												type="button"
												class="btn btn-link small text-body-tertiary"
												aria-label="Edit row"
												title="Edit row"
												disabled={!actions.enabled}
												onClick={() => actions.onEdit(i)}
											>
												<i class="bi bi-pencil" />
											</button>
										)}
										{actions.canDelete && (
											<button
												type="button"
												class="btn btn-link small text-body-tertiary"
												aria-label="Delete row"
												title="Delete row"
												disabled={!actions.enabled}
												onClick={() => actions.onDelete([i])}
											>
												<i class="bi bi-trash3" />
											</button>
										)}
									</td>
								)}
							</tr>
						))}
					</tbody>
					<tfoot>
						<tr>
							<td
								colspan={result.columns.length + (actions ? 2 : 0)}
								class="text-body-secondary"
							>
								<div class="hstack flex-wrap gap-2">
									<span>{rowCountText(result)}</span>
									<CsvButton onExport={onExport} />
								</div>
							</td>
						</tr>
					</tfoot>
				</table>
			</div>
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

// CsvButton sits in a table's footer and downloads the table as CSV — for a
// SQL table every row, not just the page. A failed download says why beside
// it until the next try.
function CsvButton({ onExport }: { onExport: () => Promise<void> | void }) {
	const [busy, setBusy] = useState(false)
	const [error, setError] = useState("")

	async function click() {
		setBusy(true)
		setError("")
		try {
			await onExport()
		} catch (err) {
			setError(err instanceof Error ? err.message : "Download failed")
		} finally {
			setBusy(false)
		}
	}

	return (
		<span class="hstack flex-wrap gap-2 d-print-none">
			<button
				type="button"
				class="btn btn-link p-0 small text-decoration-none"
				title="Download as CSV"
				disabled={busy}
				onClick={click}
			>
				<i class="bi bi-download" />
				{busy ? "Downloading…" : "CSV"}
			</button>
			{error && <span class="small text-danger">{error}</span>}
		</span>
	)
}

// toCsv renders rows as CSV text (RFC 4180): a header of column names, then
// one line per row. A cell is quoted when it holds a comma, a quote or a line
// break; null is the empty cell; objects are written as JSON.
function toCsv(columns: string[], rows: unknown[][]): string {
	const cell = (v: unknown): string => {
		if (v === null || v === undefined) return ""
		const s = typeof v === "object" ? JSON.stringify(v) : String(v)
		return /[",\r\n]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s
	}
	return [columns, ...rows].map((r) => r.map(cell).join(",") + "\r\n").join("")
}

// DataWidget renders a {type:"data"} widget — rows the dashboard code
// computed itself (`rowsToTable(rows)`, capped at 1000 server-side) straight
// from the evaluated layout: no server call, no pager. Sorting is entirely
// client-side (header click cycles asc → desc → none, same as TableWidget),
// and reuses the same cell formatting/alignment (`cellDisplay`,
// `isNumericType`) so a data widget looks identical to a SQL table widget.
//
// Its CSV download is built here from the rows in hand, in the order shown.
export function DataWidget({
	widget,
	fileName,
	urlKey,
}: {
	widget: Pick<Extract<Widget, { type: "data" }>, "columns" | "rows">
	fileName: string
	// The query-string key the sort is kept under (a dashboard's widget);
	// absent where the rows are not part of the page's address (the SQL
	// console's result).
	urlKey?: string
}) {
	const [sort, setSort] = useState<SortSpec | null>(() =>
		urlKey ? decodeTableView(readQuery(urlKey)).sort : null,
	)
	useQueryProjection(urlKey ? { [urlKey]: encodeTableView(sort, 0) } : {})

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
		<div class="pb-3 table-responsive">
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
				<tfoot>
					<tr>
						<td colspan={widget.columns.length} class="text-body-secondary">
							<div class="hstack flex-wrap gap-2">
								<span>
									{rows.length} {rows.length === 1 ? "row" : "rows"}
								</span>
								<CsvButton
									onExport={() =>
										saveFile(
											new Blob([toCsv(widget.columns, rows)], {
												type: "text/csv;charset=utf-8",
											}),
											fileName,
										)
									}
								/>
							</div>
						</td>
					</tr>
				</tfoot>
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
		<div class="hstack gap-2 flex-wrap p-3 pt-2 d-print-none">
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
