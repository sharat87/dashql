package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// QueryParam is one declared bind parameter in a query template. `name` is
// the $placeholder in the SQL; `type` is text|number|bool|date.
type QueryParam struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
	Default  string `json:"default,omitempty"`
	Label    string `json:"label,omitempty"`
}

// Query is the persistence/public shape. ApiKey is never stored or returned
// (it is plaintext only in create/regenerate responses).
type Query struct {
	ID int64 `json:"id"`
	// Name is the public endpoint slug, present only for write (API) queries.
	// Dashboards (select) have no name — their URL slug is derived from title
	// and routing uses the numeric id, not a stored slug.
	Name        string       `json:"name,omitempty"`
	Title       string       `json:"title"`
	Description string       `json:"description"`
	Kind        string       `json:"kind"`
	DatabaseID  *int64       `json:"databaseId,omitempty"`
	SQL         string       `json:"sql,omitempty"` // only in single-query responses
	Params      []QueryParam `json:"params,omitempty"`
	HasApiKey   bool         `json:"hasApiKey,omitempty"`
	CreatedAt   time.Time    `json:"createdAt"`
	UpdatedAt   time.Time    `json:"updatedAt"`
}

// queryListRow is the lightweight row shape used by list queries (no SQL body).
type queryListRow struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name,omitempty"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Kind        string    `json:"kind"`
	DatabaseID  *int64    `json:"databaseId,omitempty"`
	HasApiKey   bool      `json:"hasApiKey,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

var paramTypes = map[string]bool{"text": true, "number": true, "bool": true, "date": true}

const queryNamePattern = `^[a-z0-9][a-z0-9_-]*$`

var apiKeyHeader = "Authorization"

// --- helpers ---------------------------------------------------------------

func apiKeyHash(key string) string {
	h := sha256.Sum256([]byte(key))
	return hex.EncodeToString(h[:])
}

// nameOrEmpty copies a nullable `name` column (NULL for dashboards) into a
// plain string. pgx refuses to scan NULL into a *string destination, so query
// rows must read the column through a *string and coalesce here.
func nameOrEmpty(name *string) string {
	if name == nil {
		return ""
	}
	return *name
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

// validateQuerySpec validates the request shape for create/update before
// touching the DB. It returns a cleaned spec or a validation error.
func validateQuerySpec(q *Query) error {
	q.Name = strings.TrimSpace(q.Name)
	q.Title = strings.TrimSpace(q.Title)
	q.Kind = strings.TrimSpace(q.Kind)

	if q.Kind != "select" && q.Kind != "write" {
		return fmt.Errorf("kind must be 'select' or 'write'")
	}
	// Only write queries carry a public name (the API endpoint slug); select
	// (dashboard) queries have no stored name — their URL slug is derived from
	// the title and the numeric id is the key.
	if q.Kind == "write" && !regexp.MustCompile(queryNamePattern).MatchString(q.Name) {
		return fmt.Errorf("name must match ^[a-z0-9][a-z0-9_-]*$")
	}
	if q.Title == "" {
		return fmt.Errorf("title is required")
	}
	if strings.TrimSpace(q.SQL) == "" {
		return fmt.Errorf("sql is required")
	}
	if q.Kind == "write" && !isWriteStatement(q.SQL) {
		return fmt.Errorf("write queries must be an INSERT, UPDATE, or DELETE")
	}
	if q.DatabaseID == nil || *q.DatabaseID <= 0 {
		return fmt.Errorf("a database is required")
	}

	seen := map[string]bool{}
	for i := range q.Params {
		p := &q.Params[i]
		p.Name = strings.TrimSpace(p.Name)
		if p.Name == "" {
			return fmt.Errorf("param %d: name is required", i)
		}
		if !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(p.Name) {
			return fmt.Errorf("param %q: name must be a valid identifier", p.Name)
		}
		if seen[p.Name] {
			return fmt.Errorf("duplicate param %q", p.Name)
		}
		seen[p.Name] = true
		if !paramTypes[p.Type] {
			return fmt.Errorf("param %q: type must be text, number, bool, or date (got %q)", p.Name, p.Type)
		}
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

// --- persistence -----------------------------------------------------------

func (s *Server) fetchQuery(ctx context.Context, id int64) (*Query, error) {
	var q Query
	var params qParamsJSON
	var name *string
	err := s.db.QueryRow(ctx, `
		SELECT id, name, title, description, kind, sql, params, database_id,
		       (api_key_hash IS NOT NULL AND api_key_hash <> '') AS has_api_key,
		       created_at, updated_at
		FROM queries WHERE id = $1
	`, id).Scan(
		&q.ID, &name, &q.Title, &q.Description, &q.Kind, &q.SQL,
		&params, &q.DatabaseID, &q.HasApiKey, &q.CreatedAt, &q.UpdatedAt,
	)
	q.Name = nameOrEmpty(name)
	q.Params = []QueryParam(params)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	return &q, nil
}

func (s *Server) fetchQueryByName(ctx context.Context, name string) (*Query, error) {
	var q Query
	var params qParamsJSON
	// The name we query by is always non-null for write queries (the only
	// kind that has one), so scan it directly into the struct string.
	err := s.db.QueryRow(ctx, `
		SELECT id, name, title, description, kind, sql, params, database_id,
		       (api_key_hash IS NOT NULL AND api_key_hash <> '') AS has_api_key,
		       created_at, updated_at
		FROM queries WHERE name = $1
	`, name).Scan(
		&q.ID, &q.Name, &q.Title, &q.Description, &q.Kind, &q.SQL,
		&params, &q.DatabaseID, &q.HasApiKey, &q.CreatedAt, &q.UpdatedAt,
	)
	q.Params = []QueryParam(params)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	return &q, nil
}

type qParamsJSON []QueryParam

func (p *qParamsJSON) Scan(v any) error {
	b, ok := v.([]byte)
	if !ok {
		return fmt.Errorf("params: unexpected type %T", v)
	}
	if len(b) == 0 {
		*p = []QueryParam{}
		return nil
	}
	return json.Unmarshal(b, p)
}

func (p qParamsJSON) Value() (any, error) {
	return json.Marshal(p)
}

// --- admin handlers --------------------------------------------------------

// routeQueries handles /api/queries (the collection).
func (s *Server) routeQueries(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.listQueries(w, r)
	case http.MethodPost:
		s.createQuery(w, r)
	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

// routeQueryDetail handles /api/queries/{id} plus its sub-resource actions
// (run, regenerate-key). Sub-paths are matched by suffix.
func (s *Server) routeQueryDetail(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/run") && r.Method == http.MethodPost:
		s.runQuery(w, r)
	case strings.HasSuffix(r.URL.Path, "/regenerate-key") && r.Method == http.MethodPost:
		s.regenerateKey(w, r)
	default:
		switch r.Method {
		case http.MethodGet:
			s.getQuery(w, r)
		case http.MethodPut:
			s.updateQuery(w, r)
		case http.MethodDelete:
			s.deleteQuery(w, r)
		default:
			http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		}
	}
}

// listQueries handles GET /api/queries. An optional ?kind=select|write filter
// narrows the result (used by the APIs page and the dashboard sidebar).
func (s *Server) listQueries(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("kind")
	if kind != "" && kind != "select" && kind != "write" {
		http.Error(w, `{"error":"kind must be 'select' or 'write'"}`, http.StatusBadRequest)
		return
	}
	base := `SELECT id, name, title, description, kind, database_id,
		(api_key_hash IS NOT NULL AND api_key_hash <> '') AS has_api_key,
		created_at, updated_at
		FROM queries`
	var (
		rows pgx.Rows
		err  error
	)
	if kind == "" {
		rows, err = s.db.Query(r.Context(), base+` ORDER BY title`)
	} else {
		rows, err = s.db.Query(r.Context(), base+` WHERE kind = $1 ORDER BY title`, kind)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rows.Close()

	list := []queryListRow{}
	for rows.Next() {
		var q queryListRow
		var name *string
		if err := rows.Scan(&q.ID, &name, &q.Title, &q.Description, &q.Kind, &q.DatabaseID, &q.HasApiKey, &q.CreatedAt, &q.UpdatedAt); err != nil {
			writeErr(w, err)
			return
		}
		q.Name = nameOrEmpty(name)
		list = append(list, q)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"queries": list})
}

// createQuery handles POST /api/queries. For write queries it returns the
// one-time plaintext API key in the response.
func (s *Server) createQuery(w http.ResponseWriter, r *http.Request) {
	var q Query
	if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if err := validateQuerySpec(&q); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}

	var apiKeyPlain string
	var keyHash *string
	if q.Kind == "write" {
		key, err := newApiKey()
		if err != nil {
			writeErr(w, err)
			return
		}
		apiKeyPlain = key
		h := apiKeyHash(key)
		keyHash = &h
	}

	// Dashboards have no stored name (NULL); only write queries get a public
	// endpoint slug. Passing a *string keeps the column NULL for select.
	var name *string
	if q.Kind == "write" {
		name = &q.Name
	}
	q.Name = "" // the response omits name for select via omitempty

	err := s.db.QueryRow(r.Context(), `
		INSERT INTO queries (name, title, description, kind, sql, params, database_id, api_key_hash)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id, created_at, updated_at
	`, name, q.Title, q.Description, q.Kind, q.SQL, qParamsJSON(q.Params),
		q.DatabaseID, keyHash,
	).Scan(&q.ID, &q.CreatedAt, &q.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			http.Error(w, `{"error":"a query with this name already exists"}`, http.StatusConflict)
			return
		}
		writeErr(w, err)
		return
	}

	resp := map[string]any{"query": q, "created": true}
	if q.Kind == "write" {
		resp["apiKey"] = apiKeyPlain
		q.HasApiKey = true
	}
	writeJSON(w, http.StatusOK, resp)
}

// getQuery handles GET /api/queries/{id}.
func (s *Server) getQuery(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/queries/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	q, err := s.fetchQuery(r.Context(), id)
	if err != nil {
		handleQueryErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"query": q})
}

// updateQuery handles PUT /api/queries/{id}.
func (s *Server) updateQuery(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/queries/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	q, err := s.fetchQuery(r.Context(), id)
	if err != nil {
		handleQueryErr(w, err)
		return
	}
	var in Query
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	// The template/schema edits; the API key (if any) is unchanged on edit.
	in.Name = q.Name
	in.Kind = q.Kind
	if err := validateQuerySpec(&in); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	q.Title = in.Title
	q.Description = in.Description
	q.SQL = in.SQL
	q.Params = in.Params
	q.DatabaseID = in.DatabaseID

	err = s.db.QueryRow(r.Context(), `
		UPDATE queries
		SET title = $1, description = $2, sql = $3, params = $4, database_id = $5
		WHERE id = $6
		RETURNING created_at, updated_at
	`, q.Title, q.Description, q.SQL, qParamsJSON(q.Params), q.DatabaseID, q.ID,
	).Scan(&q.CreatedAt, &q.UpdatedAt)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"query": q})
}

// deleteQuery handles DELETE /api/queries/{id}.
func (s *Server) deleteQuery(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/queries/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	tag, err := s.db.Exec(r.Context(), `DELETE FROM queries WHERE id = $1`, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// regenerateKey handles POST /api/queries/{id}/regenerate-key (write only).
func (s *Server) regenerateKey(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/queries/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	q, err := s.fetchQuery(r.Context(), id)
	if err != nil {
		handleQueryErr(w, err)
		return
	}
	if q.Kind != "write" {
		http.Error(w, `{"error":"only write queries have an API key"}`, http.StatusBadRequest)
		return
	}
	key, err := newApiKey()
	if err != nil {
		writeErr(w, err)
		return
	}
	h := apiKeyHash(key)
	if _, err := s.db.Exec(r.Context(),
		`UPDATE queries SET api_key_hash = $1 WHERE id = $2`, h, id,
	); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"apiKey": key})
}

// runQuery handles POST /api/queries/{id}/run for select (dashboard) queries.
func (s *Server) runQuery(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/queries/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	q, err := s.fetchQuery(r.Context(), id)
	if err != nil {
		handleQueryErr(w, err)
		return
	}
	if q.Kind != "select" {
		http.Error(w, `{"error":"only select queries can be run as dashboards"}`, http.StatusBadRequest)
		return
	}

	var params map[string]any
	if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if params == nil {
		params = map[string]any{}
	}

	binds, err := bindParams(q.Params, params)
	if err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}

	if q.DatabaseID == nil {
		http.Error(w, `{"error":"this query has no database; edit it to choose one"}`, http.StatusBadRequest)
		return
	}
	conn, err := s.connectDatabase(r.Context(), *q.DatabaseID)
	if err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	defer conn.Close(r.Context())

	sql, args := buildBindQuery(q.SQL, binds, orderOf(q.Params))
	rows, err := conn.Query(r.Context(), sql, args...)
	if err != nil {
		writeRunErr(w, err)
		return
	}
	defer rows.Close()

	cols := rows.FieldDescriptions()
	columnNames := make([]string, len(cols))
	for i, c := range cols {
		columnNames[i] = string(c.Name)
	}

	out := [][]any{}
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			writeRunErr(w, err)
			return
		}
		out = append(out, vals)
	}
	if err := rows.Err(); err != nil {
		writeRunErr(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"columns": columnNames,
		"rows":    out,
	})
}

// --- public write API ------------------------------------------------------

// servePublicQuery handles POST /api/q/{name} — the API-key-protected write
// endpoint consumed by external apps. Auth is the Bearer API key in the
// Authorization header. A select query's name returns 404 even with a key.
func (s *Server) servePublicQuery(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/api/q/")
	if name == "" || !regexp.MustCompile(queryNamePattern).MatchString(name) {
		http.NotFound(w, r)
		return
	}
	q, err := s.fetchQueryByName(r.Context(), name)
	if err != nil {
		handleQueryErr(w, err)
		return
	}
	if q.Kind != "write" {
		http.NotFound(w, r)
		return
	}

	key := bearerKey(r.Header.Get(apiKeyHeader))
	if key == "" {
		http.Error(w, `{"error":"missing API key"}`, http.StatusUnauthorized)
		return
	}
	var storedHash string
	err = s.db.QueryRow(r.Context(),
		`SELECT api_key_hash FROM queries WHERE id = $1`, q.ID,
	).Scan(&storedHash)
	if err != nil {
		writeErr(w, err)
		return
	}
	if storedHash == "" || !hashEqual(apiKeyHash(key), storedHash) {
		http.Error(w, `{"error":"invalid API key"}`, http.StatusUnauthorized)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	var params map[string]any
	if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if params == nil {
		params = map[string]any{}
	}
	binds, err := bindParams(q.Params, params)
	if err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if q.DatabaseID == nil {
		http.Error(w, `{"error":"this query has no database"}`, http.StatusBadRequest)
		return
	}
	conn, err := s.connectDatabase(r.Context(), *q.DatabaseID)
	if err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	defer conn.Close(r.Context())
	sql, args := buildBindQuery(q.SQL, binds, orderOf(q.Params))
	tag, err := conn.Exec(r.Context(), sql, args...)
	if err != nil {
		writeRunErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"rowsAffected": tag.RowsAffected(),
	})
}

func bearerKey(authHeader string) string {
	const prefix = "Bearer "
	if len(authHeader) > len(prefix) && strings.EqualFold(authHeader[:len(prefix)], prefix) {
		return strings.TrimSpace(authHeader[len(prefix):])
	}
	return ""
}

// --- param binding ---------------------------------------------------------

// bindParams validates the incoming params map against the declared schema and
// returns a map from param name to Go value. Only declared params are bound
// (extra client params are ignored).
//
//   - a required param that is missing fails loudly;
//   - an optional param that is missing uses its default when one is set;
//   - an optional param that is missing and has no default is left unbound —
//     buildBindQuery renders it as SQL NULL, so templates express "optional
//     filter" with the idiom `WHERE ($p IS NULL OR col = $p)`.
func bindParams(spec []QueryParam, in map[string]any) (map[string]any, error) {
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

// orderOf returns the declared param names in schema order, so buildBindQuery
// can assign stable pgx placeholders $1,$2,...
func orderOf(spec []QueryParam) []string {
	names := make([]string, 0, len(spec))
	for _, p := range spec {
		names = append(names, p.Name)
	}
	return names
}

// buildBindQuery rewrites $name placeholders in `tpl` and returns the query and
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
func buildBindQuery(tpl string, binds map[string]any, names []string) (string, []any) {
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
