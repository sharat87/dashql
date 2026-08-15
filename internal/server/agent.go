package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	deepInfraURL   = "https://api.deepinfra.com/v1/openai/chat/completions"
	deepInfraModel = "deepseek-ai/DeepSeek-V4-Flash-0731"

	// agentChatTimeout bounds a single upstream LLM call. Chat can take a
	// while, but it must not hang the request forever.
	agentChatTimeout = 120 * time.Second

	// agentMaxToolCalls caps how many LLM turns one /api/agent/chat request may
	// run before we give up. Each iteration is one upstream call plus its tool
	// executions; a runaway model must not spin forever on a single request.
	agentMaxToolCalls = 8
)

// ChatMessage is one OpenAI-format message in a dashboard chat transcript. The
// LLM accepts exactly three shapes, all carried by a single struct with
// omitempty fields so JSON round-trips verbatim:
//
//   - user:      {role:"user", content}
//   - assistant: {role:"assistant", content?|null, tool_calls?}
//     (content may be null when the assistant only emits tool_calls)
//   - tool:      {role:"tool", tool_call_id, name, content} — the result the
//     client produced by executing an assistant tool call.
//
// Content is a *string so an assistant tool-call message can carry null.
type ChatMessage struct {
	Role       string         `json:"role"`
	Content    *string        `json:"content"`
	ToolCalls  []ChatToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	Name       string         `json:"name,omitempty"`
}

// ChatToolCall is one assistant request to run a tool, exactly as the API
// expects: an opaque id, the literal "function", and the call's function name
// plus its arguments as a JSON string.
type ChatToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function ChatFunction `json:"function"`
}

// ChatFunction names the tool and carries its arguments as an opaque JSON
// string (the client parses them when executing the call).
type ChatFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// validateTranscript checks every message in a transcript has a valid, complete
// shape for its role. It is used both for POST /api/agent/chat (before the
// upstream call) and PUT /api/dashboards/{id}/chat (before storing).
func validateTranscript(messages []ChatMessage) error {
	for i, m := range messages {
		switch m.Role {
		case "user":
			if m.Content == nil {
				return fmt.Errorf("message %d: user message requires content", i)
			}
		case "assistant":
			if m.Content == nil && len(m.ToolCalls) == 0 {
				return fmt.Errorf("message %d: assistant message requires content or tool_calls", i)
			}
		case "tool":
			if m.ToolCallID == "" || m.Content == nil {
				return fmt.Errorf("message %d: tool message requires tool_call_id and content", i)
			}
		default:
			return fmt.Errorf("message %d: invalid role %q", i, m.Role)
		}
	}
	return nil
}

// agentParam mirrors the frontend form's bind-param metadata (one $placeholder
// in the SQL). It is a distinct, stable subset of BindParam that the agent may
// adjust via set_param.
type agentParam struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
	Default  string `json:"default,omitempty"`
}

// agentForm is the client's live dashboard-edit form state, sent on every
// agentForm is the dashboard-edit form state. The client sends the full form
// with every request; the server runs the tool loop against a server-side copy
// and returns the resulting form. It is stateless across requests — nothing is
// held between them. databaseId is 0 when no database is selected.
type agentForm struct {
	Title       string       `json:"title,omitempty"`
	Description string       `json:"description,omitempty"`
	SQL         string       `json:"sql,omitempty"`
	Params      []agentParam `json:"params,omitempty"`
	DatabaseID  int64        `json:"databaseId"`
}

// agentChatRequest is the POST /api/agent/chat payload. Form is a pointer so a
// missing form key is distinguishable from an empty one (a missing form is
// invalid; a form without databaseId is fine). dashboardId is the dashboard the
// agent is editing: 0 means the dashboard does not exist yet and is created on
// the agent's first persisted edit (see agentChat).
type agentChatRequest struct {
	Messages    []ChatMessage `json:"messages"`
	Form        *agentForm    `json:"form"`
	DashboardID int64         `json:"dashboardId"`
}

// --- prompt & ephemeral context ---------------------------------------------

// systemPrompt is the static system message: identity, the standing rules, and
// tool guidance. It is constant across every request and every turn — nothing
// here is stateful. State that changes (the live form, the target schema) is
// NOT in this message; it is appended to the last message of the transcript via
// ephemeralContext (below), built fresh from each request's form. Keeping it
// out of the system message (and out of the stored transcript) means the model
// never sees stale schema/form state riding an old message.
func systemPrompt() string {
	var b strings.Builder

	b.WriteString("You are an assistant embedded in the dashql dashboard editor. ")
	b.WriteString("You help the user write and adjust the dashboard's Postgres SELECT query and ")
	b.WriteString("its form fields via tool calls. Be concise.\n\n")

	b.WriteString("RULES\n")
	b.WriteString("- Dashboards are read-only SELECT queries.\n")
	b.WriteString("- Bind parameters in the SQL use $name placeholders where name matches [A-Za-z_][A-Za-z0-9_]* ")
	b.WriteString("(e.g. $level) — NOT $1 positional arguments. Declared params are derived automatically from ")
	b.WriteString("the SQL's placeholders, and the UI re-derives them after any SQL change.\n")
	b.WriteString("- Write standard Postgres.\n\n")

	b.WriteString("TOOL GUIDANCE\n")
	b.WriteString("- Prefer replace_in_sql for small, targeted edits: its `old` argument must be an exact substring ")
	b.WriteString("of the current SQL that occurs exactly once.\n")
	b.WriteString("- Use set_sql for full rewrites or brand-new queries.\n")
	b.WriteString("- After any SQL change, params are re-derived automatically from the placeholders.\n")
	b.WriteString("- Every SQL change (set_sql, replace_in_sql) is verified against the selected database before it is ")
	b.WriteString("applied. On failure the edit is NOT applied and the tool reports the verification error — fix the SQL ")
	b.WriteString("and retry. SQL edits also require a database to be selected; pick a database or ask the user to.\n")
	b.WriteString("- Use set_param to set a param's type/required/default after introducing placeholders.\n")
	b.WriteString("- You cannot change the database — only the user picks it. Never invent tables or columns ")
	b.WriteString("that aren't in the schema.\n")

	return b.String()
}

// ephemeralContext renders the volatile part of the context — the current form
// state and, when a database is selected, the target schema's DDL. It is
// appended to the tail of the transcript at request time on a copy and is never
// persisted to llm_messages, so it reflects the live form on every request
// (including mid-turn tool continuations) without ever being replayed from
// stale history.
// ephemeralContext renders the volatile part of the context — the current
// dashboard state (the persisted row the agent is editing) and, when a database
// is selected, the target schema's DDL. It is appended to the tail of the
// transcript at request time on a copy and is never persisted to llm_messages,
// so it reflects the live dashboard on every request (including mid-turn tool
// continuations) without ever being replayed from stale history.
func (s *Server) ephemeralContext(ctx context.Context, d *Dashboard) string {
	var b strings.Builder

	dbID := int64(0)
	if d.DatabaseID != nil {
		dbID = *d.DatabaseID
	}

	b.WriteString("\n\n# DATABASE SCHEMA\n")
	if dbID > 0 {
		b.WriteString("(target database " + fmt.Sprintf("%d", dbID) + " DDL)\n")
		tables, err := s.fetchSchemaDDL(ctx, dbID)
		if err != nil {
			b.WriteString("Schema lookup failed: " + err.Error() + "\n")
		} else if len(tables) == 0 {
			b.WriteString("(no user tables found)\n")
		} else {
			for _, t := range tables {
				b.WriteString(t.DDL)
				b.WriteString("\n\n")
			}
		}
		b.WriteString("Base your SQL only on the tables above.")
	} else {
		b.WriteString("(no database selected — you don't have schema information. ")
		b.WriteString("Ask the user about this if needed; you can't write SQL without it.)")
	}

	b.WriteString("\n\n# CURRENT DASHBOARD\n")
	b.WriteString("The current saved state of the dashboard. Effects of any tool calls earlier in this turn are already applied and persisted.\n")
	state := map[string]any{
		"title":       d.Title,
		"description": d.Description,
		"sql":         d.SQL,
		"params":      d.Params,
	}
	if bs, err := json.Marshal(state); err == nil {
		b.Write(bs)
	}

	return b.String()
}

// appendEphemeralContext returns a copy of the transcript with the ephemeral
// context appended to its last message. Only the last message carries the
// snapshot, and the append is done on a copy — the caller's slice and the
// stored transcript are untouched, so the injected state never accumulates or
// persists. The injected suffix describes the current form on every request.
func appendEphemeralContext(messages []ChatMessage, suffix string) []ChatMessage {
	if len(messages) == 0 {
		return messages
	}
	out := make([]ChatMessage, len(messages))
	copy(out, messages)
	last := len(out) - 1

	// Users and tool results both carry plain text content; append to either.
	switch out[last].Role {
	case "user", "tool":
		if out[last].Content == nil {
			cp := ""
			out[last].Content = &cp
		}
		joined := *out[last].Content + suffix
		out[last].Content = &joined
	}
	return out
}

// fetchSchemaDDL reuses the existing schema dump (connectDatabase +
// schemaQueryColumns + schemaQueryConstraints + renderSchema) to produce the
// ordered list of user-table CREATE TABLE statements for database id.
func (s *Server) fetchSchemaDDL(ctx context.Context, id int64) ([]schemaTable, error) {
	conn, err := s.connectDatabase(ctx, id)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)

	tables, err := schemaQueryColumns(ctx, conn)
	if err != nil {
		return nil, err
	}
	if err := schemaQueryConstraints(ctx, conn, tables); err != nil {
		return nil, err
	}
	return renderSchema(tables), nil
}

// --- tools (server-defined, executed server-side) --------------------------

// chatTool is an OpenAI-format function tool declaration sent to the LLM. The
// server executes these against its working copy of the form on every turn.
type chatTool struct {
	Type     string       `json:"type"`
	Function chatToolFunc `json:"function"`
}

type chatToolFunc struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

func rawJSON(s string) json.RawMessage { return json.RawMessage(s) }

// agentTools returns the fixed set of tools the agent may call. There is
// deliberately no tool to change the database.
func agentTools() []chatTool {
	paramProps := `{"name":{"type":"string","description":"The $placeholder name, without the $."},` +
		`"type":{"type":"string","enum":["text","number","bool","date"],"description":"The param's value type."},` +
		`"required":{"type":"boolean","description":"Whether a value for this param is required."},` +
		`"default":{"type":"string","description":"A default value (as a string)."}}`
	return []chatTool{
		{
			Type: "function",
			Function: chatToolFunc{
				Name:        "set_title",
				Description: "Set the dashboard's title.",
				Parameters:  rawJSON(`{"type":"object","properties":{"title":{"type":"string","description":"The new dashboard title."}},"required":["title"]}`),
			},
		},
		{
			Type: "function",
			Function: chatToolFunc{
				Name:        "set_description",
				Description: "Set the dashboard's description. May be an empty string to clear it.",
				Parameters:  rawJSON(`{"type":"object","properties":{"description":{"type":"string","description":"The new description (may be empty)."}},"required":["description"]}`),
			},
		},
		{
			Type: "function",
			Function: chatToolFunc{
				Name:        "set_sql",
				Description: "Replace the entire SQL query with a new one. Use for full rewrites or a brand-new query.",
				Parameters:  rawJSON(`{"type":"object","properties":{"sql":{"type":"string","description":"The complete new Postgres SELECT query."}},"required":["sql"]}`),
			},
		},
		{
			Type: "function",
			Function: chatToolFunc{
				Name:        "replace_in_sql",
				Description: "Replace the single exact occurrence of `old` in the current SQL with `new`. `old` must be an exact substring of the current SQL occurring exactly once; it fails otherwise. Use for small, targeted edits.",
				Parameters: rawJSON(`{"type":"object","properties":` +
					`{"old":{"type":"string","description":"The exact substring of the current SQL to replace (must occur exactly once)."},` +
					`"new":{"type":"string","description":"The replacement text."}},"required":["old","new"]}`),
			},
		},
		{
			Type: "function",
			Function: chatToolFunc{
				Name:        "set_param",
				Description: "Update metadata (type/required/default) of an existing param — a $placeholder currently present in the SQL. Unknown names fail.",
				Parameters:  rawJSON(`{"type":"object","properties":` + paramProps + `,"required":["name"]}`),
			},
		},
	}
}

// --- tool execution (server-side) ------------------------------------------

// agentParamByName preserves existing param metadata when a SQL change
// re-derives the placeholder set: params survive by name, new placeholders
// start as optional text params, and placeholders that disappear are dropped.
// The returned set is always exactly the placeholder set. This mirrors the
// client's old mergeParams so server-side execution produces identical results.
func parseAgentParamNames(sql string) []string {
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

func mergeAgentParams(sql string, existing []BindParam) []BindParam {
	byName := map[string]BindParam{}
	for _, p := range existing {
		byName[p.Name] = p
	}
	names := parseAgentParamNames(sql)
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

// userQueryError turns an error from executing a user's SQL into the message
// to surface back to the model. A Postgres error is the query's own fault — a
// missing table, a bad column, a typo — so its message is surfaced verbatim.
func userQueryError(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Message
	}
	return err.Error()
}

// verifyFormSQL runs a would-be SQL body against a database in a read-only
// transaction (never reading any rows) and returns a user-facing error string,
// "" on success. Params are bound loose with their declared defaults, mirroring
// how the form verifies before save. Used by the SQL-editing tools to confirm
// a query runs before it is applied.
func (s *Server) verifyFormSQL(ctx context.Context, databaseID int64, sql string, params []BindParam) string {
	values := map[string]any{}
	for _, p := range params {
		if p.Default != "" {
			values[p.Name] = p.Default
		}
	}
	if err := s.verifySQL(ctx, databaseID, sql, params, values); err != nil {
		return userQueryError(err)
	}
	return ""
}

// agentParamsToBind converts the client form's param shape (a subset of the
// stored spec) to the persistent BindParam shape used on a Dashboard.
func agentParamsToBind(ps []agentParam) []BindParam {
	out := make([]BindParam, 0, len(ps))
	for _, p := range ps {
		out = append(out, BindParam{Name: p.Name, Type: p.Type, Required: p.Required, Default: p.Default})
	}
	return out
}

// dashboardToAgentForm converts a Dashboard back to the client-facing form
// shape carried in the /api/agent/chat response.
func dashboardToAgentForm(d *Dashboard) agentForm {
	f := agentForm{
		Title:       d.Title,
		Description: d.Description,
		SQL:         d.SQL,
	}
	if d.DatabaseID != nil {
		f.DatabaseID = *d.DatabaseID
	}
	for _, p := range d.Params {
		f.Params = append(f.Params, agentParam{Name: p.Name, Type: p.Type, Required: p.Required, Default: p.Default})
	}
	return f
}

// executeTool applies a single assistant tool call to the dashboard row the
// agent is editing and returns the one-line result ("ok" or "error: ...") that
// becomes the tool-role message content, plus whether a field actually changed
// (and therefore must be persisted). It mutates dash in place. SQL-changing
// tools (set_sql, replace_in_sql) verify the new SQL against the configured
// database before applying: on failure (or with no database selected) the edit
// is NOT applied and the verification error is returned so the model can
// correct and retry.
func (s *Server) executeTool(ctx context.Context, dash *Dashboard, call ChatToolCall) (string, bool) {
	var args map[string]any
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return "error: invalid arguments", false
	}
	str := func(k string) (string, bool) {
		v, ok := args[k].(string)
		return v, ok
	}

	dbID := int64(0)
	if dash.DatabaseID != nil {
		dbID = *dash.DatabaseID
	}

	switch call.Function.Name {
	case "set_title":
		if v, ok := str("title"); ok {
			dash.Title = v
			return "ok", true
		}
		return "error: missing title", false

	case "set_description":
		if v, ok := str("description"); ok {
			dash.Description = v
			return "ok", true
		}
		return "error: missing description", false

	case "set_sql":
		newSQL, ok := str("sql")
		if !ok {
			return "error: missing sql", false
		}
		newParams := mergeAgentParams(newSQL, dash.Params)
		if dbID <= 0 {
			return "error: no database selected, can't verify SQL", false
		}
		if msg := s.verifyFormSQL(ctx, dbID, newSQL, newParams); msg != "" {
			return "error: verification failed: " + msg, false
		}
		dash.SQL = newSQL
		dash.Params = newParams
		return "ok", true

	case "replace_in_sql":
		old, ok1 := str("old")
		new, ok2 := str("new")
		if !ok1 || !ok2 {
			return "error: missing old/new", false
		}
		idx := -1
		count := 0
		from := 0
		for {
			i := strings.Index(dash.SQL[from:], old)
			if i == -1 {
				break
			}
			count++
			idx = from + i
			from = idx + 1
			if count > 1 {
				break
			}
		}
		if count == 0 {
			return "error: old not found", false
		}
		if count > 1 {
			return "error: old appears more than once", false
		}
		newSQL := dash.SQL[:idx] + new + dash.SQL[idx+len(old):]
		newParams := mergeAgentParams(newSQL, dash.Params)
		if dbID <= 0 {
			return "error: no database selected, can't verify SQL", false
		}
		if msg := s.verifyFormSQL(ctx, dbID, newSQL, newParams); msg != "" {
			return "error: verification failed: " + msg, false
		}
		dash.SQL = newSQL
		dash.Params = newParams
		return "ok", true

	case "set_param":
		name, ok := str("name")
		if !ok {
			return "error: missing name", false
		}
		idx := -1
		for i := range dash.Params {
			if dash.Params[i].Name == name {
				idx = i
				break
			}
		}
		if idx < 0 {
			return "error: no param named $" + name, false
		}
		p := &dash.Params[idx]
		if v, present := args["type"]; present {
			t, ok := v.(string)
			if !ok || !paramTypes[t] {
				return "error: invalid type", false
			}
			p.Type = t
		}
		if v, present := args["required"]; present {
			b, ok := v.(bool)
			if !ok {
				return "error: invalid required", false
			}
			p.Required = b
		}
		if v, present := args["default"]; present {
			d, ok := v.(string)
			if !ok {
				return "error: invalid default", false
			}
			p.Default = d
		}
		return "ok", true

	default:
		return "error: unknown tool", false
	}
}

// --- POST /api/agent/chat ---------------------------------------------------

// deepInfraRequest is the OpenAI-compatible chat-completions body we send. We
// deliberately set no temperature or other extras.
type deepInfraRequest struct {
	Model      string        `json:"model"`
	Messages   []ChatMessage `json:"messages"`
	Tools      []chatTool    `json:"tools"`
	ToolChoice string        `json:"tool_choice"`
}

// deepInfraResponse is the slice of the upstream response we need; anything the
// model returns verbatim (role, content, tool_calls) is echoed as the
// assistant message.
type deepInfraResponse struct {
	Choices []struct {
		Message ChatMessage `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// callDeepInfra runs one upstream LLM call: it prepends the static system
// message, sends the given transcript (already carrying the ephemeral
// context snapshot on its last message) with the tool definitions, and returns
// the assistant message verbatim. The caller owns orchestration across calls.
func (s *Server) callDeepInfra(ctx context.Context, apiKey string, messages []ChatMessage) (ChatMessage, error) {
	prompt := systemPrompt()
	system := ChatMessage{Role: "system", Content: &prompt}
	msgs := make([]ChatMessage, 0, len(messages)+1)
	msgs = append(msgs, system)
	msgs = append(msgs, messages...)

	body := deepInfraRequest{
		Model:      deepInfraModel,
		Messages:   msgs,
		Tools:      agentTools(),
		ToolChoice: "auto",
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return ChatMessage{}, err
	}

	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, deepInfraURL, bytes.NewReader(payload))
	if err != nil {
		return ChatMessage{}, err
	}
	upReq.Header.Set("Content-Type", "application/json")
	upReq.Header.Set("Authorization", "Bearer "+apiKey)

	client := &http.Client{Timeout: agentChatTimeout}
	resp, err := client.Do(upReq)
	if err != nil {
		return ChatMessage{}, fmt.Errorf("upstream request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return ChatMessage{}, fmt.Errorf("reading upstream response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		snippet := string(respBody)
		if len(snippet) > 300 {
			snippet = snippet[:300]
		}
		return ChatMessage{}, fmt.Errorf("upstream returned %d: %s", resp.StatusCode, snippet)
	}

	var dr deepInfraResponse
	if err := json.Unmarshal(respBody, &dr); err != nil {
		return ChatMessage{}, fmt.Errorf("parsing upstream response: %w", err)
	}
	if len(dr.Choices) == 0 {
		return ChatMessage{}, errors.New("upstream returned no choices")
	}
	return dr.Choices[0].Message, nil
}

// agentChat handles POST /api/agent/chat — the server owns the whole tool loop.
// It validates the transcript and form, then runs the agent loop against a
// server-side working copy of the form: each iteration appends the ephemeral
// context snapshot (live form + schema) to the last message, calls DeepInfra,
// and executes any tool call server-side against the working copy. SQL-editing
// tools verify the new SQL against the selected database before applying (see
// executeTool). The turn ends when the model stops calling tools or the cap is
// hit, and the complete transcript plus the resulting form are returned so the
// client can commit them wholesale. Validation failures are 400 before any
// upstream call.
func (s *Server) agentChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	var req agentChatRequest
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

	form := *req.Form
	if form.Params == nil {
		form.Params = []agentParam{}
	}

	// Establish the dashboard the agent is editing. In edit mode we load the
	// persisted row (the database is the authoritative source — the client
	// form is a just-view of it, so the agent sees the last saved state). In
	// create mode there is no row yet, so the agent builds a brand-new one and
	// creates it on its first persisted edit. A database is a hard prerequisite
	// either way (the agent needs schema + verification), so require it up
	// front for creation rather than discovering it mid-turn.
	var dash *Dashboard
	if req.DashboardID > 0 {
		d, err := s.fetchDashboard(r.Context(), req.DashboardID)
		if err != nil {
			if errors.Is(err, errNotFound) {
				http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
				return
			}
			writeErr(w, err)
			return
		}
		dash = d
	} else {
		if form.DatabaseID <= 0 {
			http.Error(w, `{"error":"select a database first — the agent needs one to build and verify the dashboard's SQL"}`, http.StatusBadRequest)
			return
		}
		dbID := form.DatabaseID
		dash = &Dashboard{
			Title:       form.Title,
			Description: form.Description,
			SQL:         form.SQL,
			Params:      agentParamsToBind(form.Params),
			DatabaseID:  &dbID,
		}
	}

	// transcript grows with each assistant + tool message; the client re-sends
	// the full history each turn, so we start from it.
	transcript := req.Messages
	stopped := false

	for i := 0; i < agentMaxToolCalls; i++ {
		// Fresh snapshot of the live dashboard + schema on the last message, on
		// a copy — never persisted, never replayed stale.
		withSnapshot := appendEphemeralContext(transcript, s.ephemeralContext(r.Context(), dash))

		assistant, err := s.callDeepInfra(r.Context(), apiKey, withSnapshot)
		if err != nil {
			http.Error(w, jsonError(err), http.StatusBadGateway)
			return
		}
		transcript = append(transcript, assistant)

		calls := assistant.ToolCalls
		if len(calls) == 0 {
			stopped = true
			break
		}
		for _, call := range calls {
			result, changed := s.executeTool(r.Context(), dash, call)
			// A successful tool call mutates the dashboard; persist it so the
			// edit IS the save. On the first persisted edit in create mode the
			// row is created here.
			if changed {
				if dash.ID == 0 {
					if err := s.createDashboardRow(r.Context(), dash); err != nil {
						writeErr(w, err)
						return
					}
				} else if err := s.updateDashboardRow(r.Context(), dash); err != nil {
					writeErr(w, err)
					return
				}
			}
			transcript = append(transcript, ChatMessage{
				Role:       "tool",
				ToolCallID: call.ID,
				Name:       call.Function.Name,
				Content:    &result,
			})
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"messages":    transcript,
		"form":        dashboardToAgentForm(dash),
		"dashboardId": dash.ID,
		"stopped":     stopped,
	})
}

// --- GET/PUT /api/dashboards/{id}/chat --------------------------------------

// routeDashboardChat dispatches the {id}/chat sub-resource by method.
func (s *Server) routeDashboardChat(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.getDashboardChat(w, r)
	case http.MethodPut:
		s.putDashboardChat(w, r)
	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

// dashboardExists reports whether a dashboard row exists — the get/put chat
// handlers need it to tell a missing dashboard (404) apart from a present one
// with no messages yet (200 with []).
func (s *Server) dashboardExists(ctx context.Context, id int64) (bool, error) {
	var exists bool
	err := s.db.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM dashboards WHERE id = $1)`, id).Scan(&exists)
	return exists, err
}

// getDashboardChat handles GET /api/dashboards/{id}/chat — reads the stored
// transcript (one llm_messages row per message, ordered by seq). Missing
// dashboard -> 404.
func (s *Server) getDashboardChat(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/dashboards/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	exists, err := s.dashboardExists(r.Context(), id)
	if err != nil {
		handleQueryErr(w, err)
		return
	}
	if !exists {
		handleQueryErr(w, errNotFound)
		return
	}

	rows, err := s.db.Query(r.Context(), `
		SELECT role, content, tool_calls, tool_call_id, name
		FROM llm_messages WHERE dashboard_id = $1 ORDER BY seq`, id)
	if err != nil {
		handleQueryErr(w, err)
		return
	}
	defer rows.Close()

	messages := []ChatMessage{}
	for rows.Next() {
		var m ChatMessage
		// Nullable columns scan into optionals: tool_calls is re-marshaled
		// from its jsonb storage, content/tool_call_id/name stay NULL when
		// the message shape doesn't use them.
		var toolCalls json.RawMessage
		var toolCallID, name *string
		if err := rows.Scan(&m.Role, &m.Content, &toolCalls, &toolCallID, &name); err != nil {
			handleQueryErr(w, err)
			return
		}
		if toolCalls != nil {
			if err := json.Unmarshal(toolCalls, &m.ToolCalls); err != nil {
				handleQueryErr(w, err)
				return
			}
		}
		if toolCallID != nil {
			m.ToolCallID = *toolCallID
		}
		if name != nil {
			m.Name = *name
		}
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		handleQueryErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": messages})
}

// putDashboardChat handles PUT /api/dashboards/{id}/chat — validates and stores
// the transcript by atomically replacing the dashboard's llm_messages rows:
// the client owns the whole thread, so a save is DELETE + INSERT in one
// transaction with seq equal to the array index. Missing dashboard -> 404.
func (s *Server) putDashboardChat(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/dashboards/")
	if !ok {
		http.NotFound(w, r)
		return
	}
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

	tx, err := s.db.Begin(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	defer tx.Rollback(r.Context())

	var exists bool
	if err := tx.QueryRow(r.Context(),
		`SELECT EXISTS(SELECT 1 FROM dashboards WHERE id = $1)`, id).Scan(&exists); err != nil {
		writeErr(w, err)
		return
	}
	if !exists {
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		return
	}

	if _, err := tx.Exec(r.Context(),
		`DELETE FROM llm_messages WHERE dashboard_id = $1`, id); err != nil {
		writeErr(w, err)
		return
	}
	for i, m := range req.Messages {
		var toolCalls json.RawMessage
		if m.ToolCalls != nil {
			toolCalls, err = json.Marshal(m.ToolCalls)
			if err != nil {
				writeErr(w, err)
				return
			}
		}
		var toolCallID, name *string
		if m.ToolCallID != "" {
			toolCallID = &m.ToolCallID
		}
		if m.Name != "" {
			name = &m.Name
		}
		if _, err := tx.Exec(r.Context(), `
			INSERT INTO llm_messages (dashboard_id, seq, role, content, tool_calls, tool_call_id, name)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			id, i, m.Role, m.Content, toolCalls, toolCallID, name); err != nil {
			writeErr(w, err)
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
