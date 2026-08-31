import { useEffect, useState } from "preact/hooks"
import type { Param, SortSpec, Widget } from "../types"
import type { RunEpoch } from "./DashboardDetail"
import {
	ParamInput,
	ParamLabel,
	paramsBody,
	renderWidget,
} from "./DashboardDetail"
import { layoutDashboard, previewDashboard } from "./lib/api"

// PreviewDashboard renders the live dashboard view of the CURRENT, unsaved JS
// in the edit form — the same widgets the saved dashboard will show, but laid
// out and run against the code as it stands in the form right now (the code
// itself names its database(s) with db`Title`). It lives in the edit page's
// "Preview" tab (the left pane) so the author can see the result they want
// without saving first.

interface PreviewDashboardProps {
	code: string
	params: Param[]
	// Called with the param specs POST /api/dashboards/layout derives from the
	// current code — the form's `params` state comes from here now, not from
	// a client-side regex over the code textarea.
	onParams: (params: Param[]) => void
	// Whether the Preview tab is currently the visible one (the Tabs component
	// keeps this mounted even when hidden — see the layout effect below).
	active: boolean
}

function defaultValues(params: Param[]): Record<string, string> {
	return Object.fromEntries(
		params.map((p) => [p.name, p.type === "bool" ? "false" : ""]),
	)
}

export function PreviewDashboard({
	code,
	params,
	onParams,
	active,
}: PreviewDashboardProps) {
	const [widgets, setWidgets] = useState<Widget[]>([])
	const [layoutError, setLayoutError] = useState("")
	const [layoutLoading, setLayoutLoading] = useState(false)
	// The code most recently laid out (or attempted), so the effect below can
	// tell "the code changed since we last laid out" from "nothing to do" —
	// null means nothing has been laid out yet (or the code was cleared).
	const [lastLayoutCode, setLastLayoutCode] = useState<string | null>(null)
	const [values, setValues] = useState<Record<string, string>>(() =>
		defaultValues(params),
	)
	// The run epoch every TableWidget reacts to — bumped after a fresh layout
	// (reset: true, since the query may have changed entirely), by Refresh
	// (reset: false, keep each table's sort/page) and by Apply (reset: true).
	const [epoch, setEpoch] = useState<RunEpoch>({ n: 0, reset: false })
	// How many table widgets currently have a preview run in flight.
	const [runningCount, setRunningCount] = useState(0)
	const running = runningCount > 0

	function setTableRunning(r: boolean) {
		setRunningCount((n) => n + (r ? 1 : -1))
	}

	// Keep the param value store in sync with the set of declared params as
	// the code changes: backfill newly-declared params to their default and
	// leave the values the author has already set untouched. (Params that
	// disappear are simply ignored by the bind on the next run.)
	useEffect(() => {
		setValues((prev) => {
			let next = prev
			for (const p of params) {
				if (!(p.name in prev)) {
					next = { ...next, [p.name]: p.type === "bool" ? "false" : "" }
				}
			}
			return next
		})
	}, [params])

	// Re-derive the layout (widgets + param specs) — but only while the
	// Preview tab is actually visible, and only when the code has changed
	// since the last layout. The owner types dashboard code rarely (agents
	// write it), so this is deliberately NOT debounced on keystrokes: typing
	// on the Details tab does nothing until the author switches back here
	// (one layout then, for whatever accumulated), and an agent commit lands
	// immediately if the Preview tab is already showing — a discrete event,
	// not a keystroke stream. This is what feeds `onParams` — the form's
	// params now come from the server's derivation, not a client-side regex
	// over the textarea. A successful layout also bumps the run epoch (reset
	// to the first page: the query may have changed) so every table widget
	// runs against the new code.
	useEffect(() => {
		if (!active) return
		if (code.trim() === "") {
			setWidgets([])
			setLayoutError("")
			// Force the next non-empty code — even a repeat of an earlier
			// value — to lay out again rather than being skipped as "unchanged".
			setLastLayoutCode(null)
			return
		}
		if (code === lastLayoutCode) return
		let cancelled = false
		setLayoutLoading(true)
		layoutDashboard({ code, params })
			.then((res) => {
				if (cancelled) return
				setWidgets(res.widgets)
				setLayoutError("")
				onParams(res.params)
				setEpoch((e) => ({ n: e.n + 1, reset: true }))
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setLayoutError(err instanceof Error ? err.message : "Failed to preview")
				setWidgets([])
			})
			.finally(() => {
				if (!cancelled) {
					setLayoutLoading(false)
					setLastLayoutCode(code)
				}
			})
		return () => {
			cancelled = true
		}
		// eslint-disable-next-line react-hooks/exhaustive-deps
	}, [active, code])

	// Builds the runner a TableWidget calls for its own preview runs: the
	// widget's index plus the current code/params/values (read fresh each
	// call via the closure, not baked in at render time).
	function runTable(index: number) {
		return (opts: { sort?: SortSpec; limit: number; offset: number }) =>
			previewDashboard({
				code,
				params,
				widget: index,
				values: paramsBody(params, values),
				sort: opts.sort,
				limit: opts.limit,
				offset: opts.offset,
			})
	}

	if (code.trim() === "") {
		return (
			<div class="container py-4">
				<div class="text-body-secondary small">
					Write dashboard code to preview the result here.
				</div>
			</div>
		)
	}

	return (
		<div class="h-100 vstack">
			<div class="hstack flex-wrap gap-2 px-3 pt-3">
				<span class="small text-body-secondary">
					Preview of the unsaved dashboard
					{layoutLoading && (
						<>
							{" "}
							<span
								class="spinner-border spinner-border-sm"
								role="status"
								aria-hidden
							/>{" "}
							Loading…
						</>
					)}
				</span>
				<span class="flex-grow-1" />
				<button
					type="button"
					class="btn btn-outline-secondary small"
					disabled={running}
					onClick={() => setEpoch((e) => ({ n: e.n + 1, reset: false }))}
				>
					<i class="bi bi-arrow-clockwise" />
					{running ? "Running…" : "Refresh"}
				</button>
			</div>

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
				{layoutError ? (
					<div class="alert alert-danger py-2 mx-3 mb-0">{layoutError}</div>
				) : widgets.length === 0 ? (
					<p class="text-body-secondary px-3 mb-0">
						{layoutLoading ? "Loading…" : "No widgets yet."}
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
