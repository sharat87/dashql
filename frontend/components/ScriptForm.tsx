import { useEffect, useRef, useState } from "preact/hooks"
import type { Script } from "../types"
import {
	createScript,
	getScript,
	type TestRunResult,
	testScript,
	updateScript,
} from "./lib/api"
import { autoResize } from "./lib/autoResize"
import { formatDuration } from "./lib/time"

interface ScriptFormProps {
	mode: "create" | "edit"
	editId?: string
}

const STARTER_CODE = `// Runs in a sandbox: fetch, console, sleep, btoa/atob — nothing else.
const res = await fetch("https://api.github.com/repos/dop251/goja")
const repo = await res.json()
console.log(repo.full_name, "has", repo.stargazers_count, "stars")
`

// Handles /scripts/new and /scripts/{id}/edit. Left: the form (title,
// schedule, code). Right (side by side on lg+, stacked below on phones):
// the output of the last Run, and a reference of the sandbox's globals.
// Cmd/Ctrl+Enter runs the code, Cmd/Ctrl+S saves.
export function ScriptForm({ mode, editId }: ScriptFormProps) {
	const [title, setTitle] = useState("")
	const [description, setDescription] = useState("")
	const [schedule, setSchedule] = useState("")
	const [enabled, setEnabled] = useState(true)
	const [code, setCode] = useState(mode === "create" ? STARTER_CODE : "")

	const [loading, setLoading] = useState(mode === "edit")
	const [saving, setSaving] = useState(false)
	const [error, setError] = useState("")

	const [running, setRunning] = useState(false)
	const [output, setOutput] = useState<TestRunResult | null>(null)

	const firstFieldRef = useRef<HTMLInputElement>(null)
	const codeRef = useRef<HTMLTextAreaElement>(null)
	const formRef = useRef<HTMLFormElement>(null)

	useEffect(() => {
		if (!loading) firstFieldRef.current?.focus()
	}, [loading])

	useEffect(() => {
		const el = codeRef.current
		if (!loading && el) autoResize(el)
	}, [loading])

	useEffect(() => {
		if (mode !== "edit" || !editId) return
		let cancelled = false
		getScript(editId)
			.then((s: Script) => {
				if (cancelled) return
				setTitle(s.title)
				setDescription(s.description)
				setSchedule(s.schedule)
				setEnabled(s.enabled)
				setCode(s.code ?? "")
				setLoading(false)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(err instanceof Error ? err.message : "Failed to load script")
				setLoading(false)
			})
		return () => {
			cancelled = true
		}
	}, [mode, editId])

	async function handleRun() {
		if (running) return
		setRunning(true)
		setOutput(null)
		try {
			setOutput(await testScript(code))
		} catch (err) {
			setOutput({
				log: "",
				error: err instanceof Error ? err.message : "Run failed",
				durationMs: 0,
			})
		} finally {
			setRunning(false)
		}
	}

	async function handleSubmit(e: Event) {
		e.preventDefault()
		setError("")
		setSaving(true)
		const spec = { title, description, schedule, enabled, code }
		try {
			let id: number | string
			if (mode === "create") {
				id = (await createScript(spec)).id
			} else if (editId) {
				await updateScript(editId, spec)
				id = editId
			} else {
				return
			}
			// Full reload so the sidebar picks up the new/renamed script.
			window.location.assign(`/scripts/${id}`)
		} catch (err) {
			setError(err instanceof Error ? err.message : "Failed to save script")
			setSaving(false)
		}
	}

	// Editor keys: Tab indents (two spaces) instead of leaving the field;
	// Cmd/Ctrl+Enter runs; Cmd/Ctrl+S saves.
	function handleCodeKey(e: KeyboardEvent) {
		const el = e.currentTarget as HTMLTextAreaElement
		if (e.key === "Tab" && !e.shiftKey) {
			e.preventDefault()
			const { selectionStart: s, selectionEnd: en, value } = el
			const next = `${value.slice(0, s)}  ${value.slice(en)}`
			setCode(next)
			// Restore the caret after Preact re-renders the value.
			requestAnimationFrame(() => {
				el.selectionStart = el.selectionEnd = s + 2
			})
			return
		}
		if (!(e.metaKey || e.ctrlKey)) return
		if (e.key === "Enter") {
			e.preventDefault()
			void handleRun()
		} else if (e.key.toLowerCase() === "s") {
			e.preventDefault()
			formRef.current?.requestSubmit()
		}
	}

	if (loading) {
		return (
			<div class="container py-4">
				<p class="text-body-tertiary small mb-0">Loading…</p>
			</div>
		)
	}

	return (
		<div class="h-100 overflow-auto">
			<div class="query-form-split">
				<div class="query-form-pane">
					<form
						ref={formRef}
						onSubmit={handleSubmit}
						class="container py-4 vstack gap-3"
						style={{ maxWidth: "48rem" }}
					>
						<header class="d-flex flex-wrap align-items-center gap-2">
							<h1 class="h3 mb-0 flex-grow-1">
								{mode === "create" ? "New script" : "Edit script"}
							</h1>
							{mode === "edit" && editId && (
								<a
									role="button"
									class="btn-outline-secondary small"
									href={`/scripts/${editId}`}
								>
									Cancel
								</a>
							)}
							<button
								type="button"
								class="btn-outline-secondary small"
								disabled={running}
								onClick={() => void handleRun()}
								title="Run without saving (Cmd/Ctrl+Enter)"
							>
								<i class="bi bi-play-fill" />
								{running ? "Running…" : "Run"}
							</button>
							<button
								type="submit"
								class="btn-primary small"
								disabled={saving}
								title="Save (Cmd/Ctrl+S)"
							>
								{saving ? "Saving…" : "Save"}
							</button>
						</header>

						{error && (
							<div class="alert alert-danger py-2 mb-0 small">{error}</div>
						)}

						<div class="d-flex flex-wrap gap-3">
							<div
								class="vstack gap-1 flex-grow-1"
								style={{ minWidth: "12rem" }}
							>
								<label class="form-label mb-0" for="script-title">
									Title
								</label>
								<input
									ref={firstFieldRef}
									id="script-title"
									class="form-control"
									required
									value={title}
									onInput={(e) => setTitle(e.currentTarget.value)}
								/>
							</div>
							<div class="vstack gap-1" style={{ flex: "1 1 12rem" }}>
								<label class="form-label mb-0" for="script-schedule">
									Schedule
								</label>
								<input
									id="script-schedule"
									class="form-control font-monospace"
									placeholder="0 19 * * *"
									value={schedule}
									onInput={(e) => setSchedule(e.currentTarget.value)}
									autocomplete="off"
									spellcheck={false}
								/>
								<div class="form-text mt-0">
									Cron, in the server's time zone. Blank = run by hand only.
								</div>
							</div>
						</div>

						<div class="vstack gap-1">
							<label class="form-label mb-0" for="script-description">
								Description
							</label>
							<input
								id="script-description"
								class="form-control"
								value={description}
								onInput={(e) => setDescription(e.currentTarget.value)}
							/>
						</div>

						<label class="form-check mb-0">
							<input
								type="checkbox"
								class="form-check-input"
								checked={enabled}
								onChange={(e) => setEnabled(e.currentTarget.checked)}
							/>
							<span>
								Enabled{" "}
								<span class="text-body-secondary small">
									— uncheck to pause the schedule without deleting
								</span>
							</span>
						</label>

						<div class="vstack gap-1">
							<label class="form-label mb-0" for="script-code">
								Code
							</label>
							<textarea
								ref={codeRef}
								id="script-code"
								class="form-control font-monospace small"
								rows={16}
								required
								value={code}
								spellcheck={false}
								autocomplete="off"
								autocapitalize="off"
								onInput={(e) => {
									setCode(e.currentTarget.value)
									autoResize(e.currentTarget)
								}}
								onKeyDown={handleCodeKey}
								style={{ whiteSpace: "pre", overflowX: "auto" }}
							/>
							<div class="form-text mt-0">
								Top-level <code>await</code> works. Tab indents; Cmd/Ctrl+Enter
								runs; Cmd/Ctrl+S saves.
							</div>
						</div>
					</form>
				</div>

				<div class="query-form-divider" aria-hidden="true" />

				<div class="query-form-pane">
					<div
						class="container py-4 vstack gap-4"
						style={{ maxWidth: "48rem" }}
					>
						<section class="vstack gap-2">
							<h2 class="h5 mb-0">Output</h2>
							{running ? (
								<p class="text-body-tertiary small mb-0">Running…</p>
							) : output === null ? (
								<p class="text-body-tertiary small mb-0">
									Hit Run to execute the code as-is (not saved), 60s limit.
								</p>
							) : (
								<div class="vstack gap-1">
									<div class="small text-body-secondary">
										{output.error ? (
											<span class="text-danger">Failed</span>
										) : (
											<span class="text-success-emphasis">OK</span>
										)}{" "}
										in {formatDuration(output.durationMs)}
									</div>
									{output.log && <pre class="run-log mb-0">{output.log}</pre>}
									{output.error && (
										<pre class="run-log text-danger mb-0">{output.error}</pre>
									)}
									{!output.log && !output.error && (
										<p class="text-body-tertiary small mb-0">
											(no output — use console.log)
										</p>
									)}
								</div>
							)}
						</section>

						<section class="vstack gap-2 small">
							<h2 class="h5 mb-0">Reference</h2>
							<p class="text-body-secondary mb-0">
								Plain ECMAScript (goja) with these globals. No filesystem, no
								modules, no timers — only what's listed.
							</p>
							<dl class="ref-list mb-0">
								<dt>
									<code>
										await fetch(url, {"{"}method, headers, body{"}"})
									</code>
								</dt>
								<dd>
									→ <code>{"{status, ok, statusText, url, headers}"}</code> with{" "}
									<code>await res.text()</code> / <code>await res.json()</code>.
									Body must be a string. 60s per request, 10 MB response cap.
								</dd>
								<dt>
									<code>console.log/info/warn/error(...)</code>
								</dt>
								<dd>
									Captured into the run log (objects as JSON). Capped at 256 KB.
								</dd>
								<dt>
									<code>await sleep(ms)</code>
								</dt>
								<dd>Pause. Counts against the run's time limit.</dd>
								<dt>
									<code>btoa(s)</code>, <code>atob(s)</code>
								</dt>
								<dd>Base64, e.g. for Basic auth headers.</dd>
								<dt>Limits</dt>
								<dd>
									5 min per scheduled run (60s from this Run button). An
									uncaught throw or timeout marks the run as failed; the log up
									to that point is kept.
								</dd>
								<dt>Schedule</dt>
								<dd>
									5-field cron: <code>0 19 * * *</code> daily at 19:00,{" "}
									<code>*/30 * * * *</code> every 30 min, <code>0 9 * * 1</code>{" "}
									Mondays 09:00; also <code>@hourly</code>, <code>@daily</code>,{" "}
									<code>@weekly</code>.
								</dd>
							</dl>
						</section>
					</div>
				</div>
			</div>
		</div>
	)
}
