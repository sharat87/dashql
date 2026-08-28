import { useEffect, useRef, useState } from "preact/hooks"
import type { Api, ChatMessage, Database, Param, SchemaTable } from "../types"
import { AgentChat } from "./AgentChat"
import {
	type ApiAgentForm,
	apiAgentChat,
	createApi,
	getApi,
	getApiChat,
	getSchema,
	listDatabases,
	saveApiChat,
	updateApi,
} from "./lib/api"
import { autoResize } from "./lib/autoResize"
import { paramsFromSQL } from "./lib/params"
import { submitSqlForm } from "./lib/sqlShortcut"
import { pendingFromTranscript, useAgentChat } from "./lib/useAgentChat"
import { Tabs } from "./Tabs"

function apiApprovalKey(id: number): string {
	return `dashql:api-approval:${id}`
}

const namePattern = /^[a-z0-9][a-z0-9-]*$/

interface ApiFormProps {
	mode: "create" | "edit"
	// The id of the API being edited. Only present for edit mode.
	editId?: string
}

// Handles both /apis/new (create) and /apis/{id}/edit (edit). An API is a
// write endpoint exposed publicly at POST /api/q/{name}; it has no kind
// selector. Create does POST, edit does PUT.
export function ApiForm({ mode, editId }: ApiFormProps) {
	const [name, setName] = useState("")
	const [title, setTitle] = useState("")
	const [description, setDescription] = useState("")
	const [sql, setSql] = useState("")
	const [params, setParams] = useState<Param[]>([])
	const [databaseId, setDatabaseId] = useState<number | "">("")
	const [databases, setDatabases] = useState<Database[]>([])
	const [databasesLoaded, setDatabasesLoaded] = useState(false)
	// One-time API key revealed after a create.
	const [revealedKey, setRevealedKey] = useState("")
	const [createdId, setCreatedId] = useState<number | null>(null)

	const [loading, setLoading] = useState(mode === "edit")
	const [saving, setSaving] = useState(false)
	const [error, setError] = useState("")

	// Schema of the database currently selected in the Database dropdown.
	const [schema, setSchema] = useState<SchemaTable[] | null>(null)
	const [schemaLoading, setSchemaLoading] = useState(false)
	const [schemaError, setSchemaError] = useState("")

	const nameValid = namePattern.test(name)
	const origin = window.location.origin

	const [rightTab, setRightTab] = useState<"agent" | "schema">("agent")

	// The agent edits the same form. In edit mode it writes straight to the
	// row (like the dashboard and script agents); in create mode it can't —
	// creating an API mints its one-time key — so it only fills the form in
	// and the user's own submit creates the endpoint.
	const chat = useAgentChat<ApiAgentForm>({
		initialId: mode === "edit" && editId ? Number(editId) : 0,
		run: (messages, apiId, approvals) =>
			apiAgentChat({
				messages,
				form: { name, title, description, sql, params, databaseId },
				apiId,
				approvals,
			}).then((res) => ({ ...res, targetId: res.apiId })),
		save: (id, messages) => saveApiChat(id, messages),
		onForm: (f) => {
			// The agent only ever fills an empty URL path (a brand-new API),
			// never moves one that already has an address.
			setName(f.name)
			setTitle(f.title)
			setDescription(f.description)
			setSql(f.sql)
			setParams(f.params ?? [])
		},
		// Never fires: the agent never creates the API (see above).
		onCreated: () => {},
		approvalKey: apiApprovalKey,
	})

	// The first focusable input once the form is ready (not while loading) —
	// Name on create, Title on edit.
	const firstFieldRef = useRef<HTMLInputElement>(null)

	// The SQL editor textarea, auto-resized to fit its content.
	const sqlRef = useRef<HTMLTextAreaElement>(null)

	// Focus the first field once the form is ready (not while loading). Only
	// one ref is actually attached per render (Name on create, Title on edit).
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

	// Load the existing API — and its agent transcript — when editing.
	useEffect(() => {
		if (mode !== "edit" || !editId) return
		let cancelled = false
		Promise.all([getApi(editId), getApiChat(editId)])
			.then(([a, msgs]: [Api, ChatMessage[]]) => {
				if (cancelled) return
				setName(a.name)
				setTitle(a.title)
				setDescription(a.description)
				setSql(a.sql ?? "")
				setParams(a.params ?? [])
				setDatabaseId(a.databaseId ?? "")
				chat.load(
					msgs,
					pendingFromTranscript(msgs, "execute_sql", (args, toolCallId) => {
						let sql = ""
						try {
							sql = (JSON.parse(args) as { sql?: string }).sql ?? ""
						} catch {
							sql = ""
						}
						return { toolCallId, sql }
					}),
				)
				setLoading(false)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(err instanceof Error ? err.message : "Failed to load API")
				setLoading(false)
			})
		return () => {
			cancelled = true
		}
	}, [mode, editId])

	// Fetch the schema for the database selected in the dropdown, and show it
	// in the right-hand pane so the API author can reference the tables /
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

	async function handleSubmit(e: Event) {
		e.preventDefault()
		setError("")

		if (!nameValid) {
			setError(
				"The URL's last segment must match ^[a-z0-9][a-z0-9-]*$ (lowercase, hyphens, no spaces)",
			)
			return
		}
		if (databaseId === "") {
			setError("Choose a database to run this API against")
			return
		}

		const spec = {
			name,
			title,
			description,
			databaseId,
			sql,
		}
		setSaving(true)
		try {
			if (mode === "create") {
				const res = await createApi(spec)
				setCreatedId(res.api.id)
				if (chat.messages.length > 0) {
					try {
						await saveApiChat(res.api.id, chat.messages)
					} catch (err) {
						console.error("Failed to save agent chat", err)
					}
				}
				if (res.apiKey) {
					// Show the one-time key before navigating, so the user can
					// copy it while it's still on screen (it is never shown again).
					setRevealedKey(res.apiKey)
				} else {
					// No key on this create (e.g. re-submit) — go straight to
					// the API page.
					window.location.assign(`/apis/${res.api.id}`)
				}
			} else if (editId) {
				await updateApi(editId, spec)
				window.location.assign(`/apis/${editId}`)
			}
		} catch (err) {
			setError(err instanceof Error ? err.message : "Failed to save API")
		} finally {
			setSaving(false)
		}
	}

	// The one-time API key reveal. Shown instead of the form; the user copies
	// it and then navigates to the created API.
	if (revealedKey) {
		return (
			<div class="h-100 overflow-auto">
				<div class="container py-5 vstack gap-4" style={{ maxWidth: "40rem" }}>
					<div class="vstack gap-1">
						<h1 class="h3 mb-0">API created</h1>
						<p class="text-body-secondary mb-0">
							Here is your API key. Copy it now — it will not be shown again.
						</p>
					</div>

					<div class="vstack gap-2">
						<div class="alert alert-warning py-2 mb-0 small">
							<b>Save this somewhere safe.</b> You cannot view it again —
							regenerate a new one if you lose it.
						</div>
						<div class="d-flex gap-2">
							<input
								class="form-control font-monospace"
								readonly
								value={revealedKey}
								aria-label="API key"
							/>
							<CopyButton text={revealedKey} />
						</div>
					</div>

					{/* align-self-start: a vstack stretches its children, which
					    would render the one action on this page as a full-width
					    band rather than a button. */}
					<a
						role="button"
						class="btn-primary align-self-start"
						href={`/apis/${createdId ?? 0}`}
					>
						<i class="bi bi-arrow-right" />
						Go to API
					</a>
				</div>
			</div>
		)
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
				{/* Left: the API form. */}
				<div class="query-form-pane">
					<div class="container py-4">
						<h1 class="h3 mb-4">
							{mode === "create" ? "New API" : "Edit API"}
						</h1>

						<form onSubmit={handleSubmit} class="vstack gap-4">
							{error && <div class="alert alert-danger py-2 mb-0">{error}</div>}

							{mode === "create" &&
								databases.length === 0 &&
								databasesLoaded && (
									<div class="alert alert-warning py-2 mb-0 small">
										No databases configured yet.{" "}
										<a href="/databases/new" class="alert-link">
											Add a database
										</a>{" "}
										first — every API runs against one.
									</div>
								)}

							<div>
								<label class="form-label" for="api-name">
									URL
								</label>
								<div class="input-group">
									<span class="input-group-text font-monospace">
										<span class="text-truncate">{origin}</span>/api/q/
									</span>
									<input
										id="api-name"
										type="text"
										ref={mode === "create" ? firstFieldRef : undefined}
										class={`form-control font-monospace${!nameValid && name ? " is-invalid" : ""}`}
										value={name}
										placeholder="e.g. report-error"
										onInput={(e) =>
											setName(
												(e.target as HTMLInputElement).value.toLowerCase(),
											)
										}
									/>
								</div>
								<div class="form-text">
									Where callers POST to. Lowercase letters, digits and hyphens;
									must match ^[a-z0-9][a-z0-9-]*$
									{mode === "edit" &&
										" . Changing it moves the endpoint — anything still calling the old URL gets a 404."}
								</div>
							</div>

							<div>
								<label class="form-label" for="api-title">
									Title
								</label>
								<input
									id="api-title"
									type="text"
									ref={mode === "create" ? undefined : firstFieldRef}
									class="form-control"
									value={title}
									required
									placeholder="e.g. Report an error"
									onInput={(e) =>
										setTitle((e.target as HTMLInputElement).value)
									}
								/>
							</div>

							<div>
								<label class="form-label" for="api-description">
									Description
								</label>
								<textarea
									id="api-description"
									class="form-control"
									rows={2}
									value={description}
									placeholder="What does this endpoint do? (optional)"
									onInput={(e) =>
										setDescription((e.target as HTMLTextAreaElement).value)
									}
								/>
							</div>

							<div>
								<label class="form-label" for="api-database">
									Database
								</label>
								<select
									id="api-database"
									class="form-select"
									value={databaseId}
									required
									onChange={(e) =>
										setDatabaseId(Number((e.target as HTMLSelectElement).value))
									}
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
									The Postgres connection this endpoint writes to.
								</div>
							</div>

							<div>
								<label class="form-label" for="api-sql">
									SQL
								</label>
								<textarea
									id="api-sql"
									ref={sqlRef}
									class="form-control font-monospace"
									rows={3}
									value={sql}
									required
									spellcheck={false}
									placeholder="INSERT INTO logs (level, message) VALUES ($level, $message)"
									onInput={(e) => {
										const el = e.target as HTMLTextAreaElement
										const sql = el.value
										setSql(sql)
										setParams(paramsFromSQL(sql))
										autoResize(el)
									}}
									onKeyDown={(e) => submitSqlForm(e)}
								/>
								<div class="form-text">
									INSERT/UPDATE/DELETE — each $param becomes an API field.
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
										Derived from the <code>$placeholders</code> in your SQL —
										one per placeholder, nothing to set.
									</p>
								)}

								<div class="d-flex flex-wrap gap-2">
									{params.map((p) => (
										<span
											key={p.name}
											class="border rounded px-2 py-1 d-inline-flex align-items-center gap-2"
										>
											<span class="font-monospace small fw-bold">
												${p.name}
											</span>
											{p.type && (
												<span class="text-body-secondary small">{p.type}</span>
											)}
										</span>
									))}
								</div>
							</section>

							<div class="d-flex gap-2">
								<button type="submit" class="btn btn-primary" disabled={saving}>
									<i class="bi bi-check-lg" />
									{saving
										? "Saving…"
										: mode === "create"
											? "Create API"
											: "Save changes"}
								</button>
								{/* No Cancel on the New API form — nothing sensibly to back out
						    to mid-create, and it reads as a second submit-ish action. */}
								{mode !== "create" && (
									<a role="button" class="btn-outline-secondary" href="/">
										<i class="bi bi-x-lg" />
										Cancel
									</a>
								)}
							</div>
						</form>
					</div>
				</div>

				<div class="query-form-divider" aria-hidden="true" />

				{/* Right: the agent, and the selected database's schema. */}
				<div class="query-form-pane d-flex flex-column">
					<Tabs
						label="API tabs"
						activeKey={rightTab}
						onTabChange={(k) => setRightTab(k as "agent" | "schema")}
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
										intro={
											mode === "create"
												? "Tell me what this endpoint should record. I write the INSERT/UPDATE/DELETE and its $parameters, suggest a URL path while it's still blank, and keep the title and description right — pick a database first. Nothing is created until you submit the form (that's when your API key is shown)."
												: "Tell me what this endpoint should record. I write the INSERT/UPDATE/DELETE and its $parameters, keep the title and description right, and can read the data (with your approval) to check what I'm writing against."
										}
										placeholder="What should this endpoint do?"
									/>
								),
							},
							{
								key: "schema",
								label: "Schema",
								bodyClass: "container py-4",
								children: (
									<SchemaPane
										hasDatabase={databaseId !== ""}
										loading={schemaLoading}
										error={schemaError}
										schema={schema}
									/>
								),
							},
						]}
					/>
				</div>
			</div>
		</div>
	)
}

// The schema of the selected database, for reference while writing the SQL.
function SchemaPane({
	hasDatabase,
	loading,
	error,
	schema,
}: {
	hasDatabase: boolean
	loading: boolean
	error: string
	schema: SchemaTable[] | null
}) {
	if (!hasDatabase) {
		return (
			<div class="text-body-secondary small">
				Choose a database to see its schema here.
			</div>
		)
	}
	if (loading) {
		return (
			<div class="d-flex align-items-center gap-2 text-body-secondary small">
				<div
					class="spinner-border spinner-border-sm text-primary"
					role="status"
				/>
				Loading schema…
			</div>
		)
	}
	if (error) return <div class="text-danger small">{error}</div>
	if (!schema || schema.length === 0) {
		return <div class="text-body-secondary small">No tables found.</div>
	}
	return (
		<div class="vstack gap-4">
			{schema.map((t) => (
				<div key={`${t.schema}.${t.name}`}>
					<div class="small fw-bold text-body-secondary mb-1">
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
	)
}

// A copy-to-clipboard button with transient "copied" feedback.
function CopyButton({ text }: { text: string }) {
	const [copied, setCopied] = useState(false)

	async function copy() {
		try {
			await navigator.clipboard.writeText(text)
		} catch {
			// Fallback for contexts without the async clipboard API.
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
			<i class={`bi ${copied ? "bi-check-lg" : "bi-clipboard"} me-1`} />
			{copied ? "Copied" : "Copy"}
		</button>
	)
}
