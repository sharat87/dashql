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
					<a
						role="button"
						class="btn-outline-secondary align-self-start"
						href="/apis"
					>
						<i class="bi bi-arrow-left" />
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
					role="button"
					class="btn-outline-secondary small"
					href={`/apis/${api.id}/edit`}
				>
					<i class="bi bi-pencil" />
					Edit
				</a>
				<DeleteButton id={api.id} />
			</div>
			{api.description && (
				<p class="text-body-secondary mb-0 text-break">{api.description}</p>
			)}
			<div class="d-flex align-items-center gap-2 text-body-secondary small">
				<i class="bi bi-database" />
				{api.databaseTitle ? (
					<span>
						Writes to <span class="fw-semibold">{api.databaseTitle}</span>
					</span>
				) : (
					<span>No database</span>
				)}
			</div>
		</header>
	)
}

function DeleteButton({ id }: { id: number }) {
	const [busy, setBusy] = useState(false)

	return (
		<button
			type="button"
			class="btn btn-outline-danger small"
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
			<i class="bi bi-trash3" />
			{busy ? "Deleting…" : "Delete"}
		</button>
	)
}

function WriteDetail({ api }: { api: Api }) {
	// The key as stored — a regenerate swaps it for a new one in place.
	const [apiKey, setApiKey] = useState(api.apiKey ?? "")
	const [regenerating, setRegenerating] = useState(false)

	async function handleRegenerate() {
		if (
			apiKey &&
			!window.confirm(
				"Replace this endpoint's key? Anything using the current one stops working immediately.",
			)
		) {
			return
		}
		setRegenerating(true)
		try {
			setApiKey(await regenerateApiKey(api.id))
		} catch (err) {
			window.alert(err instanceof Error ? err.message : "Regenerate failed")
		} finally {
			setRegenerating(false)
		}
	}

	const origin = window.location.origin
	const curlBody = curlBodyFor(api.params ?? [])
	const curlExample = `curl "${origin}/api/q/${api.name}" \\
  --oauth2-bearer ${apiKey || "<API_KEY>"} \\
  --json '${curlBody}'`

	return (
		<div class="vstack gap-4">
			<section class="vstack gap-2">
				<h2 class="h5 mb-0">Endpoint</h2>
				<p class="text-body-secondary small mb-0">
					Send a <code>POST</code> to this URL with an{" "}
					<code>Authorization: Bearer &lt;API_KEY&gt;</code> header.
				</p>
				<div class="d-flex align-items-center gap-2">
					<code class="text-break flex-grow-1">
						{origin}/api/q/{api.name}
					</code>
					<CopyButton text={`${origin}/api/q/${api.name}`} />
				</div>
			</section>

			<section class="vstack gap-2">
				<h2 class="h5 mb-0">API key</h2>
				{apiKey ? (
					<>
						<p class="text-body-secondary small mb-0">
							Anyone holding this key can write through this endpoint.
						</p>
						<div class="d-flex align-items-center gap-2">
							<code class="text-break flex-grow-1">{apiKey}</code>
							<CopyButton text={apiKey} />
						</div>
					</>
				) : (
					<p class="text-body-secondary small mb-0">
						No API key — this endpoint answers 401 until you make one.
					</p>
				)}
				<div>
					<button
						type="button"
						class="btn btn-outline-secondary"
						disabled={regenerating}
						onClick={() => void handleRegenerate()}
					>
						<i class="bi bi-arrow-repeat" />
						{regenerating
							? "Regenerating…"
							: apiKey
								? "Regenerate key"
								: "Create key"}
					</button>
				</div>
			</section>

			<section class="vstack gap-2">
				<h2 class="h5 mb-0">Example</h2>
				{/* The real key goes in, so this runs as pasted. */}
				<div class="d-flex align-items-start gap-2">
					<pre class="bg-body-secondary rounded p-3 font-monospace small overflow-auto mb-0 flex-grow-1">
						{curlExample}
					</pre>
					<CopyButton text={curlExample} />
				</div>
			</section>

			<section class="vstack gap-2">
				<h2 class="h5 mb-0">Parameters</h2>
				{(api.params ?? []).length === 0 ? (
					<p class="text-body-secondary small mb-0">
						This endpoint takes no parameters.
					</p>
				) : (
					<div class="d-flex flex-wrap gap-2">
						{(api.params ?? []).map((p) => (
							<span
								key={p.name}
								class="border rounded px-2 py-1 d-inline-flex align-items-center gap-2"
							>
								<span class="font-monospace small fw-bold">{p.name}</span>
								{p.type && (
									<span class="text-body-secondary small">{p.type}</span>
								)}
							</span>
						))}
					</div>
				)}
			</section>
		</div>
	)
}

// Build the sample JSON body from the endpoint's params (just names — there's
// no type or default anymore). Each field is an empty-string placeholder.
function curlBodyFor(params: Param[]): string {
	if (params.length === 0) return "{}"
	const entries = params.map((p) => `"${p.name}": ""`)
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
