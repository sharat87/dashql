import { useEffect, useState } from "preact/hooks"
import type { Database } from "../types"
import { createDatabase, getDatabase, updateDatabase } from "./lib/api"

const namePattern = /^[a-z0-9][a-z0-9_-]*$/

interface DatabaseFormProps {
	mode: "create" | "edit"
	editId?: string
}

// Handles /databases/new (create) and /databases/:id/edit (edit).
//
// On create, `name` is editable; the server stores it. On edit it is
// read-only (the server treats it as immovable — it's the URL slug). The
// password is required on create; blank on edit means "keep the stored one"
// (the server never returns the stored password).
export function DatabaseForm({ mode, editId }: DatabaseFormProps) {
	const [name, setName] = useState("")
	const [title, setTitle] = useState("")
	const [host, setHost] = useState("localhost")
	const [port, setPort] = useState("5432")
	const [database, setDatabase] = useState("")
	const [user, setUser] = useState("")
	const [password, setPassword] = useState("")

	const [loading, setLoading] = useState(mode === "edit")
	const [saving, setSaving] = useState(false)
	const [error, setError] = useState("")

	const nameValid = namePattern.test(name)

	// Load the existing database when editing.
	useEffect(() => {
		if (mode !== "edit" || !editId) return
		let cancelled = false
		getDatabase(editId)
			.then((d: Database) => {
				if (cancelled) return
				setName(d.name)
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

	async function handleSubmit(e: Event) {
		e.preventDefault()
		setError("")

		if (mode === "create" && !nameValid) {
			setError("Name must match ^[a-z0-9][a-z0-9_-]*$ (lowercase, no spaces)")
			return
		}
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
				await createDatabase({ name, ...spec })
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
				{mode === "create" && (
					<div class="alert alert-info py-2 mb-0 small">
						DashQL verifies the connection before saving, so a typo fails here,
						not on your first query.
					</div>
				)}

				<div>
					<label class="form-label" for="db-name">
						Name
					</label>
					<input
						id="db-name"
						type="text"
						class={`form-control${!nameValid && name ? " is-invalid" : ""}`}
						value={name}
						readonly={mode === "edit"}
						disabled={mode === "edit"}
						placeholder={mode === "edit" ? undefined : "e.g. errors_main"}
						onInput={(e) =>
							setName((e.target as HTMLInputElement).value.toLowerCase())
						}
					/>
					<div class="form-text">
						{mode === "create"
							? "Lowercase letters, digits, - and _ . Must match ^[a-z0-9][a-z0-9_-]*$"
							: "The reference slug. Not editable."}
					</div>
				</div>

				<div>
					<label class="form-label" for="db-title">
						Title
					</label>
					<input
						id="db-title"
						type="text"
						class="form-control"
						value={title}
						required
						placeholder="e.g. Errors database"
						onInput={(e) => setTitle((e.target as HTMLInputElement).value)}
					/>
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

				<div class="d-flex gap-2">
					<button type="submit" class="btn btn-primary" disabled={saving}>
						{saving
							? "Saving…"
							: mode === "create"
								? "Create database"
								: "Save changes"}
					</button>
					<a class="btn btn-outline-secondary" href="/databases">
						Cancel
					</a>
				</div>
			</form>
		</div>
	)
}
