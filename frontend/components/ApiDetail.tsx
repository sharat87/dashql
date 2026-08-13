import { useEffect, useState } from "preact/hooks"
import type { Api, Param } from "../types"
import { deleteApi, getApi, regenerateApiKey } from "./lib/api"

interface ApiDetailProps {
	id: string
}

// Renders a single API as a normal scrolling document: header, public
// endpoint URL, API key section with reveal/regenerate, a curl example, and
// the declared parameters table. No live controls to pin.
export function ApiDetail({ id }: ApiDetailProps) {
	const [api, setApi] = useState<Api | null>(null)
	const [loading, setLoading] = useState(true)
	const [error, setError] = useState("")

	useEffect(() => {
		let cancelled = false
		setApi(null)
		setLoading(true)
		setError("")
		getApi(id)
			.then((a) => {
				if (cancelled) return
				setApi(a)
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
	}, [id])

	if (loading) {
		return (
			<div class="h-100 d-flex align-items-center justify-content-center bg-body">
				<div class="spinner-border text-primary" role="status" />
			</div>
		)
	}

	if (error || !api) {
		return (
			<div class="h-100 overflow-auto">
				<div class="container py-5 vstack gap-3">
					<div class="alert alert-danger py-2 mb-0">{error}</div>
					<a class="btn btn-outline-secondary align-self-start" href="/apis">
						Back to APIs
					</a>
				</div>
			</div>
		)
	}

	return (
		<div class="h-100 overflow-auto">
			<div class="container py-4 vstack gap-3" style={{ maxWidth: "48rem" }}>
				<Header api={api} />
				<WriteDetail api={api} />
			</div>
		</div>
	)
}

function Header({ api }: { api: Api }) {
	return (
		<header class="vstack gap-1">
			<div class="d-flex flex-wrap align-items-center gap-2">
				<h1 class="h3 mb-0">{api.title}</h1>
				<span class="flex-grow-1" />
				<a
					class="btn btn-outline-secondary btn-sm"
					href={`/apis/${api.id}/edit`}
				>
					<i class="bi bi-pencil me-1" />
					Edit
				</a>
				<DeleteButton id={api.id} />
			</div>
			{api.description && (
				<p class="text-body-secondary mb-0 text-break">{api.description}</p>
			)}
		</header>
	)
}

function DeleteButton({ id }: { id: number }) {
	const [busy, setBusy] = useState(false)

	return (
		<button
			type="button"
			class="btn btn-outline-danger btn-sm"
			disabled={busy}
			onClick={async () => {
				// Confirm via the native dialog (same as the Databases page),
				// rather than inline buttons — see AGENTS.md (no unsettling
				// inline confirm/cancel swaps).
				if (!window.confirm("Delete this API?")) {
					return
				}
				setBusy(true)
				try {
					await deleteApi(id)
					// After deleting, land on the APIs list.
					window.location.assign("/apis")
				} catch (err) {
					// Surface the failure loudly rather than silently swallow it.
					window.alert(err instanceof Error ? err.message : "Delete failed")
					setBusy(false)
				}
			}}
		>
			<i class="bi bi-trash3 me-1" />
			{busy ? "Deleting…" : "Delete"}
		</button>
	)
}

function WriteDetail({ api }: { api: Api }) {
	const [revealedKey, setRevealedKey] = useState("")
	const [regenerating, setRegenerating] = useState(false)

	async function handleRegenerate() {
		setRegenerating(true)
		try {
			const key = await regenerateApiKey(api.id)
			setRevealedKey(key)
		} catch (err) {
			window.alert(err instanceof Error ? err.message : "Regenerate failed")
		} finally {
			setRegenerating(false)
		}
	}

	const origin = window.location.origin
	const curlBody = curlBodyFor(api.params ?? [])

	return (
		<div class="vstack gap-4">
			<section class="vstack gap-2">
				<h2 class="h5 mb-0">Endpoint</h2>
				<p class="text-body-secondary small mb-0">
					Send a <code>POST</code> to this URL with an{" "}
					<code>Authorization: Bearer &lt;API_KEY&gt;</code> header.
				</p>
				<div class="d-flex gap-2">
					<input
						class="form-control font-monospace"
						readonly
						value={`${origin}/api/q/${api.name}`}
						aria-label="Public endpoint URL"
					/>
					<CopyButton text={`${origin}/api/q/${api.name}`} />
				</div>
			</section>

			<section class="vstack gap-2">
				<h2 class="h5 mb-0">API key</h2>
				{api.hasApiKey ? (
					<p class="text-body-secondary small mb-0">
						API key shown once at creation; copy it now or regenerate it.
					</p>
				) : (
					<p class="text-body-secondary small mb-0">
						No API key yet — regenerate to create one.
					</p>
				)}
				{revealedKey ? (
					<div class="vstack gap-2">
						<div class="alert alert-warning py-2 mb-0 small">
							<b>Save this key now.</b> It is shown only this once — you cannot
							look it up again later.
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
				) : (
					<div>
						<button
							type="button"
							class="btn btn-outline-secondary"
							disabled={regenerating}
							onClick={() => void handleRegenerate()}
						>
							{regenerating ? "Regenerating…" : "Regenerate key"}
						</button>
					</div>
				)}
			</section>

			<section class="vstack gap-2">
				<h2 class="h5 mb-0">Example</h2>
				<pre class="bg-body-secondary rounded p-3 font-monospace small overflow-auto mb-0">
					{`curl -X POST "${origin}/api/q/${api.name}" \\
  -H "Authorization: Bearer <API_KEY>" \\
  -H "Content-Type: application/json" \\
  -d '${curlBody}'`}
				</pre>
			</section>

			<section class="vstack gap-2">
				<h2 class="h5 mb-0">Parameters</h2>
				{(api.params ?? []).length === 0 ? (
					<p class="text-body-secondary small mb-0">
						This endpoint takes no parameters.
					</p>
				) : (
					<table class="table table-sm mb-0">
						<thead>
							<tr>
								<th scope="col">Name</th>
								<th scope="col">Type</th>
								<th scope="col">Required</th>
								<th scope="col">Default</th>
							</tr>
						</thead>
						<tbody>
							{(api.params ?? []).map((p) => (
								<tr key={p.name}>
									<td class="font-monospace">{p.name}</td>
									<td>{p.type}</td>
									<td>{p.required ? "yes" : "no"}</td>
									<td>{p.default || "—"}</td>
								</tr>
							))}
						</tbody>
					</table>
				)}
			</section>
		</div>
	)
}

// Build the sample JSON body from the declared params and their defaults.
function curlBodyFor(params: Param[]): string {
	if (params.length === 0) return "{}"
	const entries = params.map((p) => {
		const raw = p.default ?? ""
		let value: string
		if (p.type === "number") {
			value = raw === "" ? "0" : raw
		} else if (p.type === "bool") {
			value = raw === "" ? "false" : raw
		} else {
			value = JSON.stringify(raw)
		}
		return `"${p.name}": ${value}`
	})
	return `{ ${entries.join(", ")} }`
}

// A copy-to-clipboard button with transient "copied" feedback.
function CopyButton({ text }: { text: string }) {
	const [copied, setCopied] = useState(false)

	async function copy() {
		try {
			await navigator.clipboard.writeText(text)
		} catch {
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
