import { useState } from "preact/hooks"
import type { Api, ApiCall, Param } from "../types"
import { ApiSidebar } from "./ApiSidebar"
import { CopyButton, DeleteButton } from "./Buttons"
import {
	EditToggle,
	EntityLoadError,
	EntityLoading,
	NewEntityNotice,
	ParamChips,
	SidebarPage,
	StaleNotice,
	useConfirmDiscard,
} from "./EditSidebar"
import { deleteApi, getApi, listApiCalls, regenerateApiKey } from "./lib/api"
import { useCanEdit } from "./lib/session"
import { formatDateTime } from "./lib/time"
import { usePageTitle } from "./lib/title"
import { useLoad } from "./lib/useLoad"
import { errorMessage } from "./lib/errors"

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
	// Both fetched together so the page never shows one without the other.
	const { data, loaded, error, stale, setData } = useLoad(
		id === undefined
			? null
			: () =>
					Promise.all([getApi(id), listApiCalls(id)]).then(([api, calls]) => ({
						api,
						calls,
					})),
		"Failed to load API",
		id ?? "",
	)
	const api = data?.api ?? null
	const [setFormDirty, confirmClose] = useConfirmDiscard()
	usePageTitle(id === undefined ? "New API" : (api?.title ?? null))

	if (!loaded) return <EntityLoading />

	if (id !== undefined && !api) {
		return (
			<EntityLoadError
				error={error}
				backHref="/apis"
				backLabel="Back to APIs"
			/>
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
						<StaleNotice stale={stale} />
						<Header api={api} editing={editing} onClose={confirmClose} />
						<EndpointDetail
							api={api}
							onKey={(apiKey) =>
								setData((d) => ({ ...d, api: { ...d.api, apiKey } }))
							}
						/>
						<CallsSection calls={data?.calls ?? null} />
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
	const canEdit = useCanEdit()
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
				{canEdit && (
					<DeleteButton
						confirm="Delete this API?"
						onDelete={() => deleteApi(api.id)}
						to="/apis"
						class="btn btn-outline-danger small"
					/>
				)}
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

function EndpointDetail({
	api,
	onKey,
}: {
	api: Api
	// A regenerated key replaces the row's in place.
	onKey: (apiKey: string) => void
}) {
	// The key as stored — a regenerate swaps it for a new one in place. A
	// viewer is never sent it, so they see neither it nor a way to replace it.
	const canEdit = useCanEdit()
	const apiKey = api.apiKey ?? ""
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
			onKey(await regenerateApiKey(api.id))
		} catch (err) {
			window.alert(errorMessage(err, "Regenerate failed"))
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

			{canEdit && (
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
			)}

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
					<ParamChips params={api.params ?? []} />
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

// Build the sample JSON body from the endpoint's params: one field per
// $name, holding a placeholder of its inferred type.
function curlBodyFor(params: Param[]): string {
	if (params.length === 0) return "{}"
	const entries = params.map((p) => `"${p.name}": ${sampleValue(p)}`)
	return `{ ${entries.join(", ")} }`
}

// sampleValue is a placeholder of the param's own type, so the example call
// runs as copied: a number where the SQL wants a number, not "".
function sampleValue(p: Param): string {
	switch (p.type) {
		case "number":
			return "0"
		case "bool":
			return "false"
		case "date":
			return `"${new Date().toISOString().slice(0, 10)}"`
		default:
			return '""'
	}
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
