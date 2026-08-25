import { useEffect, useRef, useState } from "preact/hooks"
import type { ChatMessage } from "../types"
import { AgentChat } from "./AgentChat"
import {
	createScript,
	getScript,
	getScriptChat,
	saveScriptChat,
	type ScriptAgentForm,
	scriptAgentChat,
	testScript,
	updateScript,
} from "./lib/api"
import { autoResize } from "./lib/autoResize"
import { formatDuration } from "./lib/time"
import { pendingFromTranscript, useAgentChat } from "./lib/useAgentChat"
import { Tabs } from "./Tabs"

interface ScriptFormProps {
	mode: "create" | "edit"
	editId?: string
}

const STARTER_CODE = `// Runs in a sandbox: fetch, console, sleep, btoa/atob, db — nothing else.
const res = await fetch("https://api.github.com/repos/sharat87/httpbun")
const repo = await res.json()
console.log(repo.full_name, "has", repo.stargazers_count, "stars")
`

function scriptApprovalKey(id: number): string {
	return `dashql:script-approval:${id}`
}

// The browser's IANA zone — the default for a new script's schedule.
const browserTimezone =
	Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC"

// Every zone the browser knows, for the Timezone field's datalist (older
// browsers lack supportedValuesOf; the field is still free text).
const timezoneOptions: string[] = (() => {
	try {
		return Intl.supportedValuesOf("timeZone")
	} catch {
		return []
	}
})()

// Handles /scripts/new and /scripts/{id}/edit. Two panes, side by side on
// lg+ and stacked on phones. Left: the Code tab (the form) and the Output tab
// (the last run's log). Right: the coding Agent and the sandbox Docs.
// Cmd/Ctrl+Enter runs the code, Cmd/Ctrl+S saves.
export function ScriptForm({ mode, editId }: ScriptFormProps) {
	const [title, setTitle] = useState("")
	const [description, setDescription] = useState("")
	const [schedule, setSchedule] = useState("")
	const [timezone, setTimezone] = useState(browserTimezone)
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

	const firstFieldRef = useRef<HTMLInputElement>(null)
	const codeRef = useRef<HTMLTextAreaElement>(null)
	const formRef = useRef<HTMLFormElement>(null)

	const chat = useAgentChat<ScriptAgentForm>({
		initialId: mode === "edit" && editId ? Number(editId) : 0,
		run: (messages, scriptId, approvals) =>
			scriptAgentChat({
				messages,
				form: {
					title,
					description,
					schedule,
					timezone,
					code,
					clientTimezone: browserTimezone,
				},
				scriptId,
				approvals,
			}).then((res) => ({ ...res, targetId: res.scriptId })),
		save: (id, messages) => saveScriptChat(id, messages),
		onForm: (f) => {
			setTitle(f.title)
			setDescription(f.description)
			setSchedule(f.schedule)
			setTimezone(f.timezone)
			setCode(f.code)
		},
		onCreated: (id) => {
			// The agent just created the row: land on its edit route without
			// pushing history, so a refresh comes back here.
			history.replaceState(null, "", `/scripts/${id}/edit`)
		},
		approvalKey: scriptApprovalKey,
	})

	useEffect(() => {
		if (!loading) firstFieldRef.current?.focus()
	}, [loading])

	useEffect(() => {
		const el = codeRef.current
		if (!loading && el) autoResize(el)
	}, [loading, code, leftTab])

	useEffect(() => {
		if (mode !== "edit" || !editId) return
		let cancelled = false
		Promise.all([getScript(editId), getScriptChat(editId)])
			.then(([s, msgs]) => {
				if (cancelled) return
				setTitle(s.title)
				setDescription(s.description)
				setSchedule(s.schedule)
				setTimezone(s.timezone)
				setEnabled(s.enabled)
				setCode(s.code ?? "")
				chat.load(
					msgs,
					pendingFromTranscript(msgs, "run_script", (_args, toolCallId) => ({
						toolCallId,
						label: "Run the script's current code",
					})),
				)
				showAgentRun(msgs)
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

	// The latest run_script result in the transcript becomes the Output tab's
	// content, so an agent-triggered run is readable outside the chat too.
	function showAgentRun(msgs: ChatMessage[]) {
		for (let i = msgs.length - 1; i >= 0; i--) {
			const m = msgs[i]
			if (m.role === "tool" && m.name === "run_script" && m.content) {
				if (m.content.startsWith("denied")) return
				setOutput({ text: m.content, ok: m.content.startsWith("status: ok") })
				return
			}
		}
	}
	useEffect(() => {
		showAgentRun(chat.messages)
	}, [chat.messages])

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
		const spec = { title, description, schedule, timezone, enabled, code }
		try {
			// The agent may already have created the row in create mode.
			let id: number | string
			if (chat.targetId !== 0) {
				await updateScript(chat.targetId, spec)
				id = chat.targetId
			} else {
				id = (await createScript(spec)).id
			}
			if (chat.messages.length > 0) {
				try {
					await saveScriptChat(id, chat.messages)
				} catch (err) {
					console.error("Failed to save agent chat", err)
				}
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
			setCode(`${value.slice(0, s)}  ${value.slice(en)}`)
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

	const cancelHref = chat.targetId ? `/scripts/${chat.targetId}` : "/scripts"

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
										ref={formRef}
										onSubmit={handleSubmit}
										class="vstack gap-3"
										style={{ maxWidth: "48rem" }}
									>
										<header class="d-flex flex-wrap align-items-center gap-2">
											<h1 class="h3 mb-0 flex-grow-1">
												{mode === "create" && !chat.targetId
													? "New script"
													: "Edit script"}
											</h1>
											<a
												role="button"
												class="btn-outline-secondary small"
												href={cancelHref}
											>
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
													Cron. Blank = run by hand only.
												</div>
											</div>
											<div class="vstack gap-1" style={{ flex: "1 1 12rem" }}>
												<label class="form-label mb-0" for="script-timezone">
													Time zone
												</label>
												<input
													id="script-timezone"
													class="form-control"
													list="script-timezones"
													required
													value={timezone}
													onInput={(e) => setTimezone(e.currentTarget.value)}
													autocomplete="off"
													spellcheck={false}
												/>
												<datalist id="script-timezones">
													{timezoneOptions.map((z) => (
														<option key={z} value={z} />
													))}
												</datalist>
												<div class="form-text mt-0">
													The schedule is read in this zone.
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
												rows={12}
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

				<div class="query-form-divider" aria-hidden="true" />

				<div class="query-form-pane d-flex flex-column">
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
									<AgentChat
										messages={chat.messages}
										sending={chat.sending}
										error={chat.error}
										onSend={chat.send}
										pendingApproval={chat.pendingApproval}
										onSubmitApprovals={chat.submitApprovals}
										onDenyAll={chat.denyAll}
										intro="Tell me what this script should do. I write and fix the code, keep the title, description and schedule right, and can run it (with your approval) to check it works."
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
					5-field cron, evaluated in the script's time zone:{" "}
					<code>0 19 * * *</code> daily at 19:00, <code>*/30 * * * *</code>{" "}
					every 30 min, <code>0 9 * * 1</code> Mondays 09:00; also{" "}
					<code>@hourly</code>, <code>@daily</code>, <code>@weekly</code>.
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
