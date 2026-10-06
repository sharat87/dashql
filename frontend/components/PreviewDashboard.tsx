import { useEffect, useState } from "preact/hooks"
import type { Param, Widget } from "../types"
import { DashboardView, useDashboardRun } from "./DashboardView"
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
	// The shared run state: param values, the run epoch every TableWidget
	// reacts to (bumped after a fresh layout with reset: true, since the query
	// may have changed entirely, by Refresh with reset: false, and by Apply),
	// and how many table widgets have a preview run in flight.
	const run = useDashboardRun(params)
	const { setValues } = run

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
				run.restart()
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
		<DashboardView
			run={run}
			params={params}
			widgets={widgets}
			runWidget={(index, opts, body) =>
				previewDashboard({
					code,
					params,
					widget: index,
					values: body,
					sort: opts.sort,
					limit: opts.limit,
					offset: opts.offset,
				})
			}
			paneClass=" pt-3"
			header={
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
						disabled={run.running}
						onClick={run.refresh}
					>
						<i class="bi bi-arrow-clockwise" />
						{run.running ? "Running…" : "Refresh"}
					</button>
				</div>
			}
			notice={
				layoutError ? (
					<div class="alert alert-danger py-2 mx-3 mb-0">{layoutError}</div>
				) : widgets.length === 0 ? (
					<p class="text-body-secondary px-3 mb-0">
						{layoutLoading ? "Loading…" : "No widgets yet."}
					</p>
				) : null
			}
		/>
	)
}
