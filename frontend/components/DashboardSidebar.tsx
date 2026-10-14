import { useState } from "preact/hooks"
import type { Dashboard, Database } from "../types"
import { DeleteButton } from "./Buttons"
import {
	DraftNotice,
	EntitySidebar,
	FormButtons,
	NoDatabasesNotice,
	ParamChips,
	useDraft,
	useFocusWhen,
	useSaveDraft,
} from "./EditSidebar"
import { createDashboard, deleteDashboard, updateDashboard } from "./lib/api"
import { CodeEditor } from "./lib/codeEditor"
import { editRoute } from "./lib/slug"
import { SchemaBrowser, useDatabases } from "./SchemaPane"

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

// DashboardSidebar is the right half of a dashboard page while editing: the
// agent (the global agent focused on this dashboard — it edits the saved row
// directly), the schema of a database, and the form for editing by hand.
// `dashboard` is null on /d/new.
export function DashboardSidebar({
	dashboard,
	onDirty,
}: {
	dashboard: Dashboard | null
	onDirty: (dirty: boolean) => void
}) {
	// A message the "Fix it" button hands to the agent pane.
	const [fixPrompt, setFixPrompt] = useState("")
	const {
		databases,
		loaded: databasesLoaded,
		error: databasesError,
	} = useDatabases()
	// The Schema tab follows the saved code's first db`Title` reference.
	const tag = (dashboard?.code ?? "").match(dbTagRe)
	const follow = tag ? databases.find((d) => d.title === tag[1])?.id : undefined

	return (
		<EntitySidebar
			focus={{ kind: "dashboard", id: dashboard?.id ?? 0 }}
			editHref={(id) => editRoute(id, "")}
			prompt={fixPrompt}
			onPromptSent={() => setFixPrompt("")}
			intro={
				dashboard
					? "Ask me to change this dashboard. I edit it directly, and the view beside me shows each new version. I can see the schema of every database you have configured, and I can inspect data with queries you approve."
					: "Tell me what this dashboard should show. I write the code, create the dashboard, and this page follows it. I can see the schema of every database you have configured, and I can inspect data with queries you approve."
			}
			placeholder="Ask me to write or tweak the dashboard…"
			reference={{
				label: "Schema",
				bodyClass: "container py-4 vstack gap-3",
				children: (
					<SchemaBrowser
						databases={databases}
						databasesLoaded={databasesLoaded}
						follow={follow}
						help="the first db`Title` reference in the dashboard's code"
					/>
				),
			}}
			form={(active) => (
				<DashboardForm
					dashboard={dashboard}
					active={active}
					databases={databases}
					databasesLoaded={databasesLoaded}
					databasesError={databasesError}
					onDirty={onDirty}
					onFixIt={(message) =>
						setFixPrompt(
							`Saving this dashboard failed with: ${message}\n\nPlease fix the dashboard code so it runs.`,
						)
					}
				/>
			)}
		/>
	)
}

// DashboardForm edits the dashboard by hand, as a draft of the saved row
// (useDraft). Saving persists it and the page reloads; nothing here previews
// unsaved code — the view shows what is saved.
function DashboardForm({
	dashboard,
	active,
	databases,
	databasesLoaded,
	databasesError,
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
	onDirty: (dirty: boolean) => void
	onFixIt: (message: string) => void
}) {
	const draft = useDraft(
		dashboard,
		(d) => ({
			title: d?.title ?? "",
			description: d?.description ?? "",
			code: d?.code ?? "",
		}),
		onDirty,
	)
	const { title, description, code } = draft.fields
	// The server's save-time verification failure is `saveError`, shown with a
	// "Fix it" button that hands it to the agent.
	const {
		saving,
		error: saveError,
		setError: setSaveError,
		save,
	} = useSaveDraft(draft, "Failed to save dashboard")
	const [error, setError] = useState("")
	const firstFieldRef = useFocusWhen<HTMLInputElement>(active)

	// Saving IS the verify: the server evaluates the code, resolves every
	// db`Title`, and parses each table's SQL against its database; any
	// failure comes back as the message.
	function handleSave(e: Event) {
		e.preventDefault()
		setError("")
		const spec = { title, description, code }
		void save(
			dashboard && (() => updateDashboard(dashboard.id, spec)),
			async () => editRoute((await createDashboard(spec)).dashboard.id, title),
		)
	}

	const params = dashboard?.params ?? []

	return (
		<form onSubmit={handleSave} class="vstack gap-4">
			{(error || databasesError) && (
				<div class="alert alert-danger py-2 mb-0">
					{error || databasesError}
				</div>
			)}

			<DraftNotice
				stale={draft.stale}
				dirty={draft.dirty}
				onLoad={() => {
					draft.load()
					setSaveError("")
				}}
			/>

			{!dashboard && databases.length === 0 && databasesLoaded && (
				<NoDatabasesNotice what="dashboard" />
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
						draft.set({ title: (e.target as HTMLInputElement).value })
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
						draft.set({ description: (e.target as HTMLTextAreaElement).value })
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
					onInput={(code) => draft.set({ code })}
				/>
				<div class="form-text">
					Define <code>main()</code> (it may be async and use <code>fetch</code>
					) and return one widget or an array of them —{" "}
					<code>sqlToTable(db`Title`, sql)</code> for a table,{" "}
					<code>rowsToTable(rows)</code> for rows the code computed itself,{" "}
					<code>markdown(text)</code> for prose between them. A credential for a{" "}
					<code>fetch</code> is <code>await connection`Title`.token()</code>,
					set up on the <a href="/connections">Connections</a> page.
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

				<ParamChips params={params} sigil />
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

			<FormButtons
				creating={!dashboard}
				saving={saving}
				dirty={draft.dirty}
				onRevert={() => {
					draft.load()
					setSaveError("")
				}}
			>
				{dashboard && (
					<>
						<span class="flex-grow-1" />
						<DeleteButton
							confirm="Delete this dashboard?"
							onDelete={() => deleteDashboard(dashboard.id)}
							to="/dashboards"
							onError={setError}
						/>
					</>
				)}
			</FormButtons>
		</form>
	)
}
