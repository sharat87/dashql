import { useEffect, useRef, useState } from "preact/hooks"
import type { ChatMessage, Database, SchemaTable } from "../types"
import { AgentChat } from "./AgentChat"
import {
	createDatabase,
	databaseAgentChat,
	type DatabaseSpec,
	deleteDatabase,
	getDatabase,
	getDatabaseChat,
	getSchema,
	saveDatabaseChat,
	updateDatabase,
} from "./lib/api"
import { pendingFromTranscript, useAgentChat } from "./lib/useAgentChat"
import { Modal } from "./Modal"
import { SchemaPane } from "./SchemaPane"
import { Tabs } from "./Tabs"

function databaseApprovalKey(id: number): string {
	return `dashql:database-approval:${id}`
}

interface DatabaseFormProps {
	mode: "create" | "edit"
	editId?: string
}

// Parses a `postgres://` or `postgresql://` connection URL into the fields
// this form collects. Query params are ignored. Percent-encoding in the
// username/password/database/host is decoded so `p%40ss` becomes `p@ss`.
//
// Returns a partial spec, or throws with a user-facing message if the string
// doesn't look like a Postgres URL.
function parseUrlSpec(raw: string): Omit<DatabaseSpec, "title"> {
	const trimmed = raw.trim()
	if (!trimmed)
		throw new Error("Paste a Postgres URL to fill the fields from it.")
	let url: URL
	try {
		url = new URL(trimmed)
	} catch {
		throw new Error(
			"That doesn't parse as a URL. Try postgres://user:pass@host/db",
		)
	}
	if (url.protocol !== "postgres:" && url.protocol !== "postgresql:") {
		throw new Error(
			"That's not a Postgres URL — it must start with postgres:// or postgresql://",
		)
	}

	const decode = (s: string) => {
		try {
			return decodeURIComponent(s)
		} catch {
			return s // malformed percent-encoding; keep as-is and let the user fix it
		}
	}

	let db = url.pathname
	if (db.startsWith("/")) db = db.slice(1)
	// Split off a search string that occasionally lands in the path.
	const q = db.indexOf("?")
	if (q !== -1) db = db.slice(0, q)

	const port = url.port ? Number(url.port) : 5432
	return {
		host: decode(url.hostname) || "localhost",
		port,
		database: decode(db),
		user: decode(url.username),
		password: decode(url.password),
	}
}

// Handles /databases/new (create) and /databases/:id/edit (edit).
//
// The single visible name is `title`. On create the server also live-verifies
// the connection before saving. The password is required on create; blank on
// edit means "keep the stored one" (the server never returns it).
//
// Create stays the narrow form it always was — there is nothing yet for an
// agent to look at or a schema to show. Edit mode adds the same right-hand
// Agent/Schema split every other edit page has: the agent can inspect and
// change the live schema (DDL, run only after approval); the Schema tab shows
// it and refetches after every agent turn since the agent may have changed it.
export function DatabaseForm({ mode, editId }: DatabaseFormProps) {
	const [title, setTitle] = useState("")
	const [host, setHost] = useState("localhost")
	const [port, setPort] = useState("5432")
	const [database, setDatabase] = useState("")
	const [user, setUser] = useState("")
	const [password, setPassword] = useState("")

	const [loading, setLoading] = useState(mode === "edit")
	const [saving, setSaving] = useState(false)
	const [deleting, setDeleting] = useState(false)
	const [error, setError] = useState("")

	// "Fill from DB URL" modal state.
	const [urlOpen, setUrlOpen] = useState(false)
	const [urlInput, setUrlInput] = useState("")
	const [urlError, setUrlError] = useState("")

	// Edit mode only: which right-hand tab is active, and the schema shown in
	// it. schemaVersion is bumped after every agent turn (the agent has no
	// form to hand back — `onForm` fires on an empty object — but it may have
	// just changed the schema) so the Schema tab's effect refetches.
	const [rightTab, setRightTab] = useState<"agent" | "schema">("agent")
	const [schema, setSchema] = useState<SchemaTable[] | null>(null)
	const [schemaLoading, setSchemaLoading] = useState(false)
	const [schemaError, setSchemaError] = useState("")
	const [schemaVersion, setSchemaVersion] = useState(0)

	// The database agent edits the live schema directly (there is no form for
	// it to fill in — every field here stays the user's own). Only wired up in
	// edit mode; create has no row yet for it to act on.
	const chat = useAgentChat<Record<string, never>>({
		initialId: editId ? Number(editId) : 0,
		run: (messages, databaseId, approvals) =>
			databaseAgentChat({ messages, databaseId, approvals }).then((res) => ({
				...res,
				targetId: res.databaseId,
			})),
		save: saveDatabaseChat,
		onForm: () => {
			setSchemaVersion((v) => v + 1)
		},
		// Never fires: the agent only ever runs against an existing database.
		onCreated: () => {},
		approvalKey: databaseApprovalKey,
	})

	// Focus targets.
	const titleRef = useRef<HTMLInputElement | null>(null)

	// Focus the name field once the form is ready (not while loading).
	useEffect(() => {
		if (!loading) titleRef.current?.focus()
	}, [loading])

	// Load the existing database — and its agent transcript — when editing.
	useEffect(() => {
		if (mode !== "edit" || !editId) return
		let cancelled = false
		Promise.all([getDatabase(editId), getDatabaseChat(editId)])
			.then(([d, msgs]: [Database, ChatMessage[]]) => {
				if (cancelled) return
				setTitle(d.title)
				setHost(d.host)
				setPort(String(d.port))
				setDatabase(d.database)
				setUser(d.user)
				setPassword("")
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
				setError(err instanceof Error ? err.message : "Failed to load database")
				setLoading(false)
			})
		return () => {
			cancelled = true
		}
	}, [mode, editId])

	// Fetch the schema for the Schema tab in edit mode — on mount, and again
	// whenever the agent may have changed it (schemaVersion bumps).
	useEffect(() => {
		if (mode !== "edit" || !editId) return
		let cancelled = false
		setSchemaLoading(true)
		setSchemaError("")

		getSchema({ databaseId: Number(editId) })
			.then((tables) => {
				if (cancelled) return
				setSchema(tables)
				setSchemaLoading(false)
			})
			.catch((err: unknown) => {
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
	}, [mode, editId, schemaVersion])

	function openUrlModal() {
		setUrlInput("")
		setUrlError("")
		setUrlOpen(true)
	}

	function closeUrlModal() {
		setUrlOpen(false)
	}

	function applyUrl() {
		const parsed = parseUrlSpec(urlInput)
		setHost(parsed.host)
		setPort(String(parsed.port))
		setDatabase(parsed.database)
		setUser(parsed.user)
		setPassword(parsed.password)
		setUrlError("")
		closeUrlModal()
	}

	async function handleSubmit(e: Event) {
		e.preventDefault()
		setError("")

		const parsedPort = Number(port)
		if (
			!Number.isInteger(parsedPort) ||
			parsedPort <= 0 ||
			parsedPort >= 65536
		) {
			setError("Port must be a valid TCP port (1–65535)")
			return
		}

		const spec = {
			title,
			host,
			port: parsedPort,
			database,
			user,
			password,
		}
		setSaving(true)
		try {
			if (mode === "create") {
				await createDatabase(spec)
				window.location.assign("/databases")
			} else if (editId) {
				await updateDatabase(editId, spec)
				window.location.assign("/databases")
			}
		} catch (err) {
			setError(err instanceof Error ? err.message : "Failed to save database")
		} finally {
			setSaving(false)
		}
	}

	async function handleDelete() {
		if (!editId) return
		if (!window.confirm("Delete this database? This cannot be undone.")) return
		setDeleting(true)
		try {
			await deleteDatabase(editId)
			window.location.assign("/databases")
		} catch (err) {
			setError(err instanceof Error ? err.message : "Failed to delete database")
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

	const urlModal = urlOpen && (
		<Modal title="Fill from DB URL" onClose={closeUrlModal}>
			<p class="small text-body-secondary mb-0">
				Paste a Postgres connection URL and we'll fill in the fields. Query
				parameters are ignored.
			</p>
			<input
				type="text"
				class={`form-control${urlError ? " is-invalid" : ""}`}
				placeholder="postgresql://user:pass@host:5432/dbname"
				value={urlInput}
				onInput={(e) => setUrlInput((e.target as HTMLInputElement).value)}
				onKeyDown={(e) => {
					if (e.key === "Enter") {
						e.preventDefault()
						try {
							applyUrl()
						} catch (err) {
							setUrlError(err instanceof Error ? err.message : "Invalid URL")
						}
					}
				}}
			/>
			{urlError && <div class="text-danger small">{urlError}</div>}
			<button
				type="button"
				class="btn btn-primary"
				onClick={() => {
					try {
						applyUrl()
					} catch (err) {
						setUrlError(err instanceof Error ? err.message : "Invalid URL")
					}
				}}
			>
				<i class="bi bi-check-lg" />
				Fill fields
			</button>
		</Modal>
	)

	const formSection = (
		<>
			<h1 class="h3 mb-4">
				{mode === "create" ? "New database" : "Edit database"}
			</h1>

			<form onSubmit={handleSubmit} class="vstack gap-4">
				{error && <div class="alert alert-danger py-2 mb-0">{error}</div>}

				<div class="d-flex flex-wrap align-items-end gap-2">
					<div class="flex-grow-1" style={{ minWidth: "14rem" }}>
						<label class="form-label" for="db-title">
							Name
						</label>
						<input
							id="db-title"
							type="text"
							class="form-control"
							value={title}
							required
							placeholder="e.g. Errors database"
							ref={titleRef}
							onInput={(e) => setTitle((e.target as HTMLInputElement).value)}
						/>
					</div>
					<button
						type="button"
						class="btn btn-outline-secondary"
						onClick={openUrlModal}
					>
						<i class="bi bi-link-45deg" />
						Fill from DB URL
					</button>
				</div>

				<div class="d-flex flex-wrap gap-3">
					<div class="flex-grow-1" style={{ minWidth: "12rem" }}>
						<label class="form-label" for="db-host">
							Host
						</label>
						<input
							id="db-host"
							type="text"
							class="form-control"
							value={host}
							onInput={(e) => setHost((e.target as HTMLInputElement).value)}
						/>
					</div>
					<div style={{ width: "6rem" }}>
						<label class="form-label" for="db-port">
							Port
						</label>
						<input
							id="db-port"
							type="number"
							class="form-control"
							value={port}
							inputmode="numeric"
							onInput={(e) => setPort((e.target as HTMLInputElement).value)}
						/>
					</div>
				</div>

				<div>
					<label class="form-label" for="db-database">
						Database
					</label>
					<input
						id="db-database"
						type="text"
						class="form-control"
						value={database}
						required
						placeholder="e.g. errors"
						onInput={(e) => setDatabase((e.target as HTMLInputElement).value)}
					/>
				</div>

				<div>
					<label class="form-label" for="db-user">
						User
					</label>
					<input
						id="db-user"
						type="text"
						class="form-control"
						value={user}
						required
						placeholder="e.g. postgres"
						onInput={(e) => setUser((e.target as HTMLInputElement).value)}
					/>
				</div>

				<div>
					<label class="form-label" for="db-password">
						Password
					</label>
					<input
						id="db-password"
						type="password"
						class="form-control"
						value={password}
						placeholder={
							mode === "edit" ? "Leave blank to keep current" : undefined
						}
						onInput={(e) => setPassword((e.target as HTMLInputElement).value)}
					/>
					{mode === "edit" && (
						<div class="form-text">
							The stored password is never shown. Leave blank to keep it.
						</div>
					)}
				</div>

				<div class="d-flex flex-wrap align-items-center gap-2">
					<button type="submit" class="btn btn-primary" disabled={saving}>
						<i class="bi bi-check-lg" />
						{saving
							? "Saving…"
							: mode === "create"
								? "Verify and create database"
								: "Save changes"}
					</button>
					{mode === "edit" && (
						<button
							type="button"
							class="btn btn-outline-danger ms-auto"
							disabled={deleting}
							onClick={() => void handleDelete()}
						>
							{deleting ? (
								<>
									<span
										class="spinner-border spinner-border-sm me-1"
										role="status"
										aria-hidden
									/>
									Deleting…
								</>
							) : (
								<>
									<i class="bi bi-trash3" />
									Delete database
								</>
							)}
						</button>
					)}
				</div>
			</form>
		</>
	)

	if (mode === "create") {
		return (
			<div class="container py-4" style={{ maxWidth: "40rem" }}>
				{formSection}
				{urlModal}
			</div>
		)
	}

	return (
		<div class="h-100 overflow-auto">
			<div class="query-form-split">
				{/* Left: the database form. */}
				<div class="query-form-pane">
					<div class="container py-4">{formSection}</div>
				</div>

				<div class="query-form-divider" aria-hidden="true" />

				{/* Right: the agent, and this database's schema. */}
				<div class="query-form-pane d-flex flex-column">
					<Tabs
						label="Database tabs"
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
										intro="Ask about this database's schema, or tell me what to change — add a column, create or drop an index, write or edit a trigger. I show you every statement and run it only after you approve."
										placeholder="What should we look at or change?"
									/>
								),
							},
							{
								key: "schema",
								label: "Schema",
								bodyClass: "container py-4",
								children: (
									<SchemaPane
										hasDatabase={true}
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

			{urlModal}
		</div>
	)
}
