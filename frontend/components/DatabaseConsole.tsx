import { useEffect, useRef, useState } from "preact/hooks"
import { DataWidget } from "./DashboardView"
import { type ConsoleResult, queryDatabase } from "./lib/api"
import { CodeEditor } from "./lib/codeEditor"
import { errorMessage } from "./lib/errors"

// The database page's SQL console: the owner types SQL, runs it (the button
// or Cmd/Ctrl+Enter), and sees the last statement's result beneath. It runs
// whatever is typed — any statements, read-write, one transaction — through
// POST /api/databases/:id/query; the agent beside it writes SQL to paste in.
//
// The editor and Run stay put at the top (it shrinks before they scroll
// away); only the results scroll. onRan fires after every successful run so
// the page can refetch the schema, which DDL may have changed.
export function DatabaseConsole({
	databaseId,
	active,
	onRan,
}: {
	databaseId: number
	// Whether the console's tab is showing: the editor re-measures and takes
	// focus when it becomes visible.
	active: boolean
	onRan: () => void
}) {
	// The SQL being written is a draft worth keeping across a reload: it is
	// remembered in this browser, per database. The result is not — it is
	// whatever the database says when the query is run again.
	const draftKey = `dashql:console-sql:${databaseId}`
	const [sql, setSql] = useState(() => {
		try {
			return window.localStorage.getItem(draftKey) ?? ""
		} catch {
			return ""
		}
	})
	useEffect(() => {
		try {
			if (sql) window.localStorage.setItem(draftKey, sql)
			else window.localStorage.removeItem(draftKey)
		} catch {
			// Storage is unavailable (private window, blocked site data): the
			// console works, the draft just isn't remembered.
		}
	}, [sql])
	const [running, setRunning] = useState(false)
	const [result, setResult] = useState<ConsoleResult | null>(null)
	const [error, setError] = useState("")
	const editorRef = useRef<HTMLDivElement | null>(null)

	useEffect(() => {
		if (active) editorRef.current?.querySelector("textarea")?.focus()
	}, [active])

	async function run() {
		if (running || !sql.trim()) return
		setRunning(true)
		setError("")
		try {
			setResult(await queryDatabase(databaseId, sql))
			onRan()
		} catch (err) {
			setResult(null)
			setError(errorMessage(err, "Query failed"))
		} finally {
			setRunning(false)
		}
	}

	return (
		<div class="d-flex flex-column flex-grow-1 min-h-0">
			<div
				ref={editorRef}
				class="vstack gap-2 px-3 py-3 overflow-auto"
				style={{ flex: "0 1 auto", maxHeight: "60%" }}
			>
				<CodeEditor
					class="form-control font-monospace"
					rows={6}
					value={sql}
					spellcheck={false}
					autocapitalize="off"
					rekey={active}
					placeholder="SELECT * FROM … LIMIT 100"
					onInput={setSql}
					onRun={() => void run()}
				/>
				<div class="d-flex flex-wrap align-items-center gap-2">
					<button
						type="button"
						class="btn btn-primary"
						disabled={running || !sql.trim()}
						onClick={() => void run()}
					>
						{running ? (
							<span
								class="spinner-border spinner-border-sm"
								role="status"
								aria-hidden
							/>
						) : (
							<i class="bi bi-play-fill" />
						)}
						Run
					</button>
					<span class="small text-body-secondary">
						⌘/Ctrl+Enter · one transaction, read-write — writes and DDL are real
					</span>
				</div>
				{error && <div class="alert alert-danger py-2 mb-0">{error}</div>}
			</div>

			{result && (
				<div class="min-h-0 overflow-auto border-top" style={{ flex: "1 1 0" }}>
					<p class="small text-body-secondary px-3 pt-2 mb-2">
						{summary(result)}
					</p>
					{result.columns.length > 0 && (
						<DataWidget
							widget={{
								columns: result.columns,
								rows: result.rows,
							}}
							fileName="query.csv"
						/>
					)}
				</div>
			)}
		</div>
	)
}

// summary is the line above the results: the row count for a result set
// (marked when capped), the command tag otherwise, and how many statements
// ran when there were several (the result is the last one's).
function summary(r: ConsoleResult): string {
	let s: string
	if (r.columns.length > 0) {
		const n = r.rows.length
		s = r.truncated
			? `First ${n.toLocaleString()} rows (more exist)`
			: `${n.toLocaleString()} ${n === 1 ? "row" : "rows"}`
	} else {
		s = r.command || "Done"
	}
	if (r.statements > 1) s += ` · last of ${r.statements} statements`
	return s
}
