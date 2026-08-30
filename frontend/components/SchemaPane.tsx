import type { SchemaTable } from "../types"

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
