import type { Api, Database } from "../types"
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
import { createApi, updateApi } from "./lib/api"
import { CodeEditor } from "./lib/codeEditor"
import { starters } from "./lib/examples"
import { SchemaBrowser, useDatabases } from "./SchemaPane"

const namePattern = /^[a-z0-9][a-z0-9-]*$/

// ApiSidebar is the right half of an API's page while editing (EditSidebar.tsx
// has the shape): the agent focused on this API, the schema of a database,
// and the form. `api` is null on /apis/new.
export function ApiSidebar({
	api,
	onDirty,
}: {
	api: Api | null
	onDirty: (dirty: boolean) => void
}) {
	const { databases, loaded, error } = useDatabases()

	return (
		<EntitySidebar
			focus={{ kind: "api", id: api?.id ?? 0 }}
			editHref={(id) => `/apis/${id}/edit`}
			intro={
				api
					? "Tell me what this endpoint should return or record. I write the SELECT (or INSERT/UPDATE/DELETE) and its $parameters directly — the page beside me follows — keep the title and description right, and can read the data to check what I'm writing against."
					: "Tell me what this endpoint should return or record, and which database it runs against. I write the SELECT (or INSERT/UPDATE/DELETE) and its $parameters, pick a URL path, create the API, and this page follows it."
			}
			placeholder="What should this endpoint do?"
			starters={api ? undefined : starters("api", databases)}
			reference={{
				label: "Schema",
				bodyClass: "container py-4 vstack gap-3",
				children: (
					<SchemaBrowser
						databases={databases}
						databasesLoaded={loaded}
						follow={api?.databaseId}
						help="the database this endpoint runs against"
					/>
				),
			}}
			source={api?.sql ?? ""}
			form={(active) => (
				<ApiForm
					api={api}
					active={active}
					databases={databases}
					databasesLoaded={loaded}
					databasesError={error}
					onDirty={onDirty}
				/>
			)}
		/>
	)
}

// ApiForm edits the API by hand, as a draft of the saved row (useDraft).
// An API is one SQL statement exposed publicly at POST /api/q/{name}: a
// SELECT reads, an INSERT/UPDATE/DELETE writes.
function ApiForm({
	api,
	active,
	databases,
	databasesLoaded,
	databasesError,
	onDirty,
}: {
	api: Api | null
	// Whether the Form tab is showing; its first field is focused when it
	// becomes so (Name on create, Title on edit).
	active: boolean
	databases: Database[]
	databasesLoaded: boolean
	databasesError: string
	onDirty: (dirty: boolean) => void
}) {
	const draft = useDraft(
		api,
		(a) => ({
			name: a?.name ?? "",
			title: a?.title ?? "",
			description: a?.description ?? "",
			databaseId: a?.databaseId ?? ("" as number | ""),
			sql: a?.sql ?? "",
		}),
		onDirty,
	)
	const { name, title, description, databaseId, sql } = draft.fields
	const { saving, error, setError, save } = useSaveDraft(
		draft,
		"Failed to save API",
	)
	const firstFieldRef = useFocusWhen<HTMLInputElement>(active)

	const nameValid = namePattern.test(name)
	const origin = window.location.origin
	const params = api?.params ?? []

	function handleSubmit(e: Event) {
		e.preventDefault()

		if (!nameValid) {
			setError(
				"The URL's last segment must match ^[a-z0-9][a-z0-9-]*$ (lowercase, hyphens, no spaces)",
			)
			return
		}
		if (databaseId === "") {
			setError("Choose a database to run this API against")
			return
		}

		const spec = { name, title, description, databaseId, sql }
		void save(
			api && (() => updateApi(api.id, spec)),
			async () => `/apis/${(await createApi(spec)).api.id}/edit`,
		)
	}

	return (
		<form onSubmit={handleSubmit} class="vstack gap-4">
			{(error || databasesError) && (
				<div class="alert alert-danger py-2 mb-0">
					{error || databasesError}
				</div>
			)}

			<DraftNotice
				stale={draft.stale}
				dirty={draft.dirty}
				onLoad={draft.load}
			/>

			{!api && databases.length === 0 && databasesLoaded && (
				<NoDatabasesNotice what="API" />
			)}

			<div>
				<label class="form-label" for="api-name">
					URL
				</label>
				<div class="input-group">
					<span class="input-group-text font-monospace">
						<span class="text-truncate">{origin}</span>/api/q/
					</span>
					<input
						id="api-name"
						type="text"
						ref={api ? undefined : firstFieldRef}
						class={`form-control font-monospace${!nameValid && name ? " is-invalid" : ""}`}
						value={name}
						placeholder="e.g. report-error"
						onInput={(e) =>
							draft.set({
								name: (e.target as HTMLInputElement).value.toLowerCase(),
							})
						}
					/>
				</div>
				<div class="form-text">
					Where callers POST to. Lowercase letters, digits and hyphens; must
					match ^[a-z0-9][a-z0-9-]*$
					{api &&
						" . Changing it moves the endpoint — anything still calling the old URL gets a 404."}
				</div>
			</div>

			<div>
				<label class="form-label" for="api-title">
					Title
				</label>
				<input
					id="api-title"
					type="text"
					ref={api ? firstFieldRef : undefined}
					class="form-control"
					value={title}
					required
					placeholder="e.g. Report an error"
					onInput={(e) =>
						draft.set({ title: (e.target as HTMLInputElement).value })
					}
				/>
			</div>

			<div>
				<label class="form-label" for="api-description">
					Description
				</label>
				<textarea
					id="api-description"
					class="form-control"
					rows={2}
					value={description}
					placeholder="What does this endpoint do? (optional)"
					onInput={(e) =>
						draft.set({
							description: (e.target as HTMLTextAreaElement).value,
						})
					}
				/>
			</div>

			<div>
				<label class="form-label" for="api-database">
					Database
				</label>
				<select
					id="api-database"
					class="form-select"
					value={databaseId}
					required
					onChange={(e) =>
						draft.set({
							databaseId: Number((e.target as HTMLSelectElement).value),
						})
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
					The Postgres connection this endpoint runs against.
				</div>
			</div>

			<div>
				<label class="form-label" for="api-sql">
					SQL
				</label>
				<CodeEditor
					id="api-sql"
					class="form-control font-monospace"
					rows={3}
					value={sql}
					required
					spellcheck={false}
					rekey={String(active)}
					placeholder="SELECT id, message FROM logs WHERE level = $level"
					onInput={(sql) => draft.set({ sql })}
				/>
				<div class="form-text">
					A SELECT to read (answers its rows, at most 1000) or an
					INSERT/UPDATE/DELETE to write — each $param becomes an API field.
				</div>
			</div>

			<section class="vstack gap-2">
				<header class="d-flex align-items-center">
					<span class="col-form-label pt-0 mb-0">Parameters</span>
				</header>

				{params.length === 0 ? (
					<p class="text-body-secondary small mb-0">
						No parameters. Write a <code>$placeholder</code> in the SQL to
						declare one.
					</p>
				) : (
					<p class="text-body-secondary small mb-0">
						Derived from the <code>$placeholders</code> in the saved SQL — one
						per placeholder, nothing to set.
					</p>
				)}

				<ParamChips params={params} sigil />
			</section>

			<FormButtons
				creating={!api}
				saving={saving}
				dirty={draft.dirty}
				onRevert={draft.load}
			/>
		</form>
	)
}
