// Bind-parameter helpers shared by the dashboard and API forms. These mirror
// internal/server/queryparams.go's parseParamNames / mergeParams exactly: a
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

// mergeParams recomputes the declared params from a SQL body, preserving the
// per-param metadata (type / required / default) of params that survive across
// edits by name. New placeholders start as optional text params; placeholders
// that disappear from the SQL are dropped. The returned list is always exactly
// the placeholder set — there is no way to add or delete a param by hand.
export function mergeParams(sql: string, existing: Param[]): Param[] {
	const byName = new Map(existing.map((p) => [p.name, p]))
	return parseParamNames(sql).map((name) => {
		const prev = byName.get(name)
		if (prev) return prev
		return { name, type: "text", required: false, default: "" }
	})
}

// paramMeta renders a param's non-default metadata as a muted "type · required
// · default: X" summary for read-only display. Returns "" when the param is all
// defaults, so callers can omit the annotation entirely.
export function paramMeta(p: Param): string {
	const bits: string[] = []
	if (p.type && p.type !== "text") bits.push(p.type)
	if (p.required) bits.push("required")
	if (p.default) bits.push(`default: ${p.default}`)
	return bits.join(" · ")
}
