package server

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

var errNotFound = errors.New("not found")

// writeJSON writes v as a JSON response with the given status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("writeJSON: %v", err)
	}
}

// writeJSONError writes msg as a JSON error body — `{"error": msg}` — with
// the given status.
//
// It exists because http.Error is the wrong tool for a JSON API: it
// unconditionally does `Header().Set("Content-Type", "text/plain; charset=utf-8")`,
// which silently overwrites any Content-Type set beforehand. Every error
// response in this package is a JSON body, so every one of them used to go
// out mislabelled as text/plain, contradicting the `/api/*` returns JSON
// contract. Use this for anything under /api/; http.Error is still right for
// the non-API paths (the static shell), which really are text.
func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// writeErr maps a DB/query error to an HTTP response. Not-found and
// validation-shaped errors get their natural status; anything else is treated
// as an internal error and logged, never echoed to the client verbatim.
func writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNotFound):
		writeJSONError(w, http.StatusNotFound, "not found")
	default:
		log.Printf("query error: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "internal error")
	}
}

// writeRunErr writes the error from executing a user's query (the SQL that
// runs against a configured database, not the app's own DB). A Postgres /
// pgx error is the query's own fault — a missing table, a bad column, a typo
// — so it is surfaced verbatim as a 400 for the user to fix, never masked as
// a generic "internal error". Any other error (odd, non-DB) still falls
// through to the conservative writeErr.
func writeRunErr(w http.ResponseWriter, err error) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		writeJSONError(w, http.StatusBadRequest, errors.New(pgErr.Message).Error())
		return
	}
	writeErr(w, err)
}

// runErrStatus is writeRunErr as a value: the status and message a query
// failure answers with, for callers that also record the answer.
func runErrStatus(err error) (int, string) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return http.StatusBadRequest, pgErr.Message
	}
	if errors.Is(err, errNotFound) {
		return http.StatusNotFound, "not found"
	}
	log.Printf("query error: %v", err)
	return http.StatusInternalServerError, "internal error"
}

// writeInferErr surfaces an error from save-time param inference — the Parse
// against the target database that doubles as the query's verification. A
// Postgres error (syntax, bad column/table), a db`Title` naming none of the
// user's databases, or a failure to connect to the target database is the
// caller's SQL or database to fix, so it is surfaced verbatim as a 400, never
// masked as a generic internal error.
// Anything else falls through to the conservative writeErr.
func writeInferErr(w http.ResponseWriter, err error) {
	var te *databaseTitleError
	if errors.As(err, &te) {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		writeJSONError(w, http.StatusBadRequest, errors.New(pgErr.Message).Error())
		return
	}
	var ce *pgconn.ConnectError
	if errors.As(err, &ce) {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeErr(w, err)
}

// idFromPath is pathID for a handler: it answers the JSON 404 itself when the
// path carries no id, so the caller only has to return. Every /api/{entity}/{id}
// route goes through it, which is what keeps a malformed id a JSON answer
// (http.NotFound would send text/plain).
func idFromPath(w http.ResponseWriter, r *http.Request, prefix string) (int64, bool) {
	id, ok := pathID(r.URL.Path, prefix)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "not found")
	}
	return id, ok
}

// pathID parses the trailing integer id out of a `/api/dashboards/<id>/...` or
// `/api/apis/<id>/...` path. prefix is the segment up to (but not including)
// the id, e.g. "/api/apis/". It returns (id, true) on success, or (0, false)
// if the segment isn't a positive integer (in which case the path is
// malformed).
func pathID(path, prefix string) (int64, bool) {
	rest := strings.TrimPrefix(path, prefix)
	if rest == "" {
		return 0, false
	}
	// Take the id up to the next slash for suffixed routes like
	// /api/apis/5/regenerate-key.
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		rest = rest[:i]
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}
