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
	deepInfraURL = "https://api.deepinfra.com/v1/openai/chat/completions"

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
// held between them. There is no database field: the code names its database
// (sqlToTable(db`Title`, sql)). Params carry no metadata — they are the SQL's
// $placeholder names, derived server-side from the SQL (see paramsFromSQL),
// never authored by the client or the agent.
type agentForm struct {
	Title       string      `json:"title,omitempty"`
	Description string      `json:"description,omitempty"`
	Code        string      `json:"code,omitempty"`
	Params      []BindParam `json:"params,omitempty"`
}

// agentChatRequest is the POST /api/agent/chat payload. Form is a pointer so a
// missing form key is distinguishable from an empty one (a missing form is
// invalid; an empty form is fine). dashboardId is the dashboard the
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
	SQL        string `json:"sql,omitempty"`
	// Database is the title the SQL would run against (dashboard agent).
	Database string `json:"database,omitempty"`
	// Label describes a pending call that has no SQL to show (a script run).
	Label string `json:"label,omitempty"`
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
	b.WriteString("You help the user write and adjust the dashboard's JavaScript source and ")
	b.WriteString("its form fields via tool calls. Be concise.\n\n")

	b.WriteString("RUNTIME\n")
	b.WriteString("- A dashboard defines function main() — async allowed — and returns its widgets: one widget, or an array of ")
	b.WriteString("them, rendered top to bottom. The code runs server-side on every view (and to verify every edit), so keep it fast ")
	b.WriteString("and side-effect free; the whole run is capped at 30s.\n")
	b.WriteString("- sqlToTable(db`Title`, sql) is a table the SERVER runs, with paging and sorting: db`Title` names one of the user's ")
	b.WriteString("configured databases BY TITLE — a template tag with a literal title, exactly as listed under # DATABASES (no ${} ")
	b.WriteString("interpolation, no db(\"Title\")). The SQL must be a read-only Postgres SELECT or WITH query. Different tables may ")
	b.WriteString("use different databases. Prefer this for anything that is one query — it stays pageable and cheap.\n")
	b.WriteString("- rowsToTable(rows) is a table of rows the CODE computed — an array of plain objects (up to 1000; column order ")
	b.WriteString("follows key order). Use it when the data is not one SQL query: fetched from an HTTP API, combined from several ")
	b.WriteString("sources, or post-processed in JS.\n")
	b.WriteString("- The code may use await, fetch(url, {method, headers, body}) (10s per request, 10 MB per response), sleep(ms), ")
	b.WriteString("and db`Title`.query(sql, ...$args) for read-only rows as plain objects — writes are refused; there is no exec. ")
	b.WriteString("Credentials must come from the user (ask); never invent API keys or URLs.\n")
	b.WriteString("- markdown(text) is a block of markdown: use it for headings (#, ##, ###), short explanations and notes between tables. ")
	b.WriteString("A single-table dashboard needs no markdown — the page already shows the title and description.\n")
	b.WriteString("- Bind parameters in the SQL use $name placeholders where name matches [A-Za-z_][A-Za-z0-9_]* ")
	b.WriteString("(e.g. $level) — NOT $1 positional arguments. Params are a pure function of the tables' SQL: ")
	b.WriteString("the set of params is the union of every table's $placeholders, re-derived on every code change, with one input per name ")
	b.WriteString("shared by every table that uses it (so a name must mean the same type in every table).\n")
	b.WriteString("- Write standard Postgres inside sqlToTable.\n")
	b.WriteString("- Money/currency columns should be rounded to 2 decimal places in the SELECT (e.g. wrap them in ")
	b.WriteString("ROUND(...::numeric, 2)) unless the user asks otherwise.\n\n")

	b.WriteString("TOOL GUIDANCE\n")
	b.WriteString("- Prefer replace_in_code for small, targeted edits: its `old` argument must be an exact substring ")
	b.WriteString("of the current code that occurs exactly once. Consecutive replace_in_code calls in a single message are ")
	b.WriteString("applied to the code and then verified together as one change.\n")
	b.WriteString("- Use set_code for full rewrites or a brand-new dashboard. When you set a brand-new or fully-rewritten dashboard ")
	b.WriteString("and the dashboard has no title yet, also set an appropriate descriptive title (set_title) rather than ")
	b.WriteString("leaving it empty.\n")
	b.WriteString("- Every code change (set_code, replace_in_code) is verified before it is applied: the code is RUN (fetches and ")
	b.WriteString("queries included), and every table's SQL is checked against the database it names. On failure the edit is NOT ")
	b.WriteString("applied and the tool reports the error.\n")
	b.WriteString("- Pick the database whose schema fits what the user asks for; if it is unclear which one they mean, ask. ")
	b.WriteString("Never invent tables or columns that aren't in the schema index. Call get_table_schema for the tables ")
	b.WriteString("your SQL uses when you need their column types or constraints — one call naming all of them.\n")
	b.WriteString("- You may run read-only SELECT queries against a database (execute_sql, with its title) to inspect the shape of the data — ")
	b.WriteString("column vocabulary, date formats, sample rows, join-key formats. Keep them minimal and small-result, and always ")
	b.WriteString("LIMIT them. Every execute_sql must be approved by the user before it runs. If you need several inspections, ")
	b.WriteString("issue all the execute_sql calls you need in a single assistant message — they are presented to the user as one ")
	b.WriteString("approval list they can check and submit at once. If the user denies a query, ")
	b.WriteString("they may include a reason; adjust your next attempt accordingly and do not repeatedly retry the same query.\n")

	return b.String()
}

// ephemeralContext renders the volatile part of the context — every one of
// the user's databases with its schema index (see schema_context.go), and the
// current dashboard state (the persisted row the agent is editing). It is
// appended to the tail of the transcript at request time on a copy and is
// never persisted to llm_messages, so it reflects the live dashboard on every
// request (including mid-turn tool continuations) without ever being replayed
// from stale history. Every database's index rides along, rather than one on
// demand, because the agent's first job is to write SQL and the code names
// the database itself; get_table_schema gives the detail.
func (s *Server) ephemeralContext(ctx context.Context, userID int64, d *Dashboard) string {
	var b strings.Builder

	b.WriteString("\n\n# DATABASES\n")
	dbs, err := s.databaseTitles(ctx, userID)
	switch {
	case err != nil:
		b.WriteString("(lookup failed: " + err.Error() + ")\n")
	case len(dbs) == 0:
		b.WriteString("(none configured — you can't write SQL until the user adds a database)\n")
	default:
		b.WriteString("The user's configured databases, each with its schema index. Name one with db`Title` exactly as headed. ")
		b.WriteString(schemaIndexGuide)
		for _, db := range dbs {
			b.WriteString("\n## db`" + db.Title + "`\n")
			b.WriteString(s.schemaIndexText(ctx, userID, db.ID))
		}
	}

	b.WriteString("\n\n# CURRENT DASHBOARD\n")
	b.WriteString("The current saved state of the dashboard. Effects of any tool calls earlier in this turn are already applied and persisted.\n")
	state := map[string]any{
		"title":       d.Title,
		"description": d.Description,
		"code":        d.Code,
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
				Name:        "set_code",
				Description: "Replace the entire dashboard code. Use for full rewrites or a brand-new dashboard.",
				Parameters:  rawJSON(`{"type":"object","properties":{"code":{"type":"string","description":"The complete new dashboard JavaScript source."}},"required":["code"]}`),
			},
		},
		{
			Type: "function",
			Function: chatToolFunc{
				Name:        "replace_in_code",
				Description: "Replace the single exact occurrence of `old` in the current code with `new`. `old` must be an exact substring of the current code occurring exactly once; it fails otherwise. Use for small, targeted edits.",
				Parameters: rawJSON(`{"type":"object","properties":` +
					`{"old":{"type":"string","description":"The exact substring of the current code to replace (must occur exactly once)."},` +
					`"new":{"type":"string","description":"The replacement text."}},"required":["old","new"]}`),
			},
		},
		getTableSchemaTool(true),
		{
			Type: "function",
			Function: chatToolFunc{
				Name:        toolExecuteSQL,
				Description: "Run any read-only SELECT query against one of the user's databases, by title, and return its rows. Use for minimal, small-result, simple queries to inspect data shapes: distinct values of a column, a few sample rows, join-key formats, date/time formats. Always LIMIT your results and fetch only what you need. This tool is never run autonomously — the user must approve each query before it executes; if they deny it (they may give a reason), adjust your approach and do not retry the same query.",
				Parameters: rawJSON(`{"type":"object","properties":` +
					`{"database":{"type":"string","description":"The title of the database to query, exactly as listed under # DATABASES."},` +
					`"sql":{"type":"string","description":"A read-only SELECT query. Prefer small results with LIMIT."}},"required":["database","sql"]}`),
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

// verifyDashboardCode syntax-checks and evaluates a would-be dashboard source,
// then verifies the returned table SQL against the database the code named. It
// returns the inferred params (names from the returned SQL, types from the
// target schema) and a user-facing error string, "" on success.
func (s *Server) verifyDashboardCode(ctx context.Context, userID int64, code string) ([]BindParam, string) {
	res, err := s.evalDashboard(ctx, userID, code)
	if err != nil {
		return nil, err.Error()
	}
	ps, err := s.inferParamsForWidgets(ctx, userID, res)
	if err != nil {
		return paramsForTables(res.tableSQLs(), nil), userQueryError(err)
	}
	return ps, ""
}

// dashboardToAgentForm converts a Dashboard back to the client-facing form
// shape carried in the /api/agent/chat response.
func dashboardToAgentForm(d *Dashboard) agentForm {
	return agentForm{
		Title:       d.Title,
		Description: d.Description,
		Code:        d.Code,
		Params:      d.Params,
	}
}

// executeAgentQuery runs a user-approved read-only SELECT against one of the
// user's databases and renders a compact summary for the transcript: up to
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
// Used by the replace_in_code machinery to enforce the "old must occur exactly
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

// executeReplaceBatch applies a run of consecutive replace_in_code calls from a
// single assistant message as one atomic change. The model issues several
// replace_in_code calls together when it wants a set of coordinated edits to the
// dashboard source, and those edits are often individually invalid until all
// are applied. Verifying each replacement in isolation would reject exactly
// those coupled batches, which is why this applies every replacement to a
// working copy first and then verifies the combined code once against the
// database it names.
//
// The batch is all-or-nothing: dash is only mutated (and so only persisted by
// the caller) when every replacement matches exactly once and the combined code
// verifies. Each call gets its own result string: "ok" for the whole batch on
// success, or the specific error (a bad match, or the combined verification
// failure) on failure. The callers guarantee every element is a replace_in_code.
func (s *Server) executeReplaceBatch(ctx context.Context, userID int64, dash *Dashboard, calls []ChatToolCall) ([]string, bool) {
	// Phase 1: apply every replacement to a working copy (see
	// applyReplacements) — the dashboard is untouched until the whole batch
	// verifies.
	workCode, failures, ok := applyReplacements(dash.Code, calls)
	if !ok {
		return failures, false
	}

	// Phase 2: verify the combined code once against the database it names.
	// On failure nothing is committed; every call in the batch sees the same
	// error so the model knows the batch as a whole didn't land.
	newParams, msg := s.verifyDashboardCode(ctx, userID, workCode)
	if msg != "" {
		return sameResult(len(calls), "error: verification failed: "+msg), false
	}

	dash.Code = workCode
	dash.Params = newParams
	return sameResult(len(calls), "ok"), true
}

// executeTool applies a single assistant tool call to the dashboard row the
// agent is editing and returns the one-line result ("ok" or "error: ...") that
// becomes the tool-role message content, plus whether a field actually changed
// (and therefore must be persisted). It mutates dash in place. Code-changing
// tools (set_code, replace_in_code) verify the new dashboard code against the
// database it names before applying: on failure the edit is NOT applied and
// the verification error is returned so the model can correct and retry.
func (s *Server) executeTool(ctx context.Context, userID int64, dash *Dashboard, call ChatToolCall) (string, bool) {
	var args map[string]any
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return "error: invalid arguments", false
	}
	str := func(k string) (string, bool) {
		v, ok := args[k].(string)
		return v, ok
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

	case "set_code":
		newCode, ok := str("code")
		if !ok {
			return "error: missing code", false
		}
		newParams, msg := s.verifyDashboardCode(ctx, userID, newCode)
		if msg != "" {
			return "error: verification failed: " + msg, false
		}
		dash.Code = newCode
		dash.Params = newParams
		return "ok", true

	case "replace_in_code":
		old, ok1 := str("old")
		new, ok2 := str("new")
		if !ok1 || !ok2 {
			return "error: missing old/new", false
		}
		count, idx := countReplacements(old, dash.Code)
		if count != 1 {
			if count == 0 {
				return "error: old not found", false
			}
			return "error: old appears more than once", false
		}
		newCode := dash.Code[:idx] + new + dash.Code[idx+len(old):]
		newParams, msg := s.verifyDashboardCode(ctx, userID, newCode)
		if msg != "" {
			return "error: verification failed: " + msg, false
		}
		dash.Code = newCode
		dash.Params = newParams
		return "ok", true

	case toolGetTableSchema:
		title, _ := str("database")
		dbID, err := scriptDBProvider{s: s, userID: userID}.resolve(ctx, title)
		if err != nil {
			return "error: " + err.Error(), false
		}
		return s.getTableSchemaResult(ctx, userID, dbID, toolArgStrings(call, "tables")), false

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
func (s *Server) callDeepInfra(ctx context.Context, apiKey, prompt string, tools []chatTool, messages []ChatMessage) (ChatMessage, error) {
	system := ChatMessage{Role: "system", Content: &prompt}
	msgs := make([]ChatMessage, 0, len(messages)+1)
	msgs = append(msgs, system)
	msgs = append(msgs, messages...)

	// AGENT_MODEL is required at boot, so it is always set here; reading it
	// per call (like the API key) means a restart is enough to switch models.
	body := deepInfraRequest{
		Model:      os.Getenv("AGENT_MODEL"),
		Messages:   msgs,
		Tools:      tools,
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
// tools verify the new SQL against the database the code names before applying (see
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
	// creates it on its first persisted edit.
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
		dash = &Dashboard{
			Title:       form.Title,
			Description: form.Description,
			Code:        form.Code,
			Params:      form.Params,
		}
	}

	s.runAgentLoop(w, r, apiKey, &dashboardTarget{s: s, userID: uid, dash: dash}, req.Messages, req.Approvals)
}

// dashboardTarget adapts a dashboard to the generic agent loop. The tool
// implementations (executeTool, executeReplaceBatch, executeAgentQuery) are
// the dashboard-specific functions above; this only routes to them.
type dashboardTarget struct {
	s      *Server
	userID int64
	dash   *Dashboard
}

func (t *dashboardTarget) systemPrompt() string { return systemPrompt() }
func (t *dashboardTarget) tools() []chatTool    { return agentTools() }
func (t *dashboardTarget) ephemeral(ctx context.Context) string {
	return t.s.ephemeralContext(ctx, t.userID, t.dash)
}
func (t *dashboardTarget) needsApproval(tool string) bool { return tool == toolExecuteSQL }
func (t *dashboardTarget) batchTool() string              { return "replace_in_code" }
func (t *dashboardTarget) executeBatch(ctx context.Context, calls []ChatToolCall) ([]string, bool) {
	return t.s.executeReplaceBatch(ctx, t.userID, t.dash, calls)
}
func (t *dashboardTarget) execute(ctx context.Context, call ChatToolCall) (string, bool) {
	return t.s.executeTool(ctx, t.userID, t.dash, call)
}
func (t *dashboardTarget) runApproved(ctx context.Context, call ChatToolCall) string {
	title := toolArgString(call, "database")
	if strings.TrimSpace(title) == "" {
		return "error: execute_sql needs the database's title"
	}
	dbID, err := scriptDBProvider{s: t.s, userID: t.userID}.resolve(ctx, title)
	if err != nil {
		return "error: " + err.Error()
	}
	return t.s.executeAgentQuery(ctx, t.userID, dbID, toolArgString(call, "sql"))
}
func (t *dashboardTarget) persist(ctx context.Context) error {
	if t.dash.ID == 0 {
		return t.s.createDashboardRow(ctx, t.userID, t.dash)
	}
	return t.s.updateDashboardRow(ctx, t.userID, t.dash)
}
func (t *dashboardTarget) idKey() string { return "dashboardId" }
func (t *dashboardTarget) id() int64     { return t.dash.ID }
func (t *dashboardTarget) form() any     { return dashboardToAgentForm(t.dash) }
func (t *dashboardTarget) describePending(call ChatToolCall) agentPendingQuery {
	return agentPendingQuery{ToolCallID: call.ID, SQL: toolArgString(call, "sql"), Database: toolArgString(call, "database")}
}

// resolveApprovals is the dashboard-flavoured resolveApprovalsFor (see
// agent_loop.go): the user's verdicts on pending execute_sql calls.
func (s *Server) resolveApprovals(ctx context.Context, userID int64, dash *Dashboard, transcript *[]ChatMessage, approvals []agentApproval) (stillPending bool, err error) {
	return resolveApprovalsFor(ctx, &dashboardTarget{s: s, userID: userID, dash: dash}, transcript, approvals, nil)
}

// pendingSQLQueries returns every currently-unanswered execute_sql as an
// agentPendingQuery, in transcript order, or nil if none is pending.
func pendingSQLQueries(messages []ChatMessage) []agentPendingQuery {
	var out []agentPendingQuery
	for _, c := range pendingCalls(messages, func(tool string) bool { return tool == toolExecuteSQL }) {
		out = append(out, agentPendingQuery{ToolCallID: c.ID, SQL: toolArgString(c, "sql")})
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
	s.getChat(w, r, "dashboard_id", id)
}

// getChat reads the transcript owned by ownerCol = ownerID (one llm_messages
// row per message, ordered by seq). The caller has verified ownership.
func (s *Server) getChat(w http.ResponseWriter, r *http.Request, ownerCol string, ownerID int64) {
	messages, err := s.loadChat(r.Context(), ownerCol, ownerID)
	if err != nil {
		handleQueryErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": messages})
}

// loadChat reads the transcript owned by ownerCol = ownerID, in order. A
// transcript that doesn't exist is empty, not an error.
func (s *Server) loadChat(ctx context.Context, ownerCol string, ownerID int64) ([]ChatMessage, error) {
	rows, err := s.db.Query(ctx, `
		SELECT role, content, tool_calls, tool_call_id, name
		FROM llm_messages WHERE `+ownerCol+` = $1 ORDER BY seq`, ownerID)
	if err != nil {
		return nil, err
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
			return nil, err
		}
		if toolCalls != nil {
			if err := json.Unmarshal(toolCalls, &m.ToolCalls); err != nil {
				return nil, err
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
	return messages, rows.Err()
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

	exists, err := s.dashboardExists(r.Context(), currentUser(r).ID, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !exists {
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		return
	}
	s.putChat(w, r, "dashboard_id", id, req.Messages)
}

// putChat atomically replaces the transcript owned by ownerCol = ownerID:
// DELETE + INSERT in one transaction with seq equal to the array index. The
// caller has validated the messages and verified ownership.
func (s *Server) putChat(w http.ResponseWriter, r *http.Request, ownerCol string, ownerID int64, messages []ChatMessage) {
	if err := s.saveChat(r.Context(), ownerCol, ownerID, messages); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// saveChat atomically replaces the transcript owned by ownerCol = ownerID:
// DELETE + INSERT in one transaction with seq equal to the array index.
func (s *Server) saveChat(ctx context.Context, ownerCol string, ownerID int64, messages []ChatMessage) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx,
		`DELETE FROM llm_messages WHERE `+ownerCol+` = $1`, ownerID); err != nil {
		return err
	}
	for i, m := range messages {
		var toolCalls json.RawMessage
		if m.ToolCalls != nil {
			toolCalls, err = json.Marshal(m.ToolCalls)
			if err != nil {
				return err
			}
		}
		var toolCallID, name *string
		if m.ToolCallID != "" {
			toolCallID = &m.ToolCallID
		}
		if m.Name != "" {
			name = &m.Name
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO llm_messages (`+ownerCol+`, seq, role, content, tool_calls, tool_call_id, name)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			ownerID, i, m.Role, m.Content, toolCalls, toolCallID, name); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
