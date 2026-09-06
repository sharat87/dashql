package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"strings"
)

// The API editor's agent. Same loop as the dashboard and script agents (see
// agent_loop.go); the tools edit an api row — a write endpoint's SQL and its
// descriptive fields — and the consent-gated tool is the dashboard's
// read-only execute_sql, which the agent uses to inspect the data it is about
// to write to. The api's own SQL is a write, so it is never executed to
// "check" it: an edit is verified by preparing it against the database (the
// same Parse that createApi/updateApi use), which touches no rows.

// apiAgentForm is the API form as sent by the client and returned by the
// agent chat endpoint. Name (the public URL path) is the user's to choose;
// set_url_path can only fill it in while it is empty, so an existing address
// is echoed back untouched and the client's form state stays whole.
type apiAgentForm struct {
	Name        string      `json:"name"`
	Title       string      `json:"title"`
	Description string      `json:"description"`
	SQL         string      `json:"sql"`
	Params      []BindParam `json:"params"`
	DatabaseID  int64       `json:"databaseId"`
}

type apiAgentChatRequest struct {
	Messages  []ChatMessage   `json:"messages"`
	Form      *apiAgentForm   `json:"form"`
	ApiID     int64           `json:"apiId"`
	Approvals []agentApproval `json:"approvals,omitempty"`
}

func apiSystemPrompt() string {
	var b strings.Builder

	b.WriteString("You are an assistant embedded in the dashql API editor. An API is a single write ")
	b.WriteString("statement exposed publicly at POST /api/q/{name}, authenticated by a Bearer API key. ")
	b.WriteString("You help the user write and adjust that statement and the API's fields via tool calls. Be concise.\n\n")

	b.WriteString("RULES\n")
	b.WriteString("- The SQL must be ONE statement and it must be a write: INSERT, UPDATE or DELETE. ")
	b.WriteString("A SELECT is not an API — that is what a dashboard is for; say so instead of writing one.\n")
	b.WriteString("- Bind parameters use $name placeholders where name matches [A-Za-z_][A-Za-z0-9_]* ")
	b.WriteString("(e.g. $level) — NOT $1 positional arguments. Each $placeholder becomes a field of the ")
	b.WriteString("endpoint's JSON request body, so name them the way the caller should send them. Params are ")
	b.WriteString("a pure function of the SQL: the set of params is exactly the set of $placeholders, ")
	b.WriteString("re-derived on every SQL change. You never declare, add, remove, or set metadata on params — ")
	b.WriteString("editing the SQL is the only way to change them.\n")
	b.WriteString("- Write standard Postgres. RETURNING is pointless here: the endpoint answers with the number ")
	b.WriteString("of rows affected, nothing else.\n")
	b.WriteString("- You cannot pick the endpoint's database — only the user does. ")
	b.WriteString("Never invent tables or columns that aren't in the schema index; call get_table_schema for the ")
	b.WriteString("tables you write to when you need column types, defaults or constraints.\n")
	b.WriteString("- The URL path is the endpoint's public address. You may propose one with set_url_path while it is ")
	b.WriteString("still empty — do that for a brand-new API, naming it for what it records (e.g. report-error). Once it ")
	b.WriteString("has a value it is the user's alone: renaming moves a live URL, so never ask to change it and don't ")
	b.WriteString("suggest they should.\n")
	b.WriteString("- Keep the title and description accurate for what the SQL does: a short descriptive title, ")
	b.WriteString("and a description saying what the endpoint records and what its fields mean. When you write ")
	b.WriteString("a brand-new or fully-rewritten statement and either is empty or stale, fix it.\n\n")

	b.WriteString("TOOL GUIDANCE\n")
	b.WriteString("- Prefer replace_in_sql for small, targeted edits: its `old` argument must be an exact substring ")
	b.WriteString("of the current SQL that occurs exactly once. Consecutive replace_in_sql calls in a single message ")
	b.WriteString("are applied and then verified together as one change.\n")
	b.WriteString("- Use set_sql for full rewrites or a brand-new statement.\n")
	b.WriteString("- Every SQL change is verified against the selected database before it is applied — it is prepared, ")
	b.WriteString("never executed, so verifying writes nothing. On failure the edit is NOT applied and the tool reports ")
	b.WriteString("the error; fix the SQL and retry.\n")
	b.WriteString("- To see the data you are writing to (existing rows, a column's vocabulary, a join key's format) use ")
	b.WriteString("execute_sql. It runs a read-only SELECT — it can never run the API's own write statement, and there is ")
	b.WriteString("no way to test the write by executing it. Keep those queries minimal and always LIMIT them. Every ")
	b.WriteString("execute_sql must be approved by the user before it runs; issue all the ones you need in a single ")
	b.WriteString("message so they are approved as one list. If the user denies a query (they may give a reason), adjust ")
	b.WriteString("and do not retry the same query.\n")

	return b.String()
}

func apiAgentTools() []chatTool {
	return []chatTool{
		{Type: "function", Function: chatToolFunc{
			Name: "set_url_path",
			Description: "Propose the endpoint's URL path — the last segment of POST /api/q/{path}. " +
				"Only works while the field is still empty, i.e. on a brand-new API the user has not named yet; " +
				"once it has a value it is the user's to change and this tool refuses.",
			Parameters: rawJSON(`{"type":"object","properties":{"path":{"type":"string","description":"Lowercase hyphenated slug matching ^[a-z0-9][a-z0-9-]*$, e.g. report-error. Underscores are not allowed."}},"required":["path"]}`),
		}},
		{Type: "function", Function: chatToolFunc{
			Name:        "set_title",
			Description: "Set the API's title.",
			Parameters:  rawJSON(`{"type":"object","properties":{"title":{"type":"string"}},"required":["title"]}`),
		}},
		{Type: "function", Function: chatToolFunc{
			Name:        "set_description",
			Description: "Set the API's description (what the endpoint records and what its fields mean). May be empty to clear it.",
			Parameters:  rawJSON(`{"type":"object","properties":{"description":{"type":"string"}},"required":["description"]}`),
		}},
		{Type: "function", Function: chatToolFunc{
			Name:        "set_sql",
			Description: "Replace the entire SQL with a new single INSERT/UPDATE/DELETE statement. Use for a brand-new statement or a full rewrite.",
			Parameters:  rawJSON(`{"type":"object","properties":{"sql":{"type":"string","description":"The complete new Postgres write statement, using $name bind parameters."}},"required":["sql"]}`),
		}},
		{Type: "function", Function: chatToolFunc{
			Name:        "replace_in_sql",
			Description: "Replace the single exact occurrence of `old` in the current SQL with `new`. `old` must occur exactly once; it fails otherwise. Use for small, targeted edits.",
			Parameters: rawJSON(`{"type":"object","properties":` +
				`{"old":{"type":"string","description":"The exact substring of the current SQL to replace (must occur exactly once)."},` +
				`"new":{"type":"string","description":"The replacement text."}},"required":["old","new"]}`),
		}},
		getTableSchemaTool(false),
		{Type: "function", Function: chatToolFunc{
			Name:        toolExecuteSQL,
			Description: "Run a read-only SELECT against the API's database and return its rows. Use it to inspect the data the endpoint writes to: existing rows, a column's distinct values, a join key's format. Always LIMIT your results. It cannot write, so it can never be used to try the API's own statement. Never runs autonomously — the user approves each query first; if they deny it, adjust and do not retry the same query.",
			Parameters: rawJSON(`{"type":"object","properties":` +
				`{"sql":{"type":"string","description":"A read-only SELECT query. Prefer small results with LIMIT."}},"required":["sql"]}`),
		}},
	}
}

// apiTarget adapts an api row to the agent loop.
//
// In edit mode every change is persisted as it happens, like a dashboard. In
// create mode (a.ID == 0) nothing is persisted: creating an API mints a live
// key for a public endpoint, so the row must be created by the user's own
// "Create API" submit — never as a side effect of a tool call. The agent still builds the whole form and the client
// commits it on save.
type apiTarget struct {
	s      *Server
	userID int64
	a      *Api
}

func (t *apiTarget) systemPrompt() string           { return apiSystemPrompt() }
func (t *apiTarget) tools() []chatTool              { return apiAgentTools() }
func (t *apiTarget) needsApproval(tool string) bool { return tool == toolExecuteSQL }
func (t *apiTarget) batchTool() string              { return "replace_in_sql" }
func (t *apiTarget) idKey() string                  { return "apiId" }
func (t *apiTarget) id() int64                      { return t.a.ID }
func (t *apiTarget) form() any {
	f := apiAgentForm{
		Name:        t.a.Name,
		Title:       t.a.Title,
		Description: t.a.Description,
		SQL:         t.a.SQL,
		Params:      t.a.Params,
	}
	if t.a.DatabaseID != nil {
		f.DatabaseID = *t.a.DatabaseID
	}
	if f.Params == nil {
		f.Params = []BindParam{}
	}
	return f
}
func (t *apiTarget) describePending(call ChatToolCall) agentPendingQuery {
	return agentPendingQuery{ToolCallID: call.ID, SQL: toolArgString(call, "sql")}
}

func (t *apiTarget) databaseID() int64 {
	if t.a.DatabaseID == nil {
		return 0
	}
	return *t.a.DatabaseID
}

func (t *apiTarget) ephemeral(ctx context.Context) string {
	var b strings.Builder

	b.WriteString("\n\n# DATABASE SCHEMA\n")
	if dbID := t.databaseID(); dbID > 0 {
		b.WriteString("The selected database's schema index. " + schemaIndexGuide)
		b.WriteString(t.s.schemaIndexText(ctx, t.userID, dbID))
	} else {
		b.WriteString("(no database selected — you don't have schema information. ")
		b.WriteString("Ask the user to pick one; you can't write SQL without it.)")
	}

	b.WriteString("\n\n# CURRENT API\n")
	if t.a.ID == 0 {
		b.WriteString("This API does not exist yet — the user creates it themselves when they submit the form ")
		b.WriteString("(that is when its API key is minted). Your edits are held in the form until then.\n")
	} else {
		b.WriteString("The current saved state of the API. Effects of any tool calls earlier in this turn are already applied and persisted.\n")
	}
	state := map[string]any{
		"name":        t.a.Name,
		"endpoint":    "POST /api/q/" + t.a.Name,
		"title":       t.a.Title,
		"description": t.a.Description,
		"sql":         t.a.SQL,
		"params":      t.a.Params,
	}
	if bs, err := json.Marshal(state); err == nil {
		b.Write(bs)
	}

	return b.String()
}

// verifyApiSQL checks a would-be statement is a single write that prepares
// cleanly against the API's database, and returns the freshly inferred
// params. A non-empty message means the edit must NOT be applied.
func (t *apiTarget) verifyApiSQL(ctx context.Context, sql string) ([]BindParam, string) {
	if strings.TrimSpace(sql) == "" {
		return nil, "sql must not be empty"
	}
	if !isWriteStatement(sql) {
		return nil, "an API's SQL must be an INSERT, UPDATE, or DELETE"
	}
	dbID := t.databaseID()
	if dbID <= 0 {
		return nil, "no database selected, can't verify SQL"
	}
	params, err := t.s.inferParamsForDB(ctx, t.userID, dbID, sql)
	if err != nil {
		return nil, userQueryError(err)
	}
	return params, ""
}

func (t *apiTarget) execute(ctx context.Context, call ChatToolCall) (string, bool) {
	var args map[string]any
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return "error: invalid arguments", false
	}
	str := func(k string) (string, bool) {
		v, ok := args[k].(string)
		return v, ok
	}

	switch call.Function.Name {
	case "set_url_path":
		if t.a.Name != "" {
			return "error: this API already has a URL path (" + t.a.Name + "); only the user changes it", false
		}
		v, _ := str("path")
		v = strings.TrimSpace(strings.ToLower(v))
		if !regexp.MustCompile(queryNamePattern).MatchString(v) {
			return "error: url path must match " + queryNamePattern + " — hyphens, not underscores", false
		}
		t.a.Name = v
		return "ok", true

	case "set_title":
		v, ok := str("title")
		if !ok || strings.TrimSpace(v) == "" {
			return "error: missing title", false
		}
		t.a.Title = strings.TrimSpace(v)
		return "ok", true

	case "set_description":
		v, ok := str("description")
		if !ok {
			return "error: missing description", false
		}
		t.a.Description = strings.TrimSpace(v)
		return "ok", true

	case toolGetTableSchema:
		dbID := t.databaseID()
		if dbID <= 0 {
			return "error: no database selected", false
		}
		return t.s.getTableSchemaResult(ctx, t.userID, dbID, toolArgStrings(call, "tables")), false

	case "set_sql":
		sql, ok := str("sql")
		if !ok {
			return "error: missing sql", false
		}
		params, msg := t.verifyApiSQL(ctx, sql)
		if msg != "" {
			return "error: " + msg, false
		}
		t.a.SQL = sql
		t.a.Params = params
		return "ok", true

	case "replace_in_sql":
		results, changed := t.executeBatch(ctx, []ChatToolCall{call})
		return results[0], changed

	case toolExecuteSQL:
		// Never run here — the loop pauses before reaching execute and the
		// only resolution is an explicit user approval. Defensive backstop.
		return "error: query requires user approval and cannot run autonomously", false

	default:
		return "error: unknown tool", false
	}
}

// executeBatch applies consecutive replace_in_sql calls to a working copy and
// verifies the combined statement once. All-or-nothing: the api row is only
// touched when every replacement matched and the result verifies.
func (t *apiTarget) executeBatch(ctx context.Context, calls []ChatToolCall) ([]string, bool) {
	work, failures, ok := applyReplacements(t.a.SQL, calls)
	if !ok {
		return failures, false
	}
	params, msg := t.verifyApiSQL(ctx, work)
	if msg != "" {
		return sameResult(len(calls), "error: verification failed: "+msg), false
	}
	t.a.SQL = work
	t.a.Params = params
	return sameResult(len(calls), "ok"), true
}

// runApproved runs a user-approved read-only SELECT against the API's
// database — the same inspection the dashboard agent does.
func (t *apiTarget) runApproved(ctx context.Context, call ChatToolCall) string {
	dbID := t.databaseID()
	if dbID <= 0 {
		return "error: no database selected; cannot run the query"
	}
	return t.s.executeAgentQuery(ctx, t.userID, dbID, toolArgString(call, "sql"))
}

// persist saves the api row. In create mode there is no row and none is made:
// the user's own submit creates it (and mints its key), so a tool
// call is deliberately not a creation path.
//
// `name` is absent on purpose: a saved row always has one, and set_url_path
// refuses a non-empty field, so the agent can never move a live endpoint.
func (t *apiTarget) persist(ctx context.Context) error {
	if t.a.ID == 0 {
		return nil
	}
	_, err := t.s.db.Exec(ctx, `
		UPDATE apis SET title = $1, description = $2, sql = $3, params = $4
		WHERE id = $5 AND user_id = $6
	`, t.a.Title, t.a.Description, t.a.SQL, qParamsJSON(t.a.Params), t.a.ID, t.userID)
	return err
}

// apiAgentChat handles POST /api/apis/agent/chat.
func (s *Server) apiAgentChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	var req apiAgentChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if len(req.Messages) == 0 {
		http.Error(w, `{"error":"messages must not be empty"}`, http.StatusBadRequest)
		return
	}
	if err := validateTranscript(req.Messages); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if req.Form == nil {
		http.Error(w, `{"error":"form is required"}`, http.StatusBadRequest)
		return
	}
	apiKey := os.Getenv("DEEPINFRA_API_KEY")
	if apiKey == "" {
		http.Error(w, `{"error":"DEEPINFRA_API_KEY is not set"}`, http.StatusInternalServerError)
		return
	}
	uid := currentUser(r).ID

	// Edit mode: the persisted row is authoritative (the client form is a
	// view of it). Create mode: the agent works on the unsaved form — a
	// database is a hard prerequisite either way (schema + verification), so
	// require it up front rather than discovering it mid-turn.
	t := &apiTarget{s: s, userID: uid}
	if req.ApiID > 0 {
		a, err := s.fetchApi(r.Context(), uid, req.ApiID)
		if err != nil {
			handleQueryErr(w, err)
			return
		}
		t.a = a
	} else {
		if req.Form.DatabaseID <= 0 {
			http.Error(w, `{"error":"select a database first — the agent needs one to build and verify the API's SQL"}`, http.StatusBadRequest)
			return
		}
		// As with every other cross-user id, a foreign database is simply
		// "not found".
		if _, err := s.fetchDatabase(r.Context(), uid, req.Form.DatabaseID); err != nil {
			handleQueryErr(w, err)
			return
		}
		dbID := req.Form.DatabaseID
		t.a = &Api{
			Name:        strings.TrimSpace(req.Form.Name),
			Title:       strings.TrimSpace(req.Form.Title),
			Description: strings.TrimSpace(req.Form.Description),
			SQL:         req.Form.SQL,
			Params:      paramsFromSQL(req.Form.SQL),
			DatabaseID:  &dbID,
		}
	}
	s.runAgentLoop(w, r, apiKey, t, req.Messages, req.Approvals)
}

// apiExists reports whether an api row exists for the owning user.
func (s *Server) apiExists(ctx context.Context, userID, id int64) (bool, error) {
	var exists bool
	err := s.db.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM apis WHERE id = $1 AND user_id = $2)`, id, userID).Scan(&exists)
	return exists, err
}

// routeApiChat handles GET/PUT /api/apis/{id}/chat — the stored agent
// transcript, same storage as dashboards and scripts (llm_messages.api_id).
func (s *Server) routeApiChat(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/apis/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	exists, err := s.apiExists(r.Context(), currentUser(r).ID, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !exists {
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.getChat(w, r, "api_id", id)
	case http.MethodPut:
		var req struct {
			Messages []ChatMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, jsonError(err), http.StatusBadRequest)
			return
		}
		if err := validateTranscript(req.Messages); err != nil {
			http.Error(w, jsonError(err), http.StatusBadRequest)
			return
		}
		s.putChat(w, r, "api_id", id, req.Messages)
	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}
