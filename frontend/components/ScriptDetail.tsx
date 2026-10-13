import type { ComponentChildren } from "preact"
import { useEffect, useRef, useState } from "preact/hooks"
import type { InboundEmail, Script, ScriptRun } from "../types"
import {
	EditToggle,
	NewEntityNotice,
	SidebarPage,
	useConfirmDiscard,
} from "./EditSidebar"
import {
	CHANGED_EVENT,
	deleteScript,
	getScript,
	getScriptStorage,
	listScriptEmails,
	listScriptRuns,
	putScriptStorage,
	regenerateEmailToken,
	runScript,
} from "./lib/api"
import { formatDateTime, formatDuration, relativeTime } from "./lib/time"
import { usePageTitle } from "./lib/title"
import { ScriptSidebar } from "./ScriptSidebar"

interface ScriptDetailProps {
	// Absent on /scripts/new, where there is nothing to show yet.
	id?: string
	// Whether the sidebar is open (/scripts/{id}/edit).
	editing: boolean
}

// How often to refresh the run list while a run is in flight.
const POLL_MS = 2000

// A script's page: what it is, when it fires, a Run-now button, and the
// retained runs with their logs. A plain scrolling document — the run list
// is the content, not a control surface. While editing, the sidebar sits
// beside it (EditSidebar.tsx).
// A background refresh that failed: the page still shows what it last
// loaded, and says so rather than passing stale data off as current.
function staleNotice(err: unknown): string {
	const why = err instanceof Error ? err.message : "the request failed"
	return `Couldn't refresh this page (${why}). It may be out of date.`
}

export function ScriptDetail({ id, editing }: ScriptDetailProps) {
	const [script, setScript] = useState<Script | null>(null)
	const [runs, setRuns] = useState<ScriptRun[] | null>(null)
	const [emails, setEmails] = useState<InboundEmail[] | null>(null)
	const [storage, setStorage] = useState<Record<string, unknown> | null>(null)
	const [error, setError] = useState("")
	// Set when a background refresh (the poll, the after-agent refetch)
	// failed, cleared by the next one that works.
	const [stale, setStale] = useState("")
	const [starting, setStarting] = useState(false)
	const [regenerating, setRegenerating] = useState(false)
	const [setFormDirty, confirmClose] = useConfirmDiscard()
	usePageTitle(id === undefined ? "New script" : (script?.title ?? null))
	// A message a run's "Send to agent" hands to the sidebar's agent.
	const [agentPrompt, setAgentPrompt] = useState("")
	// Why a ?fix={runId} link (the failure email's) couldn't be honoured.
	const [fixError, setFixError] = useState("")

	// Everything the page shows, fetched together so runs, their receipts and
	// storage never disagree.
	const load = () => {
		const sid = id as string
		return Promise.all([
			getScript(sid),
			listScriptRuns(sid),
			listScriptEmails(sid),
			getScriptStorage(sid),
		])
	}
	const refetch = () =>
		load().then(([s, rs, es, st]) => {
			setScript(s)
			setRuns(rs)
			setEmails(es)
			setStorage(st)
			setStale("")
		})

	useEffect(() => {
		if (id === undefined) return
		let cancelled = false
		setScript(null)
		setRuns(null)
		setEmails(null)
		setStorage(null)
		setError("")
		setStale("")
		load()
			.then(([s, rs, es, st]) => {
				if (cancelled) return
				setScript(s)
				setRuns(rs)
				setEmails(es)
				setStorage(st)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(err instanceof Error ? err.message : "Failed to load script")
			})
		return () => {
			cancelled = true
		}
	}, [id])

	// Poll while any run is in flight so the row flips from running → ok/error
	// on its own. Also refetches the script so nextRunAt stays current, and
	// the emails alongside the runs so the two stay in step.
	const running = runs?.some((r) => r.status === "running") ?? false
	useEffect(() => {
		if (!running) return
		const t = window.setInterval(() => {
			// The next tick retries; until one works the page says it is
			// showing what it last loaded.
			refetch().catch((err: unknown) => setStale(staleNotice(err)))
		}, POLL_MS)
		return () => window.clearInterval(t)
	}, [running, id])

	// Also refetch after the global agent finishes a turn — it may have run
	// this script, toggled it, or otherwise changed things out from under us.
	useEffect(() => {
		if (id === undefined) return
		const onChanged = () => {
			refetch().catch((err: unknown) => setStale(staleNotice(err)))
		}
		window.addEventListener(CHANGED_EVENT, onChanged)
		return () => window.removeEventListener(CHANGED_EVENT, onChanged)
	}, [id])

	// ?fix={runId} — the failure email's "send this run to the agent" link —
	// does what the run's own "Send to agent" does, once the runs are in. The
	// param is dropped from the URL straight away so a reload doesn't resend.
	useEffect(() => {
		if (!runs) return
		const params = new URLSearchParams(window.location.search)
		const fix = params.get("fix")
		if (fix === null) return
		params.delete("fix")
		const qs = params.toString()
		window.history.replaceState(
			window.history.state,
			"",
			window.location.pathname + (qs ? `?${qs}` : "") + window.location.hash,
		)
		const run = runs.find((r) => String(r.id) === fix)
		if (run) {
			setFixError("")
			setAgentPrompt(runPrompt(run))
		} else {
			setFixError(
				`Run ${fix} isn't among this script's last 20 runs, so it can't be sent to the agent.`,
			)
		}
	}, [runs])

	async function handleRunNow() {
		if (!script) return
		setStarting(true)
		try {
			const run = await runScript(script.id)
			setRuns((prev) => [run, ...(prev ?? [])])
		} catch (err) {
			window.alert(err instanceof Error ? err.message : "Run failed to start")
		} finally {
			setStarting(false)
		}
	}

	async function handleRegenerate() {
		if (!script) return
		if (
			script?.emailAddress &&
			!window.confirm(
				"Replace this script's email address? Mail to the old address stops triggering runs immediately.",
			)
		) {
			return
		}
		setRegenerating(true)
		try {
			// The new address replaces the old in place.
			const emailAddress = await regenerateEmailToken(script.id)
			setScript((s) => (s ? { ...s, emailAddress } : s))
		} catch (err) {
			window.alert(err instanceof Error ? err.message : "Regenerate failed")
		} finally {
			setRegenerating(false)
		}
	}

	if (error) {
		return (
			<div class="container py-5 vstack gap-3">
				<div class="alert alert-danger py-2 mb-0">{error}</div>
				<a
					role="button"
					class="btn-outline-secondary align-self-start"
					href="/scripts"
				>
					<i class="bi bi-arrow-left" />
					Back to scripts
				</a>
			</div>
		)
	}
	if (id === undefined) {
		return (
			<SidebarPage
				editing={editing}
				closeHref="/scripts"
				onClose={confirmClose}
				main={
					<NewEntityNotice title="New script">
						Tell the agent what this script should do, or write it in the Form
						tab. It appears here once it's saved.
					</NewEntityNotice>
				}
				sidebar={<ScriptSidebar script={null} onDirty={setFormDirty} />}
			/>
		)
	}
	if (!script || !runs) {
		return (
			<div class="container py-4">
				<p class="text-body-tertiary small mb-0">Loading…</p>
			</div>
		)
	}

	return (
		<SidebarPage
			editing={editing}
			closeHref={`/scripts/${script.id}`}
			onClose={confirmClose}
			main={
				<>
					{stale && (
						<div class="alert alert-warning py-2 small m-3 mb-0">{stale}</div>
					)}
					<ScriptPage
						script={script}
						runs={runs}
						emails={emails}
						storage={storage}
						setStorage={setStorage}
						starting={starting}
						running={running}
						regenerating={regenerating}
						editing={editing}
						onRunNow={() => void handleRunNow()}
						onRegenerate={() => void handleRegenerate()}
						onClose={confirmClose}
						onSendRun={(run) => setAgentPrompt(runPrompt(run))}
						fixError={fixError}
					/>
				</>
			}
			sidebar={
				<ScriptSidebar
					script={script}
					onDirty={setFormDirty}
					prompt={agentPrompt}
					onPromptSent={() => setAgentPrompt("")}
				/>
			}
		/>
	)
}

// ScriptPage is the script's document: header, triggers, storage, runs.
function ScriptPage({
	script,
	runs,
	emails,
	storage,
	setStorage,
	starting,
	running,
	regenerating,
	editing,
	onRunNow,
	onRegenerate,
	onClose,
	onSendRun,
	fixError,
}: {
	script: Script
	runs: ScriptRun[]
	emails: InboundEmail[] | null
	storage: Record<string, unknown> | null
	setStorage: (storage: Record<string, unknown>) => void
	starting: boolean
	running: boolean
	regenerating: boolean
	editing: boolean
	onRunNow: () => void
	onRegenerate: () => void
	onClose: (e: Event) => void
	onSendRun: (run: ScriptRun) => void
	fixError: string
}) {
	return (
		<div class="container py-4 vstack gap-4" style={{ maxWidth: "56rem" }}>
			<header class="vstack gap-2">
				<div class="d-flex flex-wrap align-items-center gap-2">
					<h1 class="h3 mb-0 text-break">{script.title}</h1>
					<span class="flex-grow-1" />
					<button
						type="button"
						class="btn-primary small"
						disabled={starting || running}
						onClick={onRunNow}
					>
						<i class="bi bi-play-fill" />
						{running ? "Running…" : "Run now"}
					</button>
					<EditToggle
						editing={editing}
						viewHref={`/scripts/${script.id}`}
						editHref={`/scripts/${script.id}/edit`}
						onClose={onClose}
					/>
					<DeleteButton id={script.id} />
				</div>
				{script.description && (
					<p class="text-body-secondary mb-0 text-break">
						{script.description}
					</p>
				)}
				{(script.databases ?? []).length > 0 && (
					<div class="d-flex align-items-center gap-2 text-body-secondary small">
						<i class="bi bi-database" />
						<span>
							Uses{" "}
							{(script.databases ?? []).map((db, i) => (
								<>
									{i > 0 && ", "}
									<span class="fw-semibold">{db}</span>
								</>
							))}
						</span>
					</div>
				)}
			</header>
			{fixError && <div class="alert alert-danger py-2 mb-0">{fixError}</div>}

			<section class="vstack gap-2">
				<h2 class="h5 mb-0">Runs</h2>
				{runs.length === 0 ? (
					<p class="text-body-secondary small mb-0">
						No runs yet. Hit "Run now" to try it.
					</p>
				) : (
					<div class="vstack gap-1">
						{runs.map((r, i) => (
							<RunRow
								key={r.id}
								run={r}
								open={i === 0}
								editHref={`/scripts/${script.id}/edit`}
								onSend={() => onSendRun(r)}
							/>
						))}
					</div>
				)}
			</section>

			<ScheduleTriggerSection script={script} />

			<EmailTriggerSection
				address={script.emailAddress}
				emails={emails}
				runs={runs}
				regenerating={regenerating}
				onRegenerate={onRegenerate}
			/>

			<StorageSection id={script.id} storage={storage} onChange={setStorage} />
		</div>
	)
}

// Every trigger reads the same way: a heading with its glyph, its current
// state beneath, and help that stays out of the way until asked for. The
// question mark is a one-shot — once the help is out, it stays out for the
// life of the page and the button is gone.
function TriggerSection({
	title,
	icon,
	help,
	children,
}: {
	title: string
	icon: string
	help: ComponentChildren
	children: ComponentChildren
}) {
	const [helpShown, setHelpShown] = useState(false)
	return (
		<section class="vstack gap-2">
			<div class="d-flex align-items-center gap-2">
				<h2 class="h5 mb-0 d-flex align-items-center gap-2">
					<i class={`bi ${icon} text-body-tertiary`} />
					{title}
				</h2>
				{!helpShown && (
					<button
						type="button"
						class="btn btn-link small text-decoration-none text-body-tertiary"
						aria-label={`What is the ${title.toLowerCase()}?`}
						title={`What is the ${title.toLowerCase()}?`}
						onClick={() => setHelpShown(true)}
					>
						<i class="bi bi-question-circle" />
					</button>
				)}
			</div>
			{helpShown && <p class="text-body-secondary small mb-0">{help}</p>}
			{children}
		</section>
	)
}

// ScheduleTriggerSection: the cron the scheduler fires on, and when it next
// fires in the reader's own zone.
function ScheduleTriggerSection({ script }: { script: Script }) {
	return (
		<TriggerSection
			title="Schedule trigger"
			icon="bi-clock"
			help={
				<>
					A 5-field cron expression, always in UTC, run by the scheduler. Ask
					the agent for the timing in your own words ("every weekday at 7pm my
					time") and it writes the cron. Without one the script runs only when
					another trigger fires it, or from "Run now".
				</>
			}
		>
			<div class="d-flex flex-wrap gap-3 small text-body-secondary">
				<span>
					<code class="text-reset">{script.schedule || "manual only"}</code>
					{script.schedule && <> UTC</>}
				</span>
				{!script.enabled ? (
					<span class="text-warning-emphasis">Disabled</span>
				) : script.nextRuns && script.nextRuns.length > 0 ? (
					<span>
						Next runs {relativeTime(script.nextRuns[0])}:{" "}
						{script.nextRuns.map((r) => formatDateTime(r)).join(", ")}{" "}
						<span class="text-body-tertiary">(your time)</span>
					</span>
				) : null}
			</div>
		</TriggerSection>
	)
}

// EmailTriggerSection shows the script's email address and how mail to it
// behaves: one run per received message, with the message passed to
// main(event) as an `email` event (`event.from`, `event.subject`, …).
function EmailTriggerSection({
	address,
	emails,
	runs,
	regenerating,
	onRegenerate,
}: {
	address?: string
	emails: InboundEmail[] | null
	runs: ScriptRun[]
	regenerating: boolean
	onRegenerate: () => void
}) {
	// A message whose run is in the Runs list is already shown there, with the
	// same sender, subject and outcome; only the rest needs its own row.
	const shown = new Set(runs.map((r) => r.id))
	const unrun = (emails ?? []).filter((e) => !e.run || !shown.has(e.run.id))
	return (
		<TriggerSection
			title="Email trigger"
			icon="bi-envelope"
			help={
				<>
					An email to this address runs the script, with the message passed to{" "}
					<code>main(event)</code> as an <code>event</code> of type{" "}
					<code>email</code>: <code>event.from</code>,{" "}
					<code>event.subject</code>, <code>event.text</code>,{" "}
					<code>event.html</code>, and <code>event.attachments</code> (names
					only).
				</>
			}
		>
			{address ? (
				<div class="d-flex flex-wrap align-items-center gap-2">
					<code class="text-break flex-grow-1">{address}</code>
					<EmailCopyButton text={address} />
					<RegenerateButton
						label="Regenerate"
						regenerating={regenerating}
						onClick={onRegenerate}
					/>
				</div>
			) : (
				<div>
					<RegenerateButton
						label="Create address"
						regenerating={regenerating}
						onClick={onRegenerate}
					/>
				</div>
			)}
			{unrun.length > 0 && (
				<div class="vstack gap-1">
					<h3 class="small fw-semibold mb-0">Mail that didn't run</h3>
					<div class="vstack gap-1">
						{unrun.map((e) => (
							<EmailRow key={e.id} email={e} />
						))}
					</div>
				</div>
			)}
		</TriggerSection>
	)
}

// One received message: when it came in, who it was from, its subject, and
// what it did — a run's status glyph, why it was skipped, or "ran" when the
// run itself has since been pruned.
function EmailRow({ email }: { email: InboundEmail }) {
	return (
		<div class="d-flex flex-wrap align-items-center gap-2 px-2 py-1 small border rounded">
			<span
				class="text-body-tertiary text-nowrap"
				title={formatDateTime(email.receivedAt)}
			>
				{formatDateTime(email.receivedAt)}
			</span>
			<span
				class="text-body-tertiary text-truncate"
				style={{ minWidth: 0, flex: "0 1 auto" }}
				title={email.from}
			>
				{email.from}
			</span>
			<span
				class="text-truncate"
				style={{ minWidth: 0, flex: "1 1 auto" }}
				title={email.subject}
			>
				{email.subject}
			</span>
			<EmailOutcome email={email} />
		</div>
	)
}

function EmailOutcome({ email }: { email: InboundEmail }) {
	if (email.run) return <RunStatus status={email.run.status} />
	if (email.skipped) {
		return (
			<span class="text-body-tertiary text-nowrap">
				skipped: {email.skipped}
			</span>
		)
	}
	return <span class="text-body-tertiary text-nowrap">ran</span>
}

function RegenerateButton({
	label,
	regenerating,
	onClick,
}: {
	label: string
	regenerating: boolean
	onClick: () => void
}) {
	return (
		<button
			type="button"
			class="btn-outline-secondary text-nowrap"
			disabled={regenerating}
			onClick={onClick}
		>
			<i class="bi bi-arrow-repeat" />
			{regenerating ? "Working…" : label}
		</button>
	)
}

function EmailCopyButton({ text }: { text: string }) {
	const [copied, setCopied] = useState(false)
	async function copy() {
		try {
			await navigator.clipboard.writeText(text)
		} catch {
			const ta = document.createElement("textarea")
			ta.value = text
			document.body.appendChild(ta)
			ta.select()
			document.execCommand("copy")
			document.body.removeChild(ta)
		}
		setCopied(true)
		window.setTimeout(() => setCopied(false), 2000)
	}
	return (
		<button
			type="button"
			class="btn btn-outline-secondary text-nowrap"
			onClick={copy}
		>
			<i class="bi bi-clipboard" />
			{copied ? "Copied" : "Copy"}
		</button>
	)
}

// StorageSection shows the script's $storage — its own key/value store,
// carried across runs, and where a script keeps cursors, counters and API
// keys/tokens so they never sit in the code.
function StorageSection({
	id,
	storage,
	onChange,
}: {
	id: number
	storage: Record<string, unknown> | null
	onChange: (storage: Record<string, unknown>) => void
}) {
	const [adding, setAdding] = useState(false)
	return (
		<TriggerSection
			title="Storage"
			icon="bi-box-seam"
			help={
				<>
					A script's own key/value store (<code>$storage</code>), carried across
					runs. This is where a script keeps cursors, counters and — importantly
					— API keys/tokens, so they never sit in the code.
					<code>
						$storage.set({"{"}k: v{"}"})
					</code>{" "}
					writes, <code>$storage.get("k")</code> reads.
				</>
			}
		>
			{storage === null ? (
				<p class="text-body-tertiary small mb-0">Loading…</p>
			) : Object.keys(storage).length === 0 ? (
				<p class="text-body-tertiary small mb-0">
					Nothing stored. Keys set by the script (<code>$storage.set</code>) or
					here show up.
				</p>
			) : (
				<div class="vstack gap-1">
					{Object.entries(storage).map(([key, value]) => (
						<StorageRow
							key={key}
							id={id}
							name={key}
							value={value}
							onChange={onChange}
						/>
					))}
				</div>
			)}
			{adding ? (
				<StorageSetForm id={id} onChange={onChange} />
			) : (
				<div>
					<button
						type="button"
						class="btn-outline-secondary small"
						onClick={() => setAdding(true)}
					>
						<i class="bi bi-plus-lg" />
						Set a key
					</button>
				</div>
			)}
		</TriggerSection>
	)
}

// One stored key: its name, its current value as JSON, and a way to clear it.
function StorageRow({
	id,
	name,
	value,
	onChange,
}: {
	id: number
	name: string
	value: unknown
	onChange: (storage: Record<string, unknown>) => void
}) {
	const [busy, setBusy] = useState(false)
	const json = JSON.stringify(value)
	return (
		<div class="d-flex flex-wrap align-items-center gap-2 px-2 py-1 small border rounded">
			<span class="font-monospace fw-bold text-nowrap">{name}</span>
			<span
				class="text-body-secondary text-truncate"
				style={{ minWidth: 0, flex: "1 1 auto" }}
				title={json}
			>
				{json}
			</span>
			<button
				type="button"
				class="btn-outline-secondary small"
				disabled={busy}
				onClick={async () => {
					if (!window.confirm(`Clear "${name}" from storage?`)) return
					setBusy(true)
					try {
						onChange(await putScriptStorage(id, { [name]: null }))
					} catch (err) {
						window.alert(err instanceof Error ? err.message : "Clear failed")
					} finally {
						setBusy(false)
					}
				}}
			>
				<i class="bi bi-x-lg" />
				Clear
			</button>
		</div>
	)
}

// A small form to set one storage key by hand — the value is entered as
// JSON, so a string needs its own quotes ("sk_live_…" vs. sk_live_…).
function StorageSetForm({
	id,
	onChange,
}: {
	id: number
	onChange: (storage: Record<string, unknown>) => void
}) {
	const [key, setKey] = useState("")
	const [value, setValue] = useState("")
	const [error, setError] = useState("")
	const [busy, setBusy] = useState(false)

	async function handleSubmit(e: Event) {
		e.preventDefault()
		const name = key.trim()
		if (!name) {
			setError("Key name is required.")
			return
		}
		let parsed: unknown
		try {
			parsed = JSON.parse(value)
		} catch {
			setError("Not valid JSON — quotes matter around a string value.")
			return
		}
		setError("")
		setBusy(true)
		try {
			onChange(await putScriptStorage(id, { [name]: parsed }))
			setKey("")
			setValue("")
		} catch (err) {
			setError(err instanceof Error ? err.message : "Set failed")
		} finally {
			setBusy(false)
		}
	}

	return (
		<form
			class="d-flex flex-wrap align-items-start gap-2"
			onSubmit={(e) => void handleSubmit(e)}
		>
			<input
				type="text"
				class="form-control"
				style={{ flex: "1 1 10rem" }}
				placeholder="key"
				value={key}
				onInput={(e) => setKey((e.target as HTMLInputElement).value)}
			/>
			<div class="vstack gap-1" style={{ flex: "2 1 16rem", minWidth: 0 }}>
				<input
					type="text"
					class="form-control font-monospace"
					placeholder='"sk_live_…" or 42'
					value={value}
					onInput={(e) => setValue((e.target as HTMLInputElement).value)}
				/>
				<div class="form-text">
					JSON, e.g. "sk_live_…" or 42 — quotes matter
				</div>
				{error && <div class="text-danger small">{error}</div>}
			</div>
			<button type="submit" class="btn-primary" disabled={busy}>
				<i class="bi bi-check-lg" />
				{busy ? "Setting…" : "Set"}
			</button>
		</form>
	)
}

// A run's one-line summary; expands to the log. The latest run starts open.
// `open` is only the initial state — the user's toggling is theirs to keep,
// even as polling swaps in fresh run objects (the row is keyed by id).
// A finished run's body ends with "Send to agent", which opens the sidebar
// (a link to `editHref`) and hands the agent this run to look into.
function RunRow({
	run,
	open,
	editHref,
	onSend,
}: {
	run: ScriptRun
	open: boolean
	editHref: string
	onSend: () => void
}) {
	const initialOpen = useRef(open)
	const hasBody = run.log !== "" || run.error !== "" || run.result !== undefined
	return (
		<details class="border rounded" open={initialOpen.current && hasBody}>
			<summary class="d-flex flex-wrap align-items-center gap-2 px-2 py-1 small">
				<RunStatus status={run.status} />
				<span title={formatDateTime(run.startedAt)}>
					{formatDateTime(run.startedAt)}
				</span>
				<RunTrigger trigger={run.trigger} />
				{run.email && (
					<>
						<span
							class="text-body-tertiary text-truncate"
							style={{ minWidth: 0, flex: "0 1 auto" }}
							title={run.email.from}
						>
							{run.email.from}
						</span>
						<span
							class="text-truncate"
							style={{ minWidth: 0, flex: "1 1 auto" }}
							title={run.email.subject}
						>
							{run.email.subject}
						</span>
					</>
				)}
				{run.durationMs !== undefined && (
					<span class="text-body-tertiary">
						{formatDuration(run.durationMs)}
					</span>
				)}
				{run.status === "error" && (
					<span class="text-danger text-truncate" style={{ minWidth: 0 }}>
						{run.error.split("\n")[0]}
					</span>
				)}
			</summary>
			{(hasBody || run.status !== "running") && (
				<div class="border-top px-2 py-1">
					{run.result !== undefined && (
						<pre class="run-log mb-0">{formatResult(run.result)}</pre>
					)}
					{run.log && <pre class="run-log mb-0">{run.log}</pre>}
					{run.error && <pre class="run-log text-danger mb-0">{run.error}</pre>}
					{run.status !== "running" && (
						<div class="d-flex justify-content-end py-1">
							<a
								role="button"
								class="btn-outline-secondary small"
								href={editHref}
								onClick={(e) => {
									// A modified click opens a new tab (App.tsx leaves it to
									// the browser), which this page can't hand a prompt to.
									if (!isModifiedClick(e)) onSend()
								}}
							>
								<i class="bi bi-chat-dots" />
								Send to agent
							</a>
						</div>
					)}
				</div>
			)}
		</details>
	)
}

function isModifiedClick(e: MouseEvent): boolean {
	return e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey
}

// runPrompt is the message "Send to agent" sends: which run, in words the
// user would recognise in the chat, and what to do about it. The agent reads
// the run itself (get_script_run) — the log isn't pasted into the thread.
function runPrompt(run: ScriptRun): string {
	const when = formatDateTime(run.startedAt)
	const how = run.email
		? `on an email from ${run.email.from}, "${run.email.subject}"`
		: run.trigger === "email"
			? "on an email"
			: run.trigger === "manual"
				? "run by hand"
				: "on its schedule"
	const ended =
		run.status === "error"
			? "It failed."
			: "It finished, but its output shows something isn't right."
	return `Look at run ${run.id} of this script, from ${when} ${how}. ${ended} Read the run, work out what went wrong, and fix the script so a run like it does the right thing.`
}

// formatResult renders main(event)'s return value the way a console would:
// objects and arrays pretty-printed as JSON, primitives in their native
// string form (strings bare, so a result of "7 orders" reads as text, not
// `"7 orders"`).
function formatResult(value: unknown): string {
	if (typeof value === "string") return value
	return JSON.stringify(value, null, 2)
}

// One glyph per status, shared with the Scripts list and the sidebar.
// A run's trigger as a glyph: what started this run, in the width of an
// icon, since the row's words are better spent on time and errors.
function RunTrigger({ trigger }: { trigger: ScriptRun["trigger"] }) {
	switch (trigger) {
		case "email":
			return <i class="bi bi-envelope text-body-tertiary" title="email" />
		case "manual":
			return <i class="bi bi-play-circle text-body-tertiary" title="manual" />
		default:
			return <i class="bi bi-clock text-body-tertiary" title="schedule" />
	}
}

export function RunStatus({ status }: { status: ScriptRun["status"] }) {
	switch (status) {
		case "ok":
			return (
				<i class="bi bi-check-circle-fill text-success-emphasis" title="ok" />
			)
		case "error":
			return <i class="bi bi-x-circle-fill text-danger" title="error" />
		default:
			return (
				<span
					class="spinner-border spinner-border-sm text-body-secondary"
					role="status"
					title="running"
				/>
			)
	}
}

function DeleteButton({ id }: { id: number }) {
	const [busy, setBusy] = useState(false)
	return (
		<button
			type="button"
			class="btn-outline-danger small"
			disabled={busy}
			onClick={async () => {
				if (!window.confirm("Delete this script and its run history?")) return
				setBusy(true)
				try {
					await deleteScript(id)
					// Full reload so the sidebar's script list refreshes too.
					window.location.assign("/scripts")
				} catch (err) {
					window.alert(err instanceof Error ? err.message : "Delete failed")
					setBusy(false)
				}
			}}
		>
			<i class="bi bi-trash3" />
			{busy ? "Deleting…" : "Delete"}
		</button>
	)
}
