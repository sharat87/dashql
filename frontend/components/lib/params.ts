// Bind-parameter helpers shared by the dashboard and API forms. These mirror
// internal/server/queryparams.go's parseParamNames / paramsFromSQL exactly: a
// bind placeholder is `$` immediately followed by a valid identifier
// ([A-Za-z_][A-Za-z0-9_]*). Anything else ($1, $, $foo-bar) is not a declared
// param and is left as literal text by the backend, so it is not a name here
// either. Keeping this in lockstep with the server's buildBoundSQL is what
// makes it safe to treat the placeholder set as the declared param set.
import type { Param } from "../../types"

// parseParamNames extracts the bind-param names in a SQL template, in
// first-seen order and deduped.
export function parseParamNames(sql: string): string[] {
	const names: string[] = []
	const seen = new Set<string>()
	const re = /\$([A-Za-z_][A-Za-z0-9_]*)/g
	for (let m = re.exec(sql); m !== null; m = re.exec(sql)) {
		const name = m[1]
		if (!seen.has(name)) {
			seen.add(name)
			names.push(name)
		}
	}
	return names
}

// paramsFromSQL is the sole way a query's params are derived: one Param per
// $placeholder in the SQL, in first-seen order, deduped. There is no metadata
// to preserve across edits (a param is just a name), so this is a pure
// function of the SQL — the server derives params the same way, so what the
// form shows always matches what the server will bind.
export function paramsFromSQL(sql: string): Param[] {
	return parseParamNames(sql).map((name) => ({ name }))
}
