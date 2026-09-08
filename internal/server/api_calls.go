package server

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"time"
)

// Receipts for the public write endpoints (migration 036). servePublicApi
// records one per call once the key has resolved to an api; the api's page
// and the agent's get_api_calls read them back.

// apiCallsRetained is how many receipts to keep per api; older ones are
// pruned after each insert, like script runs.
const apiCallsRetained = 20

// apiCallBodyMax bounds the request body kept on a receipt. Larger bodies
// are recorded as NULL with a note in `error`-free receipts' place — the
// call still counts, only its payload is not retained.
const apiCallBodyMax = 64 << 10

// ApiCall is one receipt as the API page and the agent see it.
type ApiCall struct {
	ID           int64           `json:"id"`
	CalledAt     time.Time       `json:"calledAt"`
	Status       int             `json:"status"`
	Error        string          `json:"error"`
	Body         json.RawMessage `json:"body,omitempty"`
	RowsAffected *int64          `json:"rowsAffected,omitempty"`
}

// recordApiCall writes one receipt and prunes the api's history. It runs
// after the response has been written, on its own context, so a slow or
// failing insert never changes what the caller was told; a failure is
// logged, since the receipt is a diagnostic and the call itself succeeded
// or failed on its own terms.
func (s *Server) recordApiCall(apiID int64, status int, errText string, body []byte, rowsAffected *int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var stored []byte
	if len(body) > 0 && len(body) <= apiCallBodyMax && json.Valid(body) {
		stored = body
	}
	_, err := s.db.Exec(ctx, `
		INSERT INTO api_calls (api_id, status, error, body, rows_affected) VALUES ($1, $2, $3, $4, $5)`,
		apiID, status, errText, stored, rowsAffected)
	if err != nil {
		log.Printf("api %d: recording call: %v", apiID, err)
		return
	}
	_, err = s.db.Exec(ctx, `
		DELETE FROM api_calls WHERE api_id = $1 AND id NOT IN
		(SELECT id FROM api_calls WHERE api_id = $1 ORDER BY id DESC LIMIT $2)`, apiID, apiCallsRetained)
	if err != nil {
		log.Printf("api %d: pruning calls: %v", apiID, err)
	}
}

// listApiCalls reads an api's receipts, newest first.
func (s *Server) listApiCalls(ctx context.Context, apiID int64, limit int) ([]ApiCall, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, called_at, status, error, body, rows_affected FROM api_calls
		WHERE api_id = $1 ORDER BY id DESC LIMIT $2`, apiID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ApiCall{}
	for rows.Next() {
		var c ApiCall
		var body []byte
		if err := rows.Scan(&c.ID, &c.CalledAt, &c.Status, &c.Error, &body, &c.RowsAffected); err != nil {
			return nil, err
		}
		if body != nil {
			c.Body = json.RawMessage(body)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// listApiCallsHandler handles GET /api/apis/{id}/calls.
func (s *Server) listApiCallsHandler(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/apis/")
	if !ok {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.fetchApi(r.Context(), currentUser(r).ID, id); err != nil {
		writeErr(w, err)
		return
	}
	calls, err := s.listApiCalls(r.Context(), id, apiCallsRetained)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"calls": calls})
}
