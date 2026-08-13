import { useEffect, useState } from "preact/hooks"
import type { Query, QueryKind, QueryParam, RunResult } from "../types"
import { deleteQuery, getQuery, regenerateKey, runQuery } from "./lib/api"
import { titleSlug } from "./lib/slug"
import { KindBadge } from "./QueriesList"

interface QueryDetailProps {
	id: string
}

// Renders a single query. For select queries it's a live dashboard (param
// form on top, result table beneath, the results pan scrolls while the
// controls stay put — see AGENTS.md). For write queries it's the API page.
export function QueryDetail({ id }: QueryDetailProps) {
	const [query, setQuery] = useState<Query | null>(null)
	const [loading, setLoading] = useState(true)
	const [error, setError] = useState("")

	useEffect(() => {
		let cancelled = false
		setQuery(null)
		setLoading(true)
		setError("")
		getQuery(id)
			.then((q) => {
				if (cancelled) return
				setQuery(q)
				setLoading(false)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(err instanceof Error ? err.message : "Failed to load query")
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

	if (error || !query) {
		return (
			<div class="h-100 overflow-auto">
				<div class="container py-5 vstack gap-3">
					<div class="alert alert-danger py-2 mb-0">{error}</div>
					<a class="btn btn-outline-secondary align-self-start" href="/">
						Back to databases
					</a>
				</div>
			</div>
		)
	}

	if (query.kind === "select") {
		// Dashboard: the header + parameter form stay put while the results
		// pane below takes the remaining height and scrolls — the controls
		// never scroll out from under the fingers (AGENTS.md).
		return <SelectDashboard query={query} />
	}

	// Write (API) page: a normal scrolling document; no live controls to pin.
	return (
		<div class="h-100 overflow-auto">
			<div class="container py-4 vstack gap-3" style={{ maxWidth: "48rem" }}>
				<Header query={query} />
				<WriteDetail query={query} />
			</div>
		</div>
	)
}

function Header({
	query,
	onRefresh,
	running,
}: {
	query: Query
	onRefresh?: () => void
	running?: boolean
}) {
	return (
		<header class="vstack gap-1">
			<div class="d-flex flex-wrap align-items-center gap-2">
				<KindBadge kind={query.kind} />
				<h1 class="h3 mb-0">{query.title}</h1>
			</div>
			<div class="d-flex flex-wrap align-items-center gap-2">
				<span class="flex-grow-1" />
				<a
					class="btn btn-outline-secondary btn-sm"
					href={
						query.kind === "write"
							? `/apis/${query.id}/edit`
							: `/dashboards/${query.id}/${titleSlug(query.title)}/edit`
					}
				>
					Edit
				</a>
				{onRefresh && (
					<button
						type="button"
						class="btn btn-outline-primary btn-sm"
						disabled={running}
						onClick={onRefresh}
					>
						<i class="bi bi-arrow-clockwise me-1" />
						{running ? "Refreshing…" : "Refresh"}
					</button>
				)}
				<DeleteButton id={query.id} kind={query.kind} />
			</div>
			{query.description && (
				<p class="text-body-secondary mb-0 text-break">{query.description}</p>
			)}
		</header>
	)
}

function DeleteButton({ id, kind }: { id: number; kind: QueryKind }) {
	const [confirming, setConfirming] = useState(false)
	const [busy, setBusy] = useState(false)

	if (confirming) {
		return (
			<span class="d-inline-flex gap-2">
				<button
					type="button"
					class="btn btn-sm btn-danger"
					disabled={busy}
					onClick={async () => {
						setBusy(true)
						try {
							await deleteQuery(id)
							// After deleting, land on the owning list (if it has
							// one); dashboards live in the sidebar, so go home.
							window.location.assign(kind === "write" ? "/apis" : "/databases")
						} catch (err) {
							// Surface the failure loudly rather than silently swallow it.
							window.alert(err instanceof Error ? err.message : "Delete failed")
							setBusy(false)
							setConfirming(false)
						}
					}}
				>
					{busy ? "Deleting…" : "Confirm"}
				</button>
				<button
					type="button"
					class="btn btn-sm btn-outline-secondary"
					disabled={busy}
					onClick={() => setConfirming(false)}
				>
					Cancel
				</button>
			</span>
		)
	}

	return (
		<button
			type="button"
			class="btn btn-outline-danger btn-sm"
			onClick={() => setConfirming(true)}
		>
			Delete
		</button>
	)
}

// --- select (dashboard) ----------------------------------------------------

// The live dashboard: a fixed header + parameter form on top and a scrolling
// results pane beneath. All run state lives here.
function SelectDashboard({ query }: { query: Query }) {
	const params = query.params ?? []
	const [values, setValues] = useState<Record<string, string>>(() =>
		Object.fromEntries(params.map((p) => [p.name, p.default ?? ""])),
	)
	const [result, setResult] = useState<RunResult | null>(null)
	const [running, setRunning] = useState(false)
	const [error, setError] = useState("")

	async function run() {
		setRunning(true)
		setError("")
		const body: Record<string, unknown> = {}
		for (const p of params) {
			if (p.type === "bool") {
				body[p.name] = values[p.name] === "true"
				continue
			}
			const v = values[p.name] ?? ""
			// Omit empty optional scalars so the server can apply its
			// declared default; a missing required param surfaces as a 400.
			if (p.type === "number") {
				if (v !== "") body[p.name] = Number(v)
				continue
			}
			if (v !== "" || p.required) body[p.name] = v
		}
		try {
			const r = await runQuery(query.id, body)
			setResult(r)
		} catch (err) {
			setError(err instanceof Error ? err.message : "Failed to run query")
		} finally {
			setRunning(false)
		}
	}

	// Autorun on open: a dashboard runs as soon as it loads, with its declared
	// defaults. Refresh re-runs with the current parameter values.
	useEffect(() => {
		void run()
		// eslint-disable-next-line react-hooks/exhaustive-deps
	}, [query.id])

	return (
		<div class="h-100 vstack">
			{/* Header + controls stay visible; only the results scroll beneath. */}
			<div class="flex-shrink-1 overflow-auto">
				<div class="container py-4 vstack gap-3" style={{ maxWidth: "48rem" }}>
					<Header
						query={query}
						onRefresh={() => void run()}
						running={running}
					/>
					{params.length > 0 && (
						<div class="d-flex flex-wrap gap-3">
							{params.map((p) => (
								<ParamInput
									key={p.name}
									param={p}
									values={values}
									setValues={setValues}
								/>
							))}
						</div>
					)}
				</div>
			</div>

			<div
				class="flex-fill overflow-auto border-top pt-3"
				style={{ minHeight: 0 }}
			>
				<div class="container" style={{ maxWidth: "48rem" }}>
					{error && <div class="alert alert-danger py-2 mb-3">{error}</div>}
					<Results result={result} />
				</div>
			</div>
		</div>
	)
}

function ParamInput({
	param,
	values,
	setValues,
}: {
	param: QueryParam
	values: Record<string, string>
	setValues: (
		fn: (prev: Record<string, string>) => Record<string, string>,
	) => void
}) {
	const label = param.label || param.name
	const id = `param-${param.name}`

	if (param.type === "bool") {
		return (
			<label class="form-check" for={id}>
				<input
					id={id}
					class="form-check-input"
					type="checkbox"
					checked={values[param.name] === "true"}
					onChange={(e) =>
						setValues((prev) => ({
							...prev,
							[param.name]: (e.target as HTMLInputElement).checked
								? "true"
								: "false",
						}))
					}
				/>
				<span class="form-check-label">{label}</span>
			</label>
		)
	}

	return (
		<div class="vstack gap-1" style={{ flexBasis: "12rem" }}>
			<label class="form-label small mb-0" for={id}>
				{label}
				{param.required && (
					<span class="text-danger" aria-hidden>
						{" "}
						*
					</span>
				)}
			</label>
			<input
				id={id}
				class="form-control form-control-sm"
				type={param.type === "date" ? "date" : "text"}
				inputmode={param.type === "number" ? "numeric" : undefined}
				value={values[param.name]}
				onInput={(e) =>
					setValues((prev) => ({
						...prev,
						[param.name]: (e.target as HTMLInputElement).value,
					}))
				}
			/>
		</div>
	)
}

function Results({ result }: { result: RunResult | null }) {
	if (!result) {
		return (
			<p class="text-body-secondary small mb-0">
				This dashboard runs automatically; results appear here.
			</p>
		)
	}

	if (result.rows.length === 0) {
		return <p class="text-body-secondary mb-0">No rows returned.</p>
	}

	return (
		<div class="table-responsive">
			<table class="table table-sm table-striped mb-0">
				<thead>
					<tr>
						{result.columns.map((c) => (
							<th scope="col" key={c}>
								{c}
							</th>
						))}
					</tr>
				</thead>
				<tbody>
					{result.rows.map((row, i) => (
						<tr key={i}>
							{row.map((cell, j) => (
								<td key={j}>{cellDisplay(cell)}</td>
							))}
						</tr>
					))}
				</tbody>
			</table>
		</div>
	)
}

// Render a DB cell as escaped plain text. Numbers/bools/strings all stringify
// via String() in a Preact expression so they are rendered textually.
function cellDisplay(cell: unknown): string {
	if (cell === null || cell === undefined) return "∅"
	if (cell instanceof Date) return cell.toISOString()
	return String(cell)
}

// --- write (API) -----------------------------------------------------------

function WriteDetail({ query }: { query: Query }) {
	const [revealedKey, setRevealedKey] = useState("")
	const [regenerating, setRegenerating] = useState(false)

	async function handleRegenerate() {
		setRegenerating(true)
		try {
			const key = await regenerateKey(query.id)
			setRevealedKey(key)
		} catch (err) {
			window.alert(err instanceof Error ? err.message : "Regenerate failed")
		} finally {
			setRegenerating(false)
		}
	}

	const origin = window.location.origin
	const curlBody = curlBodyFor(query.params ?? [])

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
						value={`${origin}/api/q/${query.name}`}
						aria-label="Public endpoint URL"
					/>
					<CopyButton text={`${origin}/api/q/${query.name}`} />
				</div>
			</section>

			<section class="vstack gap-2">
				<h2 class="h5 mb-0">API key</h2>
				{query.hasApiKey ? (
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
					{`curl -X POST "${origin}/api/q/${query.name}" \\
  -H "Authorization: Bearer <API_KEY>" \\
  -H "Content-Type: application/json" \\
  -d '${curlBody}'`}
				</pre>
			</section>

			<section class="vstack gap-2">
				<h2 class="h5 mb-0">Parameters</h2>
				{(query.params ?? []).length === 0 ? (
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
							{(query.params ?? []).map((p) => (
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
function curlBodyFor(params: QueryParam[]): string {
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
