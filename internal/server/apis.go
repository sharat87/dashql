package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Api is a write endpoint (INSERT/UPDATE/DELETE) exposed publicly at
// /api/q/{name} and guarded by a Bearer API key. The key is stored as issued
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
	CreatedAt     time.Time   `json:"createdAt"`
	UpdatedAt     time.Time   `json:"updatedAt"`

	// UserID is the owning user. Never serialized — it is internal plumbing so
	// the public write API (which has no session user) can connect to the api's
	// database as the api's owner rather than as nobody.
	UserID int64 `json:"-"`
}

// apiListRow is the lightweight row shape used by list queries (no SQL body).
type apiListRow struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	DatabaseID  *int64    `json:"databaseId,omitempty"`
	HasApiKey   bool      `json:"hasApiKey,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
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
		       created_at, updated_at, user_id
		FROM apis WHERE id = $1 AND user_id = $2
	`, id, userID).Scan(
		&a.ID, &a.Name, &a.Title, &a.Description, &a.SQL,
		&stored, &a.DatabaseID, &a.ApiKey, &a.CreatedAt, &a.UpdatedAt, &a.UserID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	// Names are pure f(SQL); types are the cached inference joined by name.
	a.Params = joinParamTypes(a.SQL, []BindParam(stored))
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
		       created_at, updated_at, user_id
		FROM apis WHERE api_key = $1 AND api_key <> ''
		ORDER BY id LIMIT 1
	`, key).Scan(
		&a.ID, &a.Name, &a.Title, &a.Description, &a.SQL,
		&stored, &a.DatabaseID, &a.ApiKey, &a.CreatedAt, &a.UpdatedAt, &a.UserID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	// Names are pure f(SQL); types are the cached inference joined by name.
	a.Params = joinParamTypes(a.SQL, []BindParam(stored))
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
		       (api_key IS NOT NULL AND api_key <> '') AS has_api_key,
		       created_at, updated_at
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
		if err := rows.Scan(&a.ID, &a.Name, &a.Title, &a.Description, &a.DatabaseID, &a.HasApiKey, &a.CreatedAt, &a.UpdatedAt); err != nil {
			writeErr(w, err)
			return
		}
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
	var a Api
	if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateApiSpec(&a); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	uid := currentUser(r).ID
	// Params: names are pure f(SQL); types are inferred from the target DB's
	// schema. The inference (Parse) IS the verification — a syntax/column/
	// table error fails the save here with the Postgres message. It also
	// verifies the selected database belongs to the user.
	params, err := s.inferParamsForDB(r.Context(), uid, *a.DatabaseID, a.SQL)
	if err != nil {
		writeInferErr(w, err)
		return
	}
	a.Params = params

	if err := s.insertApiRow(r.Context(), uid, &a); err != nil {
		if isUniqueViolation(err) {
			writeJSONError(w, http.StatusConflict, "an api with this name already exists")
			return
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"api": a, "created": true, "apiKey": a.ApiKey})
}

// insertApiRow creates an API for userID from a (validated, params already
// inferred), minting its key. It fills in a.ID, a.ApiKey and the timestamps.
// A duplicate name surfaces as the unique violation for the caller to map.
func (s *Server) insertApiRow(ctx context.Context, userID int64, a *Api) error {
	key, err := newApiKey()
	if err != nil {
		return err
	}
	err = s.db.QueryRow(ctx, `
		INSERT INTO apis (name, title, description, sql, params, database_id, api_key, user_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id, created_at, updated_at
	`, a.Name, a.Title, a.Description, a.SQL, qParamsJSON(a.Params),
		a.DatabaseID, key, userID,
	).Scan(&a.ID, &a.CreatedAt, &a.UpdatedAt)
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
	err := s.db.QueryRow(ctx, `
		UPDATE apis
		SET name = $1, title = $2, description = $3, sql = $4, params = $5, database_id = $6
		WHERE id = $7 AND user_id = $8
		RETURNING created_at, updated_at
	`, a.Name, a.Title, a.Description, a.SQL, qParamsJSON(a.Params), a.DatabaseID, a.ID, userID,
	).Scan(&a.CreatedAt, &a.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return errNotFound
	}
	if err != nil {
		return err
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
	// Name the database this endpoint writes to, for the view page.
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
	params, err := s.inferParamsForDB(r.Context(), uid, *a.DatabaseID, a.SQL)
	if err != nil {
		writeInferErr(w, err)
		return
	}
	a.Params = params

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

// --- public write API ------------------------------------------------------

// servePublicApi handles POST /api/q/{name} — the API-key-protected write
// endpoint consumed by external apps. Auth is the Bearer API key in the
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
