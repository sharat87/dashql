import type { ComponentChildren } from "preact"
import { useEffect, useState } from "preact/hooks"
import type { Connection, ConnectionProvider } from "../types"
import {
	createConnection,
	deleteConnection,
	listConnections,
	startConnectionOAuth,
	updateConnection,
} from "./lib/api"
import { SharedAccount, sharedAccount } from "./lib/connections"
import { usePageTitle } from "./lib/title"
import { Modal } from "./Modal"

// The Connections page: the named credentials code uses as
// connection`Title`. A secret is write-only — the API never returns one — so
// nothing here shows a key; a key can only be replaced. Everything happens on
// this page: each action is a dialog, and every change reloads the list.

// The one dialog open at a time.
type Dialog =
	| { type: "key" }
	| { type: "oauth"; provider: ConnectionProvider }
	| { type: "rename"; connection: Connection }
	| { type: "replace"; connection: Connection }
	| { type: "delete"; connection: Connection }

// takeURLParam reads `?error=` or `?warning=` — where the server's OAuth
// callback lands a failure, or a reconnect that changed the account — and
// drops it from the URL, so a reload doesn't show it again.
function takeURLParam(name: string): string {
	const params = new URLSearchParams(window.location.search)
	const value = params.get(name)
	if (value === null) return ""
	params.delete(name)
	const qs = params.toString()
	window.history.replaceState(
		window.history.state,
		"",
		window.location.pathname + (qs ? `?${qs}` : "") + window.location.hash,
	)
	return value
}

function message(err: unknown, fallback: string): string {
	return err instanceof Error ? err.message : fallback
}

function providerName(providers: ConnectionProvider[], id: string): string {
	return providers.find((p) => p.id === id)?.name ?? id
}

export function ConnectionsPage() {
	usePageTitle("Connections")
	const [connections, setConnections] = useState<Connection[]>([])
	const [providers, setProviders] = useState<ConnectionProvider[]>([])
	const [loaded, setLoaded] = useState(false)
	const [error, setError] = useState("")
	const [warning, setWarning] = useState(() => takeURLParam("warning"))
	const [dialog, setDialog] = useState<Dialog | null>(null)
	// The oauth connection whose Reconnect is on its way to the provider.
	const [reconnecting, setReconnecting] = useState<number | null>(null)

	useEffect(() => {
		const urlError = takeURLParam("error")
		load().then(() => {
			if (urlError) setError(urlError)
		})
		// eslint-disable-next-line react-hooks/exhaustive-deps
	}, [])

	// The one loader: the first load and the refresh after every change.
	async function load() {
		try {
			const d = await listConnections()
			setConnections(d.connections)
			setProviders(d.providers)
			setLoaded(true)
			setError("")
		} catch (err) {
			setError(message(err, "Failed to load connections"))
		}
	}

	// A dialog's change went through: close it and show the new list.
	async function changed() {
		setDialog(null)
		await load()
	}

	async function reconnect(c: Connection) {
		setReconnecting(c.id)
		setError("")
		try {
			window.location.href = await startConnectionOAuth(c.provider, {
				connectionId: c.id,
			})
		} catch (err) {
			setError(message(err, "Could not start the reconnect"))
			setReconnecting(null)
		}
	}

	const unavailable = providers.filter((p) => !p.configured)

	return (
		<div class="container px-4 py-4 vstack gap-3">
			<header class="d-flex flex-wrap align-items-center gap-2">
				<div class="vstack gap-1 flex-grow-1">
					<h1 class="h3 mb-0">Connections</h1>
					<p class="text-body-secondary mb-0 small">
						A connection is a credential your scripts and dashboards use by
						name. Its secret is never shown again after saving, and the agent
						sees names only.
					</p>
				</div>
				{loaded && (
					<div class="d-flex flex-wrap gap-2">
						<button
							type="button"
							class="btn-primary small"
							onClick={() => setDialog({ type: "key" })}
						>
							<i class="bi bi-key" />
							New API key
						</button>
						{providers.map((p) => (
							<button
								key={p.id}
								type="button"
								class="btn-outline-primary small"
								disabled={!p.configured}
								title={p.configured ? undefined : "Not configured"}
								onClick={() => setDialog({ type: "oauth", provider: p })}
							>
								<i class="bi bi-plug" />
								Connect {p.name}
							</button>
						))}
					</div>
				)}
			</header>

			{unavailable.map((p) => (
				<p key={p.id} class="text-body-secondary small mb-0">
					<i class="bi bi-slash-circle" /> {p.name} is unavailable: the server
					needs <code>{p.id.toUpperCase()}_CLIENT_ID</code> and{" "}
					<code>{p.id.toUpperCase()}_CLIENT_SECRET</code> set.
				</p>
			))}

			{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}
			{warning && (
				<div class="alert alert-warning py-2 mb-0 small d-flex align-items-start gap-2">
					<i class="bi bi-exclamation-triangle" />
					<span class="flex-grow-1">{warning}</span>
					<button
						type="button"
						class="btn-close flex-shrink-0"
						aria-label="Dismiss"
						onClick={() => setWarning("")}
					/>
				</div>
			)}

			{!loaded ? (
				<p class="text-body-tertiary small mb-0">Loading…</p>
			) : connections.length === 0 ? (
				<p class="text-body-secondary mb-0">
					No connections yet. Add an API key, or connect an account, and code
					can use it as <code>connection`Title`</code>.
				</p>
			) : (
				<div class="table-responsive">
					<table class="table table-sm table-hover align-middle mb-0">
						<thead>
							<tr class="small text-body-secondary">
								<th scope="col">Connection</th>
								<th scope="col">Credential</th>
								<th scope="col" class="text-nowrap">
									Used by
								</th>
								<th scope="col" class="text-nowrap">
									In code
								</th>
								<th scope="col" />
							</tr>
						</thead>
						<tbody>
							{connections.map((c) => (
								<tr key={c.id}>
									<td>
										<span class="fw-bold d-inline-flex align-items-center gap-2">
											<i
												class={`bi ${c.kind === "key" ? "bi-key" : "bi-plug"} text-body-tertiary`}
											/>
											<span>{c.title}</span>
										</span>
									</td>
									<td class="small text-body-secondary text-break">
										{c.kind === "key"
											? "API key"
											: `${providerName(providers, c.provider)}${c.account ? ` · ${c.account}` : ""}`}
										<SharedAccount others={sharedAccount(connections, c)} />
									</td>
									<td class="small text-nowrap text-body-secondary">
										{c.scriptCount} script · {c.dashboardCount} dash
									</td>
									<td class="small text-nowrap">
										<code>{`connection\`${c.title}\``}</code>
									</td>
									<td>
										<div class="d-flex gap-2 justify-content-end">
											<button
												type="button"
												class="btn-outline-secondary small text-nowrap"
												onClick={() =>
													setDialog({ type: "rename", connection: c })
												}
											>
												<i class="bi bi-pencil" />
												Rename
											</button>
											{c.kind === "key" ? (
												<button
													type="button"
													class="btn-outline-secondary small text-nowrap"
													onClick={() =>
														setDialog({ type: "replace", connection: c })
													}
												>
													<i class="bi bi-key" />
													Replace key
												</button>
											) : (
												<button
													type="button"
													class="btn-outline-secondary small text-nowrap"
													disabled={reconnecting !== null}
													onClick={() => reconnect(c)}
												>
													<i class="bi bi-arrow-repeat" />
													{reconnecting === c.id
														? "Reconnecting…"
														: "Reconnect"}
												</button>
											)}
											<button
												type="button"
												class="btn-outline-danger small text-nowrap"
												onClick={() =>
													setDialog({ type: "delete", connection: c })
												}
											>
												<i class="bi bi-trash3" />
												Delete
											</button>
										</div>
									</td>
								</tr>
							))}
						</tbody>
					</table>
				</div>
			)}

			{dialog?.type === "key" && (
				<ConnectionDialog
					title="New API key"
					fields="both"
					submitIcon="bi-check-lg"
					submitLabel="Save"
					onClose={() => setDialog(null)}
					onSubmit={async (title, secret) => {
						await createConnection(title, secret)
						await changed()
					}}
				>
					The key is stored as you paste it and never shown again.
				</ConnectionDialog>
			)}
			{dialog?.type === "oauth" && (
				<ConnectionDialog
					title={`Connect ${dialog.provider.name}`}
					fields="title"
					submitIcon="bi-box-arrow-up-right"
					submitLabel={`Continue to ${dialog.provider.name}`}
					onClose={() => setDialog(null)}
					onSubmit={async (title) => {
						window.location.href = await startConnectionOAuth(
							dialog.provider.id,
							{ title },
						)
					}}
				>
					{dialog.provider.name} asks you to grant access, then sends you back
					here.
				</ConnectionDialog>
			)}
			{dialog?.type === "rename" && (
				<ConnectionDialog
					title="Rename connection"
					fields="title"
					initialTitle={dialog.connection.title}
					submitIcon="bi-check-lg"
					submitLabel="Rename"
					onClose={() => setDialog(null)}
					onSubmit={async (title) => {
						await updateConnection(dialog.connection.id, title)
						await changed()
					}}
				>
					Every script and dashboard using{" "}
					<code>{`connection\`${dialog.connection.title}\``}</code> is rewritten
					to the new name.
				</ConnectionDialog>
			)}
			{dialog?.type === "replace" && (
				<ConnectionDialog
					title={`Replace the key of ${dialog.connection.title}`}
					fields="secret"
					submitIcon="bi-check-lg"
					submitLabel="Replace key"
					onClose={() => setDialog(null)}
					onSubmit={async (_title, secret) => {
						await updateConnection(
							dialog.connection.id,
							dialog.connection.title,
							secret,
						)
						await changed()
					}}
				>
					The stored key cannot be shown. The new one replaces it for every
					script and dashboard using this connection.
				</ConnectionDialog>
			)}
			{dialog?.type === "delete" && (
				<ConfirmDelete
					connection={dialog.connection}
					onClose={() => setDialog(null)}
					onConfirm={async () => {
						await deleteConnection(dialog.connection.id)
						await changed()
					}}
				/>
			)}
		</div>
	)
}

// ConnectionDialog is the one form behind New API key, Connect, Rename and
// Replace key: a title, a key, or both. The key input is never prefilled.
// The Modal focuses the first input when it opens.
function ConnectionDialog({
	title: heading,
	fields,
	initialTitle = "",
	submitIcon,
	submitLabel,
	onClose,
	onSubmit,
	children,
}: {
	title: string
	fields: "title" | "secret" | "both"
	initialTitle?: string
	submitIcon: string
	submitLabel: string
	onClose: () => void
	onSubmit: (title: string, secret: string) => Promise<void>
	children: ComponentChildren
}) {
	const [title, setTitle] = useState(initialTitle)
	const [secret, setSecret] = useState("")
	const [busy, setBusy] = useState(false)
	const [error, setError] = useState("")

	return (
		<Modal title={heading} onClose={onClose}>
			<form
				class="vstack gap-3"
				onSubmit={async (e) => {
					e.preventDefault()
					setBusy(true)
					setError("")
					try {
						await onSubmit(title.trim(), secret)
					} catch (err) {
						setError(message(err, "Request failed"))
						setBusy(false)
					}
				}}
			>
				{fields !== "secret" && (
					<div>
						<label class="form-label" for="connection-title">
							Name
						</label>
						<input
							id="connection-title"
							type="text"
							class="form-control"
							value={title}
							required
							placeholder="e.g. Dropbox"
							onInput={(e) => setTitle((e.target as HTMLInputElement).value)}
						/>
						<div class="form-text">
							Code uses it as{" "}
							<code>{`connection\`${title.trim() || "Name"}\``}</code>. No
							backtick or <code>$</code>.
						</div>
					</div>
				)}
				{fields !== "title" && (
					<div>
						<label class="form-label" for="connection-secret">
							API key
						</label>
						<input
							id="connection-secret"
							type="password"
							class="form-control"
							value={secret}
							required
							minLength={8}
							autocomplete="off"
							onInput={(e) => setSecret((e.target as HTMLInputElement).value)}
						/>
					</div>
				)}
				<p class="small text-body-secondary mb-0">{children}</p>
				{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}
				<button
					type="submit"
					class="btn-primary align-self-start"
					disabled={busy}
				>
					<i class={`bi ${submitIcon}`} />
					{submitLabel}
				</button>
			</form>
		</Modal>
	)
}

// ConfirmDelete guards the delete. The server refuses while a script or
// dashboard still uses the connection, and its message is shown here.
function ConfirmDelete({
	connection,
	onClose,
	onConfirm,
}: {
	connection: Connection
	onClose: () => void
	onConfirm: () => Promise<void>
}) {
	const [busy, setBusy] = useState(false)
	const [error, setError] = useState("")
	return (
		<Modal title={`Delete ${connection.title}?`} onClose={onClose}>
			<p class="mb-0">
				This deletes the connection and its stored{" "}
				{connection.kind === "key" ? "key" : "grant"}. It can't be undone.
			</p>
			{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}
			<button
				type="button"
				class="btn-danger align-self-start"
				disabled={busy}
				onClick={async () => {
					setBusy(true)
					setError("")
					try {
						await onConfirm()
					} catch (err) {
						setError(message(err, "Delete failed"))
						setBusy(false)
					}
				}}
			>
				<i class="bi bi-trash3" />
				{busy ? "Deleting…" : "Delete"}
			</button>
		</Modal>
	)
}
