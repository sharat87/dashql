// TypeScript mirrors of the JSON shapes served under /api. Keep these in
// sync with internal/server/*.go — see AGENTS.md for the authoritative source.

export interface User {
	id: number
	email: string
}
