import { useEffect, useRef, useState } from "preact/hooks"
import type { Script } from "../types"
import { DraftNotice, FormButtons, useDraft } from "./EditSidebar"
import { EntityAgentPane } from "./EntityAgentPane"
import { announceChanged, createScript, updateScript } from "./lib/api"
import { navigate } from "./lib/router"
import { autoResize } from "./lib/autoResize"
import { CodeEditor } from "./lib/codeEditor"
import { Tabs } from "./Tabs"

const STARTER_CODE = `// Runs in a sandbox: fetch, console, sleep, btoa/atob, db — nothing else.
async function main(event) {
  const res = await fetch("https://api.github.com/repos/sharat87/httpbun")
  const repo = await res.json()
  console.log(repo.full_name, "has", repo.stargazers_count, "stars", "— trigger:", event.type)
}
`

type SidebarTab = "agent" | "docs" | "form"

// ScriptSidebar is the right half of a script's page while editing
// (EditSidebar.tsx has the shape): the agent focused on this script, the
// sandbox Docs, and the form. `script` is null on /scripts/new. `prompt` is
// a message the page hands the agent (a run's "Send to agent"); it switches
// to the Agent tab and is sent once, then onPromptSent clears it.
export function ScriptSidebar({
	script,
	onDirty,
	prompt,
	onPromptSent,
}: {
	script: Script | null
	onDirty: (dirty: boolean) => void
	prompt?: string
	onPromptSent?: () => void
}) {
	const [tab, setTab] = useState<SidebarTab>("agent")
	useEffect(() => {
		if (prompt) setTab("agent")
	}, [prompt])
	return (
		<Tabs
			label="Sidebar tabs"
			activeKey={tab}
			onTabChange={(k) => setTab(k as SidebarTab)}
			tabs={[
				{
					key: "agent",
					label: "Agent",
					bodyClass: "d-flex flex-column",
					children: (
						<EntityAgentPane
							focus={{ kind: "script", id: script?.id ?? 0 }}
							prompt={prompt}
							onPromptSent={onPromptSent}
							onCreated={(id) => navigate(`/scripts/${id}/edit`)}
							intro={
								script
									? "Tell me what this script should do. I write and fix the code directly — the page beside me follows. I keep the title, description and schedule right, and can run it (with your approval) to check it works."
									: "Tell me what this script should do. I write the code, create the script, and this page follows it. I keep the title, description and schedule right, and can run it (with your approval) to check it works."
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
				{
					key: "form",
					label: "Form",
					bodyClass: "container py-3",
					children: (
						<ScriptForm
							script={script}
							active={tab === "form"}
							onDirty={onDirty}
						/>
					),
				},
			]}
		/>
	)
}

// ScriptForm edits the script by hand, as a draft of the saved row
// (useDraft). Saving persists it and the page reloads; Run now on the page
// runs what is saved. Cmd/Ctrl+S saves.
function ScriptForm({
	script,
	active,
	onDirty,
}: {
	script: Script | null
	// Whether the Form tab is showing; Title is focused when it becomes so.
	active: boolean
	onDirty: (dirty: boolean) => void
}) {
	const draft = useDraft(
		script,
		(s) => ({
			title: s?.title ?? "",
			description: s?.description ?? "",
			schedule: s?.schedule ?? "",
			enabled: s?.enabled ?? true,
			code: s ? (s.code ?? "") : STARTER_CODE,
		}),
		onDirty,
	)
	const { title, description, schedule, enabled, code } = draft.fields
	const [saving, setSaving] = useState(false)
	const [error, setError] = useState("")

	const firstFieldRef = useRef<HTMLInputElement>(null)
	const descriptionRef = useRef<HTMLTextAreaElement>(null)

	useEffect(() => {
		if (active) firstFieldRef.current?.focus()
	}, [active])

	useEffect(() => {
		const el = descriptionRef.current
		if (el) autoResize(el)
	}, [description, active])

	async function handleSubmit(e: Event) {
		e.preventDefault()
		setError("")
		setSaving(true)
		const spec = { title, description, schedule, enabled, code }
		try {
			if (script) {
				await updateScript(script.id, spec)
				draft.saved()
				announceChanged()
			} else {
				const created = await createScript(spec)
				navigate(`/scripts/${created.id}/edit`)
				announceChanged()
			}
		} catch (err) {
			setError(err instanceof Error ? err.message : "Failed to save script")
		} finally {
			setSaving(false)
		}
	}

	return (
		<form
			onSubmit={handleSubmit}
			class="vstack gap-3"
			style={{ maxWidth: "48rem" }}
		>
			{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}

			<DraftNotice
				stale={draft.stale}
				dirty={draft.dirty}
				onLoad={draft.load}
			/>

			<div class="d-flex flex-wrap gap-3">
				<div class="vstack gap-1 flex-grow-1" style={{ minWidth: "12rem" }}>
					<label class="form-label mb-0" for="script-title">
						Title
					</label>
					<input
						ref={firstFieldRef}
						id="script-title"
						class="form-control"
						required
						value={title}
						onInput={(e) => draft.set({ title: e.currentTarget.value })}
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
						onInput={(e) => draft.set({ schedule: e.currentTarget.value })}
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
						draft.set({ description: e.currentTarget.value })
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
					onChange={(e) => draft.set({ enabled: e.currentTarget.checked })}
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
					rekey={String(active)}
					onInput={(code) => draft.set({ code })}
					style={{ whiteSpace: "pre", overflowX: "auto" }}
				/>
				<div class="form-text mt-0">
					Top-level <code>await</code> works. Tab indents; Cmd/Ctrl+S saves.
				</div>
			</div>

			<FormButtons
				creating={!script}
				saving={saving}
				dirty={draft.dirty}
				onRevert={draft.load}
			/>
		</form>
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
					<code>text</code>, <code>html</code>, and <code>attachments</code>{" "}
					(each with <code>filename</code>, <code>contentType</code>,{" "}
					<code>size</code> and <code>await a.text()</code> /{" "}
					<code>a.base64()</code> / <code>a.bytes()</code>). What it returns is
					stored on the run as JSON and shown beside the log — a count, a
					summary. Returning nothing, or a value JSON cannot hold, stores no
					result.
				</dd>
				<dt>
					<code>
						await fetch(url, {"{"}method, headers, body{"}"})
					</code>
				</dt>
				<dd>
					→ <code>{"{status, ok, statusText, url, headers}"}</code> with{" "}
					<code>await res.text()</code> / <code>await res.json()</code>, or{" "}
					<code>await res.bytes()</code> (a <code>Uint8Array</code>) /{" "}
					<code>await res.base64()</code> for a binary response. Body is a
					string, or bytes (a <code>Uint8Array</code> or{" "}
					<code>ArrayBuffer</code>) sent as they are. 60s per request, 10 MB
					response cap.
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
					<code>connection`Title`</code>
				</dt>
				<dd>
					A credential set up on the <a href="/connections">Connections</a>{" "}
					page, by title — a literal title, like <code>db</code>.{" "}
					<code>await connection`Dropbox`.token()</code> resolves to the pasted
					API key, or to a current OAuth access token. Send it yourself in a
					header with <code>fetch</code>. Credentials belong in a connection,
					not in the code. A token printed to the log, thrown or returned is
					replaced by <code>[connection Title]</code>.
				</dd>
				<dt>
					<code>btoa(s)</code>, <code>atob(s)</code>
				</dt>
				<dd>Base64, e.g. for Basic auth headers.</dd>
				<dt>Limits</dt>
				<dd>
					5 min per run (60s when the agent runs it). An uncaught throw or
					timeout marks the run as failed; the log up to that point is kept.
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
