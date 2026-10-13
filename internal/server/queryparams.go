package server

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// BindParam is one bind parameter in a query template: the name of a
// $placeholder in the SQL, plus the display category of its inferred Postgres
// type. Both are derived, never authored:
//
//   - Name is a pure function of the SQL (parseParamNames), derived at read
//     time. Nobody declares, adds, or removes a param — editing the SQL is the
//     only way to change the set.
//   - Type is inferred from the target database's schema at save time
//     (inferParams: prepare the statement, read the parameter OIDs, map to a
//     coarse category) and cached in the params column. It is a UI hint for
//     the run form's input widget (bool→checkbox, date→picker, number→numeric,
//     text→text) — run correctness never depends on it, since Postgres coerces
//     the bound string at bind time regardless of the cached category.
type BindParam struct {
	Name string `json:"name"`
	Type string `json:"type,omitempty"` // "" (unknown) is treated as "text" by clients
}

// The slug an API is published at: POST /api/q/{name}. Hyphens only — a URL
// path reads as a hyphenated word everywhere else on the web, and offering
// two separators just means half the endpoints pick the other one. Mirrored
// by the CHECK constraint on apis.name (migration 023) and by namePattern in
// the client's ApiForm.
const queryNamePattern = `^[a-z0-9][a-z0-9-]*$`

var apiNameRe = regexp.MustCompile(queryNamePattern)

// --- helpers ---------------------------------------------------------------

func bearerKey(authHeader string) string {
	const prefix = "Bearer "
	if len(authHeader) > len(prefix) && strings.EqualFold(authHeader[:len(prefix)], prefix) {
		return strings.TrimSpace(authHeader[len(prefix):])
	}
	return ""
}

// validateApiSpec validates the request shape for create/update of an API
// before touching the DB. It returns a cleaned spec or a validation error.
// Unlike dashboards, an API also requires a valid public `name` slug and its
// SQL must be a read or a write statement (apiSQLKind).
func validateApiSpec(a *Api) error {
	a.Name = strings.TrimSpace(a.Name)
	if !apiNameRe.MatchString(a.Name) {
		return fmt.Errorf("name must match %s (lowercase, hyphens, no underscores)", queryNamePattern)
	}
	if strings.TrimSpace(a.Title) == "" {
		return fmt.Errorf("title is required")
	}
	if strings.TrimSpace(a.SQL) == "" {
		return fmt.Errorf("sql is required")
	}
	if a.DatabaseID <= 0 {
		return fmt.Errorf("a database is required")
	}
	if apiSQLKind(a.SQL) == "" {
		return fmt.Errorf("%s", apiSQLKindError)
	}
	return nil
}

// validateDashboardSpec validates the request shape for create/update of a
// dashboard before touching the DB. It returns a validation error when the
// authored JS source is empty; the returned table widget (its database title
// and SQL) is validated later by the dashboard runtime and the save.
func validateDashboardSpec(d *Dashboard) error {
	d.Title = strings.TrimSpace(d.Title)
	if d.Title == "" {
		return fmt.Errorf("title is required")
	}
	if strings.TrimSpace(d.Code) == "" {
		return fmt.Errorf("code is required")
	}
	return nil
}

// firstKeyword returns the SQL's first word, upper-cased: the run of letters
// after any leading whitespace ("" when it starts with anything else). It is
// the one first-keyword classifier, behind isWriteStatement and apiSQLKind —
// a guardrail, not a security boundary: params are always bound via pgx args.
func firstKeyword(sql string) string {
	s := strings.TrimLeft(sql, " \t\r\n")
	end := 0
	for end < len(s) && ((s[end] >= 'a' && s[end] <= 'z') || (s[end] >= 'A' && s[end] <= 'Z')) {
		end++
	}
	return strings.ToUpper(s[:end])
}

// isWriteStatement reports whether sql starts with INSERT, UPDATE or DELETE.
func isWriteStatement(sql string) bool {
	switch firstKeyword(sql) {
	case "INSERT", "UPDATE", "DELETE":
		return true
	}
	return false
}

// qParamsJSON is the cached param list as stored in the jsonb `params` column:
// one entry per $placeholder with the name and the inferred display type. The
// names are a denormalized cache of parseParamNames(sql); the authoritative
// set at read time is still derived from the SQL (see joinParamTypes).
type qParamsJSON []BindParam

func (p *qParamsJSON) Scan(v any) error {
	b, ok := v.([]byte)
	if !ok {
		return fmt.Errorf("params: unexpected type %T", v)
	}
	if len(b) == 0 {
		*p = []BindParam{}
		return nil
	}
	return json.Unmarshal(b, p)
}

func (p qParamsJSON) Value() (any, error) {
	return json.Marshal(p)
}

// --- param binding ---------------------------------------------------------

// bindParams returns the map of provided param values, keyed by name. Only
// declared params (`names`: the SQL's $placeholders, parseParamNames) are
// bound; a param the client omits is left unbound, which buildBoundSQL renders
// as SQL NULL — so an optional filter is `WHERE ($p IS NULL OR col = $p)`.
//
// Every value is stringified: params carry no type, so Postgres is the only
// coercer (it casts the bound text to the column's type at bind time). There
// is no "required" (a NOT NULL column enforces that at run time) and no
// "default" (use COALESCE in the SQL if you need one).
func bindParams(names []string, in map[string]any) map[string]any {
	out := map[string]any{}
	for _, name := range names {
		raw, present := in[name]
		if !present || raw == nil {
			continue
		}
		out[name] = fmt.Sprint(raw)
	}
	return out
}

var paramRe = regexp.MustCompile(`\$([A-Za-z_][A-Za-z0-9_]*)`)

// maskSQL returns sql with everything that is not code blanked to spaces,
// byte for byte (so offsets still line up): '...' strings (E'...' with
// backslash escapes), "..." identifiers, -- line comments, nestable /* */
// comments and $tag$...$tag$ dollar-quoted strings. What is left is where a
// $name can be a bind param. An unterminated literal runs to the end, and an
// unmatched $tag$ is not a quote. Mirrored by maskSQL in
// frontend/components/lib/params.ts.
func maskSQL(sql string) string {
	b := []byte(sql)
	for i := 0; i < len(sql); {
		c := sql[i]
		end := -1 // exclusive end of the literal or comment starting at i
		switch {
		case c == '\'' || c == '"':
			esc := c == '\'' && i > 0 && (sql[i-1] == 'e' || sql[i-1] == 'E') && (i < 2 || !isIdentChar(sql[i-2]))
			j := i + 1
			for ; j < len(sql); j++ {
				if esc && sql[j] == '\\' {
					j++
				} else if sql[j] == c {
					if j+1 < len(sql) && sql[j+1] == c { // doubled quote
						j++
						continue
					}
					break
				}
			}
			end = min(j+1, len(sql))
		case c == '-' && i+1 < len(sql) && sql[i+1] == '-':
			end = len(sql)
			if j := strings.IndexByte(sql[i:], '\n'); j >= 0 {
				end = i + j
			}
		case c == '/' && i+1 < len(sql) && sql[i+1] == '*':
			depth, j := 1, i+2
			for ; j < len(sql) && depth > 0; j++ {
				if strings.HasPrefix(sql[j:], "/*") {
					depth++
					j++
				} else if strings.HasPrefix(sql[j:], "*/") {
					depth--
					j++
				}
			}
			end = j
		case c == '$' && (i == 0 || !isIdentChar(sql[i-1])):
			j := i + 1
			for j < len(sql) && isIdentChar(sql[j]) {
				j++
			}
			if j < len(sql) && sql[j] == '$' && !(j > i+1 && sql[i+1] >= '0' && sql[i+1] <= '9') {
				tag := sql[i : j+1]
				if k := strings.Index(sql[j+1:], tag); k >= 0 {
					end = j + 1 + k + len(tag)
				}
			}
		}
		if end < 0 {
			i++
			continue
		}
		for k := i; k < min(end, len(b)); k++ {
			b[k] = ' '
		}
		i = end
	}
	return string(b)
}

// parseParamNames extracts the bind-parameter names declared in a SQL template,
// in first-seen order and deduped. A bind placeholder is `$` immediately
// followed by a valid identifier ([A-Za-z_][A-Za-z0-9_]*); anything else ($1,
// $, $foo-bar) is not a declared param and is left as literal text by
// buildBoundSQL, so it is not a name here either. Keeping this in lockstep with
// buildBoundSQL is what makes it safe to treat the placeholder set as the
// declared param set.
func parseParamNames(sql string) []string {
	var names []string
	seen := map[string]bool{}
	for _, m := range paramRe.FindAllStringSubmatch(maskSQL(sql), -1) {
		name := m[1]
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return names
}

// joinParamTypes is the read-time view: the authoritative param names come
// from the SQL (parseParamNames, pure), and each one's cached type is looked
// up by name from `stored` (the last save's inference). A name with no cached
// entry (a placeholder added since the last save, or never inferred) gets Type
// "" (treated as "text"). So the SET of params is always f(SQL); only the
// TYPE is a cache — exactly the split the rule calls for.
func joinParamTypes(sql string, stored []BindParam) []BindParam {
	typeByName := map[string]string{}
	for _, p := range stored {
		typeByName[p.Name] = p.Type
	}
	names := parseParamNames(sql)
	out := make([]BindParam, len(names))
	for i, n := range names {
		out[i] = BindParam{Name: n, Type: typeByName[n]}
	}
	return out
}

// paramTypeCategory maps a Postgres parameter type OID to the coarse display
// category the run form uses to pick an input widget. It reuses the result-
// column OID constants from dashboards.go (same package): bool→checkbox,
// date→date picker, the integer/float/numeric/money families→numeric input,
// everything else (text, varchar, uuid, timestamps, json, …)→text. A param
// whose OID Postgres couldn't determine (oid 0, e.g. an ambiguous placeholder
// with no type context) falls back to "text".
func paramTypeCategory(oid uint32) string {
	switch oid {
	case pgBoolOID:
		return "bool"
	case pgDateOID:
		return "date"
	case pgInt8OID, pgInt2OID, pgInt4OID, pgOIDOID,
		pgFloat4OID, pgFloat8OID, pgMoneyOID, pgNumericOID:
		return "number"
	default:
		return "text"
	}
}

// positionalSQL rewrites every declared $placeholder in `sql` to a pgx
// positional argument ($1, $2, …) in first-seen order, leaving any other
// $word untouched. It is the shape Postgres's Parse message expects, so
// inferParams can prepare the statement and read back the parameter OIDs.
// (buildBoundSQL with every name present renders each as $N rather than
// NULL; the returned args are unused by Prepare.)
func positionalSQL(sql string, names []string) string {
	binds := map[string]any{}
	for _, n := range names {
		binds[n] = nil // present → renders $N (not NULL)
	}
	out, _ := buildBoundSQL(sql, binds, names)
	return out
}

// inferParams prepares `sql` (with $name rewritten to positional $N) against
// `conn` and returns one BindParam per $placeholder with the display category
// inferred from its parameter OID. Postgres resolves each param's type from
// the SQL context — the column it's compared to, a cast, etc. — so this is
// the server deriving the type, never a human.
//
// The Prepare (Parse + Describe) is also the query's verification: a syntax
// error, a bad column, a missing table all fail here. It runs unconditionally —
// even for a parameterless query — so saving always verifies, whether or not
// the SQL has $placeholders. (A parameterless query prepares its body verbatim,
// since positionalSQL returns it unchanged when there are no names.)
func inferParams(ctx context.Context, conn *pgx.Conn, sql string) ([]BindParam, error) {
	names := parseParamNames(sql)
	sd, err := conn.PgConn().Prepare(ctx, "", positionalSQL(sql, names), nil)
	if err != nil {
		return nil, err
	}
	out := make([]BindParam, len(names))
	for i, n := range names {
		var oid uint32
		if i < len(sd.ParamOIDs) {
			oid = sd.ParamOIDs[i]
		}
		out[i] = BindParam{Name: n, Type: paramTypeCategory(oid)}
	}
	return out, nil
}

// bindSQL binds a SQL template for a run: the values given for its $names
// (bindParams) become positional args, the rest render as NULL
// (buildBoundSQL). It is what every read of user SQL with params goes through.
func bindSQL(tpl string, values map[string]any) (string, []any) {
	names := parseParamNames(tpl)
	return buildBoundSQL(tpl, bindParams(names, values), names)
}

// buildBoundSQL rewrites $name placeholders in `tpl` and returns the query and
// the positional args to run it with.
//
//   - a declared param present in `binds` becomes a pgx positional arg ($1…);
//   - a declared param absent from `binds` (an optional param with no default
//     and not provided) renders as SQL `NULL`, so optional filters use the
//     idiom `WHERE ($p IS NULL OR col = $p)`;
//   - any other $word (not a declared param) is left untouched.
//
// Placeholders are matched on word boundaries so $level_id doesn't collide
// with $level.
func buildBoundSQL(tpl string, binds map[string]any, names []string) (string, []any) {
	declared := make(map[string]bool, len(names))
	for _, n := range names {
		declared[n] = true
	}
	order := make(map[string]int, len(names))
	args := make([]any, 0, len(names))
	for _, n := range names {
		if _, ok := binds[n]; ok {
			args = append(args, binds[n])
			order[n] = len(args)
		}
	}
	if len(names) == 0 {
		return tpl, nil
	}
	var sb strings.Builder
	sb.Grow(len(tpl) + 16)
	code := maskSQL(tpl) // $names are only looked for outside literals and comments
	for i := 0; i < len(tpl); i++ {
		c := tpl[i]
		if c == '$' && code[i] == '$' {
			j := i + 1
			start := j
			for j < len(tpl) && isIdentChar(code[j]) {
				j++
			}
			name := tpl[start:j]
			if declared[name] {
				if n, ok := order[name]; ok {
					sb.WriteString("$")
					sb.WriteString(strconv.Itoa(n))
				} else {
					sb.WriteString("NULL")
				}
				i = j - 1
				continue
			}
		}
		sb.WriteByte(c)
	}
	return sb.String(), args
}

func isIdentChar(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// sortSpec holds one requested sort for a dashboard run: `col` is the 1-based
// ordinal of the result column to sort by, `dir` is "asc" or "desc". Only
// validated values ever reach SQL — the ordinal is an integer, the direction
// is written from a switch, never from the raw request string.
type sortSpec struct {
	Col int    `json:"col"`
	Dir string `json:"dir"`
}

// validate checks what is knowable before the query runs; nil (no sort) is
// valid. It deliberately does NOT check col against the result's column
// count — that can't be known until the query runs, so Postgres itself
// errors (`ORDER BY position N is not in select list`) via writeRunErr.
func (s *sortSpec) validate() error {
	if s == nil {
		return nil
	}
	if s.Dir != "asc" && s.Dir != "desc" {
		return fmt.Errorf("sort.dir must be \"asc\" or \"desc\"")
	}
	if s.Col < 1 {
		return fmt.Errorf("sort.col must be >= 1")
	}
	return nil
}

// wrapForPage wraps a bound dashboard SELECT as a derived table and appends
// ORDER BY (by ordinal, optional) + LIMIT/OFFSET (bound as the next two
// positional args after `nargs`). It returns the SQL and the two extra args
// to append. The bound LIMIT is `limit+1`: the caller reads at most `limit`
// rows and treats the presence of one more as "there is a next page". Sorting by column ordinal sidesteps duplicate/unnamed/quoted
// column names, and nothing user-controlled is spliced into SQL as a string —
// the ordinal is a validated integer, the direction comes from a switch, and
// LIMIT/OFFSET are bound params.
//
// Any single SELECT (CTEs, UNION, DISTINCT ON, window functions, an inner
// ORDER BY / LIMIT) is legal inside a derived table in Postgres, so no SQL
// parsing is needed — only trailing whitespace and at most one trailing `;`
// are stripped from the body before wrapping.
func wrapForPage(sql string, nargs int, sort *sortSpec, limit, offset int) (string, []any) {
	sql = strings.TrimRight(sql, " \t\r\n")
	sql = strings.TrimSuffix(sql, ";")
	sql = strings.TrimRight(sql, " \t\r\n")

	var sb strings.Builder
	sb.WriteString("SELECT * FROM (\n")
	sb.WriteString(sql)
	sb.WriteString("\n) AS q")
	if sort != nil {
		switch sort.Dir {
		case "desc":
			sb.WriteString(" ORDER BY ")
			sb.WriteString(strconv.Itoa(sort.Col))
			sb.WriteString(" DESC")
		default: // "asc"
			sb.WriteString(" ORDER BY ")
			sb.WriteString(strconv.Itoa(sort.Col))
			sb.WriteString(" ASC")
		}
	}
	sb.WriteString(" LIMIT $")
	sb.WriteString(strconv.Itoa(nargs + 1))
	sb.WriteString(" OFFSET $")
	sb.WriteString(strconv.Itoa(nargs + 2))
	return sb.String(), []any{limit + 1, offset}
}

// wrapForCount wraps a bound dashboard SELECT (the same inner derived table
// wrapForPage uses) as a bounded COUNT(*): it counts at most cap+1 rows and
// then stops, returning the SQL and the one extra arg to append. The caller
// reads the count and, when it comes back as cap+1, treats the total as "at
// least cap" ("500+") rather than spending a full COUNT(*) over the whole
// result set. No ORDER BY is applied — the count is order-independent — and
// the inner SQL keeps the same named bind args, so the extra LIMIT is bound
// as the next positional arg after `nargs`.
func wrapForCount(sql string, nargs, cap int) (string, []any) {
	var sb strings.Builder
	sb.WriteString("SELECT COUNT(*) FROM (SELECT 1 FROM (\n")
	sb.WriteString(sql)
	sb.WriteString("\n) AS q LIMIT $")
	sb.WriteString(strconv.Itoa(nargs + 1))
	sb.WriteString(") AS c")
	return sb.String(), []any{cap + 1}
}
