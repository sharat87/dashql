import { useEffect, useState } from "preact/hooks"
import type { Api, ApiCall, Param } from "../types"
import { ApiSidebar } from "./ApiSidebar"
import {
	EditToggle,
	NewEntityNotice,
	SidebarPage,
	useConfirmDiscard,
} from "./EditSidebar"
import {
	CHANGED_EVENT,
	announceChanged,
	deleteApi,
	getApi,
	listApiCalls,
	regenerateApiKey,
} from "./lib/api"
import { navigate } from "./lib/router"
import { formatDateTime } from "./lib/time"
import { usePageTitle } from "./lib/title"

interface ApiDetailProps {
	// Absent on /apis/new, where there is nothing to show yet.
	id?: number
	// Whether the sidebar is open (/apis/{id}/edit).
	editing: boolean
}

// Renders a single API as a normal scrolling document: header, public
// endpoint URL, API key section with reveal/regenerate, a curl example, the
// declared parameters table, and the calls it has answered. No live controls
// to pin. While editing, the sidebar sits beside it (EditSidebar.tsx).
export function ApiDetail({ id, editing }: ApiDetailProps) {
	const [api, setApi] = useState<Api | null>(null)
	const [calls, setCalls] = useState<ApiCall[] | null>(null)
	const [loading, setLoading] = useState(id !== undefined)
	const [error, setError] = useState("")
	// Set when the after-agent refetch failed, cleared by one that works.
	const [stale, setStale] = useState("")
	const [setFormDirty, confirmClose] = useConfirmDiscard()
	usePageTitle(id === undefined ? "New API" : (api?.title ?? null))

	// Both fetched together so the page never shows one without the other.
	const load = () =>
		Promise.all([getApi(id as number), listApiCalls(id as number)])

	useEffect(() => {
		if (id === undefined) return
		let cancelled = false
		setApi(null)
		setCalls(null)
		setLoading(true)
		setError("")
		setStale("")
		load()
			.then(([a, cs]) => {
				if (cancelled) return
				setApi(a)
				setCalls(cs)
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

	// Refetch after the global agent finishes a turn — it may have edited
	// this API or run something against it.
	useEffect(() => {
		if (id === undefined) return
		const onChanged = () => {
			load()
				.then(([a, cs]) => {
					setApi(a)
					setCalls(cs)
					setStale("")
				})
				.catch((err: unknown) => {
					// The page keeps what it last loaded, and says so.
					const why = err instanceof Error ? err.message : "the request failed"
					setStale(
						`Couldn't refresh this page (${why}). It may be out of date.`,
					)
				})
		}
		window.addEventListener(CHANGED_EVENT, onChanged)
		return () => window.removeEventListener(CHANGED_EVENT, onChanged)
	}, [id])

	if (loading) {
		return (
			<div class="h-100 d-flex align-items-center justify-content-center bg-body">
				<div class="spinner-border text-primary" role="status" />
			</div>
		)
	}

	if (id !== undefined && (error || !api)) {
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
		<SidebarPage
			editing={editing}
			closeHref={api ? `/apis/${api.id}` : "/apis"}
			onClose={confirmClose}
			main={
				api ? (
					<div
						class="container py-4 vstack gap-3"
						style={{ maxWidth: "48rem" }}
					>
						{stale && (
							<div class="alert alert-warning py-2 small mb-0">{stale}</div>
						)}
						<Header api={api} editing={editing} onClose={confirmClose} />
						<EndpointDetail api={api} />
						<CallsSection calls={calls} />
					</div>
				) : (
					<NewEntityNotice title="New API">
						Tell the agent what this endpoint should return or record, or fill
						in the Form tab. It appears here once it's saved.
					</NewEntityNotice>
				)
			}
			sidebar={<ApiSidebar api={api} onDirty={setFormDirty} />}
		/>
	)
}

function Header({
	api,
	editing,
	onClose,
}: {
	api: Api
	editing: boolean
	onClose: (e: Event) => void
}) {
	return (
		<header class="vstack gap-1">
			<div class="d-flex flex-wrap align-items-center gap-2">
				<h1 class="h3 mb-0">{api.title}</h1>
				<span class="flex-grow-1" />
				<EditToggle
					editing={editing}
					viewHref={`/apis/${api.id}`}
					editHref={`/apis/${api.id}/edit`}
					onClose={onClose}
				/>
				<DeleteButton id={api.id} />
			</div>
			{api.description && (
				<p class="text-body-secondary mb-0 text-break">{api.description}</p>
			)}
			<div class="d-flex align-items-center gap-2 text-body-secondary small">
				<i class="bi bi-database" />
				{api.databaseTitle ? (
					<span>
						{api.kind === "read" ? "Reads from" : "Writes to"}{" "}
						<span class="fw-semibold">{api.databaseTitle}</span>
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
					navigate("/apis")
					announceChanged()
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

function EndpointDetail({ api }: { api: Api }) {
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
	const reads = api.kind === "read"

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
							Anyone holding this key can {reads ? "read" : "write"} through
							this endpoint.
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
				<p class="text-body-secondary small mb-0">
					{reads
						? `It answers the rows, at most ${API_READ_MAX_ROWS} (truncated is true when there were more):`
						: "It answers the rows the statement affected:"}
				</p>
				<pre class="bg-body-secondary rounded p-3 font-monospace small overflow-auto mb-0">
					{reads ? READ_RESPONSE : WRITE_RESPONSE}
				</pre>
			</section>

			<section class="vstack gap-2">
				<h2 class="h5 mb-0">SQL</h2>
				<pre class="bg-body-secondary rounded p-3 font-monospace small overflow-auto mb-0">
					{api.sql}
				</pre>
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

// The cap and the two response shapes, as servePublicApi answers them
// (apiReadMaxRows in internal/server/apis.go).
const API_READ_MAX_ROWS = 1000
const READ_RESPONSE = `{
  "columns": ["column", …],
  "rows": [{ "column": value, … }, …],
  "truncated": false
}`
const WRITE_RESPONSE = `{ "ok": true, "rowsAffected": 1 }`

// Build the sample JSON body from the endpoint's params (just names — there's
// no type or default anymore). Each field is an empty-string placeholder.
function curlBodyFor(params: Param[]): string {
	if (params.length === 0) return "{}"
	const entries = params.map((p) => `"${p.name}": ""`)
	return `{ ${entries.join(", ")} }`
}

// CallsSection lists the endpoint's answered calls, newest first — a plain
// document section like the Runs list on a script's page.
function CallsSection({ calls }: { calls: ApiCall[] | null }) {
	return (
		<section class="vstack gap-2">
			<h2 class="h5 mb-0">Recent calls</h2>
			{calls === null ? (
				<p class="text-body-secondary small mb-0">Loading…</p>
			) : calls.length === 0 ? (
				<p class="text-body-secondary small mb-0">No calls yet.</p>
			) : (
				<div class="vstack gap-1">
					{calls.map((c) => (
						<CallRow key={c.id} call={c} />
					))}
				</div>
			)}
		</section>
	)
}

// One answered call's one-line summary; expands to the body the caller sent,
// when there was one to keep.
function CallRow({ call }: { call: ApiCall }) {
	const hasBody = call.body !== undefined
	return (
		<details class="border rounded">
			<summary class="d-flex flex-wrap align-items-center gap-2 px-2 py-1 small">
				<CallStatus status={call.status} />
				<span title={formatDateTime(call.calledAt)}>
					{formatDateTime(call.calledAt)}
				</span>
				{call.rowsAffected !== undefined && (
					<span class="text-body-tertiary">
						{call.rowsAffected} row{call.rowsAffected === 1 ? "" : "s"}
					</span>
				)}
				{call.error && (
					<span class="text-danger text-truncate" style={{ minWidth: 0 }}>
						{call.error.split("\n")[0]}
					</span>
				)}
			</summary>
			{hasBody && (
				<div class="border-top px-2 py-1">
					<pre class="run-log mb-0">{JSON.stringify(call.body, null, 2)}</pre>
				</div>
			)}
		</details>
	)
}

// The status number, coloured by outcome — success (< 400) or an error.
function CallStatus({ status }: { status: number }) {
	return (
		<span
			class={`fw-semibold ${status < 400 ? "text-success-emphasis" : "text-danger"}`}
		>
			{status}
		</span>
	)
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
