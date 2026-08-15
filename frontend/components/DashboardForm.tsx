import { useEffect, useRef, useState } from "preact/hooks"
import type {
	ChatMessage,
	Database,
	Param,
	ParamType,
	SchemaTable,
} from "../types"
import { AgentChat } from "./AgentChat"
import {
	agentChat,
	createDashboard,
	deleteDashboard,
	getDashboard,
	getDashboardChat,
	getSchema,
	listDatabases,
	saveDashboardChat,
	updateDashboard,
	verifyDashboard,
} from "./lib/api"
import { autoResize } from "./lib/autoResize"
import { titleSlug } from "./lib/slug"
import { submitSqlForm } from "./lib/sqlShortcut"

const paramTypes: ParamType[] = ["text", "number", "bool", "date"]

// parseParamNames extracts the bind-param names in a SQL template, in
// first-seen order and deduped. It mirrors internal/server/queryparams.go: a
// bind placeholder is `$` immediately followed by a valid identifier
// ([A-Za-z_][A-Za-z0-9_]*). Anything else ($1, $, $foo-bar) is not a declared
// param and is left as literal text by the backend, so it is not declared here
// either. Keeping this in lockstep with buildBoundSQL is what makes it safe to
// trust the placeholder set as the "declare params" step.
function parseParamNames(sql: string): string[] {
	const names: string[] = []
	const seen = new Set<string>()
	const re = /\$([A-Za-z_][A-Za-z0-9_]*)/g
	for (let m = re.exec(sql); m !== null; m = re.exec(sql)) {
		const name = m[1]
		if (!seen.has(name)) {
			seen.add(name)
			names.push(name)
		}
	}
	return names
}

// mergeParams recomputes the declared params from a SQL body, preserving the
// per-param metadata (type / required / default) of params that survive across
// edits by name. New placeholders start as optional text params; placeholders
// that disappear from the SQL are dropped. The returned list is always exactly
// the placeholder set — there is no way to add or delete a param by hand.
function mergeParams(sql: string, existing: Param[]): Param[] {
	const byName = new Map(existing.map((p) => [p.name, p]))
	return parseParamNames(sql).map((name) => {
		const prev = byName.get(name)
		if (prev) return prev
		return { name, type: "text", required: false, default: "" }
	})
}

// Dashboard detail route: /d/{id}/{title-slug} (id is the key; the
// slug is presentational).
function detailRoute(id: number, title: string): string {
	return `/d/${id}/${titleSlug(title)}`
}

// Dashboard edit route: the form, under the same id/slug as the detail page.
function editRoute(id: number, title: string): string {
	return `/d/${id}/${titleSlug(title)}/edit`
}

// The Agent tab's form is committed by the server after it runs the tool loop;
// the client no longer executes tools. This file owns only the manual form
// editing (the SQL textarea re-derives params via mergeParams below).

interface DashboardFormProps {
	mode: "create" | "edit"
	// The id of the dashboard being edited. Only present for edit mode.
	editId?: string
}

// Handles both /d/new (create) and /d/{id}/{slug}/edit (edit). A dashboard is always a read-only SELECT view, so there is no kind
// selector and no name field. Create does POST, edit does PUT.
export function DashboardForm({ mode, editId }: DashboardFormProps) {
	const [title, setTitle] = useState("")
	const [description, setDescription] = useState("")
	const [sql, setSql] = useState("")
	const [params, setParams] = useState<Param[]>([])
	const [databaseId, setDatabaseId] = useState<number | "">("")
	const [databases, setDatabases] = useState<Database[]>([])
	const [databasesLoaded, setDatabasesLoaded] = useState(false)
	// Whether the user has interacted with the database select. The red invalid
	// highlight is only shown after they've touched it (or tried to submit), so
	// the freshly-opened form doesn't start out scaring the user with a red box.
	const [databaseTouched, setDatabaseTouched] = useState(false)

	const [loading, setLoading] = useState(mode === "edit")
	const [saving, setSaving] = useState(false)
	const [deleting, setDeleting] = useState(false)
	const [verifying, setVerifying] = useState(false)
	// Pre-save verify error: null = not run yet / passed, or a string = the
	// query error the server surfaced. Verify runs before save and proceeds
	// straight to save (and navigation) on success, so there is no success
	// state to surface — only failures are shown.
	const [verifyOutcome, setVerifyOutcome] = useState<string | null>(null)
	const [error, setError] = useState("")

	// Schema of the database currently selected in the Database dropdown.
	const [schema, setSchema] = useState<SchemaTable[] | null>(null)
	const [schemaLoading, setSchemaLoading] = useState(false)
	const [schemaError, setSchemaError] = useState("")

	// Agent chat tab: the transcript, whether a request is in flight, and any
	// surfaced error. The chat UI lives in AgentChat; the transcript and the
	// send/tool loop live here so they survive tab switches. In edit mode the
	// transcript is loaded from and saved to the server; in create mode it just
	// lives in state until the dashboard is created.
	const [chatMessages, setChatMessages] = useState<ChatMessage[]>([])
	const [chatSending, setChatSending] = useState(false)
	const [chatError, setChatError] = useState("")
	// The id of the dashboard the agent is editing. In create mode this starts
	// 0 and flips to the id the server creates on the agent's first persisted
	// edit; in edit mode it's the route id. Used both to tell the server which
	// dashboard to edit and, after an agent-created dashboard, to swap the URL.
	const [agentDashboardId, setAgentDashboardId] = useState<number>(
		mode === "edit" && editId ? Number(editId) : 0,
	)
	// Which tab of the right-hand pane is showing. Both tab bodies stay mounted
	// and are toggled with d-none so scroll position and composer text survive
	// switching.
	const [activeTab, setActiveTab] = useState<"agent" | "schema">("agent")

	// The first focusable input once the form is ready (not while loading).
	const firstFieldRef = useRef<HTMLInputElement>(null)

	// The SQL editor textarea, auto-resized to fit its content.
	const sqlRef = useRef<HTMLTextAreaElement>(null)

	// Focus the Title field once the form is ready (not while loading).
	useEffect(() => {
		if (!loading) firstFieldRef.current?.focus()
	}, [loading])

	// Grow/shrink the SQL editor once it (and its loaded value) is ready.
	useEffect(() => {
		const el = sqlRef.current
		if (!loading && el) autoResize(el)
	}, [loading])

	// Load the available databases into the selector.
	useEffect(() => {
		let cancelled = false
		listDatabases()
			.then((ds) => {
				if (cancelled) return
				setDatabases(ds)
				setDatabasesLoaded(true)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(
					err instanceof Error ? err.message : "Failed to load databases",
				)
				setDatabasesLoaded(true)
			})
		return () => {
			cancelled = true
		}
	}, [])

	// Load the existing dashboard (and its Agent chat transcript) when editing.
	// Both must resolve before the loading gate is lifted; a failed chat load
	// surfaces through the same error state as any other load failure. In
	// create mode there is no chat to load — it lives in state for now.
	useEffect(() => {
		if (mode !== "edit" || !editId) return
		let cancelled = false
		Promise.all([getDashboard(editId), getDashboardChat(editId)])
			.then(([d, msgs]) => {
				if (cancelled) return
				setTitle(d.title)
				setDescription(d.description)
				setSql(d.sql ?? "")
				setParams(d.params ?? [])
				setDatabaseId(d.databaseId ?? "")
				setChatMessages(msgs)
				setLoading(false)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(
					err instanceof Error ? err.message : "Failed to load dashboard",
				)
				setLoading(false)
			})
		return () => {
			cancelled = true
		}
	}, [mode, editId])

	// Fetch the schema for the database selected in the dropdown, and show it
	// in the right-hand pane so the dashboard author can reference the tables /
	// columns while writing SQL. Only fires when a concrete database is chosen.
	useEffect(() => {
		if (!databaseId) {
			setSchema(null)
			setSchemaError("")
			setSchemaLoading(false)
			return
		}

		let cancelled = false
		setSchemaLoading(true)
		setSchemaError("")

		getSchema({ databaseId })
			.then((tables) => {
				if (cancelled) return
				setSchema(tables)
				setSchemaLoading(false)
			})
			.catch((err) => {
				if (cancelled) return
				setSchema(null)
				setSchemaError(
					err instanceof Error ? err.message : "Couldn't load schema",
				)
				setSchemaLoading(false)
			})

		return () => {
			cancelled = true
		}
	}, [databaseId])

	function updateParam(index: number, patch: Partial<Param>) {
		setParams((prev) =>
			prev.map((p, i) => (i === index ? { ...p, ...patch } : p)),
		)
	}

	// sendChat runs one user turn. The server owns the whole tool loop: it
	// executes every tool call against its own working copy of the form
	// (verifying SQL edits against the selected database before applying) and
	// returns the complete updated transcript plus the resulting form. The
	// client just commits them wholesale — no local mutation of tools here.
	async function sendChat(userText: string) {
		const text = userText.trim()
		if (!text || chatSending) return
		setChatError("")
		const userMsg: ChatMessage = { role: "user", content: text }
		const transcript: ChatMessage[] = [...chatMessages, userMsg]
		setChatMessages(transcript)
		setChatSending(true)

		try {
			const res = await agentChat({
				messages: transcript,
				form: { title, description, sql, params, databaseId },
				dashboardId: agentDashboardId,
			})

			// The dashboard the agent acted on — in create mode the server may
			// have just created it on the agent's first persisted edit.
			const resolvedId = res.dashboardId || agentDashboardId

			// Commit the server's full transcript and resulting form.
			setChatMessages(res.messages)
			setTitle(res.form.title ?? "")
			setDescription(res.form.description ?? "")
			setSql(res.form.sql ?? "")
			setParams(res.form.params ?? [])
			// The backend uses 0 for "no database"; keep the client's "" sentinel.
			setDatabaseId(res.form.databaseId ? res.form.databaseId : "")

			// In create mode the agent just created the dashboard: remember its
			// id and swap the URL to the new edit route without pushing to
			// history, so a refresh lands on the right page.
			if (resolvedId && agentDashboardId === 0) {
				setAgentDashboardId(resolvedId)
				history.replaceState(
					null,
					"",
					editRoute(resolvedId, res.form.title ?? title),
				)
			}

			if (!res.stopped) {
				setChatError("agent stopped after too many steps")
			}

			// Persist the transcript against the dashboard the agent edited
			// (streams it even for a just-created one). A failed save is surfaced
			// inline, never thrown.
			if (resolvedId) {
				try {
					await saveDashboardChat(String(resolvedId), res.messages)
				} catch (err) {
					setChatError(
						err instanceof Error ? err.message : "Failed to save chat",
					)
				}
			}
		} catch (err) {
			// An agentChat request failed: surface inline and keep the transcript
			// as-is (the user message stays).
			setChatError(err instanceof Error ? err.message : "Agent request failed")
		} finally {
			setChatSending(false)
		}
	}

	async function handleVerifyAndSave(e: Event) {
		e.preventDefault()
		setError("")
		setVerifyOutcome(null)

		if (databaseId === "") {
			setDatabaseTouched(true)
			setError("Choose a database to run this dashboard against")
			return
		}

		// Verify first: run the query the way it'll run, but with unbound params
		// left as NULL — so the author can check the SQL before filling in every
		// required value. Use each param's declared default as a stand-in where
		// one exists. If verify fails, surface the query error and stop — never
		// save a query that doesn't run.
		const values: Record<string, unknown> = {}
		for (const p of params) {
			if (p.default) values[p.name] = p.default
		}
		setVerifying(true)
		try {
			await verifyDashboard({ databaseId, sql, params, values })
		} catch (err) {
			setVerifyOutcome(err instanceof Error ? err.message : "Verify failed")
			setVerifying(false)
			return
		}
		setVerifying(false)

		// Verify passed — save.
		const spec = {
			title,
			description,
			databaseId,
			sql,
			params,
		}
		setSaving(true)
		try {
			// The dashboard being saved. In create mode the agent may already
			// have created it (agentDashboardId set), in which case this is an
			// update, not a fresh create — we must not mint a duplicate row.
			let id: number
			if (mode === "create") {
				if (agentDashboardId !== 0) {
					await updateDashboard(agentDashboardId, spec)
					id = agentDashboardId
				} else {
					const res = await createDashboard(spec)
					id = res.dashboard.id
				}
			} else if (editId) {
				await updateDashboard(editId, spec)
				id = Number(editId)
			} else {
				return
			}

			// Persist any Agent chat transcript before leaving. A failure here
			// must NOT block navigation — log and move on.
			if (chatMessages.length > 0) {
				try {
					await saveDashboardChat(String(id), chatMessages)
				} catch (err) {
					console.error("Failed to save agent chat", err)
				}
			}
			window.location.assign(detailRoute(id, title))
		} catch (err) {
			setError(err instanceof Error ? err.message : "Failed to save dashboard")
		} finally {
			setSaving(false)
		}
	}

	// "fix it" in the verification error: hand the SQL and the failure over to
	// the agent tab so it can repair the query. Switches to the Agent tab and
	// sends a prompt containing the specific verify error; the agent has the
	// selected database's schema, so it can act on it.
	async function handleFixIt() {
		if (!verifyOutcome) return
		setActiveTab("agent")
		await sendChat(
			`Verifying this dashboard failed with: ${verifyOutcome}\n\nPlease fix the SQL so it runs. I'll verify and save after you're done.`,
		)
	}

	async function handleDelete() {
		if (!editId) return
		if (!window.confirm("Delete this dashboard?")) return
		setDeleting(true)
		try {
			await deleteDashboard(editId)
			// Dashboards live in the sidebar, so go home.
			window.location.assign("/databases")
		} catch (err) {
			setError(
				err instanceof Error ? err.message : "Failed to delete dashboard",
			)
			setDeleting(false)
		}
	}

	if (loading) {
		return (
			<div class="h-100 d-flex align-items-center justify-content-center bg-body">
				<div class="spinner-border text-primary" role="status" />
			</div>
		)
	}

	return (
		<div class="h-100 overflow-auto">
			<div class="query-form-split">
				{/* Left: the dashboard form. */}
				<div class="query-form-pane">
					<div class="container py-4">
						<h1 class="h3 mb-4">
							{mode === "create" ? "New dashboard" : "Edit dashboard"}
						</h1>

						<form onSubmit={handleVerifyAndSave} class="vstack gap-4">
							{error && <div class="alert alert-danger py-2 mb-0">{error}</div>}

							{mode === "create" &&
								databases.length === 0 &&
								databasesLoaded && (
									<div class="alert alert-warning py-2 mb-0 small">
										No databases configured yet.{" "}
										<a href="/databases/new" class="alert-link">
											Add a database
										</a>{" "}
										first — every dashboard runs against one.
									</div>
								)}

							<div>
								<label class="form-label" for="dashboard-title">
									Title
								</label>
								<input
									id="dashboard-title"
									type="text"
									ref={firstFieldRef}
									class="form-control"
									value={title}
									required
									placeholder="e.g. Errors by level"
									onInput={(e) =>
										setTitle((e.target as HTMLInputElement).value)
									}
								/>
							</div>

							<div>
								<label class="form-label" for="dashboard-description">
									Description
								</label>
								<textarea
									id="dashboard-description"
									class="form-control"
									rows={2}
									value={description}
									placeholder="What does this dashboard show? (optional)"
									onInput={(e) =>
										setDescription((e.target as HTMLTextAreaElement).value)
									}
								/>
							</div>

							<div>
								<label class="form-label" for="dashboard-database">
									Database
								</label>
								<select
									id="dashboard-database"
									class={`form-select${databaseTouched && databaseId === "" ? " is-invalid" : ""}`}
									value={databaseId}
									required
									onChange={(e) => {
										setDatabaseId(Number((e.target as HTMLSelectElement).value))
										setDatabaseTouched(true)
									}}
								>
									<option value="" disabled>
										{databases.length === 0 && !databasesLoaded
											? "Loading databases…"
											: "Choose a database…"}
									</option>
									{databases.map((d) => (
										<option key={d.id} value={d.id}>
											{d.title}
										</option>
									))}
								</select>
								<div class="form-text">
									The Postgres connection this dashboard runs against.
								</div>
							</div>

							<div>
								<label class="form-label" for="dashboard-sql">
									SQL
								</label>
								<textarea
									id="dashboard-sql"
									ref={sqlRef}
									class="form-control font-monospace"
									rows={3}
									value={sql}
									required
									spellcheck={false}
									placeholder="SELECT level, count(*) FROM logs GROUP BY level"
									onInput={(e) => {
										const el = e.target as HTMLTextAreaElement
										const sql = el.value
										setSql(sql)
										setParams((prev) => mergeParams(sql, prev))
										autoResize(el)
									}}
									onKeyDown={(e) => submitSqlForm(e)}
								/>
								<div class="form-text">
									SELECT … — write your query with $param placeholders.
								</div>
							</div>

							<section class="vstack gap-2">
								<header class="d-flex align-items-center">
									<span class="col-form-label pt-0 mb-0">Parameters</span>
								</header>

								{params.length === 0 ? (
									<p class="text-body-secondary small mb-0">
										No parameters yet. Write a <code>$placeholder</code> in your
										SQL to declare one.
									</p>
								) : (
									<p class="text-body-secondary small mb-0">
										Derived automatically from the <code>$placeholders</code> in
										your SQL. Type, required, and default are yours to set.
									</p>
								)}

								{params.map((p, i) => (
									<div key={p.name} class="border rounded p-2 vstack gap-2">
										<div class="font-monospace small fw-semibold">
											${p.name}
										</div>
										<div class="d-flex flex-wrap gap-2 align-items-center">
											<select
												class="form-select form-select-sm"
												value={p.type}
												onChange={(e) =>
													updateParam(i, {
														type: (e.target as HTMLSelectElement)
															.value as ParamType,
													})
												}
											>
												{paramTypes.map((t) => (
													<option value={t}>{t}</option>
												))}
											</select>
											<label class="form-check mb-0 text-nowrap">
												<input
													class="form-check-input"
													type="checkbox"
													checked={p.required}
													onChange={(e) =>
														updateParam(i, {
															required: (e.target as HTMLInputElement).checked,
														})
													}
												/>
												<span class="form-check-label small">required</span>
											</label>
											<input
												class="form-control form-control-sm"
												placeholder="default"
												value={p.default ?? ""}
												onInput={(e) =>
													updateParam(i, {
														default: (e.target as HTMLInputElement).value,
													})
												}
											/>
										</div>
									</div>
								))}
							</section>

							{verifyOutcome && (
								<div class="alert alert-danger py-2 mb-0 d-flex flex-wrap gap-2 align-items-center">
									<span class="flex-grow-1">
										<i class="bi bi-x-circle me-1" />
										{verifyOutcome}
									</span>
									<button
										type="button"
										class="btn btn-sm btn-outline-danger text-nowrap"
										onClick={() => void handleFixIt()}
									>
										<i class="bi bi-wrench-adjustable me-1" />
										Fix it
									</button>
								</div>
							)}

							<div class="d-flex flex-wrap gap-2 align-items-center">
								<button
									type="submit"
									class="btn btn-primary"
									disabled={verifying || saving}
								>
									{verifying
										? "Verifying…"
										: saving
											? "Saving…"
											: "Verify & save"}
								</button>
								<a
									class="btn btn-outline-secondary"
									href={
										mode === "edit" && editId
											? detailRoute(Number(editId), title)
											: "/"
									}
								>
									Cancel
								</a>
								{mode === "edit" && editId && (
									<>
										<span class="flex-grow-1" />
										<button
											type="button"
											class="btn btn-outline-danger"
											disabled={deleting}
											onClick={() => void handleDelete()}
										>
											<i class="bi bi-trash3 me-1" />
											{deleting ? "Deleting…" : "Delete"}
										</button>
									</>
								)}
							</div>
						</form>
					</div>
				</div>

				<div class="query-form-divider" aria-hidden="true" />

				{/* Right: schema of the selected database. */}
				{/* Right: schema of the selected database, plus the Agent chat.
							The pane is a flex column so the active tab fills it: only the
							tab content scrolls, the tabs themselves stay put. Both tab
							bodies stay mounted (toggled with d-none) so scroll position
							and composer text survive switching. */}
				<div class="query-form-pane d-flex flex-column">
					<nav
						class="nav nav-tabs flex-shrink-0 pt-1 px-1 gap-1"
						aria-label="Detail tabs"
					>
						<button
							type="button"
							class={`nav-link${activeTab === "agent" ? " active" : ""}`}
							onClick={() => setActiveTab("agent")}
						>
							Agent
						</button>
						<button
							type="button"
							class={`nav-link${activeTab === "schema" ? " active" : ""}`}
							onClick={() => setActiveTab("schema")}
						>
							Schema
						</button>
					</nav>

					<div
						class={`container py-4 flex-grow-1 min-h-0${activeTab === "schema" ? "" : " d-none"}`}
					>
						{!databaseId && (
							<div class="text-body-secondary small">
								Choose a database to see its schema here.
							</div>
						)}
						{databaseId && schemaLoading && (
							<div class="d-flex align-items-center gap-2 text-body-secondary small">
								<div
									class="spinner-border spinner-border-sm text-primary"
									role="status"
								/>
								Loading schema…
							</div>
						)}
						{databaseId && !schemaLoading && schemaError && (
							<div class="text-danger small">{schemaError}</div>
						)}
						{databaseId &&
							!schemaLoading &&
							!schemaError &&
							schema &&
							schema.length === 0 && (
								<div class="text-body-secondary small">No tables found.</div>
							)}
						{databaseId &&
							!schemaLoading &&
							!schemaError &&
							schema &&
							schema.length > 0 && (
								<div class="vstack gap-4">
									{schema.map((t) => (
										<div key={`${t.schema}.${t.name}`}>
											<div class="small fw-semibold text-body-secondary mb-1">
												{t.schema}.{t.name}
											</div>
											<pre
												class="p-3 bg-body-secondary rounded mb-0 overflow-auto"
												style={{ fontSize: ".8rem" }}
											>
												{t.ddl}
											</pre>
										</div>
									))}
								</div>
							)}
					</div>

					<div
						class={`d-flex flex-column flex-grow-1 min-h-0${activeTab === "agent" ? "" : " d-none"}`}
					>
						<AgentChat
							messages={chatMessages}
							sending={chatSending}
							error={chatError}
							onSend={sendChat}
						/>
					</div>
				</div>
			</div>
		</div>
	)
}
