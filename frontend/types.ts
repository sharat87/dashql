// TypeScript mirrors of the JSON shapes served under /api. Keep these in
// sync with internal/server/*.go — see AGENTS.md for the authoritative source.

export interface User {
	id: number
	email: string
}

export type QueryKind = "select" | "write"
export type QueryParamType = "text" | "number" | "bool" | "date"

export interface QueryParam {
	name: string
	type: QueryParamType
	required: boolean
	default?: string
	label?: string
}

// A configured Postgres connection that queries run against.
export interface Database {
	id: number
	title: string
	host: string
	port: number
	database: string
	user: string
	hasPassword: boolean
	createdAt: string
	updatedAt: string
}

// `sql` and `params` are present only in single-fetch (GET /api/queries/:id)
// responses; list items omit them. `name` is the public endpoint slug and is
// present only on write (API) queries — dashboards have no stored name; their
// URL slug is derived from `title`.
export interface Query {
	id: number
	name?: string
	title: string
	description: string
	kind: QueryKind
	databaseId?: number
	sql?: string
	params?: QueryParam[]
	hasApiKey?: boolean
	createdAt: string
	updatedAt: string
}

export interface RunResult {
	columns: string[]
	rows: unknown[][]
}

// One table's reconstructed CREATE TABLE statement, served by
// POST /api/databases/schema.
export interface SchemaTable {
	schema: string
	name: string
	ddl: string
}
