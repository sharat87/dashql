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

// `sql` and `params` are present only in single-fetch (GET /api/queries/:id)
// responses; list items omit them.
export interface Query {
	id: number
	name: string
	title: string
	description: string
	kind: QueryKind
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
