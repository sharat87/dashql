package server

import (
	"encoding/json"
	"net/http"
)

// previewRequest is the body of POST /api/databases/preview — the edit page's
// live preview of the CURRENT, unsaved dashboard JS before it's saved. It
// carries the connection (database id), the code being edited, the derived
// param specs, and the same run options as a saved-dashboard run so the
// preview renders exactly like the saved view (params, sort, paging).
type previewRequest struct {
	DatabaseID int64          `json:"databaseId"`
	Code       string         `json:"code"`
	Params     []BindParam    `json:"params"`
	Values     map[string]any `json:"values"`
	Sort       *sortSpec      `json:"sort"`
	Limit      *int           `json:"limit"`
	Offset     *int           `json:"offset"`
}

// handleDashboardPreview handles POST /api/databases/preview — runs the
// currently-edited (unsaved) dashboard JS against the user's database,
// read-only, and returns the same RunResult shape runDashboard does. It is
// wired before /api/databases/{id} so "preview" is never parsed as a database
// id.
func (s *Server) handleDashboardPreview(w http.ResponseWriter, r *http.Request) {
	var req previewRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if req.DatabaseID <= 0 {
		http.Error(w, `{"error":"choose a database to preview against"}`, http.StatusBadRequest)
		return
	}
	if req.Code == "" {
		http.Error(w, `{"error":"write dashboard code to preview"}`, http.StatusBadRequest)
		return
	}
	res, err := evalDashboardScript(req.Code)
	if err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	params := joinParamTypes(res.Widget.SQL, req.Params)

	run := &runRequest{
		Params: req.Values,
		Sort:   req.Sort,
		Limit:  req.Limit,
		Offset: req.Offset,
	}
	if err := run.validate(maxDashboardRows); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if run.Params == nil {
		run.Params = map[string]any{}
	}
	binds := bindParams(params, run.Params)

	uid := currentUser(r).ID
	conn, err := s.connectDatabase(r.Context(), uid, req.DatabaseID)
	if err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	defer conn.Close(r.Context())

	resp, err := runPagedQuery(r.Context(), conn, res.Widget.SQL, params, binds, run)
	if err != nil {
		writeRunErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
