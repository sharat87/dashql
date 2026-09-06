import { useEffect, useRef, useState } from "preact/hooks"
import type { Database, Param, SchemaTable } from "../types"
import {
	AgentPaneClose,
	AgentPaneOpener,
	EntityAgentPane,
	useAgentPane,
} from "./EntityAgentPane"
import {
	createDashboard,
	deleteDashboard,
	getDashboard,
	getSchema,
	listDatabases,
	updateDashboard,
} from "./lib/api"
import { CodeEditor } from "./lib/codeEditor"
import { titleSlug } from "./lib/slug"
import { PreviewDashboard } from "./PreviewDashboard"
import { SchemaPane } from "./SchemaPane"
import { Tabs } from "./Tabs"

// Dashboard detail route: /d/{id}/{title-slug} (id is the key; the
// slug is presentational).
function detailRoute(id: number, title: string): string {
	return `/d/${id}/${titleSlug(title)}`
}

// Dashboard edit route: the form, under the same id/slug as the detail page.
function editRoute(id: number, title: string): string {
	return `/d/${id}/${titleSlug(title)}/edit`
}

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

// The agent pane on the right is the global agent focused on this dashboard
// (EntityAgentPane): it edits the row directly, and the form reloads it after
// every turn. This file owns only the manual form editing.

interface DashboardFormProps {
	mode: "create" | "edit"
	// The id of the dashboard being edited. Only present for edit mode.
	editId?: string
}

// Handles both /d/new (create) and /d/{id}/{slug}/edit (edit). A dashboard is
// authored as JS and currently returns one table widget, so there is no kind
// selector and no name field. Create does POST, edit does PUT.
export function DashboardForm({ mode, editId }: DashboardFormProps) {
	const [title, setTitle] = useState("")
	const [description, setDescription] = useState("")
	const [code, setCode] = useState("")
	const [params, setParams] = useState<Param[]>([])
	// The schema pane's database picker. This is a viewing aid only — it is
	// never saved — so the author can browse the schema of any configured
	// database while writing code. It auto-follows the code's first db`Title`
	// reference (see the effect below); nothing to do with which database the
	// dashboard actually runs against, which the code alone decides.
	const [schemaDatabaseId, setSchemaDatabaseId] = useState<number | "">("")
	const [databases, setDatabases] = useState<Database[]>([])
	const [databasesLoaded, setDatabasesLoaded] = useState(false)

	const [loading, setLoading] = useState(mode === "edit")
	const [saving, setSaving] = useState(false)
	const [deleting, setDeleting] = useState(false)
	// Save error from the server's save-time verification (the inference Parse
	// that doubles as the verify): null = not run / passed, or a string = the
	// query error the server surfaced. Shown with a "Fix it" button that hands
	// the error to the agent.
	const [verifyOutcome, setVerifyOutcome] = useState<string | null>(null)
	const [error, setError] = useState("")

	// Schema of the database currently selected in the "Schema of" dropdown.
	const [schema, setSchema] = useState<SchemaTable[] | null>(null)
	const [schemaLoading, setSchemaLoading] = useState(false)
	const [schemaError, setSchemaError] = useState("")

	// Which tab of the right-hand pane is showing. Controlled — the "Fix it"
	// button switches to the Agent tab programmatically; see handleFixIt.
	const [activeTab, setActiveTab] = useState<"agent" | "schema">("agent")
	const [agentShown, toggleAgent] = useAgentPane()
	// A message the "Fix it" button hands to the agent pane.
	const [fixPrompt, setFixPrompt] = useState("")
	// Which tab of the left pane is showing. A new dashboard has nothing to
	// preview, so it opens on the form; an existing one opens on its preview.
	const [leftTab, setLeftTab] = useState<"preview" | "details">(
		mode === "create" ? "details" : "preview",
	)

	// The first focusable input once the form is ready (not while loading).
	const firstFieldRef = useRef<HTMLInputElement>(null)

	// Focus the Title field once the form is ready (not while loading).
	useEffect(() => {
		if (!loading) firstFieldRef.current?.focus()
	}, [loading])

	// Load the available databases into the schema pane's selector.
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
				setError(
					err instanceof Error ? err.message : "Failed to load databases",
				)
				setDatabasesLoaded(true)
			})
		return () => {
			cancelled = true
		}
	}, [])

	// The schema pane's database selection auto-follows the code: whenever the
	// code's first db`Title` reference names a loaded database, select it. If
	// the code references nothing (or nothing that resolves), keep whatever is
	// already selected, defaulting to the first configured database once the
	// list loads.
	useEffect(() => {
		if (!databasesLoaded) return
		const m = code.match(dbTagRe)
		const found = m ? databases.find((d) => d.title === m[1]) : undefined
		if (found) {
			setSchemaDatabaseId(found.id)
			return
		}
		setSchemaDatabaseId((prev) =>
			prev === "" && databases.length > 0 ? databases[0].id : prev,
		)
	}, [code, databases, databasesLoaded])

	// Load the existing dashboard when editing, and again after every agent
	// turn (the agent edits the row; the form is a view of it).
	const [rowVersion, setRowVersion] = useState(0)
	useEffect(() => {
		if (mode !== "edit" || !editId) return
		let cancelled = false
		getDashboard(editId)
			.then((d) => {
				if (cancelled) return
				setTitle(d.title)
				setDescription(d.description)
				setCode(d.code ?? "")
				setParams(d.params ?? [])
				setLoading(false)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(
					err instanceof Error ? err.message : "Failed to load dashboard",
				)
				setLoading(false)
			})
		return () => {
			cancelled = true
		}
	}, [mode, editId, rowVersion])

	// Fetch the schema for the database selected in the "Schema of" dropdown,
	// and show it in the right-hand pane so the dashboard author can reference
	// the tables / columns while writing dashboard code. Only fires when a
	// concrete database is chosen.
	useEffect(() => {
		if (!schemaDatabaseId) {
			setSchema(null)
			setSchemaError("")
			setSchemaLoading(false)
			return
		}

		let cancelled = false
		setSchemaLoading(true)
		setSchemaError("")

		getSchema({ databaseId: schemaDatabaseId })
			.then((tables) => {
				if (cancelled) return
				setSchema(tables)
				setSchemaLoading(false)
			})
			.catch((err) => {
				if (cancelled) return
				setSchema(null)
				setSchemaError(
					err instanceof Error ? err.message : "Couldn't load schema",
				)
				setSchemaLoading(false)
			})

		return () => {
			cancelled = true
		}
	}, [schemaDatabaseId])

	async function handleSave(e: Event) {
		e.preventDefault()
		setError("")
		setVerifyOutcome(null)

		// Saving IS the verify now: the server evaluates the dashboard code,
		// resolves the db`Title` it references, and verifies the returned table
		// SQL against that database — a syntax/column/table error, or an
		// unresolved database name, fails the save with the server's message.
		// Route that to the Fix-it banner so the author can hand it to the
		// agent; other failures land there too.
		const spec = {
			title,
			description,
			code,
		}
		setSaving(true)
		try {
			let id: number
			if (mode === "create") {
				const res = await createDashboard(spec)
				id = res.dashboard.id
			} else if (editId) {
				await updateDashboard(editId, spec)
				id = Number(editId)
			} else {
				return
			}
			window.location.assign(detailRoute(id, title))
		} catch (err) {
			setVerifyOutcome(
				err instanceof Error ? err.message : "Failed to save dashboard",
			)
		} finally {
			setSaving(false)
		}
	}

	// "fix it" in the verification error: hand the failure over to the agent
	// pane so it can repair the code. Shows the pane on its Agent tab and
	// sends a prompt with the specific verify error; the agent sees the
	// saved dashboard and every database's schema, so it can act on it.
	function handleFixIt() {
		if (!verifyOutcome) return
		if (!agentShown) toggleAgent()
		setActiveTab("agent")
		setFixPrompt(
			`Saving this dashboard failed with: ${verifyOutcome}\n\nPlease fix the dashboard code so it runs.`,
		)
	}

	async function handleDelete() {
		if (!editId) return
		if (!window.confirm("Delete this dashboard?")) return
		setDeleting(true)
		try {
			await deleteDashboard(editId)
			// Dashboards live in the sidebar, so go home.
			window.location.assign("/databases")
		} catch (err) {
			setError(
				err instanceof Error ? err.message : "Failed to delete dashboard",
			)
			setDeleting(false)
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
		<div class="h-100 overflow-auto">
			<div class="query-form-split">
				{/* Left pane: the dashboard form plus a live preview of the
					current (unsaved) dashboard code, as two tabs. */}
				<div class="query-form-pane d-flex flex-column">
					<Tabs
						label="Form tabs"
						activeKey={leftTab}
						onTabChange={(k) => setLeftTab(k as "preview" | "details")}
						tabs={[
							{
								key: "preview",
								label: "Preview",
								bodyClass: "d-flex flex-column",
								children: (
									<PreviewDashboard
										code={code}
										params={params}
										onParams={setParams}
										active={leftTab === "preview"}
									/>
								),
							},
							{
								key: "details",
								label: "Dashboard Details",
								bodyClass: "container py-4",
								children: (
									<>
										<h1 class="h3 mb-4">
											{mode === "create" ? "New dashboard" : "Edit dashboard"}
										</h1>

										<form onSubmit={handleSave} class="vstack gap-4">
											{error && (
												<div class="alert alert-danger py-2 mb-0">{error}</div>
											)}

											{mode === "create" &&
												databases.length === 0 &&
												databasesLoaded && (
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
													onInput={(e) =>
														setTitle((e.target as HTMLInputElement).value)
													}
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
														setDescription(
															(e.target as HTMLTextAreaElement).value,
														)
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
													rekey={leftTab}
													placeholder={codePlaceholder(
														databases[0]?.title ?? "Local",
													)}
													onInput={setCode}
												/>
												<div class="form-text">
													Define <code>main()</code> (it may be async and use{" "}
													<code>fetch</code>) and return one widget or an array
													of them — <code>sqlToTable(db`Title`, sql)</code> for
													a table, <code>rowsToTable(rows)</code> for rows the
													code computed itself, <code>markdown(text)</code> for
													prose between them.
												</div>
											</div>

											<section class="vstack gap-2">
												<header class="d-flex align-items-center">
													<span class="col-form-label pt-0 mb-0">
														Parameters
													</span>
												</header>

												{params.length === 0 ? (
													<p class="text-body-secondary small mb-0">
														No parameters yet. Put a <code>$placeholder</code>{" "}
														inside the SQL you pass to <code>sqlToTable()</code>
														.
													</p>
												) : (
													<p class="text-body-secondary small mb-0">
														Derived from the <code>$placeholders</code> in the
														SQL passed to <code>sqlToTable()</code> — one per
														placeholder, nothing to set.
													</p>
												)}

												<div class="d-flex flex-wrap gap-2">
													{params.map((p) => (
														<span
															key={p.name}
															class="border rounded px-2 py-1 d-inline-flex align-items-center gap-2"
														>
															<span class="font-monospace small fw-bold">
																${p.name}
															</span>
															{p.type && (
																<span class="text-body-secondary small">
																	{p.type}
																</span>
															)}
														</span>
													))}
												</div>
											</section>

											{verifyOutcome && (
												<div class="alert alert-danger py-2 mb-0 d-flex flex-wrap gap-2 align-items-center">
													<span class="flex-grow-1">
														<i class="bi bi-x-circle" />
														{verifyOutcome}
													</span>
													<button
														type="button"
														class="btn small btn-outline-danger text-nowrap"
														onClick={() => void handleFixIt()}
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
													disabled={saving}
												>
													<i class="bi bi-check-lg" />
													{saving ? "Saving…" : "Save"}
												</button>
												<a
													role="button"
													class="btn-outline-secondary"
													href={
														mode === "edit" && editId
															? detailRoute(Number(editId), title)
															: "/"
													}
												>
													<i class="bi bi-x-lg" />
													Cancel
												</a>
												{mode === "edit" && editId && (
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
									</>
								),
							},
						]}
					/>
				</div>

				{agentShown ? (
					<div class="query-form-divider" aria-hidden="true" />
				) : (
					<AgentPaneOpener onOpen={toggleAgent} />
				)}

				{/* Right pane: the agent focused on this dashboard, plus the schema
					of the database picked to browse, as two tabs. Hidden by the
					divider's toggle. */}
				{agentShown && (
					<div class="query-form-pane d-flex flex-column position-relative">
						<AgentPaneClose onClose={toggleAgent} />
						<Tabs
							label="Detail tabs"
							activeKey={activeTab}
							onTabChange={(k) => setActiveTab(k as "agent" | "schema")}
							tabs={[
								{
									key: "agent",
									label: "Agent",
									bodyClass: "d-flex flex-column",
									children: (
										<EntityAgentPane
											focus={{
												kind: "dashboard",
												id: editId ? Number(editId) : 0,
											}}
											prompt={fixPrompt}
											onPromptSent={() => setFixPrompt("")}
											onChanged={() => setRowVersion((v) => v + 1)}
											onCreated={(id) =>
												window.location.assign(editRoute(id, title))
											}
											intro={
												mode === "create"
													? "Tell me what this dashboard should show. I write the code, create the dashboard, and this page follows it. I can see the schema of every database you have configured, and I can inspect data with queries you approve."
													: "Ask me to write or tweak this dashboard's code. I edit it directly — the form and preview follow. I can see the schema of every database you have configured, and I can inspect data with queries you approve."
											}
											placeholder="Ask me to write or tweak the dashboard code…"
										/>
									),
								},
								{
									key: "schema",
									label: "Schema",
									bodyClass: "container py-4 vstack gap-3",
									children: (
										<>
											<div>
												<label
													class="form-label"
													for="dashboard-schema-database"
												>
													Schema of
												</label>
												<select
													id="dashboard-schema-database"
													class="form-select"
													value={schemaDatabaseId}
													onChange={(e) =>
														setSchemaDatabaseId(
															Number((e.target as HTMLSelectElement).value),
														)
													}
												>
													<option value="" disabled>
														{databases.length === 0 && !databasesLoaded
															? "Loading databases…"
															: "Choose a database…"}
													</option>
													{databases.map((d) => (
														<option key={d.id} value={d.id}>
															{d.title}
														</option>
													))}
												</select>
												<div class="form-text">
													A viewing aid only, not saved — browse any configured
													database's schema while writing code. Follows the
													first <code>db`Title`</code> reference in the code
													automatically.
												</div>
											</div>
											<SchemaPane
												hasDatabase={schemaDatabaseId !== ""}
												loading={schemaLoading}
												error={schemaError}
												schema={schema}
											/>
										</>
									),
								},
							]}
						/>
					</div>
				)}
			</div>
		</div>
	)
}
