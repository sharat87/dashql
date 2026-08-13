import { useEffect, useRef, useState } from "preact/hooks"
import type {
	Database,
	Query,
	QueryKind,
	QueryParam,
	QueryParamType,
	SchemaTable,
} from "../types"
import {
	createQuery,
	getQuery,
	getSchema,
	listDatabases,
	updateQuery,
} from "./lib/api"
import { titleSlug } from "./lib/slug"

const namePattern = /^[a-z0-9][a-z0-9_-]*$/
const paramTypes: QueryParamType[] = ["text", "number", "bool", "date"]

// The detail route for a query, split by kind: dashboards (select) live under
// /dashboards/{id}/{title-slug} (id is the key; the slug is presentational),
// and APIs (write) under /apis/{id}.
function detailRoute(kind: QueryKind, id: number, title: string): string {
	return kind === "write"
		? `/apis/${id}`
		: `/dashboards/${id}/${titleSlug(title)}`
}

interface QueryFormProps {
	mode: "create" | "edit"
	// The id of the query being edited. Only present for edit mode.
	editId?: string
	// When set (creating a dashboard or API via its own route), the kind is
	// locked and the kind selector is hidden.
	presetKind?: QueryKind
}

// Handles both /queries/new (create) and /queries/:id/edit (edit).
//
// On create, `name` and `kind` are editable; the server stores them. On edit
// they are read-only because the server ignores them (see AGENTS.md / API
// contract). The dirty-save differences: create does POST, edit does PUT.
export function QueryForm({ mode, editId, presetKind }: QueryFormProps) {
	const [name, setName] = useState("")
	const [title, setTitle] = useState("")
	const [description, setDescription] = useState("")
	const [kind, setKind] = useState<QueryKind>(presetKind ?? "select")
	const [sql, setSql] = useState("")
	const [params, setParams] = useState<QueryParam[]>([])
	const [databaseId, setDatabaseId] = useState<number | "">("")
	const [databases, setDatabases] = useState<Database[]>([])
	const [databasesLoaded, setDatabasesLoaded] = useState(false)
	// One-time API key revealed after a create (write query).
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
	const queryKind: QueryKind = presetKind ?? kind

	// The first focusable input once the form is ready (not while loading) —
	// Name for write queries, Title otherwise.
	const firstFieldRef = useRef<HTMLInputElement>(null)

	// Focus the first field once the form is ready (not while loading).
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

	// Load the existing query when editing.
	useEffect(() => {
		if (mode !== "edit" || !editId) return
		let cancelled = false
		getQuery(editId)
			.then((q: Query) => {
				if (cancelled) return
				setName(q.name)
				setTitle(q.title)
				setDescription(q.description)
				setKind(q.kind)
				setSql(q.sql ?? "")
				setParams(q.params ?? [])
				setDatabaseId(q.databaseId ?? "")
				setLoading(false)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(err instanceof Error ? err.message : "Failed to load query")
				setLoading(false)
			})
		return () => {
			cancelled = true
		}
	}, [mode, editId])

	// Fetch the schema for the database selected in the dropdown, and show it
	// in the right-hand pane so the query author can reference the tables /
	// columns while writing SQL. Only fires when a concrete database is chosen
	// (from the dropdown on create, or loaded for edit).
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

	function updateParam(index: number, patch: Partial<QueryParam>) {
		setParams((prev) =>
			prev.map((p, i) => (i === index ? { ...p, ...patch } : p)),
		)
	}
	function addParam() {
		setParams((prev) => [
			...prev,
			{ name: "", type: "text", required: false, default: "" },
		])
	}
	function removeParam(index: number) {
		setParams((prev) => prev.filter((_, i) => i !== index))
	}

	async function handleSubmit(e: Event) {
		e.preventDefault()
		setError("")

		if (mode === "create" && queryKind === "write" && !nameValid) {
			setError("Name must match ^[a-z0-9][a-z0-9_-]*$ (lowercase, no spaces)")
			return
		}
		if (databaseId === "") {
			setError("Choose a database to run this query against")
			return
		}

		const spec = {
			title,
			description,
			kind: queryKind,
			databaseId,
			sql,
			params,
		}
		setSaving(true)
		try {
			if (mode === "create") {
				// Only write (API) queries carry a name — it becomes the public
				// endpoint slug. Dashboards send no name; the server stores NULL.
				const res = await createQuery(
					queryKind === "write" ? { name, ...spec } : spec,
				)
				setCreatedId(res.query.id)
				if (res.apiKey) {
					// Show the one-time key before navigating, so the user can
					// copy it while it's still on screen (it is never shown again).
					setRevealedKey(res.apiKey)
				} else {
					// Select (or otherwise key-less) queries go straight to the
					// detail page.
					window.location.assign(
						detailRoute(res.query.kind, res.query.id, res.query.title),
					)
				}
			} else if (editId) {
				await updateQuery(editId, spec)
				window.location.assign(detailRoute(queryKind, Number(editId), title))
			}
		} catch (err) {
			setError(err instanceof Error ? err.message : "Failed to save query")
		} finally {
			setSaving(false)
		}
	}

	// The one-time API key reveal. Shown instead of the form; the user copies
	// it and then navigates to the created query.
	if (revealedKey) {
		return (
			<div class="h-100 overflow-auto">
				<div class="container py-5 vstack gap-4" style={{ maxWidth: "40rem" }}>
					<div class="vstack gap-1">
						<h1 class="h3 mb-0">Query created</h1>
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

					<a
						class="btn btn-primary"
						href={detailRoute(queryKind, createdId ?? 0, title)}
					>
						Go to {queryKind === "write" ? "API" : "dashboard"}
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
			<div class="container py-5">
				<h1 class="h3 mb-4">
					{mode === "create"
						? presetKind === "write"
							? "New API"
							: presetKind === "select"
								? "New dashboard"
								: "New query"
						: "Edit query"}
				</h1>

				<div class="d-flex flex-wrap gap-4 align-items-start">
					{/* Left: the query form. */}
					<div
						class="flex-grow-1"
						style={{ minWidth: "18rem", maxWidth: "40rem" }}
					>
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
										first — every query runs against one.
									</div>
								)}

							{queryKind === "write" && (
								<div>
									<label class="form-label" for="query-name">
										Name
									</label>
									<input
										id="query-name"
										type="text"
										ref={firstFieldRef}
										class={`form-control${!nameValid && name ? " is-invalid" : ""}`}
										value={name}
										readonly={mode === "edit"}
										disabled={mode === "edit"}
										placeholder={
											mode === "edit" ? undefined : "e.g. daily_errors"
										}
										onInput={(e) =>
											setName(
												(e.target as HTMLInputElement).value.toLowerCase(),
											)
										}
									/>
									<div class="form-text">
										{mode === "create"
											? "Lowercase letters, digits, - and _ . Becomes the public API endpoint. Must match ^[a-z0-9][a-z0-9_-]*$"
											: "The public API endpoint slug. Not editable."}
									</div>
								</div>
							)}

							<div>
								<label class="form-label" for="query-title">
									Title
								</label>
								<input
									id="query-title"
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
								<label class="form-label" for="query-description">
									Description
								</label>
								<textarea
									id="query-description"
									class="form-control"
									rows={2}
									value={description}
									placeholder="What does this query show? (optional)"
									onInput={(e) =>
										setDescription((e.target as HTMLTextAreaElement).value)
									}
								/>
							</div>

							<div>
								<label class="form-label" for="query-database">
									Database
								</label>
								<select
									id="query-database"
									class={`form-select${databaseId === "" ? " is-invalid" : ""}`}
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
									The Postgres connection this query runs against.
								</div>
							</div>

							{!presetKind && (
								<fieldset class="vstack gap-2">
									<legend class="col-form-label pt-0 mb-0">Kind</legend>
									<div class="d-flex flex-wrap gap-4">
										<label class="form-check">
											<input
												class="form-check-input"
												type="radio"
												name="kind"
												value="select"
												checked={kind === "select"}
												disabled={mode === "edit"}
												onChange={() => setKind("select")}
											/>
											<span class="form-check-label">
												select
												<span class="text-body-secondary"> — a dashboard</span>
											</span>
										</label>
										<label class="form-check">
											<input
												class="form-check-input"
												type="radio"
												name="kind"
												value="write"
												checked={kind === "write"}
												disabled={mode === "edit"}
												onChange={() => setKind("write")}
											/>
											<span class="form-check-label">
												write
												<span class="text-body-secondary"> — an API</span>
											</span>
										</label>
									</div>
									{mode === "edit" && (
										<div class="form-text">
											Kind is not editable after creation.
										</div>
									)}
								</fieldset>
							)}

							<div>
								<label class="form-label" for="query-sql">
									SQL
								</label>
								<textarea
									id="query-sql"
									class="form-control font-monospace"
									rows={6}
									value={sql}
									required
									spellcheck={false}
									placeholder={
										queryKind === "select"
											? "SELECT level, count(*) FROM logs GROUP BY level"
											: "INSERT INTO logs (level, message) VALUES ($level, $message)"
									}
									onInput={(e) =>
										setSql((e.target as HTMLTextAreaElement).value)
									}
								/>
								<div class="form-text">
									{queryKind === "select"
										? "SELECT … — write your query with $param placeholders."
										: "INSERT/UPDATE/DELETE — each $param becomes an API field."}
								</div>
							</div>

							<section class="vstack gap-2">
								<header class="d-flex flex-wrap align-items-center gap-2">
									<span class="col-form-label pt-0">Parameters</span>
									<span class="flex-grow-1" />
									<button
										type="button"
										class="btn btn-outline-secondary btn-sm"
										onClick={addParam}
									>
										Add param
									</button>
								</header>

								{params.length === 0 && (
									<p class="text-body-secondary small mb-0">
										No parameters. Add one for each $placeholder in your SQL.
									</p>
								)}

								{params.map((p, i) => (
									<div key={i} class="border rounded p-2 vstack gap-2">
										<div class="d-flex gap-2">
											<input
												class="form-control form-control-sm"
												placeholder="name"
												value={p.name}
												onInput={(e) =>
													updateParam(i, {
														name: (e.target as HTMLInputElement).value,
													})
												}
											/>
											<select
												class="form-select form-select-sm"
												value={p.type}
												onChange={(e) =>
													updateParam(i, {
														type: (e.target as HTMLSelectElement)
															.value as QueryParamType,
													})
												}
											>
												{paramTypes.map((t) => (
													<option value={t}>{t}</option>
												))}
											</select>
											<button
												type="button"
												class="btn btn-outline-danger btn-sm"
												aria-label={`Remove param ${p.name}`}
												onClick={() => removeParam(i)}
											>
												<i class="bi bi-trash" />
											</button>
										</div>
										<div class="d-flex gap-2 align-items-center">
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

							<div class="d-flex gap-2">
								<button type="submit" class="btn btn-primary" disabled={saving}>
									{saving
										? "Saving…"
										: mode === "create"
											? "Create query"
											: "Save changes"}
								</button>
								{/* No Cancel on the New API form — nothing sensibly to back out
						    to mid-create, and it reads as a second submit-ish action. */}
								{!(mode === "create" && queryKind === "write") && (
									<a class="btn btn-outline-secondary" href="/">
										Cancel
									</a>
								)}
							</div>
						</form>
					</div>

					{/* Right: schema of the selected database. */}
					<div
						class="flex-grow-1"
						style={{ minWidth: "18rem", maxWidth: "34rem" }}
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
				</div>
			</div>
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
