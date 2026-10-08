package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Api is one SQL statement exposed publicly at POST /api/q/{name} and guarded
// by a Bearer API key: a write (INSERT/UPDATE/DELETE) answering the rows it
// affected, or a read (SELECT/WITH/VALUES/TABLE, see apiSQLKind) answering
// its rows. The key is stored as issued
// (migration 024) so the API's own page can show it at any time — it is the
// one secret in the schema that is not hashed.
type Api struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	DatabaseID  *int64 `json:"databaseId,omitempty"`
	// DatabaseTitle is the owning database's title, populated on single-api
	// responses so the view page can name the database this endpoint writes to.
	DatabaseTitle string      `json:"databaseTitle,omitempty"`
	ApiKey        string      `json:"apiKey,omitempty"` // only in single-api responses
	SQL           string      `json:"sql,omitempty"`    // only in single-api responses
	Params        []BindParam `json:"params,omitempty"`
	// Kind is "read" or "write", derived from the SQL (apiSQLKind) whenever
	// the row is read — never stored.
	Kind string `json:"kind"`

	// UserID is the owning user. Never serialized — it is internal plumbing so
	// the public API (which has no session user) can connect to the api's
	// database as the api's owner rather than as nobody.
	UserID int64 `json:"-"`
}

// apiListRow is the lightweight row shape used by list queries (no SQL body).
type apiListRow struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	DatabaseID  *int64 `json:"databaseId,omitempty"`
	HasApiKey   bool   `json:"hasApiKey,omitempty"`
	Kind        string `json:"kind"`
}

// --- persistence -----------------------------------------------------------

// fetchApi loads an api row, scoped to the owning user. A row that exists but
// belongs to another user is indistinguishable from a missing one (errNotFound).
func (s *Server) fetchApi(ctx context.Context, userID, id int64) (*Api, error) {
	var a Api
	var stored qParamsJSON
	err := s.db.QueryRow(ctx, `
		SELECT id, name, title, description, sql, params, database_id,
		       COALESCE(api_key, ''),
		       user_id
		FROM apis WHERE id = $1 AND user_id = $2
	`, id, userID).Scan(
		&a.ID, &a.Name, &a.Title, &a.Description, &a.SQL,
		&stored, &a.DatabaseID, &a.ApiKey, &a.UserID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	// Names are pure f(SQL); types are the cached inference joined by name.
	a.Params = joinParamTypes(a.SQL, []BindParam(stored))
	a.Kind = apiSQLKind(a.SQL)
	return &a, nil
}

// fetchApiByKey is the unscoped public lookup by API key — the public write
// API (/api/q/{name}) is authorized by its Bearer key, not a session, so the
// key is the identity and the row is found by it regardless of owner. It
// returns the owner's user_id so the caller can connect to the api's database
// as that owner. Keys are 256-bit random, so one matches at most one row in
// practice; an empty key never matches (a row without one is unreachable,
// and the query refuses it anyway).
func (s *Server) fetchApiByKey(ctx context.Context, key string) (*Api, error) {
	var a Api
	var stored qParamsJSON
	err := s.db.QueryRow(ctx, `
		SELECT id, name, title, description, sql, params, database_id,
		       COALESCE(api_key, ''),
		       user_id
		FROM apis WHERE api_key = $1 AND api_key <> ''
		ORDER BY id LIMIT 1
	`, key).Scan(
		&a.ID, &a.Name, &a.Title, &a.Description, &a.SQL,
		&stored, &a.DatabaseID, &a.ApiKey, &a.UserID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	// Names are pure f(SQL); types are the cached inference joined by name.
	a.Params = joinParamTypes(a.SQL, []BindParam(stored))
	a.Kind = apiSQLKind(a.SQL)
	return &a, nil
}

// --- admin handlers --------------------------------------------------------

// routeApis handles /api/apis (the collection).
func (s *Server) routeApis(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.listApis(w, r)
	case http.MethodPost:
		s.createApi(w, r)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// routeApiDetail handles /api/apis/{id} plus its sub-resource
// (regenerate-key). Sub-paths are matched by suffix.
func (s *Server) routeApiDetail(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/regenerate-key") && r.Method == http.MethodPost:
		s.regenerateApiKey(w, r)
	case strings.HasSuffix(r.URL.Path, "/calls") && r.Method == http.MethodGet:
		s.listApiCallsHandler(w, r)
	default:
		switch r.Method {
		case http.MethodGet:
			s.getApi(w, r)
		case http.MethodPut:
			s.updateApi(w, r)
		case http.MethodDelete:
			s.deleteApi(w, r)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	}
}

// listApis handles GET /api/apis.
func (s *Server) listApis(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(), `
		SELECT id, name, title, description, database_id,
		       (api_key IS NOT NULL AND api_key <> '') AS has_api_key, sql
		FROM apis WHERE user_id = $1 ORDER BY title
	`, currentUser(r).ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rows.Close()

	list := []apiListRow{}
	for rows.Next() {
		var a apiListRow
		var sql string
		if err := rows.Scan(&a.ID, &a.Name, &a.Title, &a.Description, &a.DatabaseID, &a.HasApiKey, &sql); err != nil {
			writeErr(w, err)
			return
		}
		a.Kind = apiSQLKind(sql)
		list = append(list, a)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"apis": list})
}

// createApi handles POST /api/apis. It mints the endpoint's API key and
// returns it; the key is stored as issued, so the API's page can show it
// again on any later visit.
func (s *Server) createApi(w http.ResponseWriter, r *http.Request) {
	var spec struct {
		Name        string `json:"name"`
		Title       string `json:"title"`
		Description string `json:"description"`
		SQL         string `json:"sql"`
		DatabaseID  *int64 `json:"databaseId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	a := Api{Name: spec.Name, Title: spec.Title, Description: spec.Description, SQL: spec.SQL, DatabaseID: spec.DatabaseID}
	if err := validateApiSpec(&a); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	uid := currentUser(r).ID
	// Params: names are pure f(SQL); types are inferred from the target DB's
	// schema. The inference (Parse) IS the verification — a syntax/column/
	// table error fails the save here with the Postgres message. It also
	// verifies the selected database belongs to the user.
	params, err := s.inferApiParams(r.Context(), uid, *a.DatabaseID, a.SQL)
	if err != nil {
		writeInferErr(w, err)
		return
	}
	a.Params = params
	a.Kind = apiSQLKind(a.SQL)

	if err := s.insertApiRow(r.Context(), uid, &a); err != nil {
		if isUniqueViolation(err) {
			writeJSONError(w, http.StatusConflict, "an api with this name already exists")
			return
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"api": a})
}

// insertApiRow creates an API for userID from a (validated, params already
// inferred), minting its key. It fills in a.ID and a.ApiKey.
// A duplicate name surfaces as the unique violation for the caller to map.
func (s *Server) insertApiRow(ctx context.Context, userID int64, a *Api) error {
	key, err := newApiKey()
	if err != nil {
		return err
	}
	err = s.db.QueryRow(ctx, `
		INSERT INTO apis (name, title, description, sql, params, database_id, api_key, user_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id
	`, a.Name, a.Title, a.Description, a.SQL, qParamsJSON(a.Params),
		a.DatabaseID, key, userID,
	).Scan(&a.ID)
	if err != nil {
		return err
	}
	a.ApiKey = key
	return recordCodeVersion(ctx, s.db, "api", a.ID, a.SQL)
}

// updateApiRow writes every editable field of a (by a.ID, scoped to
// userID); the key is untouched. A duplicate name surfaces as the unique
// violation, another user's row as errNotFound.
func (s *Server) updateApiRow(ctx context.Context, userID int64, a *Api) error {
	tag, err := s.db.Exec(ctx, `
		UPDATE apis
		SET name = $1, title = $2, description = $3, sql = $4, params = $5, database_id = $6
		WHERE id = $7 AND user_id = $8
	`, a.Name, a.Title, a.Description, a.SQL, qParamsJSON(a.Params), a.DatabaseID, a.ID, userID,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errNotFound
	}
	return recordCodeVersion(ctx, s.db, "api", a.ID, a.SQL)
}

// getApi handles GET /api/apis/{id}.
func (s *Server) getApi(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/apis/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	a, err := s.fetchApi(r.Context(), currentUser(r).ID, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	// Name the database this endpoint runs against, for the view page.
	if a.DatabaseID != nil {
		if row, err := s.fetchDatabase(r.Context(), currentUser(r).ID, *a.DatabaseID); err == nil {
			a.DatabaseTitle = row.Title
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"api": a})
}

// updateApi handles PUT /api/apis/{id}. The `name` (public endpoint slug) is
// editable — renaming moves the endpoint's URL, which is the owner's call to
// make and their callers to follow. The API key is unchanged on edit.
func (s *Server) updateApi(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/apis/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	uid := currentUser(r).ID
	a, err := s.fetchApi(r.Context(), uid, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in Api
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	// The name, template and schema all edit; the API key is unchanged.
	if err := validateApiSpec(&in); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	a.Name = in.Name
	a.Title = in.Title
	a.Description = in.Description
	a.SQL = in.SQL
	a.DatabaseID = in.DatabaseID
	// Params: names are pure f(new SQL); types re-inferred from the target
	// DB's schema. The inference (Parse) IS the verification — a syntax/
	// column/table error fails the save here with the Postgres message. It
	// also re-verifies the selected database belongs to the user.
	params, err := s.inferApiParams(r.Context(), uid, *a.DatabaseID, a.SQL)
	if err != nil {
		writeInferErr(w, err)
		return
	}
	a.Params = params
	a.Kind = apiSQLKind(a.SQL)

	if err := s.updateApiRow(r.Context(), uid, a); err != nil {
		if isUniqueViolation(err) {
			writeJSONError(w, http.StatusConflict, "an api with this name already exists")
			return
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"api": a})
}

// deleteApi handles DELETE /api/apis/{id}.
func (s *Server) deleteApi(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/apis/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	tag, err := s.db.Exec(r.Context(), `DELETE FROM apis WHERE id = $1 AND user_id = $2`, id, currentUser(r).ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// regenerateApiKey handles POST /api/apis/{id}/regenerate-key. It replaces
// the endpoint's key with a fresh one — the old key stops working the moment
// this returns — and hands back the new one.
func (s *Server) regenerateApiKey(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/apis/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	uid := currentUser(r).ID
	if _, err := s.fetchApi(r.Context(), uid, id); err != nil {
		writeErr(w, err)
		return
	}
	key, err := newApiKey()
	if err != nil {
		writeErr(w, err)
		return
	}
	if _, err := s.db.Exec(r.Context(),
		`UPDATE apis SET api_key = $1 WHERE id = $2 AND user_id = $3`, key, id, uid,
	); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"apiKey": key})
}

// --- public API ------------------------------------------------------------

// servePublicApi handles POST /api/q/{name} — the API-key-protected endpoint
// consumed by external apps: a write answers {ok, rowsAffected}, a read
// {columns, rows, truncated} (runApiRead). Auth is the Bearer API key in the
// Authorization header, and it comes first: the api is looked up by the
// key, and only then is the name checked against it. So without a
// valid key every name answers the same 401 — nobody can enumerate which
// endpoints exist — and a valid key learns nothing beyond its own api.
func (s *Server) servePublicApi(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/api/q/")
	if name == "" || !regexp.MustCompile(queryNamePattern).MatchString(name) {
		http.NotFound(w, r)
		return
	}

	key := bearerKey(r.Header.Get(apiKeyHeader))
	if key == "" {
		writeJSONError(w, http.StatusUnauthorized, "missing API key")
		return
	}
	a, err := s.fetchApiByKey(r.Context(), key)
	if errors.Is(err, errNotFound) {
		writeJSONError(w, http.StatusUnauthorized, "invalid API key")
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	// From here on the call is the api's, and every answer — including a
	// wrong name or a bad body — becomes a receipt on it (api_calls.go), so
	// the owner can see what their callers actually sent.
	var raw []byte
	fail := func(status int, msg string) {
		writeJSONError(w, status, msg)
		s.recordApiCall(a.ID, status, msg, raw, nil)
	}
	if a.Name != name {
		fail(http.StatusNotFound, "this key belongs to /api/q/"+a.Name+", not /api/q/"+name)
		return
	}
	if r.Method != http.MethodPost {
		fail(http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	raw, err = io.ReadAll(r.Body)
	if err != nil {
		fail(http.StatusBadRequest, "reading body: "+err.Error())
		return
	}
	var params map[string]any
	if err := json.Unmarshal(raw, &params); err != nil {
		fail(http.StatusBadRequest, err.Error())
		return
	}
	if params == nil {
		params = map[string]any{}
	}
	binds := bindParams(a.Params, params)
	if a.DatabaseID == nil {
		fail(http.StatusBadRequest, "this api has no database")
		return
	}
	// No session here — the Bearer key authorized the call. Connect to the
	// api's database as its owner (the api row carries user_id), so the
	// scoped fetchDatabase inside connectDatabase finds the row.
	conn, err := s.connectDatabase(r.Context(), a.UserID, *a.DatabaseID)
	if err != nil {
		fail(http.StatusBadRequest, err.Error())
		return
	}
	defer conn.Close(r.Context())
	sql, args := buildBoundSQL(a.SQL, binds, orderOf(a.Params))
	if a.Kind == apiKindRead {
		resp, n, err := runApiRead(r.Context(), conn, sql, args)
		if err != nil {
			var re apiReadError
			if errors.As(err, &re) {
				fail(http.StatusBadRequest, re.Error())
				return
			}
			status, msg := runErrStatus(err)
			fail(status, msg)
			return
		}
		writeJSON(w, http.StatusOK, resp)
		s.recordApiCall(a.ID, http.StatusOK, "", raw, &n)
		return
	}
	if a.Kind != apiKindWrite {
		// Unreachable for a row saved through validateApiSpec; a row whose
		// SQL is neither is refused rather than guessed at.
		fail(http.StatusBadRequest, apiSQLKindError)
		return
	}
	tag, err := conn.Exec(r.Context(), sql, args...)
	if err != nil {
		status, msg := runErrStatus(err)
		fail(status, msg)
		return
	}
	n := tag.RowsAffected()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"rowsAffected": n,
	})
	s.recordApiCall(a.ID, http.StatusOK, "", raw, &n)
}

// --- read APIs -------------------------------------------------------------

// apiReadMaxRows caps the rows a read API answers with. A result past it is
// clipped and the response says `truncated: true`; a caller that needs more
// pages with its own $limit/$offset params.
const apiReadMaxRows = 1000

const (
	apiKindRead  = "read"
	apiKindWrite = "write"
)

const apiSQLKindError = "api SQL must be one SELECT (or WITH … SELECT, VALUES, TABLE) to read, or one INSERT, UPDATE or DELETE to write"

// apiSQLKind classifies an API's SQL by its first keyword: INSERT/UPDATE/
// DELETE (isWriteStatement) is a write; SELECT, WITH, VALUES or TABLE is a
// read; anything else ("") is not an API. Like isWriteStatement it is a
// guardrail, not the boundary: a read runs wrapped as a derived table in a
// READ ONLY transaction (runApiRead), so a WITH … INSERT — which classifies
// as a read — can never write, and inferApiParams refuses it at save time.
func apiSQLKind(sql string) string {
	s := strings.TrimLeft(sql, "( \t\r\n")
	if s == "" {
		return ""
	}
	if isWriteStatement(s) {
		return apiKindWrite
	}
	end := 0
	for end < len(s) && ((s[end] >= 'a' && s[end] <= 'z') || (s[end] >= 'A' && s[end] <= 'Z')) {
		end++
	}
	switch strings.ToUpper(s[:end]) {
	case "SELECT", "WITH", "VALUES", "TABLE":
		return apiKindRead
	}
	return ""
}

// apiReadSQL wraps a read API's SQL as a derived table, which is how it
// runs. Postgres takes any single query there but refuses a data-modifying
// WITH (it must be top-level), so the wrap is also what makes the save-time
// Prepare reject a WITH … INSERT. At most one trailing `;` is dropped first.
func apiReadSQL(sql string) string {
	sql = strings.TrimRight(sql, " \t\r\n")
	sql = strings.TrimSuffix(sql, ";")
	return "SELECT * FROM (\n" + sql + "\n) AS q"
}

// inferApiParams verifies an API's SQL against database dbID — the Prepare
// that infers the param types IS the verification; nothing is executed —
// and returns the params. A read is Prepared in the wrapped form it runs in,
// so a data-modifying CTE fails the save with a message saying why.
func (s *Server) inferApiParams(ctx context.Context, userID, dbID int64, sql string) ([]BindParam, error) {
	switch apiSQLKind(sql) {
	case apiKindWrite:
		return s.inferParamsForDB(ctx, userID, dbID, sql)
	case apiKindRead:
		params, err := s.inferParamsForDB(ctx, userID, dbID, apiReadSQL(sql))
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && strings.Contains(pgErr.Message, "data-modifying") {
			return nil, &databaseTitleError{"a read API cannot modify data (this WITH holds an INSERT, UPDATE or DELETE); a write API must start with INSERT, UPDATE or DELETE"}
		}
		return params, err
	}
	return nil, &databaseTitleError{apiSQLKindError}
}

// apiReadError is a result the read can't be answered as (rows are objects,
// so two columns may not share a name) — surfaced as a 400.
type apiReadError string

func (e apiReadError) Error() string { return string(e) }

// runApiRead runs a read API's bound SQL in a READ ONLY transaction, so
// nothing it does can write or lock: a data-modifying CTE, a side-effecting
// function or a FOR UPDATE fails with Postgres's own error. It answers
// {columns, rows, truncated}: rows are objects keyed by column, values made
// JSON-natural the way a script's db`…`.query sees them (scriptDBValue), at
// most apiReadMaxRows of them. n is the number of rows returned, for the
// receipt.
func runApiRead(ctx context.Context, conn *pgx.Conn, sql string, args []any) (map[string]any, int64, error) {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx) // read-only: there is nothing to commit

	// One row past the cap says whether the result was clipped. The limit
	// is a constant integer, so splicing it in is safe.
	rows, err := tx.Query(ctx, apiReadSQL(sql)+" LIMIT "+strconv.Itoa(apiReadMaxRows+1), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	fds := rows.FieldDescriptions()
	cols := make([]string, len(fds))
	seen := make(map[string]bool, len(fds))
	for i, f := range fds {
		if seen[f.Name] {
			return nil, 0, apiReadError(fmt.Sprintf("two columns are named %q; alias each one distinctly, since rows are objects keyed by column", f.Name))
		}
		seen[f.Name] = true
		cols[i] = f.Name
	}
	out := []map[string]any{}
	truncated := false
	for rows.Next() {
		if len(out) == apiReadMaxRows {
			truncated = true
			break
		}
		vals, err := rows.Values()
		if err != nil {
			return nil, 0, err
		}
		row := make(map[string]any, len(vals))
		for i, v := range vals {
			jv, err := scriptDBValue(v, fds[i].DataTypeOID)
			if err != nil {
				return nil, 0, apiReadError(fmt.Sprintf("column %q: %v", cols[i], err))
			}
			row[cols[i]] = jv
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return map[string]any{
		"columns":   cols,
		"rows":      out,
		"truncated": truncated,
	}, int64(len(out)), nil
}
