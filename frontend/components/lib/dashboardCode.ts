import type { Param } from "../../types"
import { paramsFromSQL } from "./params"

// extractTableSQL pulls the first sqlToTable(...) SQL string from dashboard
// code for live editor UX only (preview param inputs while typing). The server
// remains authoritative: save/run re-evaluate the code in goja.
export function extractTableSQL(code: string): string {
	const patterns = [
		/sqlToTable\s*\(\s*`([\s\S]*?)`\s*\)/,
		/sqlToTable\s*\(\s*"([\s\S]*?)"\s*\)/,
		/sqlToTable\s*\(\s*'([\s\S]*?)'\s*\)/,
	]
	for (const re of patterns) {
		const m = code.match(re)
		if (m) return m[1]
	}
	return ""
}

export function paramsFromDashboardCode(code: string): Param[] {
	const sql = extractTableSQL(code)
	return sql ? paramsFromSQL(sql) : []
}
