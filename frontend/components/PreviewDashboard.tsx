import { useEffect, useState } from "preact/hooks"
import type { Param, RunResult, SortSpec } from "../types"
import { PAGE_SIZE, ParamInput, ParamLabel, Results } from "./DashboardDetail"
import { previewDashboard } from "./lib/api"

// PreviewDashboard renders the live dashboard view of the CURRENT, unsaved JS
// in the edit form — the same results table the saved dashboard will show, but
// run against the code + database as they stand in the form right now. It
// lives in the edit page's "Preview" tab (the left pane) so the author can
// see the result they want without saving first.

interface PreviewDashboardProps {
	// "" means no database chosen yet — nothing to preview against.
	databaseId: number | ""
	code: string
	params: Param[]
}

function defaultValues(params: Param[]): Record<string, string> {
	return Object.fromEntries(
		params.map((p) => [p.name, p.type === "bool" ? "false" : ""]),
	)
}

export function PreviewDashboard({
	databaseId,
	code,
	params,
}: PreviewDashboardProps) {
	const [values, setValues] = useState<Record<string, string>>(() =>
		defaultValues(params),
	)
	const [result, setResult] = useState<RunResult | null>(null)
	const [running, setRunning] = useState(false)
	const [error, setError] = useState("")
	const [sort, setSort] = useState<SortSpec | null>(null)
	const [offset, setOffset] = useState(0)

	// Keep the param value store in sync with the set of declared params as the
	// SQL changes: backfill newly-declared params to their default and leave
	// the values the author has already set untouched. (Params that disappear
	// from the SQL are simply ignored by the bind on the next run.)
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

	// Runs the current dashboard code against the database. `next` optionally overrides
	// sort/offset (used by sort-header clicks and paging, and to reset paging
	// when the query changes). Reading the passed-in values rather than state
	// avoids racing on a stale read when a header click flips sort + resets
	// offset in the same render.
	async function run(next?: { sort?: SortSpec | null; offset?: number }) {
		if (!databaseId || code.trim() === "") {
			setError(!databaseId ? "Choose a database to preview" : "")
			return
		}
		const runSort = next && "sort" in next ? (next.sort ?? null) : sort
		const runOffset = next && "offset" in next ? next.offset : offset
		setRunning(true)
		setError("")
		// Build the bind map from the inferred param types: bool sends a
		// boolean, number sends Number(v) when non-empty, anything else the text
		// value. Empty optional values are omitted so the param is unbound
		// (NULL) — the `WHERE ($p IS NULL OR col = $p)` idiom.
		const valuesBody: Record<string, unknown> = {}
		for (const p of params) {
			if (p.type === "bool") {
				valuesBody[p.name] = values[p.name] === "true"
				continue
			}
			const v = values[p.name] ?? ""
			if (p.type === "number") {
				if (v !== "") valuesBody[p.name] = Number(v)
				continue
			}
			if (v !== "") valuesBody[p.name] = v
		}
		try {
			const r = await previewDashboard({
				databaseId,
				code,
				params,
				values: valuesBody,
				sort: runSort ?? undefined,
				limit: PAGE_SIZE,
				offset: runOffset,
			})
			setResult(r)
		} catch (err) {
			setError(err instanceof Error ? err.message : "Failed to preview")
		} finally {
			setRunning(false)
		}
	}

	// Auto-run the preview whenever the code or database changes, debounced so
	// the tail of typing settles before a run fires. A change to the code
	// resets paging and sort back to the first page.
	useEffect(() => {
		if (!databaseId || code.trim() === "") return
		setSort(null)
		setOffset(0)
		const t = setTimeout(() => void run({ sort: null, offset: 0 }), 400)
		return () => clearTimeout(t)
		// eslint-disable-next-line react-hooks/exhaustive-deps
	}, [databaseId, code])

	// Clicking a column header cycles sort on that column: none → asc → desc →
	// none, resetting to the first page on any change.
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
		void run({ sort: next, offset: 0 })
	}

	if (!databaseId) {
		return (
			<div class="container py-4">
				<div class="text-body-secondary small">
					Choose a database to preview the result here.
				</div>
			</div>
		)
	}

	return (
		<div class="h-100 vstack">
			<div class="hstack flex-wrap gap-2 px-3 pt-3">
				<span class="small text-body-secondary">
					Preview of the unsaved dashboard
				</span>
				<span class="flex-grow-1" />
				<button
					type="button"
					class="btn btn-outline-secondary small"
					disabled={running}
					onClick={() => void run()}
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
						setOffset(0)
						void run({ offset: 0 })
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

			<div class="flex-fill overflow-hidden pt-3" style={{ minHeight: 0 }}>
				{error ? (
					<div class="alert alert-danger py-2 m-3">{error}</div>
				) : (
					<Results
						result={result}
						sort={sort}
						running={running}
						onToggleSort={toggleSort}
						onPage={(off) => {
							setOffset(off)
							void run({ offset: off })
						}}
					/>
				)}
			</div>
		</div>
	)
}
