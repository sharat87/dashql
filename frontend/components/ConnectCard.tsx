import type { ComponentChildren } from "preact"
import { useEffect, useState } from "preact/hooks"
import {
	announceChanged,
	CHANGED_EVENT,
	type ConnectionList,
	createConnection,
	listConnections,
	startConnectionOAuth,
} from "./lib/api"
import { connectionIcon, SharedAccount, sharedAccount } from "./lib/connections"
import { errorMessage } from "./lib/errors"
import { useCanEdit } from "./lib/session"

// ConnectCard is what the agent's request_connection call looks like in the
// chat: the way to set up the one connection it named. Nothing about it is
// stored — it reads the live connections list, so it says "connected" as
// soon as a connection with that title exists, whoever made it and on
// whichever page, and a reload shows the same card.
//
// An OAuth provider is a button that leaves for the provider's consent page
// and comes back to this page. An API key is a field posted straight to the
// server: the key never enters the conversation. A viewer can't make one,
// so they see only whether it exists.
export function ConnectCard({
	title,
	provider,
}: {
	title: string
	provider: string
}) {
	const canEdit = useCanEdit()
	const [list, setList] = useState<ConnectionList | null>(null)
	const [error, setError] = useState("")
	const [secret, setSecret] = useState("")
	const [busy, setBusy] = useState(false)

	useEffect(() => {
		const load = () =>
			listConnections()
				.then(setList)
				.catch((e) => setError(errorMessage(e, String(e))))
		load()
		window.addEventListener(CHANGED_EVENT, load)
		return () => window.removeEventListener(CHANGED_EVENT, load)
	}, [])

	const act = async (fn: () => Promise<void>) => {
		setBusy(true)
		setError("")
		try {
			await fn()
		} catch (e) {
			setError(errorMessage(e, String(e)))
			setBusy(false)
		}
	}

	const frame = (body: ComponentChildren) => (
		<div class="border rounded bg-body px-2 py-2 my-1 d-flex flex-column gap-2">
			<div class="small d-flex align-items-center gap-1 flex-wrap">
				<i class="bi bi-plug" />
				<span>Connection</span>
				<code>{title}</code>
			</div>
			{body}
			{error && <div class="small text-danger">{error}</div>}
		</div>
	)

	if (!list) return frame(null)

	const existing = list.connections.find((c) => c.title === title)
	if (existing) {
		return frame(
			<div class="small">
				<div class="text-success-emphasis d-flex align-items-center gap-1">
					<i class="bi bi-check-circle" />
					Connected{existing.account ? ` as ${existing.account}` : ""}
				</div>
				<SharedAccount others={sharedAccount(list.connections, existing)} />
			</div>,
		)
	}

	if (!canEdit) {
		return frame(
			<div class="small text-body-secondary">
				Not connected yet. An editor of this team can set it up.
			</div>,
		)
	}

	if (provider === "key") {
		return frame(
			<form
				class="d-flex gap-2 flex-wrap"
				onSubmit={(e) => {
					e.preventDefault()
					act(async () => {
						await createConnection(title, secret)
						setSecret("")
						setBusy(false)
						announceChanged()
					})
				}}
			>
				<input
					type="password"
					class="form-control"
					style={{ flex: "1 1 12rem", minWidth: 0 }}
					autocomplete="off"
					placeholder="Paste the API key"
					aria-label={`API key for ${title}`}
					value={secret}
					onInput={(e) => setSecret((e.target as HTMLInputElement).value)}
				/>
				<button
					type="submit"
					class="btn-primary small text-nowrap"
					disabled={busy || !secret.trim()}
				>
					<i class="bi bi-key" />
					Save key
				</button>
				<div class="small text-body-secondary w-100">
					Sent straight to the server and never shown again — the agent does not
					see it.
				</div>
			</form>,
		)
	}

	const p = list.providers.find((x) => x.id === provider)
	if (!p?.configured) {
		return frame(
			<div class="small text-body-secondary">
				{p?.name ?? provider} is not available on this server.
			</div>,
		)
	}
	return frame(
		<div>
			<button
				type="button"
				class="btn-primary small"
				disabled={busy}
				onClick={() =>
					act(async () => {
						window.location.href = await startConnectionOAuth(
							provider,
							{ title },
							window.location.pathname + window.location.search,
						)
					})
				}
			>
				<i class={`bi ${connectionIcon("oauth", p.id)}`} />
				Connect {p.name}
			</button>
		</div>,
	)
}
