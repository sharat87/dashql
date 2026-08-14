package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	deepInfraURL   = "https://api.deepinfra.com/v1/openai/chat/completions"
	deepInfraModel = "deepseek-ai/DeepSeek-V4-Flash-0731"

	// agentChatTimeout bounds a single upstream LLM call. Chat can take a
	// while, but it must not hang the request forever.
	agentChatTimeout = 120 * time.Second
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
// request. databaseId is omitted/0 when no database is selected. The server is
// stateless: it holds no draft, only the transcript column; every request
// re-sends the full form + transcript.
type agentForm struct {
	Title       string       `json:"title,omitempty"`
	Description string       `json:"description,omitempty"`
	SQL         string       `json:"sql,omitempty"`
	Params      []agentParam `json:"params,omitempty"`
	DatabaseID  int64        `json:"databaseId"`
}

// agentChatRequest is the POST /api/agent/chat payload. Form is a pointer so a
// missing form key is distinguishable from an empty one (a missing form is
// invalid; a form without databaseId is fine).
type agentChatRequest struct {
	Messages []ChatMessage `json:"messages"`
	Form     *agentForm    `json:"form"`
}

// --- system prompt ---------------------------------------------------------

// buildSystemPrompt assembles the system message from the current form state.
// When a database is selected it fetches the full schema DDL; if that fails it
// says so inline rather than failing the request — the model can still answer
// general questions, it just must not invent tables it can't see.
func (s *Server) buildSystemPrompt(ctx context.Context, form agentForm) string {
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

	b.WriteString("CURRENT FORM STATE (JSON)\n")
	state := map[string]any{
		"title":       form.Title,
		"description": form.Description,
		"sql":         form.SQL,
		"params":      form.Params,
	}
	if bs, err := json.Marshal(state); err == nil {
		b.Write(bs)
	}
	b.WriteString("\n\n")

	if form.DatabaseID > 0 {
		b.WriteString("SCHEMA (target database " + fmt.Sprintf("%d", form.DatabaseID) + " DDL)\n")
		tables, err := s.fetchSchemaDDL(ctx, form.DatabaseID)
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
		b.WriteString("Base your SQL only on the tables above.\n\n")
	} else {
		b.WriteString("The user has not selected a database, so you don't have schema information. ")
		b.WriteString("Ask the user about this if needed — you can't write SQL unless you have schema information.\n\n")
	}

	b.WriteString("TOOL GUIDANCE\n")
	b.WriteString("- Prefer replace_in_sql for small, targeted edits: its `old` argument must be an exact substring ")
	b.WriteString("of the current SQL that occurs exactly once.\n")
	b.WriteString("- Use set_sql for full rewrites or brand-new queries.\n")
	b.WriteString("- After any SQL change, params are re-derived automatically from the placeholders.\n")
	b.WriteString("- Use set_param to set a param's type/required/default after introducing placeholders.\n")
	b.WriteString("- You cannot change the database — only the user picks it. Never invent tables or columns ")
	b.WriteString("that aren't in the schema.\n")

	return b.String()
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

// --- tools (server-defined, executed client-side) --------------------------

// chatTool is an OpenAI-format function tool declaration sent to the LLM. The
// client actually executes these against the live form draft.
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
				Description: "Update metadata (type/required/default) of an existing param — a $placeholder currently present in the SQL. Unknown names fail client-side.",
				Parameters:  rawJSON(`{"type":"object","properties":` + paramProps + `,"required":["name"]}`),
			},
		},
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

// agentChat handles POST /api/agent/chat — a stateless proxy. It validates the
// transcript, prepends the freshly-built system prompt, calls DeepInfra with
// the tool definitions, and returns the assistant message as-is. Validation
// failures are returned as 400 before any upstream call.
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

	prompt := s.buildSystemPrompt(r.Context(), *req.Form)
	system := ChatMessage{Role: "system", Content: &prompt}
	messages := make([]ChatMessage, 0, len(req.Messages)+1)
	messages = append(messages, system)
	messages = append(messages, req.Messages...)

	body := deepInfraRequest{
		Model:      deepInfraModel,
		Messages:   messages,
		Tools:      agentTools(),
		ToolChoice: "auto",
	}
	payload, err := json.Marshal(body)
	if err != nil {
		http.Error(w, jsonError(err), http.StatusInternalServerError)
		return
	}

	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, deepInfraURL, bytes.NewReader(payload))
	if err != nil {
		http.Error(w, jsonError(err), http.StatusInternalServerError)
		return
	}
	upReq.Header.Set("Content-Type", "application/json")
	upReq.Header.Set("Authorization", "Bearer "+apiKey)

	client := &http.Client{Timeout: agentChatTimeout}
	resp, err := client.Do(upReq)
	if err != nil {
		http.Error(w, jsonError(fmt.Errorf("upstream request failed: %v", err)), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		http.Error(w, jsonError(fmt.Errorf("reading upstream response: %v", err)), http.StatusBadGateway)
		return
	}
	if resp.StatusCode != http.StatusOK {
		snippet := string(respBody)
		if len(snippet) > 300 {
			snippet = snippet[:300]
		}
		http.Error(w, jsonError(fmt.Errorf("upstream returned %d: %s", resp.StatusCode, snippet)), http.StatusBadGateway)
		return
	}

	var dr deepInfraResponse
	if err := json.Unmarshal(respBody, &dr); err != nil {
		http.Error(w, jsonError(fmt.Errorf("parsing upstream response: %v", err)), http.StatusBadGateway)
		return
	}
	if len(dr.Choices) == 0 {
		http.Error(w, `{"error":"upstream returned no choices"}`, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": dr.Choices[0].Message})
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
