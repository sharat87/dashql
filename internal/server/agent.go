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
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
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

	// executeSQLMaxRows caps how many rows an approved agent query may read back
	// into the transcript; the agent needs shape signal, not the whole table.
	executeSQLMaxRows = 20
	// executeSQLMaxCell bounds each cell rendered into the transcript so a
	// single huge value (a giant jsonb, blob, or text) can't blow the token
	// budget for the rest of the conversation.
	executeSQLMaxCell = 200
	// executeSQLTimeout bounds one approved agent query running in the read-only
	// transaction, so a slow/large scan becomes a clean error instead of a hang.
	executeSQLTimeout = 15 * time.Second

	// toolExecuteSQL is the name of the approved-only SELECT tool. It can never
	// be run autonomously: the only path to resolution is an explicit user
	// approval carried on a follow-up request.
	toolExecuteSQL = "execute_sql"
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

// agentForm is the dashboard-edit form state. The client sends the full form
// with every request; the server runs the tool loop against a server-side copy
// and returns the resulting form. It is stateless across requests — nothing is
// held between them. databaseId is 0 when no database is selected. Params carry
// no metadata — they are the SQL's $placeholder names, derived server-side from
// the SQL (see paramsFromSQL), never authored by the client or the agent.
type agentForm struct {
	Title       string      `json:"title,omitempty"`
	Description string      `json:"description,omitempty"`
	SQL         string      `json:"sql,omitempty"`
	Params      []BindParam `json:"params,omitempty"`
	DatabaseID  int64       `json:"databaseId"`
}

// agentChatRequest is the POST /api/agent/chat payload. Form is a pointer so a
// missing form key is distinguishable from an empty one (a missing form is
// invalid; a form without databaseId is fine). dashboardId is the dashboard the
// agent is editing: 0 means the dashboard does not exist yet and is created on
// the agent's first persisted edit (see agentChat).
//
// Approvals, when present, resolve one or more execute_sql the agent issued on
// a prior request that the server paused for user consent. It is the ONLY way
// an execute_sql ever runs — the transcript the client re-sends still ends with
// the assistant's unanswered tool calls, and this field supplies the user's
// verdict for each (see resolveApprovals). The client sends a verdict for every
// query it was asked about, approving the checked ones and denying the rest, so
// no pending query is left unresolved. No autonomous execution path exists.
type agentChatRequest struct {
	Messages    []ChatMessage   `json:"messages"`
	Form        *agentForm      `json:"form"`
	DashboardID int64           `json:"dashboardId"`
	Approvals   []agentApproval `json:"approvals,omitempty"`
}

// agentApproval is a user's verdict on one pending execute_sql, attached to the
// request that resumes a paused turn. Approved runs the query and the server
// appends real rows as the tool result; denied appends a denial message (with
// the user's optional reason) telling the agent not to proceed.
type agentApproval struct {
	ToolCallID string `json:"toolCallId"`
	Approved   bool   `json:"approved"`
	Reason     string `json:"reason,omitempty"`
}

// agentPendingQuery describes one execute_sql the agent wants to run that is
// waiting on the user's approval control. The client renders all pending
// queries it's sent as an approval list and answers each via the `approvals`
// field on a follow-up request.
type agentPendingQuery struct {
	ToolCallID string `json:"toolCallId"`
	SQL        string `json:"sql"`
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
	b.WriteString("(e.g. $level) — NOT $1 positional arguments. Params are a pure function of the SQL: ")
	b.WriteString("the set of params is exactly the set of $placeholders, re-derived on every SQL change. ")
	b.WriteString("You never declare, add, remove, or set metadata on params — editing the SQL is the only ")
	b.WriteString("way to change them.\n")
	b.WriteString("- Write standard Postgres.\n")
	b.WriteString("- Money/currency columns should be rounded to 2 decimal places in the SELECT (e.g. wrap them in ")
	b.WriteString("ROUND(...::numeric, 2)) unless the user asks otherwise.\n\n")

	b.WriteString("TOOL GUIDANCE\n")
	b.WriteString("- Prefer replace_in_sql for small, targeted edits: its `old` argument must be an exact substring ")
	b.WriteString("of the current SQL that occurs exactly once. Consecutive replace_in_sql calls in a single message are ")
	b.WriteString("applied to the SQL and then verified together as one change — so use several in one message when a ")
	b.WriteString("column must move in more than one place at once (e.g. SELECT, GROUP BY).\n")
	b.WriteString("- Use set_sql for full rewrites or brand-new queries. When you set a brand-new or fully-rewritten query ")
	b.WriteString("and the dashboard has no title yet, also set an appropriate descriptive title (set_title) rather than ")
	b.WriteString("leaving it empty.\n")
	b.WriteString("- Every SQL change (set_sql, replace_in_sql) is verified against the selected database before it is ")
	b.WriteString("applied. On failure the edit is NOT applied and the tool reports the verification error — fix the SQL ")
	b.WriteString("and retry. SQL edits also require a database to be selected; pick a database or ask the user to.\n")
	b.WriteString("- You cannot change the database — only the user picks it. Never invent tables or columns ")
	b.WriteString("that aren't in the schema.\n")
	b.WriteString("- You may run read-only SELECT queries against the database (execute_sql) to inspect the shape of the data — ")
	b.WriteString("column vocabulary, date formats, sample rows, join-key formats. Keep them minimal and small-result, and always ")
	b.WriteString("LIMIT them. Every execute_sql must be approved by the user before it runs. If you need several inspections, ")
	b.WriteString("issue all the execute_sql calls you need in a single assistant message — they are presented to the user as one ")
	b.WriteString("approval list they can check and submit at once. If the user denies a query, ")
	b.WriteString("they may include a reason; adjust your next attempt accordingly and do not repeatedly retry the same query.\n")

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
func (s *Server) ephemeralContext(ctx context.Context, userID int64, d *Dashboard) string {
	var b strings.Builder

	dbID := int64(0)
	if d.DatabaseID != nil {
		dbID = *d.DatabaseID
	}

	b.WriteString("\n\n# DATABASE SCHEMA\n")
	if dbID > 0 {
		b.WriteString("(target database " + fmt.Sprintf("%d", dbID) + " DDL)\n")
		tables, err := s.fetchSchemaDDL(ctx, userID, dbID)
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
// ordered list of user-table CREATE TABLE statements for database id. The
// fetch is user-scoped so the agent only ever sees the schema of a database
// the owner controls.
func (s *Server) fetchSchemaDDL(ctx context.Context, userID, id int64) ([]schemaTable, error) {
	conn, err := s.connectDatabase(ctx, userID, id)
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
				Name:        toolExecuteSQL,
				Description: "Run any read-only SELECT query against the selected database and return its rows. Use for minimal, small-result, simple queries to inspect data shapes: distinct values of a column, a few sample rows, join-key formats, date/time formats. Always LIMIT your results and fetch only what you need. This tool is never run autonomously — the user must approve each query before it executes; if they deny it (they may give a reason), adjust your approach and do not retry the same query.",
				Parameters: rawJSON(`{"type":"object","properties":` +
					`{"sql":{"type":"string","description":"A read-only SELECT query. Prefer small results with LIMIT."}},"required":["sql"]}`),
			},
		},
	}
}

// --- tool execution (server-side) ------------------------------------------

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
// verifyFormSQL infers a would-be SQL body's params against the configured
// database — the Parse that doubles as verification. It returns the inferred
// params (names from the SQL, types from the target schema) and a user-facing
// error string, "" on success. The agent's SQL-editing tools use this so a SQL
// change is verified AND its param types re-inferred in one step: on a
// non-empty msg the edit is not applied and the tool reports the error; on
// success the inferred params are persisted with the new SQL.
func (s *Server) verifyFormSQL(ctx context.Context, userID, databaseID int64, sql string) ([]BindParam, string) {
	ps, err := s.inferParamsForDB(ctx, userID, databaseID, sql)
	if err != nil {
		return paramsFromSQL(sql), userQueryError(err)
	}
	return ps, ""
}

// dashboardToAgentForm converts a Dashboard back to the client-facing form
// shape carried in the /api/agent/chat response. Params are just names now
// (derived from the SQL), so they copy straight across.
func dashboardToAgentForm(d *Dashboard) agentForm {
	f := agentForm{
		Title:       d.Title,
		Description: d.Description,
		SQL:         d.SQL,
		Params:      d.Params,
	}
	if d.DatabaseID != nil {
		f.DatabaseID = *d.DatabaseID
	}
	return f
}

// executeAgentQuery runs a user-approved read-only SELECT against the selected
// database and renders a compact summary for the transcript: up to
// executeSQLMaxRows rows, each cell truncated to executeSQLMaxCell runes. It
// runs in a read-only transaction (AccessMode ReadOnly) so an approved query is
// still forbidden from writing to or locking rows on the target database — a
// data-modifying CTE, a side-effecting function, or SELECT ... FOR UPDATE all
// fail in that mode, keeping the approval boundary about *content* consent, not
// capability. The query is only ever a SELECT the user explicitly approved.
// databaseID must be > 0; the caller guards that.
func (s *Server) executeAgentQuery(ctx context.Context, userID, databaseID int64, sql string) string {
	conn, err := s.connectDatabase(ctx, userID, databaseID)
	if err != nil {
		return "error: " + err.Error()
	}
	defer conn.Close(ctx)

	qctx, cancel := context.WithTimeout(ctx, executeSQLTimeout)
	defer cancel()

	bg, err := conn.BeginTx(qctx, pgx.TxOptions{
		AccessMode: pgx.ReadOnly,
		IsoLevel:   pgx.RepeatableRead,
	})
	if err != nil {
		return "error: " + err.Error()
	}
	defer bg.Rollback(qctx)

	rows, err := bg.Query(qctx, sql)
	if err != nil {
		return "error: " + userQueryError(err)
	}
	cols := rows.FieldDescriptions()
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = string(c.Name)
	}

	out := [][]any{}
	truncated := false
	for rows.Next() {
		if len(out) >= executeSQLMaxRows {
			truncated = true
			break
		}
		vals, err := rows.Values()
		if err != nil {
			return "error: " + err.Error()
		}
		out = append(out, vals)
	}
	if err := rows.Err(); err != nil {
		return "error: " + err.Error()
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "error: " + err.Error()
	}
	if err := bg.Commit(qctx); err != nil {
		return "error: " + err.Error()
	}

	// Render a compact JSON/structured text the model can read without burning
	// its token budget on huge cells.
	var cellVal = func(v any) any {
		switch t := v.(type) {
		case []byte:
			return "<binary " + strconv.Itoa(len(t)) + " bytes>"
		case nil:
			return nil
		}
		str := fmt.Sprintf("%v", v)
		if n := len([]rune(str)); n > executeSQLMaxCell {
			str = string([]rune(str)[:executeSQLMaxCell]) + "…"
		}
		return str
	}

	rowsJSON := make([]any, len(out))
	for i, r := range out {
		obj := make(map[string]any, len(names))
		for j, c := range names {
			obj[c] = cellVal(r[j])
		}
		rowsJSON[i] = obj
	}

	var sb strings.Builder
	confirmed := len(out)
	if len(out) == executeSQLMaxRows && truncated {
		sb.WriteString(fmt.Sprintf("First %d rows (more may exist):\n", confirmed))
	} else {
		sb.WriteString(fmt.Sprintf("%d row(s):\n", confirmed))
	}
	if bs, err := json.Marshal(rowsJSON); err == nil {
		sb.Write(bs)
	} else {
		sb.WriteString("(could not render rows)")
	}
	return sb.String()
}

// pendingToolCall scans the transcript for the assistant-issued tool call with
// the given id; if found with no answering tool-role message yet, it returns
// the call. A pending call is one the agent emitted that has not been resolved
// (approved/denied). Used both to detect that the turn must pause for approval
// and to locate the pending call on a resume request.
func pendingToolCall(messages []ChatMessage, id string) *ChatToolCall {
	var found *ChatToolCall
	for _, m := range messages {
		if m.Role == "assistant" {
			for i := range m.ToolCalls {
				if m.ToolCalls[i].ID == id {
					c := m.ToolCalls[i]
					found = &c
				}
			}
		}
	}
	if found == nil {
		return nil
	}
	// An answering tool message clears the pending state.
	for _, m := range messages {
		if m.Role == "tool" && m.ToolCallID == id {
			return nil
		}
	}
	return found
}

// countReplacements returns how many times old occurs as a substring of src,
// along with the index of its first occurrence (or -1 when it never occurs).
// Used by the replace_in_sql machinery to enforce the "old must occur exactly
// once" rule (count) and to know where to splice (idx).
func countReplacements(old, src string) (count int, idx int) {
	idx = -1
	count = 0
	from := 0
	for {
		i := strings.Index(src[from:], old)
		if i == -1 {
			break
		}
		count++
		if count == 1 {
			idx = from + i
		}
		from += i + 1
		if count > 1 {
			break
		}
	}
	return count, idx
}

// executeReplaceBatch applies a run of consecutive replace_in_sql calls from a
// single assistant message as one atomic change. The model issues several
// replace_in_sql calls together when it wants a set of coordinated edits to the
// SQL — and those edits are often individually invalid, because each half of a
// coupled change (e.g. a column used in both SELECT and GROUP BY) only becomes
// valid once all halves are applied. Verifying each replacement in isolation
// would reject exactly those coupled batches, which is why this applies every
// replacement to a working copy first and then verifies the combined SQL once
// against the selected database.
//
// The batch is all-or-nothing: dash is only mutated (and so only persisted by
// the caller) when every replacement matches exactly once and the combined SQL
// verifies. Each call gets its own result string: "ok" for the whole batch on
// success, or the specific error (a bad match, or the combined verification
// failure) on failure. The callers guarantee every element is a replace_in_sql.
func (s *Server) executeReplaceBatch(ctx context.Context, userID int64, dash *Dashboard, calls []ChatToolCall) ([]string, bool) {
	results := make([]string, len(calls))

	dbID := int64(0)
	if dash.DatabaseID != nil {
		dbID = *dash.DatabaseID
	}
	if dbID <= 0 {
		for i := range results {
			results[i] = "error: no database selected, can't verify SQL"
		}
		return results, false
	}

	// Phase 1: apply each replacement to a working copy, in order. A
	// replacement may target text an earlier one in the batch introduced, so
	// each match is found against the evolving copy — never against dash.SQL
	// and never touching the dashboard until the whole batch verifies.
	workSQL := dash.SQL
	for i, call := range calls {
		var args map[string]any
		if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
			results[i] = "error: invalid arguments"
			for j := i + 1; j < len(results); j++ {
				results[j] = "error: not applied (an earlier replace_in_sql failed)"
			}
			return results, false
		}
		old, ok1 := args["old"].(string)
		new, ok2 := args["new"].(string)
		if !ok1 || !ok2 {
			results[i] = "error: missing old/new"
			for j := i + 1; j < len(results); j++ {
				results[j] = "error: not applied (an earlier replace_in_sql failed)"
			}
			return results, false
		}
		count, idx := countReplacements(old, workSQL)
		switch count {
		case 0:
			results[i] = "error: old not found"
			for j := i + 1; j < len(results); j++ {
				results[j] = "error: not applied (an earlier replace_in_sql failed)"
			}
			return results, false
		case 1:
			workSQL = workSQL[:idx] + new + workSQL[idx+len(old):]
		default:
			results[i] = "error: old appears more than once"
			for j := i + 1; j < len(results); j++ {
				results[j] = "error: not applied (an earlier replace_in_sql failed)"
			}
			return results, false
		}
	}

	// Phase 2: verify the combined SQL once against the database. On failure
	// nothing is committed; every call in the batch sees the same error so the
	// model knows the batch as a whole didn't land.
	newParams, msg := s.verifyFormSQL(ctx, userID, dbID, workSQL)
	if msg != "" {
		for i := range results {
			results[i] = "error: verification failed: " + msg
		}
		return results, false
	}

	dash.SQL = workSQL
	dash.Params = newParams
	for i := range results {
		results[i] = "ok"
	}
	return results, true
}

// executeTool applies a single assistant tool call to the dashboard row the
// agent is editing and returns the one-line result ("ok" or "error: ...") that
// becomes the tool-role message content, plus whether a field actually changed
// (and therefore must be persisted). It mutates dash in place. SQL-changing
// tools (set_sql, replace_in_sql) verify the new SQL against the configured
// database before applying: on failure (or with no database selected) the edit
// is NOT applied and the verification error is returned so the model can
// correct and retry.
func (s *Server) executeTool(ctx context.Context, userID int64, dash *Dashboard, call ChatToolCall) (string, bool) {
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
		if dbID <= 0 {
			return "error: no database selected, can't verify SQL", false
		}
		newParams, msg := s.verifyFormSQL(ctx, userID, dbID, newSQL)
		if msg != "" {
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
		count, idx := countReplacements(old, dash.SQL)
		if count != 1 {
			if count == 0 {
				return "error: old not found", false
			}
			return "error: old appears more than once", false
		}
		newSQL := dash.SQL[:idx] + new + dash.SQL[idx+len(old):]
		if dbID <= 0 {
			return "error: no database selected, can't verify SQL", false
		}
		newParams, msg := s.verifyFormSQL(ctx, userID, dbID, newSQL)
		if msg != "" {
			return "error: verification failed: " + msg, false
		}
		dash.SQL = newSQL
		dash.Params = newParams
		return "ok", true

	case toolExecuteSQL:
		// execute_sql is never run here — there is no autonomous execution path.
		// The loop pauses before reaching executeTool (see agentChat) and the
		// only resolution is an explicit user approval on a resume request. This
		// is a defensive backstop.
		return "error: query requires user approval and cannot run autonomously", false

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

	// All DB work below is scoped to the session user — the agent only ever
	// sees and edits that user's dashboards and databases.
	uid := currentUser(r).ID

	form := *req.Form
	if form.Params == nil {
		form.Params = []BindParam{}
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
		d, err := s.fetchDashboard(r.Context(), uid, req.DashboardID)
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
			Params:      paramsFromSQL(form.SQL),
			DatabaseID:  &dbID,
		}
	}

	// transcript grows with each assistant + tool message; the client re-sends
	// the full history each turn, so we start from it.
	transcript := req.Messages
	stopped := false

	// A resume request carries Approval verdicts for the pending execute_sql
	// queries whose assistant tool calls sit unresolved at the tail of the
	// transcript. Resolve them here — the ONLY place an execute_sql is ever
	// executed — before the loop runs more LLM turns. Every query the user was
	// asked about must be covered: checked ones run, unchecked ones record a
	// denial.
	if len(req.Approvals) > 0 {
		stillPending, err := s.resolveApprovals(r.Context(), uid, dash, &transcript, req.Approvals)
		if err != nil {
			http.Error(w, jsonError(err), http.StatusBadRequest)
			return
		}
		if stillPending {
			// The resumed transcript somehow needs more approvals; hand them back.
			writeJSON(w, http.StatusOK, map[string]any{
				"messages":         transcript,
				"form":             dashboardToAgentForm(dash),
				"dashboardId":      dash.ID,
				"stopped":          false,
				"awaitingApproval": true,
				"pendingQueries":   pendingSQLQueries(transcript),
			})
			return
		}
	}

	for i := 0; i < agentMaxToolCalls; i++ {
		// Fresh snapshot of the live dashboard + schema on the last message, on
		// a copy — never persisted, never replayed stale.
		withSnapshot := appendEphemeralContext(transcript, s.ephemeralContext(r.Context(), uid, dash))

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
		// execute_sql is never run autonomously. Collect every execute_sql in
		// this message, execute the non-SQL calls as usual, then pause once for
		// ALL of the pending queries together — so the user sees one approval
		// list instead of a separate prompt per query.
		sqlCalls := []ChatToolCall{}
		rest := []ChatToolCall{}
		for _, call := range calls {
			if call.Function.Name == toolExecuteSQL &&
				pendingToolCall(transcript, call.ID) != nil {
				sqlCalls = append(sqlCalls, call)
				continue
			}
			rest = append(rest, call)
		}

		// persist commits a mutation to the dashboard row. A successful tool
		// call mutates the dashboard; persisting it IS the save. On the first
		// persisted edit in create mode the row is created here.
		persist := func() bool {
			if dash.ID == 0 {
				if err := s.createDashboardRow(r.Context(), uid, dash); err != nil {
					writeErr(w, err)
					return false
				}
			} else if err := s.updateDashboardRow(r.Context(), uid, dash); err != nil {
				writeErr(w, err)
				return false
			}
			return true
		}
		appendToolResult := func(call ChatToolCall, result string) {
			transcript = append(transcript, ChatMessage{
				Role:       "tool",
				ToolCallID: call.ID,
				Name:       call.Function.Name,
				Content:    &result,
			})
		}

		// Run the non-approval calls in order, but treat each run of consecutive
		// replace_in_sql calls as a single atomic batch (see executeReplaceBatch):
		// the model issues several replacements together for coupled edits that
		// are only valid once every replacement is applied, so they are applied
		// to the SQL and verified as one change rather than each in isolation.
		for j := 0; j < len(rest); {
			call := rest[j]
			if call.Function.Name == "replace_in_sql" {
				k := j
				for k < len(rest) && rest[k].Function.Name == "replace_in_sql" {
					k++
				}
				batch := rest[j:k]
				results, changed := s.executeReplaceBatch(r.Context(), uid, dash, batch)
				if changed && !persist() {
					return
				}
				for m, call := range batch {
					appendToolResult(call, results[m])
				}
				j = k
				continue
			}
			result, changed := s.executeTool(r.Context(), uid, dash, call)
			if changed && !persist() {
				return
			}
			appendToolResult(call, result)
			j++
		}
		if len(sqlCalls) > 0 {
			// Pause: collect the current pending query set (all questions the
			// user still owes a verdict on) and hand it to the client as one
			// approval list. The client resumes with a verdict for each.
			writeJSON(w, http.StatusOK, map[string]any{
				"messages":         transcript,
				"form":             dashboardToAgentForm(dash),
				"dashboardId":      dash.ID,
				"stopped":          false,
				"awaitingApproval": true,
				"pendingQueries":   pendingSQLQueries(transcript),
			})
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"messages":    transcript,
		"form":        dashboardToAgentForm(dash),
		"dashboardId": dash.ID,
		"stopped":     stopped,
	})
}

// resolveApprovals applies the user's verdicts to the pending execute_sql
// queries named by the approvals: for each it locates the unanswered assistant
// tool call, runs the query (approved) or records a denial (denied), and appends
// the tool-role result message — the shape the model consumes — to *transcript
// (the caller's slice is grown by reference). It returns whether any pending
// execute_sql still lies unresolved after all verdicts are applied, and an
// error if any verdict does not match a genuine pending query (the client must
// always send a verdict for every query it was asked about).
func (s *Server) resolveApprovals(ctx context.Context, userID int64, dash *Dashboard, transcript *[]ChatMessage, approvals []agentApproval) (stillPending bool, err error) {
	for _, ap := range approvals {
		call := pendingToolCall(*transcript, ap.ToolCallID)
		if call == nil {
			return false, fmt.Errorf("approval %q does not match a pending query", ap.ToolCallID)
		}
		var sql string
		if args := map[string]any{}; json.Unmarshal([]byte(call.Function.Arguments), &args) == nil {
			sql, _ = args["sql"].(string)
		}

		var content string
		if ap.Approved {
			dbID := int64(0)
			if dash.DatabaseID != nil {
				dbID = *dash.DatabaseID
			}
			if dbID <= 0 {
				content = "error: no database selected; cannot run the query"
			} else {
				content = s.executeAgentQuery(ctx, userID, dbID, sql)
			}
		} else {
			content = "denied: " + ap.Reason
		}

		*transcript = append(*transcript, ChatMessage{
			Role:       "tool",
			ToolCallID: call.ID,
			Name:       call.Function.Name,
			Content:    &content,
		})
	}

	// Any execute_sql still lying unanswered is abnormal (the client should
	// have sent a verdict for every query it was asked about); surface it
	// rather than looping silently.
	return pendingSQLQueries(*transcript) != nil, nil
}

// pendingSQLQueries returns every currently-unanswered execute_sql as an
// agentPendingQuery, in transcript order, or nil if none is pending. Used to
// report the full approval list back on a pause response.
func pendingSQLQueries(messages []ChatMessage) []agentPendingQuery {
	var out []agentPendingQuery
	for _, m := range messages {
		if m.Role != "assistant" {
			continue
		}
		for _, c := range m.ToolCalls {
			if c.Function.Name != toolExecuteSQL {
				continue
			}
			if p := pendingToolCall(messages, c.ID); p != nil {
				var sql string
				if args := map[string]any{}; json.Unmarshal([]byte(p.Function.Arguments), &args) == nil {
					sql, _ = args["sql"].(string)
				}
				out = append(out, agentPendingQuery{ToolCallID: p.ID, SQL: sql})
			}
		}
	}
	return out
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

// dashboardExists reports whether a dashboard row exists for the owning user —
// the get/put chat handlers need it to tell a missing/not-owned dashboard
// (404) apart from a present one with no messages yet (200 with []).
func (s *Server) dashboardExists(ctx context.Context, userID, id int64) (bool, error) {
	var exists bool
	err := s.db.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM dashboards WHERE id = $1 AND user_id = $2)`, id, userID).Scan(&exists)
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
	exists, err := s.dashboardExists(r.Context(), currentUser(r).ID, id)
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

	uid := currentUser(r).ID
	tx, err := s.db.Begin(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	defer tx.Rollback(r.Context())

	var exists bool
	if err := tx.QueryRow(r.Context(),
		`SELECT EXISTS(SELECT 1 FROM dashboards WHERE id = $1 AND user_id = $2)`, id, uid).Scan(&exists); err != nil {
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
