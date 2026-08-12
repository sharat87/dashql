import { useEffect, useState } from "preact/hooks"
import type { Query, QueryKind, QueryParam, QueryParamType } from "../types"
import { createQuery, getQuery, updateQuery } from "./lib/api"

const namePattern = /^[a-z0-9][a-z0-9_-]*$/
const paramTypes: QueryParamType[] = ["text", "number", "bool", "date"]

interface QueryFormProps {
	mode: "create" | "edit"
	// The id of the query being edited. Only present for edit mode.
	editId?: string
}

// Handles both /queries/new (create) and /queries/:id/edit (edit).
//
// On create, `name` and `kind` are editable; the server stores them. On edit
// they are read-only because the server ignores them (see AGENTS.md / API
// contract). The dirty-save differences: create does POST, edit does PUT.
export function QueryForm({ mode, editId }: QueryFormProps) {
	const [name, setName] = useState("")
	const [title, setTitle] = useState("")
	const [description, setDescription] = useState("")
	const [kind, setKind] = useState<QueryKind>("select")
	const [sql, setSql] = useState("")
	const [params, setParams] = useState<QueryParam[]>([])
	// One-time API key revealed after a create (write query).
	const [revealedKey, setRevealedKey] = useState("")
	const [createdId, setCreatedId] = useState<number | null>(null)

	const [loading, setLoading] = useState(mode === "edit")
	const [saving, setSaving] = useState(false)
	const [error, setError] = useState("")

	const nameValid = namePattern.test(name)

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

		if (mode === "create" && !nameValid) {
			setError("Name must match ^[a-z0-9][a-z0-9_-]*$ (lowercase, no spaces)")
			return
		}

		const spec = { title, description, kind, sql, params }
		setSaving(true)
		try {
			if (mode === "create") {
				const res = await createQuery({ name, ...spec })
				setCreatedId(res.query.id)
				if (res.apiKey) {
					// Show the one-time key before navigating, so the user can
					// copy it while it's still on screen (it is never shown again).
					setRevealedKey(res.apiKey)
				} else {
					// Select (or otherwise key-less) queries go straight to the
					// detail page.
					window.location.assign(`/queries/${res.query.id}`)
				}
			} else if (editId) {
				await updateQuery(editId, spec)
				window.location.assign(`/queries/${editId}`)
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

					<a class="btn btn-primary" href={`/queries/${createdId}`}>
						Go to query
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
			<div class="container py-5" style={{ maxWidth: "40rem" }}>
				<h1 class="h3 mb-4">
					{mode === "create" ? "New query" : "Edit query"}
				</h1>

				<form onSubmit={handleSubmit} class="vstack gap-4">
					{error && <div class="alert alert-danger py-2 mb-0">{error}</div>}

					<div>
						<label class="form-label" for="query-name">
							Name
						</label>
						<input
							id="query-name"
							type="text"
							class={`form-control${!nameValid && name ? " is-invalid" : ""}`}
							value={name}
							readonly={mode === "edit"}
							disabled={mode === "edit"}
							placeholder={mode === "edit" ? undefined : "e.g. daily_errors"}
							onInput={(e) =>
								setName((e.target as HTMLInputElement).value.toLowerCase())
							}
						/>
						<div class="form-text">
							{mode === "create"
								? "Lowercase letters, digits, - and _ . Must match ^[a-z0-9][a-z0-9_-]*$"
								: "The URL slug and public API name. Not editable."}
						</div>
					</div>

					<div>
						<label class="form-label" for="query-title">
							Title
						</label>
						<input
							id="query-title"
							type="text"
							class="form-control"
							value={title}
							required
							placeholder="e.g. Errors by level"
							onInput={(e) => setTitle((e.target as HTMLInputElement).value)}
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
							<div class="form-text">Kind is not editable after creation.</div>
						)}
					</fieldset>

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
								kind === "select"
									? "SELECT level, count(*) FROM logs GROUP BY level"
									: "INSERT INTO logs (level, message) VALUES ($level, $message)"
							}
							onInput={(e) => setSql((e.target as HTMLTextAreaElement).value)}
						/>
						<div class="form-text">
							{kind === "select"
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
						<a class="btn btn-outline-secondary" href="/">
							Cancel
						</a>
					</div>
				</form>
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
