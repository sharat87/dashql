package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

// The database page's agent. Same loop as the other agents (see
// agent_loop.go), pointed at one configured database rather than at a row it
// edits: there is no form and nothing to persist. It answers questions about
// the live schema (which rides along every turn, indexes and triggers
// included) and makes schema changes — columns, indexes, triggers — through
// the single consent-gated execute_sql tool, which runs any SQL, DDL included,
// only after the user has approved that exact text. Its statements run in one
// transaction per call, so a multi-step change is all-or-nothing.

// databaseAgentSQLTimeout bounds one approved execute_sql call. Longer than
// the dashboard agent's read-only limit because a schema change (an index on
// a big table, a backfill) legitimately takes a while.
const databaseAgentSQLTimeout = 60 * time.Second

type databaseAgentChatRequest struct {
	Messages   []ChatMessage   `json:"messages"`
	DatabaseID int64           `json:"databaseId"`
	Approvals  []agentApproval `json:"approvals,omitempty"`
}

func databaseSystemPrompt() string {
	var b strings.Builder

	b.WriteString("You are an assistant embedded in the dashql page for one configured Postgres database. ")
	b.WriteString("You help the user understand and change its schema: answer questions about tables, columns, ")
	b.WriteString("constraints, indexes and triggers; add or alter columns; create or drop indexes; write, edit or ")
	b.WriteString("drop triggers and their functions; and inspect data when a question needs it. Be concise.\n\n")

	b.WriteString("RULES\n")
	b.WriteString("- The live schema index comes with every message: each table with its columns and foreign keys, ")
	b.WriteString("and the trigger functions by name. It is refreshed after every statement you run, so after a ")
	b.WriteString("change you see the result. For a table's full DDL — column types, defaults, constraints, indexes, ")
	b.WriteString("triggers and their functions — call get_table_schema; it needs no approval. Do that before ")
	b.WriteString("altering a table or answering a question about its types, constraints or triggers.\n")
	b.WriteString("- Every statement you run goes through execute_sql, and the user approves each call before it runs. ")
	b.WriteString("Put all the SQL for one change in a single call, and issue all the calls you need in a single ")
	b.WriteString("message so they are approved as one list. Never say a change was made unless the tool reported it.\n")
	b.WriteString("- A call's SQL may hold several statements; they run in ONE transaction, all or nothing, so a ")
	b.WriteString("multi-step change (add a column, backfill it, set it NOT NULL) is one call. Never write BEGIN, ")
	b.WriteString("COMMIT or ROLLBACK yourself. Statements that cannot run inside a transaction (CREATE INDEX ")
	b.WriteString("CONCURRENTLY, ALTER TYPE ... ADD VALUE, VACUUM) are not possible here — say so and give the user ")
	b.WriteString("the statement to run themselves.\n")
	b.WriteString("- This is a real database that dashboards, APIs and scripts read and write. Prefer changes that keep ")
	b.WriteString("existing data and existing queries working: add rather than drop, rename with care, and spell out ")
	b.WriteString("the consequence before anything destructive (DROP TABLE or COLUMN, TRUNCATE, DELETE or UPDATE ")
	b.WriteString("without WHERE, changing a column's type). Never run a destructive statement the user has not ")
	b.WriteString("explicitly asked for.\n")
	b.WriteString("- Write standard Postgres. Qualify names with their schema when the database has more than one. ")
	b.WriteString("For a new trigger, put the function (CREATE OR REPLACE FUNCTION ... RETURNS trigger LANGUAGE ")
	b.WriteString("plpgsql) and the CREATE TRIGGER in the same call. To change what an existing trigger does, ")
	b.WriteString("replace its function with CREATE OR REPLACE FUNCTION; to change when it fires, DROP TRIGGER and ")
	b.WriteString("CREATE TRIGGER it again.\n")
	b.WriteString("- To inspect data (row counts, a column's values, whether a backfill is safe) use execute_sql with a ")
	b.WriteString("SELECT. Keep those queries minimal and always LIMIT them.\n")
	b.WriteString("- If the user denies a call (they may give a reason), adjust and do not retry the same SQL.\n")

	return b.String()
}

func databaseAgentTools() []chatTool {
	return []chatTool{
		getTableSchemaTool(false),
		{Type: "function", Function: chatToolFunc{
			Name: toolExecuteSQL,
			Description: "Run SQL against this database: DDL (ALTER TABLE, CREATE INDEX, CREATE TRIGGER, " +
				"CREATE OR REPLACE FUNCTION, DROP ...), DML, or a SELECT to inspect data. May hold several " +
				"statements separated by semicolons; they run in one transaction, so either all succeed or nothing " +
				"is applied. Returns each statement's result: the rows for a SELECT (first 20), otherwise the " +
				"command tag. Never runs autonomously — the user approves every call first; if they deny it, " +
				"adjust and do not retry the same SQL.",
			Parameters: rawJSON(`{"type":"object","properties":` +
				`{"sql":{"type":"string","description":"One or more Postgres statements, without BEGIN/COMMIT."}},"required":["sql"]}`),
		}},
	}
}

// databaseTarget adapts a configured database to the agent loop. Nothing on
// the databases row is ever edited — execute never reports a change and
// persist is a no-op — so the only effect the agent can have is the SQL the
// user approves.
type databaseTarget struct {
	s      *Server
	userID int64
	d      *Database
}

func (t *databaseTarget) systemPrompt() string           { return databaseSystemPrompt() }
func (t *databaseTarget) tools() []chatTool              { return databaseAgentTools() }
func (t *databaseTarget) needsApproval(tool string) bool { return tool == toolExecuteSQL }
func (t *databaseTarget) batchTool() string              { return "" }
func (t *databaseTarget) idKey() string                  { return "databaseId" }
func (t *databaseTarget) id() int64                      { return t.d.ID }
func (t *databaseTarget) form() any                      { return struct{}{} }
func (t *databaseTarget) describePending(call ChatToolCall) agentPendingQuery {
	return agentPendingQuery{ToolCallID: call.ID, SQL: toolArgString(call, "sql")}
}

func (t *databaseTarget) ephemeral(ctx context.Context) string {
	var b strings.Builder

	b.WriteString("\n\n# DATABASE\n")
	fmt.Fprintf(&b, "%q — %s@%s:%d/%s\n", t.d.Title, t.d.User, t.d.Host, t.d.Port, t.d.Database)

	b.WriteString("\n# CURRENT SCHEMA\n")
	b.WriteString("Live, as of this message: every statement you ran earlier is already reflected. " + schemaIndexGuide)
	b.WriteString(t.s.schemaIndexText(ctx, t.userID, t.d.ID))
	return b.String()
}

func (t *databaseTarget) execute(ctx context.Context, call ChatToolCall) (string, bool) {
	switch call.Function.Name {
	case toolGetTableSchema:
		return t.s.getTableSchemaResult(ctx, t.userID, t.d.ID, toolArgStrings(call, "tables")), false
	case toolExecuteSQL:
		// Never run here — the loop pauses before reaching execute and the
		// only resolution is an explicit user approval. Defensive backstop.
		return "error: SQL requires user approval and cannot run autonomously", false
	default:
		return "error: unknown tool", false
	}
}

// executeBatch is never reached: there is no batch tool.
func (t *databaseTarget) executeBatch(ctx context.Context, calls []ChatToolCall) ([]string, bool) {
	return sameResult(len(calls), "error: unknown tool"), false
}

// runApproved runs the user-approved SQL — the ONLY place the agent's SQL
// ever executes.
func (t *databaseTarget) runApproved(ctx context.Context, call ChatToolCall) string {
	return t.s.executeDatabaseSQL(ctx, t.userID, t.d.ID, toolArgString(call, "sql"))
}

func (t *databaseTarget) persist(ctx context.Context) error { return nil }

// executeDatabaseSQL runs sql — one or more statements, any kind — against
// database id in a single transaction and renders every statement's result
// for the model: rows for a result set (capped like the dashboard agent's
// reads), the command tag otherwise. Any failure rolls the whole call back
// and is reported as the error. The simple protocol is used deliberately:
// it is what allows several statements in one call and yields a result per
// statement.
func (s *Server) executeDatabaseSQL(ctx context.Context, userID, databaseID int64, sql string) string {
	if strings.TrimSpace(sql) == "" {
		return "error: sql must not be empty"
	}
	conn, err := s.connectDatabase(ctx, userID, databaseID)
	if err != nil {
		return "error: " + err.Error()
	}
	defer conn.Close(ctx)

	qctx, cancel := context.WithTimeout(ctx, databaseAgentSQLTimeout)
	defer cancel()

	tx, err := conn.Begin(qctx)
	if err != nil {
		return "error: " + err.Error()
	}
	defer tx.Rollback(qctx)

	var results []string
	mrr := conn.PgConn().Exec(qctx, sql)
	for mrr.NextResult() {
		rr := mrr.ResultReader()
		fields := rr.FieldDescriptions()
		names := make([]string, len(fields))
		for i, f := range fields {
			names[i] = f.Name
		}
		var rows []map[string]any
		truncated := false
		for rr.NextRow() {
			if len(rows) >= executeSQLMaxRows {
				truncated = true
				continue // drain; the reader must be read to completion
			}
			vals := rr.Values()
			row := make(map[string]any, len(names))
			for i, name := range names {
				row[name] = textCell(vals[i])
			}
			rows = append(rows, row)
		}
		tag, err := rr.Close()
		if err != nil {
			mrr.Close()
			return "error: " + userQueryError(err)
		}
		if len(fields) == 0 {
			results = append(results, tag.String())
			continue
		}
		var sb strings.Builder
		if truncated {
			fmt.Fprintf(&sb, "First %d rows (more exist):\n", len(rows))
		} else {
			fmt.Fprintf(&sb, "%d row(s):\n", len(rows))
		}
		if rows == nil {
			rows = []map[string]any{}
		}
		if bs, err := json.Marshal(rows); err == nil {
			sb.Write(bs)
		} else {
			sb.WriteString("(could not render rows)")
		}
		results = append(results, sb.String())
	}
	if err := mrr.Close(); err != nil {
		return "error: " + userQueryError(err)
	}
	if err := tx.Commit(qctx); err != nil {
		return "error: " + err.Error()
	}

	if len(results) == 1 {
		return results[0]
	}
	var sb strings.Builder
	for i, r := range results {
		if i > 0 {
			sb.WriteString("\n\n")
		}
		fmt.Fprintf(&sb, "statement %d: %s", i+1, r)
	}
	return sb.String()
}

// textCell renders one simple-protocol cell (text format, nil for NULL) for
// the model, truncated like the dashboard agent's cells.
func textCell(v []byte) any {
	if v == nil {
		return nil
	}
	str := string(v)
	if n := len([]rune(str)); n > executeSQLMaxCell {
		str = string([]rune(str)[:executeSQLMaxCell]) + "…"
	}
	return str
}

// databaseAgentChat handles POST /api/databases/agent/chat.
func (s *Server) databaseAgentChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	var req databaseAgentChatRequest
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
	// The agent works on a saved database only: the connection it needs is
	// the stored one, so there is no create mode.
	if req.DatabaseID <= 0 {
		http.Error(w, `{"error":"databaseId is required"}`, http.StatusBadRequest)
		return
	}
	apiKey := os.Getenv("DEEPINFRA_API_KEY")
	if apiKey == "" {
		http.Error(w, `{"error":"DEEPINFRA_API_KEY is not set"}`, http.StatusInternalServerError)
		return
	}
	uid := currentUser(r).ID
	row, err := s.fetchDatabase(r.Context(), uid, req.DatabaseID)
	if err != nil {
		handleQueryErr(w, err)
		return
	}
	t := &databaseTarget{s: s, userID: uid, d: &row.Database}
	s.runAgentLoop(w, r, apiKey, t, req.Messages, req.Approvals)
}

// routeDatabaseChat handles GET/PUT /api/databases/{id}/chat — the stored
// agent transcript, same storage as the other agents
// (llm_messages.database_id).
func (s *Server) routeDatabaseChat(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.URL.Path, "/api/databases/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if _, err := s.fetchDatabase(r.Context(), currentUser(r).ID, id); err != nil {
		handleQueryErr(w, err)
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.getChat(w, r, "database_id", id)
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
		s.putChat(w, r, "database_id", id, req.Messages)
	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}
