// Bind-parameter helpers shared by the dashboard and API forms. These mirror
// internal/server/queryparams.go's parseParamNames / paramsFromSQL exactly: a
// bind placeholder is `$` immediately followed by a valid identifier
// ([A-Za-z_][A-Za-z0-9_]*). Anything else ($1, $, $foo-bar) is not a declared
// param and is left as literal text by the backend, so it is not a name here
// either. Keeping this in lockstep with the server's buildBoundSQL is what
// makes it safe to treat the placeholder set as the declared param set.
import type { Param } from "../../types"

const isIdent = (c: string | undefined) =>
	c !== undefined && /[A-Za-z0-9_]/.test(c)

// maskSQL blanks everything that is not code — '...' strings (E'...' with
// backslash escapes), "..." identifiers, -- comments, nestable /* */ comments
// and $tag$...$tag$ strings — to spaces, so a $name is only found where the
// server's maskSQL (queryparams.go) would find it.
function maskSQL(sql: string): string {
	const out = sql.split("")
	for (let i = 0; i < sql.length; ) {
		const c = sql[i]
		let end = -1
		if (c === "'" || c === '"') {
			const esc =
				c === "'" &&
				(sql[i - 1] === "e" || sql[i - 1] === "E") &&
				!isIdent(sql[i - 2])
			let j = i + 1
			for (; j < sql.length; j++) {
				if (esc && sql[j] === "\\") j++
				else if (sql[j] === c) {
					if (sql[j + 1] === c) j++
					else break
				}
			}
			end = Math.min(j + 1, sql.length)
		} else if (c === "-" && sql[i + 1] === "-") {
			const j = sql.indexOf("\n", i)
			end = j < 0 ? sql.length : j
		} else if (c === "/" && sql[i + 1] === "*") {
			let depth = 1
			let j = i + 2
			for (; j < sql.length && depth > 0; j++) {
				if (sql.startsWith("/*", j)) {
					depth++
					j++
				} else if (sql.startsWith("*/", j)) {
					depth--
					j++
				}
			}
			end = j
		} else if (c === "$" && !isIdent(sql[i - 1])) {
			let j = i + 1
			while (isIdent(sql[j])) j++
			if (sql[j] === "$" && !(j > i + 1 && /[0-9]/.test(sql[i + 1]))) {
				const tag = sql.slice(i, j + 1)
				const k = sql.indexOf(tag, j + 1)
				if (k >= 0) end = k + tag.length
			}
		}
		if (end < 0) {
			i++
			continue
		}
		for (let k = i; k < Math.min(end, sql.length); k++) out[k] = " "
		i = end
	}
	return out.join("")
}

// parseParamNames extracts the bind-param names in a SQL template, in
// first-seen order and deduped.
function parseParamNames(sql: string): string[] {
	const names: string[] = []
	const seen = new Set<string>()
	const code = maskSQL(sql)
	const re = /\$([A-Za-z_][A-Za-z0-9_]*)/g
	for (let m = re.exec(code); m !== null; m = re.exec(code)) {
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
