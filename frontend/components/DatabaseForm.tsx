import { useEffect, useRef, useState } from "preact/hooks"
import type { Database } from "../types"
import {
	createDatabase,
	type DatabaseSpec,
	getDatabase,
	updateDatabase,
} from "./lib/api"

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
export function DatabaseForm({ mode, editId }: DatabaseFormProps) {
	const [title, setTitle] = useState("")
	const [host, setHost] = useState("localhost")
	const [port, setPort] = useState("5432")
	const [database, setDatabase] = useState("")
	const [user, setUser] = useState("")
	const [password, setPassword] = useState("")

	const [loading, setLoading] = useState(mode === "edit")
	const [saving, setSaving] = useState(false)
	const [error, setError] = useState("")

	// "Fill from DB URL" modal state.
	const [urlOpen, setUrlOpen] = useState(false)
	const [urlInput, setUrlInput] = useState("")
	const [urlError, setUrlError] = useState("")

	// Focus targets.
	const titleRef = useRef<HTMLInputElement | null>(null)
	const urlInputRef = useRef<HTMLInputElement | null>(null)
	// The element that had focus before the dialog opened, so we can return it
	// after the dialog closes.
	const focusReturnRef = useRef<HTMLElement | null>(null)

	// Focus the name field once the form is ready (not while loading).
	useEffect(() => {
		if (!loading) titleRef.current?.focus()
	}, [loading])

	// Focus the URL input whenever the dialog opens.
	useEffect(() => {
		if (urlOpen) urlInputRef.current?.focus()
	}, [urlOpen])

	// Load the existing database when editing.
	useEffect(() => {
		if (mode !== "edit" || !editId) return
		let cancelled = false
		getDatabase(editId)
			.then((d: Database) => {
				if (cancelled) return
				setTitle(d.title)
				setHost(d.host)
				setPort(String(d.port))
				setDatabase(d.database)
				setUser(d.user)
				setPassword("")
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

	function openUrlModal() {
		// Remember what was focused so we can give focus back on close.
		focusReturnRef.current = document.activeElement as HTMLElement | null
		setUrlInput("")
		setUrlError("")
		setUrlOpen(true)
	}

	function closeUrlModal() {
		setUrlOpen(false)
		// Restore focus to the element that opened the dialog.
		focusReturnRef.current?.focus?.()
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

	if (loading) {
		return (
			<div class="h-100 d-flex align-items-center justify-content-center bg-body">
				<div class="spinner-border text-primary" role="status" />
			</div>
		)
	}

	return (
		<div class="container py-4" style={{ maxWidth: "40rem" }}>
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

				<div>
					<button type="submit" class="btn btn-primary" disabled={saving}>
						{saving
							? "Saving…"
							: mode === "create"
								? "Verify and create database"
								: "Save changes"}
					</button>
				</div>
			</form>

			{/* "Fill from DB URL" modal */}
			{urlOpen && (
				<div
					class="modal d-block"
					tabindex="-1"
					role="dialog"
					style={{ backgroundColor: "rgba(0,0,0,0.5)" }}
				>
					<div class="modal-dialog modal-dialog-centered">
						<div class="modal-content">
							<div class="modal-header">
								<h5 class="modal-title">Fill from DB URL</h5>
								<button
									type="button"
									class="btn-close"
									aria-label="Close"
									onClick={closeUrlModal}
								/>
							</div>
							<div class="modal-body vstack gap-3">
								<p class="small text-body-secondary mb-0">
									Paste a Postgres connection URL and we'll fill in the fields.
									Query parameters are ignored.
								</p>
								<input
									type="text"
									class={`form-control${urlError ? " is-invalid" : ""}`}
									placeholder="postgresql://user:pass@host:5432/dbname"
									value={urlInput}
									ref={urlInputRef}
									onInput={(e) =>
										setUrlInput((e.target as HTMLInputElement).value)
									}
									onKeyDown={(e) => {
										if (e.key === "Enter") {
											e.preventDefault()
											try {
												applyUrl()
											} catch (err) {
												setUrlError(
													err instanceof Error ? err.message : "Invalid URL",
												)
											}
										}
									}}
								/>
								{urlError && <div class="text-danger small">{urlError}</div>}
							</div>
							<div class="modal-footer">
								<button
									type="button"
									class="btn btn-outline-secondary"
									onClick={closeUrlModal}
								>
									Cancel
								</button>
								<button
									type="button"
									class="btn btn-primary"
									onClick={() => {
										try {
											applyUrl()
										} catch (err) {
											setUrlError(
												err instanceof Error ? err.message : "Invalid URL",
											)
										}
									}}
								>
									Fill fields
								</button>
							</div>
						</div>
					</div>
				</div>
			)}
		</div>
	)
}
