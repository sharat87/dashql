import { useEffect, useState } from "preact/hooks"
import type { Database, SchemaTable } from "../types"
import { getSchema, listDatabases } from "./lib/api"

interface SchemaPaneProps {
	hasDatabase: boolean
	loading: boolean
	error: string
	schema: SchemaTable[] | null
}

// The schema of the selected database, for reference while writing SQL or
// briefing the agent. Shared by the API, dashboard and database forms' Schema
// tab. `kind` distinguishes tables (whose ddl may include CREATE INDEX /
// CREATE TRIGGER statements after the CREATE TABLE) from trigger functions
// (a full CREATE OR REPLACE FUNCTION body) — the qualified name in the header
// is enough to tell them apart, so kind isn't shown separately.
export function SchemaPane({
	hasDatabase,
	loading,
	error,
	schema,
}: SchemaPaneProps) {
	if (!hasDatabase) {
		return (
			<div class="text-body-secondary small">
				Choose a database to see its schema here.
			</div>
		)
	}
	if (loading) {
		return (
			<div class="d-flex align-items-center gap-2 text-body-secondary small">
				<div
					class="spinner-border spinner-border-sm text-primary"
					role="status"
				/>
				Loading schema…
			</div>
		)
	}
	if (error) return <div class="text-danger small">{error}</div>
	if (!schema || schema.length === 0) {
		return <div class="text-body-secondary small">No tables found.</div>
	}
	return (
		<div class="vstack gap-4">
			{schema.map((t) => (
				<div key={`${t.schema}.${t.name}`}>
					<div class="small fw-bold text-body-secondary mb-1">
						{t.schema}.{t.name}
					</div>
					<pre
						class="p-3 bg-body-secondary rounded mb-0 overflow-auto"
						style={{ fontSize: ".8rem" }}
					>
						{t.ddl}
					</pre>
				</div>
			))}
		</div>
	)
}

// useDatabases loads the configured databases once, for a picker.
export function useDatabases() {
	const [databases, setDatabases] = useState<Database[]>([])
	const [loaded, setLoaded] = useState(false)
	const [error, setError] = useState("")
	useEffect(() => {
		let cancelled = false
		listDatabases()
			.then((ds) => {
				if (cancelled) return
				setDatabases(ds)
				setLoaded(true)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(
					err instanceof Error ? err.message : "Failed to load databases",
				)
				setLoaded(true)
			})
		return () => {
			cancelled = true
		}
	}, [])
	return { databases, loaded, error }
}

// SchemaBrowser is a sidebar's Schema tab: any configured database's schema,
// picked here. The picker is a viewing aid only, never saved; it follows the
// entity's own database (`follow`, described by `help`) whenever that
// resolves, and otherwise defaults to the first database.
export function SchemaBrowser({
	databases,
	databasesLoaded,
	follow,
	help,
}: {
	databases: Database[]
	databasesLoaded: boolean
	follow: number | undefined
	help: string
}) {
	const [databaseId, setDatabaseId] = useState<number | "">("")
	const [schema, setSchema] = useState<SchemaTable[] | null>(null)
	const [loading, setLoading] = useState(false)
	const [error, setError] = useState("")

	useEffect(() => {
		if (!databasesLoaded) return
		if (follow !== undefined) {
			setDatabaseId(follow)
			return
		}
		setDatabaseId((prev) =>
			prev === "" && databases.length > 0 ? databases[0].id : prev,
		)
	}, [follow, databases, databasesLoaded])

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
				<label class="form-label" for="schema-database">
					Schema of
				</label>
				<select
					id="schema-database"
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
					A viewing aid only, not saved. Follows {help}.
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
