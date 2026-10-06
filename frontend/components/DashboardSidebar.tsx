import { useEffect, useRef, useState } from "preact/hooks"
import type { Dashboard, Database, SchemaTable } from "../types"
import { editRoute } from "./DashboardDetail"
import { EntityAgentPane } from "./EntityAgentPane"
import {
	createDashboard,
	deleteDashboard,
	getSchema,
	listDatabases,
	updateDashboard,
} from "./lib/api"
import { CodeEditor } from "./lib/codeEditor"
import { SchemaPane } from "./SchemaPane"
import { Tabs } from "./Tabs"

// codePlaceholder is the code textarea's hint for a new dashboard, naming
// dbTitle with the same db`Title` template tag scripts use.
function codePlaceholder(dbTitle: string): string {
	return `function main() {
  return sqlToTable(db\`${dbTitle}\`, \`SELECT level, count(*) FROM logs GROUP BY level\`)
}`
}

// dbTagRe matches the first db`Title` reference in dashboard code: a literal
// title only (no `${}` interpolation), exactly what the server itself scans
// for in scripts.
const dbTagRe = /\bdb`([^`$]+)`/

type SidebarTab = "agent" | "schema" | "form"

// DashboardSidebar is the right half of a dashboard page while editing: the
// agent (the global agent focused on this dashboard — it edits the saved row
// directly), the schema of a database, and the form for editing by hand.
// `dashboard` is null on /d/new. `onChanged` fires whenever the saved row may
// have changed (an agent turn, a save), and the page reloads it.
export function DashboardSidebar({
	dashboard,
	onChanged,
	onDirty,
}: {
	dashboard: Dashboard | null
	onChanged: () => void
	onDirty: (dirty: boolean) => void
}) {
	// Controlled, so the Form tab's "Fix it" can switch to the agent.
	const [tab, setTab] = useState<SidebarTab>("agent")
	// A message the "Fix it" button hands to the agent pane.
	const [fixPrompt, setFixPrompt] = useState("")
	const [databases, setDatabases] = useState<Database[]>([])
	const [databasesLoaded, setDatabasesLoaded] = useState(false)
	const [databasesError, setDatabasesError] = useState("")

	useEffect(() => {
		let cancelled = false
		listDatabases()
			.then((ds) => {
				if (cancelled) return
				setDatabases(ds)
				setDatabasesLoaded(true)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setDatabasesError(
					err instanceof Error ? err.message : "Failed to load databases",
				)
				setDatabasesLoaded(true)
			})
		return () => {
			cancelled = true
		}
	}, [])

	return (
		<Tabs
			label="Sidebar tabs"
			activeKey={tab}
			onTabChange={(k) => setTab(k as SidebarTab)}
			tabs={[
				{
					key: "agent",
					label: "Agent",
					bodyClass: "d-flex flex-column",
					children: (
						<EntityAgentPane
							focus={{ kind: "dashboard", id: dashboard?.id ?? 0 }}
							prompt={fixPrompt}
							onPromptSent={() => setFixPrompt("")}
							onChanged={onChanged}
							onCreated={(id) => window.location.assign(editRoute(id, ""))}
							intro={
								dashboard
									? "Ask me to change this dashboard. I edit it directly, and the view beside me shows each new version. I can see the schema of every database you have configured, and I can inspect data with queries you approve."
									: "Tell me what this dashboard should show. I write the code, create the dashboard, and this page follows it. I can see the schema of every database you have configured, and I can inspect data with queries you approve."
							}
							placeholder="Ask me to write or tweak the dashboard…"
						/>
					),
				},
				{
					key: "schema",
					label: "Schema",
					bodyClass: "container py-4 vstack gap-3",
					children: (
						<SchemaTab
							code={dashboard?.code ?? ""}
							databases={databases}
							databasesLoaded={databasesLoaded}
						/>
					),
				},
				{
					key: "form",
					label: "Form",
					bodyClass: "container py-4",
					children: (
						<DashboardForm
							dashboard={dashboard}
							active={tab === "form"}
							databases={databases}
							databasesLoaded={databasesLoaded}
							databasesError={databasesError}
							onSaved={onChanged}
							onDirty={onDirty}
							onFixIt={(message) => {
								setTab("agent")
								setFixPrompt(
									`Saving this dashboard failed with: ${message}\n\nPlease fix the dashboard code so it runs.`,
								)
							}}
						/>
					),
				},
			]}
		/>
	)
}

// SchemaTab browses any configured database's schema. The picker is a viewing
// aid only, never saved; it follows the saved code's first db`Title`
// reference, defaulting to the first database.
function SchemaTab({
	code,
	databases,
	databasesLoaded,
}: {
	code: string
	databases: Database[]
	databasesLoaded: boolean
}) {
	const [databaseId, setDatabaseId] = useState<number | "">("")
	const [schema, setSchema] = useState<SchemaTable[] | null>(null)
	const [loading, setLoading] = useState(false)
	const [error, setError] = useState("")

	useEffect(() => {
		if (!databasesLoaded) return
		const m = code.match(dbTagRe)
		const found = m ? databases.find((d) => d.title === m[1]) : undefined
		if (found) {
			setDatabaseId(found.id)
			return
		}
		setDatabaseId((prev) =>
			prev === "" && databases.length > 0 ? databases[0].id : prev,
		)
	}, [code, databases, databasesLoaded])

	useEffect(() => {
		if (!databaseId) {
			setSchema(null)
			setError("")
			setLoading(false)
			return
		}
		let cancelled = false
		setLoading(true)
		setError("")
		getSchema(databaseId)
			.then((tables) => {
				if (cancelled) return
				setSchema(tables)
				setLoading(false)
			})
			.catch((err) => {
				if (cancelled) return
				setSchema(null)
				setError(err instanceof Error ? err.message : "Couldn't load schema")
				setLoading(false)
			})
		return () => {
			cancelled = true
		}
	}, [databaseId])

	return (
		<>
			<div>
				<label class="form-label" for="dashboard-schema-database">
					Schema of
				</label>
				<select
					id="dashboard-schema-database"
					class="form-select"
					value={databaseId}
					onChange={(e) =>
						setDatabaseId(Number((e.target as HTMLSelectElement).value))
					}
				>
					<option value="" disabled>
						{!databasesLoaded ? "Loading databases…" : "Choose a database…"}
					</option>
					{databases.map((d) => (
						<option key={d.id} value={d.id}>
							{d.title}
						</option>
					))}
				</select>
				<div class="form-text">
					A viewing aid only, not saved. Follows the first{" "}
					<code>db`Title`</code> reference in the dashboard's code.
				</div>
			</div>
			<SchemaPane
				hasDatabase={databaseId !== ""}
				loading={loading}
				error={error}
				schema={schema}
			/>
		</>
	)
}

// DashboardForm edits the dashboard by hand. Its fields are a draft of the
// saved row (`base`, the version they were loaded from): a new version of
// the row (an agent turn) replaces them unless they hold unsaved edits, in
// which case it is offered instead of applied. Saving persists the draft and
// the page reloads; nothing here previews unsaved code — the view shows what
// is saved.
function DashboardForm({
	dashboard,
	active,
	databases,
	databasesLoaded,
	databasesError,
	onSaved,
	onDirty,
	onFixIt,
}: {
	dashboard: Dashboard | null
	// Whether the Form tab is the one showing; its first field is focused
	// when it becomes so.
	active: boolean
	databases: Database[]
	databasesLoaded: boolean
	databasesError: string
	onSaved: () => void
	onDirty: (dirty: boolean) => void
	onFixIt: (message: string) => void
}) {
	const [base, setBase] = useState<Dashboard | null>(dashboard)
	const [title, setTitle] = useState(dashboard?.title ?? "")
	const [description, setDescription] = useState(dashboard?.description ?? "")
	const [code, setCode] = useState(dashboard?.code ?? "")
	const [saving, setSaving] = useState(false)
	const [deleting, setDeleting] = useState(false)
	// The server's save-time verification failure, shown with a "Fix it"
	// button that hands it to the agent.
	const [saveError, setSaveError] = useState<string | null>(null)
	const [error, setError] = useState("")
	const firstFieldRef = useRef<HTMLInputElement>(null)

	const dirty =
		title !== (base?.title ?? "") ||
		description !== (base?.description ?? "") ||
		code !== (base?.code ?? "")
	// A newer saved version than the one the draft started from.
	const stale = dashboard !== null && base?.updatedAt !== dashboard.updatedAt

	function load(d: Dashboard | null) {
		setBase(d)
		setTitle(d?.title ?? "")
		setDescription(d?.description ?? "")
		setCode(d?.code ?? "")
		setSaveError(null)
	}

	useEffect(() => {
		if (stale && !dirty) load(dashboard)
	}, [dashboard])

	useEffect(() => onDirty(dirty), [dirty])

	useEffect(() => {
		if (active) firstFieldRef.current?.focus()
	}, [active])

	async function handleSave(e: Event) {
		e.preventDefault()
		setError("")
		setSaveError(null)
		// Saving IS the verify: the server evaluates the code, resolves every
		// db`Title`, and parses each table's SQL against its database; any
		// failure comes back as the message.
		const spec = { title, description, code }
		setSaving(true)
		try {
			if (dashboard) {
				await updateDashboard(String(dashboard.id), spec)
				// The reload brings the saved row back as a new version, which
				// replaces the (now clean) draft.
				setBase({ ...dashboard, ...spec })
				onSaved()
			} else {
				const res = await createDashboard(spec)
				window.location.assign(editRoute(res.dashboard.id, title))
			}
		} catch (err) {
			setSaveError(
				err instanceof Error ? err.message : "Failed to save dashboard",
			)
		} finally {
			setSaving(false)
		}
	}

	async function handleDelete() {
		if (!dashboard) return
		if (!window.confirm("Delete this dashboard?")) return
		setDeleting(true)
		try {
			await deleteDashboard(String(dashboard.id))
			window.location.assign("/dashboards")
		} catch (err) {
			setError(
				err instanceof Error ? err.message : "Failed to delete dashboard",
			)
			setDeleting(false)
		}
	}

	const params = dashboard?.params ?? []

	return (
		<form onSubmit={handleSave} class="vstack gap-4">
			{(error || databasesError) && (
				<div class="alert alert-danger py-2 mb-0">
					{error || databasesError}
				</div>
			)}

			{stale && dirty && (
				<div class="alert alert-warning py-2 mb-0 d-flex flex-wrap gap-2 align-items-center">
					<span class="flex-grow-1">
						The dashboard changed since you started editing here (the agent,
						most likely). Saving would overwrite that.
					</span>
					<button
						type="button"
						class="btn small btn-outline-secondary text-nowrap"
						onClick={() => load(dashboard)}
					>
						<i class="bi bi-arrow-repeat" />
						Load it
					</button>
				</div>
			)}

			{!dashboard && databases.length === 0 && databasesLoaded && (
				<div class="alert alert-warning py-2 mb-0 small">
					No databases configured yet.{" "}
					<a href="/databases/new" class="alert-link">
						Add a database
					</a>{" "}
					first — every dashboard runs against one.
				</div>
			)}

			<div>
				<label class="form-label" for="dashboard-title">
					Title
				</label>
				<input
					id="dashboard-title"
					type="text"
					ref={firstFieldRef}
					class="form-control"
					value={title}
					required
					placeholder="e.g. Errors by level"
					onInput={(e) => setTitle((e.target as HTMLInputElement).value)}
				/>
			</div>

			<div>
				<label class="form-label" for="dashboard-description">
					Description
				</label>
				<textarea
					id="dashboard-description"
					class="form-control"
					rows={2}
					value={description}
					placeholder="What does this dashboard show? (optional)"
					onInput={(e) =>
						setDescription((e.target as HTMLTextAreaElement).value)
					}
				/>
			</div>

			<div>
				<label class="form-label" for="dashboard-code">
					Code
				</label>
				<CodeEditor
					id="dashboard-code"
					class="form-control font-monospace"
					rows={6}
					value={code}
					required
					spellcheck={false}
					rekey={String(active)}
					placeholder={codePlaceholder(databases[0]?.title ?? "Local")}
					onInput={setCode}
				/>
				<div class="form-text">
					Define <code>main()</code> (it may be async and use <code>fetch</code>
					) and return one widget or an array of them —{" "}
					<code>sqlToTable(db`Title`, sql)</code> for a table,{" "}
					<code>rowsToTable(rows)</code> for rows the code computed itself,{" "}
					<code>markdown(text)</code> for prose between them.
				</div>
			</div>

			<section class="vstack gap-2">
				<header class="d-flex align-items-center">
					<span class="col-form-label pt-0 mb-0">Parameters</span>
				</header>

				{params.length === 0 ? (
					<p class="text-body-secondary small mb-0">
						No parameters. Put a <code>$placeholder</code> inside the SQL you
						pass to <code>sqlToTable()</code>.
					</p>
				) : (
					<p class="text-body-secondary small mb-0">
						Derived from the <code>$placeholders</code> in the saved code's SQL
						— one per placeholder, nothing to set.
					</p>
				)}

				<div class="d-flex flex-wrap gap-2">
					{params.map((p) => (
						<span
							key={p.name}
							class="border rounded px-2 py-1 d-inline-flex align-items-center gap-2"
						>
							<span class="font-monospace small fw-bold">${p.name}</span>
							{p.type && (
								<span class="text-body-secondary small">{p.type}</span>
							)}
						</span>
					))}
				</div>
			</section>

			{saveError && (
				<div class="alert alert-danger py-2 mb-0 d-flex flex-wrap gap-2 align-items-center">
					<span class="flex-grow-1">
						<i class="bi bi-x-circle" />
						{saveError}
					</span>
					<button
						type="button"
						class="btn small btn-outline-danger text-nowrap"
						onClick={() => onFixIt(saveError)}
					>
						<i class="bi bi-wrench-adjustable" />
						Fix it
					</button>
				</div>
			)}

			<div class="d-flex flex-wrap gap-2 align-items-center">
				<button
					type="submit"
					class="btn btn-primary"
					disabled={saving || (!!dashboard && !dirty)}
				>
					<i class="bi bi-check-lg" />
					{saving ? "Saving…" : dashboard ? "Save" : "Create"}
				</button>
				{dashboard && (
					<button
						type="button"
						class="btn btn-outline-secondary"
						disabled={!dirty}
						onClick={() => load(dashboard)}
					>
						<i class="bi bi-arrow-counterclockwise" />
						Revert
					</button>
				)}
				{dashboard && (
					<>
						<span class="flex-grow-1" />
						<button
							type="button"
							class="btn btn-outline-danger"
							disabled={deleting}
							onClick={() => void handleDelete()}
						>
							<i class="bi bi-trash3" />
							{deleting ? "Deleting…" : "Delete"}
						</button>
					</>
				)}
			</div>
		</form>
	)
}
