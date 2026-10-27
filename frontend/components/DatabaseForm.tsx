import { useEffect, useRef, useState } from "preact/hooks"
import { DeleteButton } from "./Buttons"
import { DatabaseConsole } from "./DatabaseConsole"
import { EntityAgentPane, useAgentPane } from "./EntityAgentPane"
import {
	announceChanged,
	createDatabase,
	type DatabaseSpec,
	deleteDatabase,
	getDatabase,
	updateDatabase,
} from "./lib/api"
import { navigate } from "./lib/router"
import { useCanEdit } from "./lib/session"
import { usePageTitle } from "./lib/title"
import { Modal } from "./Modal"
import { SchemaPane, useSchema } from "./SchemaPane"
import { Tabs } from "./Tabs"
import { errorMessage } from "./lib/errors"

interface DatabaseFormProps {
	// The database being edited; absent on /databases/new.
	editId?: number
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
// agent to look at or a schema to show. An existing database's page is a DB
// client: its left pane has two tabs, Console (the default — a SQL console,
// DatabaseConsole) and Connection (this form), and beside it the same
// right-hand Agent/Schema split every other edit page has: the agent, focused
// on this database, writes SQL for the console and can inspect and change the
// live schema itself (run only after approval); the Schema tab shows it and
// refetches after every agent turn and console run, since either may have
// changed it.
//
// A viewer gets neither tab on the left — the console writes, and the
// connection's details aren't sent to them — only the schema, with the
// agent's threads beside it to read.
export function DatabaseForm({ editId }: DatabaseFormProps) {
	const canEdit = useCanEdit()
	const creating = editId === undefined
	const [title, setTitle] = useState("")
	// The saved title, for the tab — not the field, which changes as you type.
	const [savedTitle, setSavedTitle] = useState<string | null>(null)
	usePageTitle(creating ? "New database" : savedTitle)
	const [host, setHost] = useState("localhost")
	const [port, setPort] = useState("5432")
	const [database, setDatabase] = useState("")
	const [user, setUser] = useState("")
	const [password, setPassword] = useState("")

	const [loading, setLoading] = useState(!creating)
	const [saving, setSaving] = useState(false)
	const [error, setError] = useState("")

	// "Fill from DB URL" modal state.
	const [urlOpen, setUrlOpen] = useState(false)
	const [urlInput, setUrlInput] = useState("")
	const [urlError, setUrlError] = useState("")

	// Edit mode only: which right-hand tab is active, and the schema shown in
	// it — refetched after every agent turn (useSchema) and every console run.
	const [rightTab, setRightTab] = useState<"agent" | "schema">("agent")
	const [leftTab, setLeftTab] = useState<"console" | "connection" | "schema">(
		canEdit ? "console" : "schema",
	)
	const [agentShown, toggleAgent] = useAgentPane()
	const schema = useSchema(editId)

	// Focus targets.
	const titleRef = useRef<HTMLInputElement | null>(null)

	// Focus the name field once the form is ready (not while loading) — on an
	// existing database, when its Connection tab is opened (the console
	// focuses its own editor).
	useEffect(() => {
		if (!loading && (creating || leftTab === "connection"))
			titleRef.current?.focus()
	}, [loading, creating, leftTab])

	// Load the existing database when editing.
	useEffect(() => {
		if (!editId) return
		let cancelled = false
		getDatabase(editId)
			.then((d) => {
				if (cancelled) return
				setTitle(d.title)
				setSavedTitle(d.title)
				setHost(d.host ?? "")
				setPort(String(d.port ?? ""))
				setDatabase(d.database ?? "")
				setUser(d.user ?? "")
				setPassword("")
				setLoading(false)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(errorMessage(err, "Failed to load database"))
				setLoading(false)
			})
		return () => {
			cancelled = true
		}
	}, [editId])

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
			if (editId) await updateDatabase(editId, spec)
			else await createDatabase(spec)
			navigate("/databases")
			announceChanged()
		} catch (err) {
			setError(errorMessage(err, "Failed to save database"))
		} finally {
			setSaving(false)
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
							setUrlError(errorMessage(err, "Invalid URL"))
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
						setUrlError(errorMessage(err, "Invalid URL"))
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
			{creating && <h1 class="h3 mb-4">New database</h1>}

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
						placeholder={creating ? undefined : "Leave blank to keep current"}
						onInput={(e) => setPassword((e.target as HTMLInputElement).value)}
					/>
					{!creating && (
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
							: creating
								? "Verify and create database"
								: "Save changes"}
					</button>
					{!creating && (
						<DeleteButton
							confirm="Delete this database? This cannot be undone."
							onDelete={() => deleteDatabase(editId)}
							to="/databases"
							onError={setError}
							class="btn btn-outline-danger ms-auto"
						/>
					)}
				</div>
			</form>
		</>
	)

	if (!editId) {
		return (
			<div class="container py-4" style={{ maxWidth: "40rem" }}>
				{formSection}
				{urlModal}
			</div>
		)
	}

	return (
		<div class="h-100 overflow-auto">
			<div class="split-page">
				{/* Left: the console and the connection form. */}
				<div class="split-pane d-flex flex-column">
					<h1 class="h5 px-3 pt-3 mb-0 text-truncate">{savedTitle}</h1>
					<Tabs
						label="Database"
						activeKey={leftTab}
						onTabChange={(k) => setLeftTab(k as typeof leftTab)}
						tabs={
							!canEdit
								? [
										{
											key: "schema",
											label: "Schema",
											bodyClass: "container py-4",
											children: <SchemaPane hasDatabase={true} {...schema} />,
										},
									]
								: [
										{
											key: "console",
											label: "Console",
											bodyClass: "d-flex flex-column",
											children: (
												<DatabaseConsole
													databaseId={editId}
													active={leftTab === "console"}
													onRan={schema.reload}
												/>
											),
										},
										{
											key: "connection",
											label: "Connection",
											bodyClass: "container py-4 overflow-auto",
											children: formSection,
										},
									]
						}
					/>
				</div>

				{/* Right: the agent and the schema, hidden behind a bubble when
				    closed (useAgentPane remembers which). */}
				{agentShown ? (
					<>
						<div class="split-divider" aria-hidden="true" />
						<div class="split-pane d-flex flex-column position-relative">
							<button
								type="button"
								class="btn-close agent-pane-close"
								aria-label="Hide the agent"
								title="Hide the agent"
								onClick={toggleAgent}
							/>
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
											<EntityAgentPane
												focus={{ kind: "database", id: editId }}
												intro="Ask me to write a query for the console, explain this database's schema, or change it — add a column, create or drop an index, write or edit a trigger. I read data without asking; anything that changes it I show you first and run only after you approve."
												placeholder="What should we look at or change?"
											/>
										),
									},
									{
										key: "schema",
										label: "Schema",
										bodyClass: "container py-4",
										children: <SchemaPane hasDatabase={true} {...schema} />,
									},
								].filter((t) => canEdit || t.key === "agent")}
							/>
						</div>
					</>
				) : (
					<button
						type="button"
						class="btn btn-primary agent-pane-open d-print-none"
						aria-label="Show the agent"
						title="Show the agent"
						onClick={toggleAgent}
					>
						<i class="bi bi-chat-dots-fill" />
					</button>
				)}
			</div>

			{urlModal}
		</div>
	)
}
