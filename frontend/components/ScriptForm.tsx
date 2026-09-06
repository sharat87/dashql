import { useEffect, useRef, useState } from "preact/hooks"
import {
	AgentPaneClose,
	AgentPaneOpener,
	EntityAgentPane,
	useAgentPane,
} from "./EntityAgentPane"
import {
	createScript,
	getScript,
	listScriptRuns,
	testScript,
	updateScript,
} from "./lib/api"
import { autoResize } from "./lib/autoResize"
import { CodeEditor } from "./lib/codeEditor"
import { formatDuration } from "./lib/time"
import { Tabs } from "./Tabs"

interface ScriptFormProps {
	mode: "create" | "edit"
	editId?: string
}

const STARTER_CODE = `// Runs in a sandbox: fetch, console, sleep, btoa/atob, db — nothing else.
async function main(event) {
  const res = await fetch("https://api.github.com/repos/sharat87/httpbun")
  const repo = await res.json()
  console.log(repo.full_name, "has", repo.stargazers_count, "stars", "— trigger:", event.type)
}
`

// Handles /scripts/new and /scripts/{id}/edit. Two panes, side by side on
// lg+ and stacked on phones. Left: the Code tab (the form) and the Output tab
// (the last run's log). Right: the agent focused on this script (it edits
// the row; the form reloads after every turn) and the sandbox Docs.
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
	// The Output tab's content: the last Run from here, or the agent's last
	// approved run (its tool result, verbatim).
	const [output, setOutput] = useState<{
		text: string
		ok: boolean
		durationMs?: number
	} | null>(null)

	const [leftTab, setLeftTab] = useState<"code" | "output">("code")
	const [rightTab, setRightTab] = useState<"agent" | "docs">("agent")
	const [agentShown, toggleAgent] = useAgentPane()

	const firstFieldRef = useRef<HTMLInputElement>(null)
	const descriptionRef = useRef<HTMLTextAreaElement>(null)

	useEffect(() => {
		if (!loading) firstFieldRef.current?.focus()
	}, [loading])

	useEffect(() => {
		const el = descriptionRef.current
		if (!loading && el) autoResize(el)
	}, [loading, description, leftTab])

	// Load the script when editing, and again after every agent turn (the
	// agent edits the row; the form is a view of it). A run the agent made
	// lands in the Output tab, so it is readable outside the chat too.
	const [rowVersion, setRowVersion] = useState(0)
	useEffect(() => {
		if (mode !== "edit" || !editId) return
		let cancelled = false
		getScript(editId)
			.then((s) => {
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
		if (rowVersion > 0) {
			listScriptRuns(editId)
				.then((runs) => {
					if (cancelled || runs.length === 0) return
					const run = runs[0]
					if (run.trigger !== "manual" || run.status === "running") return
					const text = run.error
						? `${run.log}${run.log ? "\n" : ""}${run.error}`
						: run.log || "(no output — use console.log)"
					setOutput({
						text,
						ok: run.status === "ok",
						durationMs: run.durationMs,
					})
				})
				.catch(() => {})
		}
		return () => {
			cancelled = true
		}
	}, [mode, editId, rowVersion])

	async function handleRun() {
		if (running) return
		setRunning(true)
		setLeftTab("output")
		setOutput(null)
		try {
			const res = await testScript(code)
			const text = res.error
				? `${res.log}${res.log ? "\n" : ""}${res.error}`
				: res.log || "(no output — use console.log)"
			setOutput({ text, ok: !res.error, durationMs: res.durationMs })
		} catch (err) {
			setOutput({
				text: err instanceof Error ? err.message : "Run failed",
				ok: false,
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
			if (mode === "edit" && editId) {
				await updateScript(editId, spec)
				id = editId
			} else {
				id = (await createScript(spec)).id
			}
			// Full reload so the sidebar picks up the new/renamed script.
			window.location.assign(`/scripts/${id}`)
		} catch (err) {
			setError(err instanceof Error ? err.message : "Failed to save script")
			setSaving(false)
		}
	}

	if (loading) {
		return (
			<div class="container py-4">
				<p class="text-body-tertiary small mb-0">Loading…</p>
			</div>
		)
	}

	const cancelHref =
		mode === "edit" && editId ? `/scripts/${editId}` : "/scripts"

	return (
		<div class="h-100 overflow-auto">
			<div class="query-form-split">
				<div class="query-form-pane d-flex flex-column">
					<Tabs
						label="Script tabs"
						activeKey={leftTab}
						onTabChange={(k) => setLeftTab(k as "code" | "output")}
						tabs={[
							{
								key: "code",
								label: "Code",
								bodyClass: "container py-3",
								children: (
									<form
										onSubmit={handleSubmit}
										class="vstack gap-3"
										style={{ maxWidth: "48rem" }}
									>
										<header class="d-flex flex-wrap align-items-center gap-2">
											<h1 class="h3 mb-0 flex-grow-1">
												{mode === "create" ? "New script" : "Edit script"}
											</h1>
											<a
												role="button"
												class="btn-outline-secondary small"
												href={cancelHref}
											>
												<i class="bi bi-x-lg" />
												Cancel
											</a>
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
												<i class="bi bi-check-lg" />
												{saving ? "Saving…" : "Save"}
											</button>
										</header>

										{error && (
											<div class="alert alert-danger py-2 mb-0 small">
												{error}
											</div>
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
													Cron, in UTC. Blank = run by hand only.
												</div>
											</div>
										</div>

										<div class="vstack gap-1">
											<label class="form-label mb-0" for="script-description">
												Description
											</label>
											<textarea
												ref={descriptionRef}
												id="script-description"
												class="form-control"
												rows={2}
												value={description}
												onInput={(e) => {
													setDescription(e.currentTarget.value)
													autoResize(e.currentTarget)
												}}
												style={{ minHeight: "auto", resize: "none" }}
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
											<CodeEditor
												id="script-code"
												class="form-control font-monospace small"
												rows={12}
												required
												value={code}
												spellcheck={false}
												autocomplete="off"
												autocapitalize="off"
												onInput={setCode}
												onRun={() => void handleRun()}
												style={{ whiteSpace: "pre", overflowX: "auto" }}
											/>
											<div class="form-text mt-0">
												Top-level <code>await</code> works. Tab indents;
												Cmd/Ctrl+Enter runs; Cmd/Ctrl+S saves.
											</div>
										</div>
									</form>
								),
							},
							{
								key: "output",
								label: "Output",
								bodyClass: "container py-3",
								children: (
									<div class="vstack gap-2">
										{running ? (
											<p class="text-body-tertiary small mb-0">Running…</p>
										) : output === null ? (
											<p class="text-body-tertiary small mb-0">
												Nothing has run yet. Run executes the code as-is (not
												saved) with a 60s limit; the agent's runs land here too.
											</p>
										) : (
											<>
												<div class="small text-body-secondary">
													{output.ok ? (
														<span class="text-success-emphasis">OK</span>
													) : (
														<span class="text-danger">Failed</span>
													)}
													{output.durationMs !== undefined && (
														<> in {formatDuration(output.durationMs)}</>
													)}
												</div>
												<pre
													class={`run-log mb-0${output.ok ? "" : " text-danger"}`}
													style={{ maxHeight: "none" }}
												>
													{output.text}
												</pre>
											</>
										)}
									</div>
								),
							},
						]}
					/>
				</div>

				{agentShown ? (
					<div class="query-form-divider" aria-hidden="true" />
				) : (
					<AgentPaneOpener onOpen={toggleAgent} />
				)}

				{agentShown && (
					<div class="query-form-pane d-flex flex-column position-relative">
						<AgentPaneClose onClose={toggleAgent} />
						<Tabs
							label="Agent tabs"
							activeKey={rightTab}
							onTabChange={(k) => setRightTab(k as "agent" | "docs")}
							tabs={[
								{
									key: "agent",
									label: "Agent",
									bodyClass: "d-flex flex-column",
									children: (
										<EntityAgentPane
											focus={{
												kind: "script",
												id: editId ? Number(editId) : 0,
											}}
											onChanged={() => setRowVersion((v) => v + 1)}
											onCreated={(id) =>
												window.location.assign(`/scripts/${id}/edit`)
											}
											intro={
												mode === "create"
													? "Tell me what this script should do. I write the code, create the script, and this page follows it. I keep the title, description and schedule right, and can run it (with your approval) to check it works."
													: "Tell me what this script should do. I write and fix the code directly — the form follows. I keep the title, description and schedule right, and can run it (with your approval) to check it works."
											}
											placeholder="What should this script do?"
										/>
									),
								},
								{
									key: "docs",
									label: "Docs",
									bodyClass: "container py-3",
									children: <SandboxDocs />,
								},
							]}
						/>
					</div>
				)}
			</div>
		</div>
	)
}

// What a script can do — the sandbox's globals and limits.
function SandboxDocs() {
	return (
		<section class="vstack gap-2 small" style={{ maxWidth: "48rem" }}>
			<p class="text-body-secondary mb-0">
				Plain ECMAScript (goja) with these globals. No filesystem, no modules,
				no timers — only what's listed.
			</p>
			<dl class="ref-list mb-0">
				<dt>
					<code>function main(event)</code>
				</dt>
				<dd>
					The entry point, called once per run with the triggering event.{" "}
					<code>event.type</code> is <code>"schedule"</code>,{" "}
					<code>"manual"</code>, or <code>"email"</code>; an <code>email</code>{" "}
					event adds <code>from</code>, <code>to</code>, <code>subject</code>,{" "}
					<code>text</code>, <code>html</code>, and <code>attachments</code>.
					The return value is ignored.
				</dd>
				<dt>
					<code>
						await fetch(url, {"{"}method, headers, body{"}"})
					</code>
				</dt>
				<dd>
					→ <code>{"{status, ok, statusText, url, headers}"}</code> with{" "}
					<code>await res.text()</code> / <code>await res.json()</code>. Body
					must be a string. 60s per request, 10 MB response cap.
				</dd>
				<dt>
					<code>console.log/info/warn/error(...)</code>
				</dt>
				<dd>Captured into the run log (objects as JSON). Capped at 256 KB.</dd>
				<dt>
					<code>await sleep(ms)</code>
				</dt>
				<dd>Pause. Counts against the run's time limit.</dd>
				<dt>
					<code>db`Title`</code>
				</dt>
				<dd>
					One of your configured databases, by title — a template tag with a
					literal title (no <code>{"${...}"}</code>), so the databases a script
					uses are visible in its source.{" "}
					<code>await d.query(sql, ...args)</code> → rows as plain objects (keys
					in column order); <code>await d.exec(sql, ...args)</code> → rows
					affected. Parameters are <code>$1, $2, …</code>. Reads and writes. 30s
					per statement, 10000 rows per query; failures throw.
				</dd>
				<dt>
					<code>btoa(s)</code>, <code>atob(s)</code>
				</dt>
				<dd>Base64, e.g. for Basic auth headers.</dd>
				<dt>Limits</dt>
				<dd>
					5 min per scheduled run (60s from the Run button and the agent). An
					uncaught throw or timeout marks the run as failed; the log up to that
					point is kept.
				</dd>
				<dt>Schedule</dt>
				<dd>
					5-field cron, always UTC: <code>0 19 * * *</code> daily at 19:00,{" "}
					<code>*/30 * * * *</code> every 30 min, <code>0 9 * * 1</code> Mondays
					09:00; also <code>@hourly</code>, <code>@daily</code>,{" "}
					<code>@weekly</code>.
				</dd>
				<dt>Agent</dt>
				<dd>
					Edits are syntax-checked and saved as they happen. A run the agent
					asks for needs your approval — the script may call external APIs.
				</dd>
			</dl>
		</section>
	)
}
