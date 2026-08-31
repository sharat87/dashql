package server

import (
	"encoding/json"
	"net/http"
)

// previewRequest is the body of POST /api/dashboards/preview — the edit page's
// live preview of the CURRENT, unsaved dashboard JS before it's saved. It
// carries the code being edited (which names its own database), the derived
// param specs, and the same run options as a saved-dashboard run so the
// preview renders exactly like the saved view (params, sort, paging).
type previewRequest struct {
	Widget int            `json:"widget"`
	Code   string         `json:"code"`
	Params []BindParam    `json:"params"`
	Values map[string]any `json:"values"`
	Sort   *sortSpec      `json:"sort"`
	Limit  *int           `json:"limit"`
	Offset *int           `json:"offset"`
}

// handleDashboardPreview handles POST /api/dashboards/preview — runs the
// currently-edited (unsaved) dashboard JS against the database it names,
// read-only, and returns the same RunResult shape runDashboard does. It is
// wired before /api/dashboards/{id} so "preview" is never parsed as a
// dashboard id.
func (s *Server) handleDashboardPreview(w http.ResponseWriter, r *http.Request) {
	var req previewRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if req.Code == "" {
		http.Error(w, `{"error":"write dashboard code to preview"}`, http.StatusBadRequest)
		return
	}
	uid := currentUser(r).ID
	res, err := s.evalDashboard(r.Context(), uid, req.Code)
	if err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	widget, err := res.tableWidget(req.Widget)
	if err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	params := joinParamTypes(widget.SQL, req.Params)

	run := &runRequest{
		Widget: req.Widget,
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

	conn, err := s.connectWidgetDatabase(r.Context(), uid, widget)
	if err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	defer conn.Close(r.Context())

	resp, err := runPagedQuery(r.Context(), conn, widget.SQL, params, binds, run)
	if err != nil {
		writeRunErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// layoutRequest is the body of POST /api/dashboards/layout: the edit page's
// current (unsaved) code, and the param specs it already holds so the
// response can keep their types.
type layoutRequest struct {
	Code   string      `json:"code"`
	Params []BindParam `json:"params"`
}

// handleDashboardLayout handles POST /api/dashboards/layout — evaluates the
// unsaved code and returns the widgets it describes plus the params those
// widgets' SQL declares (typed from the request's params where known). It
// touches no database: this is what the edit page needs to lay the preview
// out and show the param inputs as the author types, before anything runs.
func (s *Server) handleDashboardLayout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	var req layoutRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	res, err := s.evalDashboard(r.Context(), currentUser(r).ID, req.Code)
	if err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"widgets": res.Widgets,
		"params":  paramsForTables(res.tableSQLs(), req.Params),
	})
}
