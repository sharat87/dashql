package server

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// BindParam is one declared bind parameter in a query template. `name` is
// the $placeholder in the SQL; `type` is text|number|bool|date. Shared by
// dashboards and APIs (both carry a bind-param spec).
type BindParam struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
	Default  string `json:"default,omitempty"`
	Label    string `json:"label,omitempty"`
}

var paramTypes = map[string]bool{"text": true, "number": true, "bool": true, "date": true}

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
// NOT validate a bind-param spec: the param set is inferred from the SQL's
// $placeholders (see mergeParams), so there is no client-authored list to
// check. Inferred names are valid identifiers by construction and new params
// default to type "text", so no param-level validation is needed here.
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

// qParamsJSON is the bind-param spec as stored in a jsonb column.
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

// bindParams validates the incoming params map against the declared schema and
// returns a map from param name to Go value. Only declared params are bound
// (extra client params are ignored).
//
//   - a required param that is missing fails loudly;
//   - an optional param that is missing uses its default when one is set;
//   - an optional param that is missing and has no default is left unbound —
//     buildBoundSQL renders it as SQL NULL, so templates express "optional
//     filter" with the idiom `WHERE ($p IS NULL OR col = $p)`.
func bindParams(spec []BindParam, in map[string]any) (map[string]any, error) {
	out := map[string]any{}
	for _, p := range spec {
		raw, present := in[p.Name]
		if !present || raw == nil {
			if p.Required {
				return nil, fmt.Errorf("missing required param %q", p.Name)
			}
			if p.Default != "" {
				out[p.Name] = rawDefault(p.Type, p.Default)
			}
			continue
		}
		v, err := convertParam(raw, p.Type, p.Name)
		if err != nil {
			return nil, err
		}
		out[p.Name] = v
	}
	return out, nil
}

// bindParamsLoose is like bindParams but for pre-save verification: a declared
// param that isn't provided (even a "required" one) is left unbound so
// buildBoundSQL renders it as NULL, letting the query execute for a structural
// check without the author having to fill in every required value first.
// Provided params are still type-checked, so a bad value fails loud here too.
func bindParamsLoose(spec []BindParam, in map[string]any) (map[string]any, error) {
	out := map[string]any{}
	for _, p := range spec {
		raw, present := in[p.Name]
		if !present || raw == nil {
			if p.Default != "" {
				out[p.Name] = rawDefault(p.Type, p.Default)
			}
			continue
		}
		v, err := convertParam(raw, p.Type, p.Name)
		if err != nil {
			return nil, err
		}
		out[p.Name] = v
	}
	return out, nil
}

// rawDefault converts a declared string default to the typed Go value.
func rawDefault(typ, def string) any {
	switch typ {
	case "number":
		if f, err := strconv.ParseFloat(def, 64); err == nil {
			return f
		}
	case "bool":
		if b, err := strconv.ParseBool(def); err == nil {
			return b
		}
	}
	return def
}

func convertParam(raw any, typ, name string) (any, error) {
	switch typ {
	case "text", "":
		return fmt.Sprint(raw), nil
	case "number":
		switch v := raw.(type) {
		case float64:
			return v, nil
		case string:
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return nil, fmt.Errorf("param %q: %q is not a number", name, v)
			}
			return f, nil
		default:
			return nil, fmt.Errorf("param %q: not a number", name)
		}
	case "bool":
		switch v := raw.(type) {
		case bool:
			return v, nil
		case string:
			b, err := strconv.ParseBool(v)
			if err != nil {
				return nil, fmt.Errorf("param %q: %q is not a bool", name, v)
			}
			return b, nil
		default:
			return nil, fmt.Errorf("param %q: not a bool", name)
		}
	case "date":
		s := fmt.Sprint(raw)
		if _, err := time.Parse("2006-01-02", s); err != nil {
			return nil, fmt.Errorf("param %q: %q is not a date (YYYY-MM-DD)", name, s)
		}
		return s, nil
	default:
		return nil, fmt.Errorf("param %q: unknown type %q", name, typ)
	}
}

// parseParamNames extracts the bind-parameter names declared in a SQL template,
// in first-seen order and deduped. A bind placeholder is `$` immediately
// followed by a valid identifier ([A-Za-z_][A-Za-z0-9_]*); anything else ($1,
// $, $foo-bar) is not a declared param and is left as literal text by
// buildBoundSQL, so it is not a name here either. Keeping this in lockstep with
// buildBoundSQL is what makes it safe to treat the placeholder set as the
// declared param set.
//
// This is the single source of truth for "which params does this query have":
// the manual create/update endpoints, the pre-save verify check, and the
// agent's SQL-editing tools all derive the param set from here, so a query's
// params are always exactly its placeholders — never a hand-authored list.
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

// mergeParams recomputes the declared params from a SQL body, preserving the
// per-param metadata (type / required / default) of params that survive across
// edits by name. New placeholders start as optional text params; placeholders
// that disappear from the SQL are dropped. The returned set is always exactly
// the placeholder set — there is no way to add or delete a param by hand. The
// `existing` set is the stored row's params for the create/update endpoints
// and the working dashboard's params for the agent's tools; the frontend
// mirrors this for live display.
func mergeParams(sql string, existing []BindParam) []BindParam {
	byName := map[string]BindParam{}
	for _, p := range existing {
		byName[p.Name] = p
	}
	names := parseParamNames(sql)
	out := make([]BindParam, 0, len(names))
	for _, name := range names {
		if prev, ok := byName[name]; ok {
			out = append(out, prev)
		} else {
			out = append(out, BindParam{Name: name, Type: "text"})
		}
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
