package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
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

// The upstream call's bounds. Vars, not consts, only so tests can point
// them at a fake server and shrink them.
var (
	deepInfraURL = "https://api.deepinfra.com/v1/openai/chat/completions"

	// agentChatTimeout bounds one attempt at an upstream LLM call, start to
	// finish. A long answer streams for a while, but it must not hang the
	// turn forever.
	agentChatTimeout = 5 * time.Minute
	// agentChatIdleTimeout is how long an attempt may receive nothing at
	// all — response headers included — before it is abandoned. The answer
	// streams, so silence this long means a stalled connection, not a slow
	// model.
	agentChatIdleTimeout = 90 * time.Second
	// agentChatRetryDelays are the waits before each retry of a failed
	// attempt (a timeout, a dropped stream, a 429 or 5xx); its length is the
	// number of retries.
	agentChatRetryDelays = []time.Duration{3 * time.Second, 10 * time.Second}
	// agentChatMaxStream caps the bytes one attempt reads from the event
	// stream. Each token travels in its own JSON event, so this is far more
	// than any real answer needs; it only stops a runaway upstream from
	// growing memory for the whole of agentChatTimeout.
	agentChatMaxStream int64 = 16 << 20
)

const (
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
	// toolQuerySQL is execute_sql's read-only sibling: one statement in a
	// READ ONLY transaction, so it runs without approval.
	toolQuerySQL = "query_sql"
)

// ChatMessage is one OpenAI-format message in a thread's chat transcript. The
// LLM accepts exactly three shapes, all carried by a single struct with
// omitempty fields so JSON round-trips verbatim:
//
//   - user:      {role:"user", content}
//   - assistant: {role:"assistant", content?|null, tool_calls?}
//     (content may be null when the assistant only emits tool_calls)
//   - tool:      {role:"tool", tool_call_id, name, content} — the result the
//     server produced by executing an assistant tool call.
//
// Content is a *string so an assistant tool-call message can carry null.
type ChatMessage struct {
	Role       string         `json:"role"`
	Content    *string        `json:"content"`
	ToolCalls  []ChatToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	Name       string         `json:"name,omitempty"`
	// UserID is who sent a user message (0 on every other message, and on
	// one whose sender's account is gone). Stored with the transcript
	// (llm_messages.user_id), never sent to the model.
	UserID int64 `json:"-"`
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
// string (the tool's handler parses them when the call runs).
type ChatFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// agentApproval is a user's verdict on one pending consent-gated call (SQL, a
// script run, a storage write, a delete), attached to the request that
// resumes a paused turn. Approved runs the call and the server appends its
// real result; denied appends a denial message (with the user's optional
// reason) telling the agent not to proceed.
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
	// Database is the title the SQL would run against (execute_sql).
	Database string `json:"database,omitempty"`
	// Label describes a pending call that has no SQL to show (a script run).
	Label string `json:"label,omitempty"`
}

// appendEphemeralContext returns a copy of the transcript with the ephemeral
// context appended to its last message. Only the last message carries the
// snapshot, and the append is done on a copy — the caller's slice and the
// stored transcript are untouched, so the injected state never accumulates or
// persists. The injected suffix is the workspace as it is on this request.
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
// server executes these against the workspace's rows on every turn.
type chatTool struct {
	Type     string       `json:"type"`
	Function chatToolFunc `json:"function"`
}

type chatToolFunc struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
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
// deliberately set no temperature or other extras. The response is always
// streamed: a non-streamed call sends nothing until the whole answer is
// generated, so a long answer can't be told apart from a hung connection.
type deepInfraRequest struct {
	Model      string        `json:"model"`
	Messages   []ChatMessage `json:"messages"`
	Tools      []chatTool    `json:"tools"`
	ToolChoice string        `json:"tool_choice"`
	Stream     bool          `json:"stream"`
	// StreamOptions asks for the usage chunk at the end of the stream,
	// which is what the per-team budget is charged from.
	StreamOptions struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
}

// chatUsage is what one upstream call cost, from the stream's closing usage
// chunk. DeepInfra prices the call itself (estimated_cost, in USD), so no
// price table for AGENT_MODEL is kept here.
type chatUsage struct {
	PromptTokens     int64    `json:"prompt_tokens"`
	CompletionTokens int64    `json:"completion_tokens"`
	CostUSD          *float64 `json:"estimated_cost"`
}

// deepInfraChunk is the slice of one streamed event we need: the deltas of
// the first choice (text, and tool calls keyed by index), whether it
// finished, or an error the upstream reports mid-stream.
type deepInfraChunk struct {
	Choices []struct {
		Delta struct {
			Content   *string `json:"content"`
			ToolCalls []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *chatUsage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// permanentUpstreamError marks an upstream failure that retrying can't fix
// (a 4xx other than 429: a bad key, a bad request, an unknown model).
type permanentUpstreamError struct{ err error }

func (e permanentUpstreamError) Error() string { return e.err.Error() }
func (e permanentUpstreamError) Unwrap() error { return e.err }

// callDeepInfra runs one upstream LLM call: it prepends the static system
// message, sends the given transcript (already carrying the ephemeral
// context snapshot on its last message) with the tool definitions, and returns
// the assistant message assembled from the stream. A failed attempt that
// isn't permanent is retried after each of agentChatRetryDelays — an LLM call
// has no side effects, so a retry is always safe. The caller owns
// orchestration across calls, and charging the returned usage.
func callDeepInfra(ctx context.Context, prompt string, tools []chatTool, messages []ChatMessage) (ChatMessage, chatUsage, error) {
	system := ChatMessage{Role: "system", Content: &prompt}
	msgs := make([]ChatMessage, 0, len(messages)+1)
	msgs = append(msgs, system)
	msgs = append(msgs, messages...)

	// AGENT_MODEL and DEEPINFRA_API_KEY are required at boot, so they are
	// always set here; reading them per call means a restart is enough to
	// switch models or rotate the key.
	apiKey := os.Getenv("DEEPINFRA_API_KEY")
	body := deepInfraRequest{
		Model:      os.Getenv("AGENT_MODEL"),
		Messages:   msgs,
		Tools:      tools,
		ToolChoice: "auto",
		Stream:     true,
	}
	body.StreamOptions.IncludeUsage = true
	payload, err := json.Marshal(body)
	if err != nil {
		return ChatMessage{}, chatUsage{}, err
	}

	for attempt := 0; ; attempt++ {
		msg, usage, err := postDeepInfra(ctx, apiKey, payload)
		if err == nil {
			return msg, usage, nil
		}
		var permanent permanentUpstreamError
		if ctx.Err() != nil || errors.As(err, &permanent) || attempt == len(agentChatRetryDelays) {
			return ChatMessage{}, chatUsage{}, err
		}
		delay := agentChatRetryDelays[attempt]
		log.Printf("agent: upstream attempt %d failed, retrying in %s: %v", attempt+1, delay, err)
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ChatMessage{}, chatUsage{}, err
		}
	}
}

// postDeepInfra is one attempt: the request, and the stream read to its end.
// It fails when nothing arrives for agentChatIdleTimeout (headers included)
// or the whole attempt outlasts agentChatTimeout.
func postDeepInfra(ctx context.Context, apiKey string, payload []byte) (ChatMessage, chatUsage, error) {
	ctx, cancelTotal := context.WithTimeoutCause(ctx, agentChatTimeout,
		fmt.Errorf("upstream call took longer than %s", agentChatTimeout))
	defer cancelTotal()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := time.AfterFunc(agentChatIdleTimeout, func() {
		cancel(fmt.Errorf("upstream sent nothing for %s", agentChatIdleTimeout))
	})
	defer idle.Stop()

	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, deepInfraURL, bytes.NewReader(payload))
	if err != nil {
		return ChatMessage{}, chatUsage{}, err
	}
	upReq.Header.Set("Content-Type", "application/json")
	upReq.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := http.DefaultClient.Do(upReq)
	if err != nil {
		return ChatMessage{}, chatUsage{}, upstreamFailure(ctx, err)
	}
	defer resp.Body.Close()
	idle.Reset(agentChatIdleTimeout)

	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		err := fmt.Errorf("upstream returned %d: %s", resp.StatusCode, snippet)
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
			return ChatMessage{}, chatUsage{}, permanentUpstreamError{err}
		}
		return ChatMessage{}, chatUsage{}, err
	}

	body := &cappedReader{r: &idleResetReader{r: resp.Body, idle: idle}, left: agentChatMaxStream}
	msg, usage, err := readChatStream(body)
	// The scanner hands over the cut-off last line before it reports the
	// read error, so the cap shows up as a parse failure; ask the reader.
	if err != nil && body.exceeded {
		return ChatMessage{}, chatUsage{}, permanentUpstreamError{errUpstreamTooLarge}
	}
	if err != nil {
		return ChatMessage{}, chatUsage{}, upstreamFailure(ctx, err)
	}
	// The budget is charged from this; a call that cannot be priced is a
	// failure rather than a free one.
	if usage.CostUSD == nil {
		return ChatMessage{}, chatUsage{}, errors.New("upstream stream carried no estimated_cost")
	}
	return msg, usage, nil
}

// upstreamFailure names why an attempt's context ended, when it did — the
// idle watchdog or the total cap — rather than a bare "context canceled".
func upstreamFailure(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); cause != nil {
		return fmt.Errorf("upstream request failed: %w", cause)
	}
	return fmt.Errorf("upstream request failed: %w", err)
}

// idleResetReader pushes the idle watchdog back every time bytes arrive.
type idleResetReader struct {
	r    io.Reader
	idle *time.Timer
}

func (r *idleResetReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.idle.Reset(agentChatIdleTimeout)
	}
	return n, err
}

// errUpstreamTooLarge is a stream past agentChatMaxStream. Not retried: the
// same request would most likely run away the same way.
var errUpstreamTooLarge = errors.New("upstream stream exceeded its size cap (agentChatMaxStream)")

// cappedReader fails with errUpstreamTooLarge once more than left bytes
// have been read, instead of silently stopping like io.LimitReader.
type cappedReader struct {
	r        io.Reader
	left     int64
	exceeded bool
}

func (c *cappedReader) Read(p []byte) (int, error) {
	if c.left <= 0 {
		c.exceeded = true
		return 0, errUpstreamTooLarge
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	return n, err
}

// readChatStream assembles the assistant message from a chat-completions
// event stream: `data: {chunk}` lines, ended by `data: [DONE]`. Text deltas
// concatenate; tool calls build up by index (id and name arrive once, the
// arguments in pieces). A stream that stops before [DONE] or a finish
// reason is an error, never a silently truncated message, and so is one
// that carried no choice at all. The usage chunk, when one came, is
// returned beside the message.
func readChatStream(r io.Reader) (ChatMessage, chatUsage, error) {
	var content strings.Builder
	calls := []ChatToolCall{}
	finished, sawChoice := false, false
	var usage chatUsage

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue // blank separators, ": keep-alive" comments, event names
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			finished = true
			break
		}
		var chunk deepInfraChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return ChatMessage{}, chatUsage{}, fmt.Errorf("parsing upstream stream: %w", err)
		}
		if chunk.Error != nil {
			return ChatMessage{}, chatUsage{}, fmt.Errorf("upstream error: %s", chunk.Error.Message)
		}
		if chunk.Usage != nil {
			usage = *chunk.Usage
		}
		if len(chunk.Choices) == 0 {
			continue // e.g. the trailing usage-only chunk
		}
		sawChoice = true
		choice := chunk.Choices[0]
		if choice.Delta.Content != nil {
			content.WriteString(*choice.Delta.Content)
		}
		for _, tc := range choice.Delta.ToolCalls {
			if tc.Index < 0 || tc.Index > 255 {
				return ChatMessage{}, chatUsage{}, fmt.Errorf("upstream tool call index %d out of range", tc.Index)
			}
			for len(calls) <= tc.Index {
				calls = append(calls, ChatToolCall{Type: "function"})
			}
			call := &calls[tc.Index]
			if call.ID == "" {
				call.ID = tc.ID
			}
			if call.Function.Name == "" {
				call.Function.Name = tc.Function.Name
			}
			call.Function.Arguments += tc.Function.Arguments
		}
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			finished = true
		}
	}
	if err := sc.Err(); err != nil {
		return ChatMessage{}, chatUsage{}, err
	}
	if !finished {
		return ChatMessage{}, chatUsage{}, errors.New("upstream stream ended before the answer finished")
	}
	if !sawChoice {
		return ChatMessage{}, chatUsage{}, errors.New("upstream stream carried no answer")
	}
	for _, call := range calls {
		if call.ID == "" || call.Function.Name == "" {
			return ChatMessage{}, chatUsage{}, errors.New("upstream sent a tool call without an id or name")
		}
	}

	msg := ChatMessage{Role: "assistant"}
	if text := content.String(); text != "" || len(calls) == 0 {
		msg.Content = &text
	}
	if len(calls) > 0 {
		msg.ToolCalls = calls
	}
	return msg, usage, nil
}

// --- transcript storage --------------------------------------------------------

// loadChat reads thread threadID's transcript, in order. A transcript that
// doesn't exist is empty, not an error.
func (s *Server) loadChat(ctx context.Context, threadID int64) ([]ChatMessage, error) {
	rows, err := s.db.Query(ctx, `
		SELECT role, content, tool_calls, tool_call_id, name, COALESCE(user_id, 0)
		FROM llm_messages WHERE thread_id = $1 ORDER BY seq`, threadID)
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
		if err := rows.Scan(&m.Role, &m.Content, &toolCalls, &toolCallID, &name, &m.UserID); err != nil {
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

// saveChat atomically replaces thread threadID's transcript: DELETE + INSERT
// in one transaction with seq equal to the array index.
func (s *Server) saveChat(ctx context.Context, threadID int64, messages []ChatMessage) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx,
		`DELETE FROM llm_messages WHERE thread_id = $1`, threadID); err != nil {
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
		var userID *int64
		if m.UserID != 0 {
			userID = &m.UserID
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO llm_messages (thread_id, seq, role, content, tool_calls, tool_call_id, name, user_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			threadID, i, m.Role, m.Content, toolCalls, toolCallID, name, userID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
