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

// writeErr maps a DB/query error to an HTTP response. Not-found and
// validation-shaped errors get their natural status; anything else is treated
// as an internal error and logged, never echoed to the client verbatim.
func writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNotFound):
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
	default:
		log.Printf("query error: %v", err)
		http.Error(w, `{"error":"internal error"}`, http.StatusInternalServerError)
	}
}

// handleQueryErr is a thin wrapper over writeErr so call sites read cleanly.
func handleQueryErr(w http.ResponseWriter, err error) { writeErr(w, err) }

// writeRunErr writes the error from executing a user's query (the SQL that
// runs against a configured database, not the app's own DB). A Postgres /
// pgx error is the query's own fault — a missing table, a bad column, a typo
// — so it is surfaced verbatim as a 400 for the user to fix, never masked as
// a generic "internal error". Any other error (odd, non-DB) still falls
// through to the conservative writeErr.
func writeRunErr(w http.ResponseWriter, err error) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		http.Error(w, jsonError(errors.New(pgErr.Message)), http.StatusBadRequest)
		return
	}
	writeErr(w, err)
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
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		http.Error(w, jsonError(errors.New(pgErr.Message)), http.StatusBadRequest)
		return
	}
	var ce *pgconn.ConnectError
	if errors.As(err, &ce) {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	writeErr(w, err)
}

// pathID parses the trailing integer id out of a `/api/dashboards/<id>/...` or
// `/api/apis/<id>/...` path. prefix is the segment up to (but not including)
// the id, e.g. "/api/apis/". It returns (id, true) on success, or (0, false)
// if the segment isn't a positive integer (in which case the path is
// malformed). It is a generic helper shared by the dashboards and apis routes.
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
