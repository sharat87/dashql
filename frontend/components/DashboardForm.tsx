import { useEffect, useRef, useState } from "preact/hooks"
import type {
	ChatMessage,
	ChatToolCall,
	Dashboard,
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

// The agent's workspace: a mutable copy of the dashboard form the chat tools
// edit before the result is committed to Preact state.
interface AgentForm {
	title: string
	description: string
	sql: string
	params: Param[]
	databaseId: number | ""
}

function isParamType(v: unknown): v is ParamType {
	return v === "text" || v === "number" || v === "bool" || v === "date"
}

// executeTool applies a single tool call to a local AgentForm and returns a
// one-line result string ("ok" or "error: ...") for the tool-role message. It
// mutates `form` in place — the caller commits the final copy to state.
function executeTool(form: AgentForm, call: ChatToolCall): { content: string } {
	let args: Record<string, unknown>
	try {
		args = JSON.parse(call.function.arguments) as Record<string, unknown>
	} catch {
		return { content: "error: invalid arguments" }
	}

	switch (call.function.name) {
		case "set_title":
			if (typeof args.title === "string") {
				form.title = args.title
				return { content: "ok" }
			}
			return { content: "error: missing title" }

		case "set_description":
			if (typeof args.description === "string") {
				form.description = args.description
				return { content: "ok" }
			}
			return { content: "error: missing description" }

		case "set_sql":
			if (typeof args.sql === "string") {
				form.sql = args.sql
				form.params = mergeParams(form.sql, form.params)
				return { content: "ok" }
			}
			return { content: "error: missing sql" }

		case "replace_in_sql": {
			if (typeof args.old !== "string" || typeof args.new !== "string") {
				return { content: "error: missing old/new" }
			}
			let count = 0
			let idx = -1
			let from = 0
			for (;;) {
				const i = form.sql.indexOf(args.old, from)
				if (i === -1) break
				count++
				idx = i
				from = i + 1
			}
			if (count === 0) return { content: "error: old not found" }
			if (count > 1) return { content: "error: old appears more than once" }
			form.sql =
				form.sql.slice(0, idx) +
				args.new +
				form.sql.slice(idx + args.old.length)
			form.params = mergeParams(form.sql, form.params)
			return { content: "ok" }
		}

		case "set_param": {
			if (typeof args.name !== "string") {
				return { content: "error: missing name" }
			}
			const p = form.params.find((x) => x.name === args.name)
			if (!p) return { content: `error: no param named $${args.name}` }
			if (args.type !== undefined) {
				if (!isParamType(args.type)) return { content: "error: invalid type" }
				p.type = args.type
			}
			if (args.required !== undefined) {
				if (typeof args.required !== "boolean") {
					return { content: "error: invalid required" }
				}
				p.required = args.required
			}
			if (args.default !== undefined) {
				if (typeof args.default !== "string") {
					return { content: "error: invalid default" }
				}
				p.default = args.default
			}
			return { content: "ok" }
		}

		default:
			return { content: "error: unknown tool" }
	}
}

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
	// Pre-save verify outcome: null = not run yet, true = it ran clean, or a
	// string = the query error the server surfaced.
	const [verifyOutcome, setVerifyOutcome] = useState<boolean | string | null>(
		null,
	)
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
	// Which tab of the right-hand pane is showing. Both tab bodies stay mounted
	// and are toggled with d-none so scroll position and composer text survive
	// switching.
	const [activeTab, setActiveTab] = useState<"schema" | "agent">("schema")

	// The first focusable input once the form is ready (not while loading).
	const firstFieldRef = useRef<HTMLInputElement>(null)

	// Focus the Title field once the form is ready (not while loading).
	useEffect(() => {
		if (!loading) firstFieldRef.current?.focus()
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

	// sendChat runs one user turn: append the user message, then loop until the
	// assistant stops calling tools (or a cap is hit), applying each tool call
	// against a local copy of the form so the transcript stays correct for the
	// backend to replay.
	async function sendChat(userText: string) {
		const text = userText.trim()
		if (!text || chatSending) return
		setChatError("")
		const userMsg: ChatMessage = { role: "user", content: text }
		let transcript: ChatMessage[] = [...chatMessages, userMsg]
		setChatMessages(transcript)
		setChatSending(true)

		try {
			// A mutable local copy of the form the tools edit. Params are cloned
			// per-param so mutating a tool target never touches a shared state
			// object. The loop reads this fresh each agentChat call.
			let form: AgentForm = {
				title,
				description,
				sql,
				params: params.map((p) => ({ ...p })),
				databaseId,
			}

			let stopped = false
			for (let i = 0; i < 8 && !stopped; i++) {
				const assistant = await agentChat({
					messages: transcript,
					form: {
						title: form.title,
						description: form.description,
						sql: form.sql,
						params: form.params,
						databaseId: form.databaseId,
					},
				})
				transcript = [...transcript, assistant]
				setChatMessages(transcript)

				// The backend always answers with an assistant message; if that
				// ever isn't the case, there are no tool calls this turn.
				const calls =
					assistant.role === "assistant" ? (assistant.tool_calls ?? []) : []
				if (calls.length === 0) {
					stopped = true
					break
				}

				// Execute tool calls sequentially against the local copy.
				for (const call of calls) {
					const result = executeTool(form, call)
					transcript = [
						...transcript,
						{
							role: "tool",
							tool_call_id: call.id,
							name: call.function.name,
							content: result.content,
						},
					]
					setChatMessages(transcript)
				}

				// Apply the final local copy to the form in one go.
				setTitle(form.title)
				setDescription(form.description)
				setSql(form.sql)
				setParams(form.params)
				setDatabaseId(form.databaseId)
			}

			if (!stopped) {
				setChatError("agent stopped after too many steps")
			}

			// In edit mode, persist the whole transcript after the turn ends.
			// A failed save is surfaced as an inline chat error, never thrown.
			if (mode === "edit" && editId) {
				try {
					await saveDashboardChat(editId, transcript)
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

	async function handleVerify() {
		setError("")
		setVerifyOutcome(null)

		if (databaseId === "") {
			setDatabaseTouched(true)
			setError("Choose a database to verify this query against")
			return
		}
		// Verify runs the query the way it'll run, but with unbound params
		// left as NULL — so the author can check the SQL before filling in
		// every required value. Use each param's declared default as a stand-in
		// where one exists.
		const values: Record<string, unknown> = {}
		for (const p of params) {
			if (p.default) values[p.name] = p.default
		}
		setVerifying(true)
		try {
			await verifyDashboard({ databaseId, sql, params, values })
			setVerifyOutcome(true)
		} catch (err) {
			setVerifyOutcome(err instanceof Error ? err.message : "Verify failed")
		} finally {
			setVerifying(false)
		}
	}

	async function handleSubmit(e: Event) {
		e.preventDefault()
		setError("")

		if (databaseId === "") {
			setDatabaseTouched(true)
			setError("Choose a database to run this dashboard against")
			return
		}

		const spec = {
			title,
			description,
			databaseId,
			sql,
			params,
		}
		setSaving(true)
		try {
			if (mode === "create") {
				const res = await createDashboard(spec)
				// Persist any Agent chat transcript before leaving. A failure
				// here must NOT block navigation — log and move on.
				if (chatMessages.length > 0) {
					try {
						await saveDashboardChat(String(res.dashboard.id), chatMessages)
					} catch (err) {
						console.error("Failed to save agent chat", err)
					}
				}
				window.location.assign(
					detailRoute(res.dashboard.id, res.dashboard.title),
				)
			} else if (editId) {
				await updateDashboard(editId, spec)
				window.location.assign(detailRoute(Number(editId), title))
			}
		} catch (err) {
			setError(err instanceof Error ? err.message : "Failed to save dashboard")
		} finally {
			setSaving(false)
		}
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

						<form onSubmit={handleSubmit} class="vstack gap-4">
							{error && <div class="alert alert-danger py-2 mb-0">{error}</div>}
							{verifyOutcome === true && (
								<div class="alert alert-success py-2 mb-0">
									<i class="bi bi-check-circle me-1" />
									Query ran without errors.
								</div>
							)}
							{typeof verifyOutcome === "string" && (
								<div class="alert alert-danger py-2 mb-0">
									<i class="bi bi-x-circle me-1" />
									{verifyOutcome}
								</div>
							)}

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
									class="form-control font-monospace"
									rows={6}
									value={sql}
									required
									spellcheck={false}
									placeholder="SELECT level, count(*) FROM logs GROUP BY level"
									onInput={(e) => {
										const sql = (e.target as HTMLTextAreaElement).value
										setSql(sql)
										setParams((prev) => mergeParams(sql, prev))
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

							<div class="d-flex flex-wrap gap-2 align-items-center">
								<button
									type="button"
									class="btn btn-outline-primary"
									disabled={verifying || saving}
									onClick={() => void handleVerify()}
								>
									<i class="bi bi-play-circle me-1" />
									{verifying ? "Verifying…" : "Verify"}
								</button>
								<button
									type="submit"
									class="btn btn-primary"
									disabled={saving || verifying}
								>
									{saving
										? "Saving…"
										: mode === "create"
											? "Create dashboard"
											: "Save changes"}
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
					<nav class="nav nav-tabs flex-shrink-0" aria-label="Detail tabs">
						<button
							type="button"
							class={`nav-link${activeTab === "schema" ? " active" : ""}`}
							onClick={() => setActiveTab("schema")}
						>
							Schema
						</button>
						<button
							type="button"
							class={`nav-link${activeTab === "agent" ? " active" : ""}`}
							onClick={() => setActiveTab("agent")}
						>
							Agent
						</button>
					</nav>

					<div
						class={`container py-4 flex-grow-1 min-h-0${activeTab === "schema" ? "" : " d-none"}`}
					>
						<h2 class="h5 mb-3">Schema</h2>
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
