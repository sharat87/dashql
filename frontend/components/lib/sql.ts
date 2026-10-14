import { format as formatSQL } from "sql-formatter"

// Formatting + syntax highlighting for SQL shown to the user (e.g. the exact
// query in the agent's approval card). The repo has no SQL editor, so this is
// a read-only view: format the query with sql-formatter (Postgres dialect,
// since dashboards run Postgres) and tokenize it into a few adaptive classes.
//
// Everything here is pure over the input string and returns plain HTML. The
// highlighter escapes every character that originates from the input, so the
// only tags in the output are the ones we emit ourselves — no need for a
// sanitizer, and untrusted SQL (from the agent LLM) never reaches the DOM as
// markup.

// formatSql pretty-prints a SQL query. sql-formatter throws on input it can't
// parse; an approval card must never fail to render because the query is
// unruly, so a formatting error falls back to the raw SQL.
function formatSql(sql: string): string {
	try {
		return formatSQL(sql, { language: "postgresql" })
	} catch {
		return sql
	}
}

// Postgres + common SQL keywords and bare type names worth coloring.
const KEYWORDS = new Set(
	(
		"SELECT FROM WHERE AND OR NOT IN LIKE ILIKE BETWEEN IS NULL TRUE FALSE CASE WHEN THEN ELSE END " +
		"JOIN INNER LEFT RIGHT FULL OUTER CROSS ON USING AS ORDER BY GROUP HAVING LIMIT OFFSET FETCH " +
		"DISTINCT ALL UNION INTERSECT EXCEPT ASC DESC NULLS FIRST LAST WITH OVER PARTITION ROW ROWS " +
		"EXISTS ANY SOME CAST COALESCE NULLIF COUNT SUM AVG MIN MAX RETURNING INTO VALUES INSERT " +
		"UPDATE DELETE CREATE TABLE VIEW INDEX ADD ALTER DROP IF TO SET UNIQUE PRIMARY KEY REFERENCES " +
		"INT INTEGER BIGINT SMALLINT INT2 INT4 INT8 TEXT VARCHAR CHAR CHARACTER DATE TIME TIMESTAMP " +
		"TIMESTAMPTZ BOOLEAN BOOL NUMERIC DECIMAL FLOAT DOUBLE REAL SERIAL SMALLSERIAL BIGSERIAL JSON " +
		"JSONB UUID BYTEA ARRAY INTERVAL"
	).split(/\s+/),
)

// escapeHtml makes every source-sourced character inert so only our own <span>
// tags (added below) can be markup. & first, so the rest aren't re-escaped.
export function escapeHtml(s: string): string {
	return s
		.replace(/&/g, "&amp;")
		.replace(/</g, "&lt;")
		.replace(/>/g, "&gt;")
		.replace(/"/g, "&quot;")
}

// SQL token kinds, in the order the scanner tries them. The alternation order
// matters: longer / more specific literals (dollar-quoted, block comments)
// must come before generic matches so they win at a given position. Groups map
// to the destructure in the loop: 1 line-comment, 2 block-comment, 3
// dollar-quoted, 4 double-quoted identifier, 5 single-quoted string, 6 number,
// 7 identifier.
const TOKEN =
	/(--[^\n]*)|(\/\*[\s\S]*?\*\/)|(\$[A-Za-z_][A-Za-z0-9_]*\$[\s\S]*?\$[A-Za-z_][A-Za-z0-9_]*\$|\$\$[\s\S]*?\$\$)|("[^"\n]*(?:""[^"\n]*)*")|('(?:[^']|'')*')|(\d+(?:\.\d+)?)|\b([A-Za-z_][A-Za-z0-9_]*)\b/gs

// highlightSql tokenizes a SQL string into HTML with adaptive token classes:
// kw (keyword/type), str (quoted or dollar-quoted literal), num (number),
// com (line/block comment). Everything else — identifiers, operators,
// punctuation — is left unstyled text. All input is escaped first.
export function highlightSql(sql: string): string {
	let out = ""
	let last = 0
	for (const m of sql.matchAll(TOKEN)) {
		const idx = m.index
		// Text between the last token and this one.
		if (idx > last) out += escapeHtml(sql.slice(last, idx))

		const [
			whole,
			lineCom,
			blockCom,
			dollarStr,
			doubleStr,
			singleStr,
			num,
			ident,
		] = m
		if (lineCom) {
			out += `<span class="sql-com">${escapeHtml(lineCom)}</span>`
		} else if (blockCom) {
			out += `<span class="sql-com">${escapeHtml(blockCom)}</span>`
		} else if (dollarStr) {
			out += `<span class="sql-str">${escapeHtml(dollarStr)}</span>`
		} else if (doubleStr) {
			out += `<span class="sql-str">${escapeHtml(doubleStr)}</span>`
		} else if (singleStr) {
			out += `<span class="sql-str">${escapeHtml(singleStr)}</span>`
		} else if (num) {
			out += `<span class="sql-num">${escapeHtml(num)}</span>`
		} else if (ident) {
			if (KEYWORDS.has(ident.toUpperCase())) {
				out += `<span class="sql-kw">${escapeHtml(ident)}</span>`
			} else {
				out += escapeHtml(ident)
			}
		}
		last = idx + whole.length
	}
	if (last < sql.length) out += escapeHtml(sql.slice(last))
	return out
}

// formatAndHighlightSql formats a query and returns an HTML string ready to
// inject into an approval card's <pre>.
export function formatAndHighlightSql(sql: string): string {
	return highlightSql(formatSql(sql))
}
