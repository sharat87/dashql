import type { ComponentChildren } from "preact"
import { useState } from "preact/hooks"
import type { Connection, ConnectionProvider } from "../types"
import {
	createConnection,
	deleteConnection,
	listConnections,
	startConnectionOAuth,
	updateConnection,
} from "./lib/api"
import {
	connectionIcon,
	credentialLabel,
	SharedAccount,
	sharedAccount,
} from "./lib/connections"
import { useCanEdit } from "./lib/session"
import { usePageTitle } from "./lib/title"
import { takeQuery } from "./lib/urlState"
import { useLoad } from "./lib/useLoad"
import { ConfirmDelete } from "./Buttons"
import { Modal } from "./Modal"
import { errorMessage } from "./lib/errors"

// The Connections page: the named credentials code uses as
// connection`Title`. A secret is write-only — the API never returns one — so
// nothing here shows a key; a key can only be replaced.
//
// The page has one way in, New connection, whatever the connection holds: an
// API key or a grant from any OAuth provider the server knows. The kind is
// the dialog's first choice, so another provider is another row there, never
// another button here. Each row has one Edit, which holds everything else
// about it. Every change reloads the list. A viewer sees the list only:
// neither New connection nor Edit.

// The one dialog open at a time. Edit holds the id, not the row, so it shows
// the list's latest copy.
type Dialog =
	| { type: "new" }
	| { type: "edit"; id: number }
	| { type: "delete"; connection: Connection }

export function ConnectionsPage() {
	usePageTitle("Connections")
	const list = useLoad(listConnections, "Failed to load connections")
	const connections = list.data?.connections ?? []
	const providers = list.data?.providers ?? []
	// Where a provider's consent sent the browser back with a failure or a
	// warning (an account that changed on reconnect).
	const [urlError, setUrlError] = useState(() => takeQuery("error") ?? "")
	const [warning, setWarning] = useState(() => takeQuery("warning") ?? "")
	const [dialog, setDialog] = useState<Dialog | null>(null)
	const canEdit = useCanEdit()

	// A dialog's change went through: close it and show the new list.
	function changed() {
		setDialog(null)
		list.reload()
	}

	const editing =
		dialog?.type === "edit"
			? connections.find((c) => c.id === dialog.id)
			: undefined
	const error = list.error || list.stale

	return (
		<div class="container px-4 py-4 vstack gap-3">
			<header class="d-flex flex-wrap align-items-center gap-2">
				<div class="vstack gap-1" style={{ flex: "1 1 0", minWidth: "16rem" }}>
					<h1 class="h3 mb-0">Connections</h1>
					<p class="text-body-secondary mb-0 small">
						A connection is a credential your scripts and dashboards use by
						name. Its secret is never shown again after saving, and the agent
						sees names only.
					</p>
				</div>
				{canEdit && (
					<button
						type="button"
						class="btn-primary small"
						disabled={!list.loaded || !!list.error}
						onClick={() => setDialog({ type: "new" })}
					>
						<i class="bi bi-plus-lg" />
						New connection
					</button>
				)}
			</header>

			{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}
			{urlError && (
				<Dismissable kind="danger" onDismiss={() => setUrlError("")}>
					{urlError}
				</Dismissable>
			)}
			{warning && (
				<Dismissable kind="warning" onDismiss={() => setWarning("")}>
					{warning}
				</Dismissable>
			)}

			{!list.loaded ? (
				<p class="text-body-tertiary small mb-0">Loading…</p>
			) : list.error ? null : connections.length === 0 ? (
				<p class="text-body-secondary mb-0">
					No connections yet.
					{canEdit && (
						<>
							{" "}
							Add an API key or connect an account with{" "}
							<strong>New connection</strong>, and code can use it as{" "}
							<code>connection`Title`</code>.
						</>
					)}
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
								<th scope="col" class="text-nowrap d-none d-lg-table-cell">
									In code
								</th>
								{canEdit && <th scope="col" />}
							</tr>
						</thead>
						<tbody>
							{connections.map((c) => (
								<tr key={c.id}>
									<td>
										<span class="fw-bold d-inline-flex align-items-center gap-2">
											<i
												class={`bi ${connectionIcon(c.kind, c.provider)} text-body-tertiary`}
											/>
											<span>{c.title}</span>
										</span>
									</td>
									<td class="small text-body-secondary text-break">
										{credentialLabel(providers, c)}
										<SharedAccount others={sharedAccount(connections, c)} />
									</td>
									<td class="small text-nowrap text-body-secondary">
										{c.scriptCount} script · {c.dashboardCount} dash
									</td>
									<td class="small text-nowrap d-none d-lg-table-cell">
										<code>{`connection\`${c.title}\``}</code>
									</td>
									{canEdit && (
										<td class="text-end">
											<button
												type="button"
												class="btn-outline-secondary small text-nowrap"
												onClick={() => setDialog({ type: "edit", id: c.id })}
											>
												<i class="bi bi-pencil" />
												Edit
											</button>
										</td>
									)}
								</tr>
							))}
						</tbody>
					</table>
				</div>
			)}

			{dialog?.type === "new" && (
				<NewConnectionDialog
					providers={providers}
					onClose={() => setDialog(null)}
					onCreated={changed}
				/>
			)}
			{editing && (
				<EditConnectionDialog
					connection={editing}
					connections={connections}
					providers={providers}
					onClose={() => setDialog(null)}
					onSaved={changed}
					onDelete={() => setDialog({ type: "delete", connection: editing })}
				/>
			)}
			{dialog?.type === "delete" && (
				<ConfirmDelete
					title={`Delete ${dialog.connection.title}?`}
					onClose={() => setDialog({ type: "edit", id: dialog.connection.id })}
					onConfirm={async () => {
						await deleteConnection(dialog.connection.id)
						changed()
					}}
				>
					This deletes the connection and its stored{" "}
					{dialog.connection.kind === "key" ? "key" : "grant"}. It can't be
					undone.
				</ConfirmDelete>
			)}
		</div>
	)
}

function Dismissable({
	kind,
	onDismiss,
	children,
}: {
	kind: "danger" | "warning"
	onDismiss: () => void
	children: ComponentChildren
}) {
	return (
		<div
			class={`alert alert-${kind} py-2 mb-0 small d-flex align-items-start gap-2`}
		>
			<i
				class={`bi ${kind === "danger" ? "bi-x-octagon" : "bi-exclamation-triangle"}`}
			/>
			<span class="flex-grow-1">{children}</span>
			<button
				type="button"
				class="btn-close flex-shrink-0"
				aria-label="Dismiss"
				onClick={onDismiss}
			/>
		</div>
	)
}

// NewConnectionDialog creates either kind. First what it holds — an API key,
// or one row per OAuth provider (an unconfigured one listed, disabled, with
// the variables it needs) — then its name, and for a key the key. Picking a
// provider names the connection after it until the name is typed.
function NewConnectionDialog({
	providers,
	onClose,
	onCreated,
}: {
	providers: ConnectionProvider[]
	onClose: () => void
	onCreated: () => void
}) {
	// "key", or a provider's id.
	const [kind, setKind] = useState("key")
	const [title, setTitle] = useState("")
	const [titleTyped, setTitleTyped] = useState(false)
	const [secret, setSecret] = useState("")
	const [busy, setBusy] = useState(false)
	const [error, setError] = useState("")
	const provider = providers.find((p) => p.id === kind)

	function pick(next: string) {
		setKind(next)
		if (!titleTyped) {
			setTitle(providers.find((p) => p.id === next)?.name ?? "")
		}
	}

	return (
		<Modal title="New connection" onClose={onClose}>
			<form
				class="vstack gap-3"
				onSubmit={async (e) => {
					e.preventDefault()
					setBusy(true)
					setError("")
					try {
						if (provider) {
							window.location.href = await startConnectionOAuth(provider.id, {
								title: title.trim(),
							})
							return
						}
						await createConnection(title.trim(), secret)
						onCreated()
					} catch (err) {
						setError(errorMessage(err, "Request failed"))
						setBusy(false)
					}
				}}
			>
				<fieldset class="vstack gap-2">
					<legend class="form-label mb-1">What it holds</legend>
					<Choice
						checked={kind === "key"}
						icon="bi-key"
						name="API key"
						onPick={() => pick("key")}
					>
						A token you paste, for any service that issues one.
					</Choice>
					{providers.map((p) => (
						<Choice
							key={p.id}
							checked={kind === p.id}
							disabled={!p.configured}
							icon={connectionIcon("oauth", p.id)}
							name={p.name}
							onPick={() => pick(p.id)}
						>
							{p.configured ? (
								<>Sign in to {p.name} and grant access.</>
							) : (
								<>
									Not set up on this server: it needs{" "}
									{p.env.map((v, i) => (
										<span key={v}>
											{i > 0 && " and "}
											<code>{v}</code>
										</span>
									))}
									.
								</>
							)}
						</Choice>
					))}
				</fieldset>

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
						onInput={(e) => {
							setTitle((e.target as HTMLInputElement).value)
							setTitleTyped(true)
						}}
					/>
					<div class="form-text">
						Code uses it as{" "}
						<code>{`connection\`${title.trim() || "Name"}\``}</code>. No
						backtick or <code>$</code>.
					</div>
				</div>

				{!provider && (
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
						<div class="form-text">
							Stored as you paste it and never shown again.
						</div>
					</div>
				)}

				{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}
				<button
					type="submit"
					class="btn-primary align-self-start"
					disabled={busy}
				>
					{provider ? (
						<>
							<i class="bi bi-box-arrow-up-right" />
							Continue to {provider.name}
						</>
					) : (
						<>
							<i class="bi bi-check-lg" />
							Save
						</>
					)}
				</button>
				{provider && (
					<p class="small text-body-secondary mb-0">
						{provider.name} asks which account to grant, then sends you back
						here.
					</p>
				)}
			</form>
		</Modal>
	)
}

function Choice({
	checked,
	disabled = false,
	icon,
	name,
	onPick,
	children,
}: {
	checked: boolean
	disabled?: boolean
	icon: string
	name: string
	onPick: () => void
	children: ComponentChildren
}) {
	return (
		<label class="choice mb-0">
			<input
				type="radio"
				name="connection-kind"
				class="form-check-input mt-1"
				checked={checked}
				disabled={disabled}
				onChange={onPick}
			/>
			<span class="vstack gap-1">
				<span class="fw-semibold d-inline-flex align-items-center gap-2">
					<i class={`bi ${icon}`} />
					{name}
				</span>
				<span class="small text-body-secondary">{children}</span>
			</span>
		</label>
	)
}

// EditConnectionDialog is everything about one connection: what it holds
// and who uses it, its name and — for a key — a replacement key in one
// form, Reconnect for an OAuth grant, and Delete, which is refused while
// code uses it.
function EditConnectionDialog({
	connection: c,
	connections,
	providers,
	onClose,
	onSaved,
	onDelete,
}: {
	connection: Connection
	connections: Connection[]
	providers: ConnectionProvider[]
	onClose: () => void
	onSaved: () => void
	onDelete: () => void
}) {
	const [title, setTitle] = useState(c.title)
	const [secret, setSecret] = useState("")
	const [busy, setBusy] = useState<"" | "save" | "reconnect">("")
	const [error, setError] = useState("")
	const renamed = title.trim() !== c.title
	const inUse = c.scriptCount + c.dashboardCount > 0

	async function act(what: "save" | "reconnect", fn: () => Promise<void>) {
		setBusy(what)
		setError("")
		try {
			await fn()
		} catch (err) {
			setError(errorMessage(err, "Request failed"))
			setBusy("")
		}
	}

	return (
		<Modal title={c.title} onClose={onClose}>
			<form
				class="vstack gap-3"
				onSubmit={(e) => {
					e.preventDefault()
					act("save", async () => {
						await updateConnection(c.id, title.trim(), secret || undefined)
						onSaved()
					})
				}}
			>
				<div class="small vstack gap-1">
					<span class="d-inline-flex align-items-center gap-2">
						<i class={`bi ${connectionIcon(c.kind, c.provider)}`} />
						<span class="text-break">{credentialLabel(providers, c)}</span>
					</span>
					<SharedAccount others={sharedAccount(connections, c)} />
					<span class="text-body-secondary">
						Used by {c.scriptCount} script{c.scriptCount === 1 ? "" : "s"} and{" "}
						{c.dashboardCount} dashboard{c.dashboardCount === 1 ? "" : "s"}.
					</span>
				</div>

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
						onInput={(e) => setTitle((e.target as HTMLInputElement).value)}
					/>
					<div class="form-text">
						{renamed && inUse ? (
							<>
								Saving rewrites <code>{`connection\`${c.title}\``}</code> to{" "}
								<code>{`connection\`${title.trim() || "Name"}\``}</code> in
								every script and dashboard using it.
							</>
						) : (
							<>
								Code uses it as{" "}
								<code>{`connection\`${title.trim() || "Name"}\``}</code>.
							</>
						)}
					</div>
				</div>

				{c.kind === "key" && (
					<div>
						<label class="form-label" for="connection-secret">
							Replace the key
						</label>
						<input
							id="connection-secret"
							type="password"
							class="form-control"
							value={secret}
							minLength={8}
							autocomplete="off"
							placeholder="Leave blank to keep the stored key"
							onInput={(e) => setSecret((e.target as HTMLInputElement).value)}
						/>
						<div class="form-text">
							The stored key can't be shown, only replaced.
						</div>
					</div>
				)}

				{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}
				<button
					type="submit"
					class="btn-primary align-self-start"
					disabled={busy !== "" || (!renamed && !secret)}
				>
					<i class="bi bi-check-lg" />
					{busy === "save" ? "Saving…" : "Save"}
				</button>
			</form>

			{c.kind === "oauth" && (
				<section class="vstack gap-2 border-top pt-3">
					<h2 class="h6 mb-0">Grant</h2>
					<p class="small text-body-secondary mb-0">
						Reconnect when the provider stopped accepting the grant, or to grant
						a different account. Code using it keeps working with the new grant.
					</p>
					<button
						type="button"
						class="btn-outline-secondary small align-self-start"
						disabled={busy !== ""}
						onClick={() =>
							act("reconnect", async () => {
								window.location.href = await startConnectionOAuth(c.provider, {
									connectionId: c.id,
								})
							})
						}
					>
						<i class="bi bi-arrow-repeat" />
						{busy === "reconnect" ? "Reconnecting…" : "Reconnect"}
					</button>
				</section>
			)}

			<section class="vstack gap-2 border-top pt-3">
				<h2 class="h6 mb-0">Delete</h2>
				<p class="small text-body-secondary mb-0">
					{inUse
						? "Code uses this connection, so it can't be deleted. Remove it from the scripts and dashboards first."
						: "Nothing uses this connection."}
				</p>
				<button
					type="button"
					class="btn-outline-danger small align-self-start"
					disabled={busy !== "" || inUse}
					onClick={onDelete}
				>
					<i class="bi bi-trash3" />
					Delete
				</button>
			</section>
		</Modal>
	)
}
