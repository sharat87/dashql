package server

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// BindParam is one bind parameter in a query template: the name of a
// $placeholder in the SQL. There is no type, no required, no default — a
// param is nothing but a placeholder name, and the set of params is always
// exactly the set of $placeholders in the SQL (see paramsFromSQL). Nobody
// authors, sets, or stores a param list; the SQL is the sole authority.
type BindParam struct {
	Name string `json:"name"`
}

const queryNamePattern = `^[a-z0-9][a-z0-9_-]*$`

var apiKeyHeader = "Authorization"

// --- helpers ---------------------------------------------------------------

func apiKeyHash(key string) string {
	h := sha256.Sum256([]byte(key))
	return hex.EncodeToString(h[:])
}

func newApiKey() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// hashEqual is a constant-time comparison of two sha256 hex strings.
func hashEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := range a {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}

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
// SQL must be a write statement (INSERT/UPDATE/DELETE).
func validateApiSpec(a *Api) error {
	a.Name = strings.TrimSpace(a.Name)
	if !regexp.MustCompile(queryNamePattern).MatchString(a.Name) {
		return fmt.Errorf("name must match ^[a-z0-9][a-z0-9_-]*$")
	}
	if err := validateBoundSQL(a.Title, a.SQL, a.DatabaseID); err != nil {
		return err
	}
	if !isWriteStatement(a.SQL) {
		return fmt.Errorf("api SQL must be an INSERT, UPDATE, or DELETE")
	}
	return nil
}

// validateDashboardSpec validates the request shape for create/update of a
// dashboard before touching the DB. It returns a cleaned spec or a validation
// error. Dashboards have no `name`; their SQL must not be a write — the true
// guarantee that a dashboard can never mutate or lock rows is the read-only
// transaction it always runs in, which refuses any write/row-locking statement
// (including a data-modifying CTE or `SELECT ... FOR UPDATE`) with a clear
// runtime error even if one slips past this first-keyword check.
func validateDashboardSpec(d *Dashboard) error {
	if err := validateBoundSQL(d.Title, d.SQL, d.DatabaseID); err != nil {
		return err
	}
	if isWriteStatement(d.SQL) {
		return fmt.Errorf("dashboard SQL must not write to the database (SELECT only)")
	}
	return nil
}

// validateBoundSQL validates the parts dashboards and APIs share: a non-empty
// title, a non-empty SQL body, and a required database. It deliberately does
// NOT validate a bind-param spec: params are a pure function of the SQL's
// $placeholders (see paramsFromSQL), so there is no client-authored list to
// check. Inferred names are valid identifiers by construction, so no
// param-level validation is needed here.
func validateBoundSQL(title, sql string, databaseID *int64) error {
	title = strings.TrimSpace(title)
	if title == "" {
		return fmt.Errorf("title is required")
	}
	if strings.TrimSpace(sql) == "" {
		return fmt.Errorf("sql is required")
	}
	if databaseID == nil || *databaseID <= 0 {
		return fmt.Errorf("a database is required")
	}
	return nil
}

// isWriteStatement does a very light, first-keyword check. It is a
// guardrail, not a security boundary — params are always bound via pgx args.
func isWriteStatement(sql string) bool {
	s := strings.ToUpper(strings.TrimSpace(sql))
	first := strings.Fields(s)[0]
	switch first {
	case "INSERT", "UPDATE", "DELETE":
		return true
	}
	return false
}

// --- param binding ---------------------------------------------------------

// bindParams returns the map of provided param values, keyed by name. Only
// declared params (names present in `spec`, i.e. the SQL's $placeholders) are
// bound; a param the client omits is left unbound, which buildBoundSQL renders
// as SQL NULL — so an optional filter is `WHERE ($p IS NULL OR col = $p)`.
//
// Every value is stringified: params carry no type, so Postgres is the only
// coercer (it casts the bound text to the column's type at bind time). There
// is no "required" (a NOT NULL column enforces that at run time) and no
// "default" (use COALESCE in the SQL if you need one).
func bindParams(spec []BindParam, in map[string]any) map[string]any {
	out := map[string]any{}
	for _, p := range spec {
		raw, present := in[p.Name]
		if !present || raw == nil {
			continue
		}
		out[p.Name] = fmt.Sprint(raw)
	}
	return out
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
	re := regexp.MustCompile(`\$([A-Za-z_][A-Za-z0-9_]*)`)
	for _, m := range re.FindAllStringSubmatch(sql, -1) {
		name := m[1]
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return names
}

// paramsFromSQL is the sole way a query's params are derived: one BindParam
// per $placeholder in the SQL, in first-seen order, deduped. There is no
// metadata to preserve across edits (a param is just a name), so this is a
// pure function of the SQL — the manual create/update endpoints, the
// pre-save verify check, and the agent's SQL-editing tools all call it, so a
// query's params are always exactly its placeholders. The frontend mirrors it
// for live display.
func paramsFromSQL(sql string) []BindParam {
	names := parseParamNames(sql)
	out := make([]BindParam, len(names))
	for i, n := range names {
		out[i] = BindParam{Name: n}
	}
	return out
}

// orderOf returns the declared param names in schema order, so buildBoundSQL
// can assign stable pgx placeholders $1,$2,...
func orderOf(spec []BindParam) []string {
	names := make([]string, 0, len(spec))
	for _, p := range spec {
		names = append(names, p.Name)
	}
	return names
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
	for i := 0; i < len(tpl); i++ {
		c := tpl[i]
		if c == '$' {
			j := i + 1
			start := j
			for j < len(tpl) && isIdentChar(tpl[j]) {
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
