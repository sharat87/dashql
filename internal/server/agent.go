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
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// The chat plumbing every agent turn is built from: the OpenAI-format
// message shapes, the upstream call, the ephemeral-context append, the
// consent types, and transcript storage. The agent itself is in
// global_agent.go; the loop that drives it in agent_loop.go.

const (
	deepInfraURL = "https://api.deepinfra.com/v1/openai/chat/completions"

	// agentChatTimeout bounds a single upstream LLM call. Chat can take a
	// while, but it must not hang the request forever.
	agentChatTimeout = 120 * time.Second

	// executeSQLMaxRows caps how many rows an approved query reads back into
	// the transcript; the agent needs shape signal, not the whole table.
	executeSQLMaxRows = 20
	// executeSQLMaxCell bounds each cell rendered into the transcript so a
	// single huge value (a giant jsonb, blob, or text) can't blow the token
	// budget for the rest of the conversation.
	executeSQLMaxCell = 200

	// toolExecuteSQL is the name of the consent-gated SQL tool. It can never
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

// agentApproval is a user's verdict on one pending execute_sql, attached to the
// request that resumes a paused turn. Approved runs the query and the server
// appends real rows as the tool result; denied appends a denial message (with
// the user's optional reason) telling the agent not to proceed.
type agentApproval struct {
	ToolCallID string `json:"toolCallId"`
	Approved   bool   `json:"approved"`
	Reason     string `json:"reason,omitempty"`
}

// agentPendingQuery describes one consent-gated call the agent wants to run
// that is waiting on the user's verdict. The client renders all pending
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

// --- upstream -----------------------------------------------------------------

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

// --- transcript storage --------------------------------------------------------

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
