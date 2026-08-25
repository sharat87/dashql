package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// agentTarget is the thing an agent chat edits — a dashboard or a script.
// The loop in runAgentLoop is the same for both: snapshot the target into the
// transcript, call the LLM, execute its tool calls against the target,
// persist after each change, pause on the one tool that needs the user's
// consent. Everything target-specific (prompt, tools, how a tool applies,
// what "verify" means) lives behind this interface.
type agentTarget interface {
	systemPrompt() string
	tools() []chatTool
	// ephemeral renders the live state appended to the last message each
	// turn (never persisted).
	ephemeral(ctx context.Context) string
	// approvalTool names the tool that is never run autonomously; the loop
	// pauses and the user's verdicts arrive on a resume request.
	approvalTool() string
	// batchTool names the tool whose consecutive calls in one message are
	// applied atomically via executeBatch ("" for none).
	batchTool() string
	executeBatch(ctx context.Context, calls []ChatToolCall) ([]string, bool)
	// execute applies one tool call; it reports the tool result and whether
	// the target changed (and so must be persisted).
	execute(ctx context.Context, call ChatToolCall) (string, bool)
	// runApproved runs an approved approvalTool call and returns its result.
	runApproved(ctx context.Context, call ChatToolCall) string
	// persist saves the target (creating it on first change when id() == 0).
	persist(ctx context.Context) error
	// idKey is the response field carrying id() ("dashboardId"/"scriptId").
	idKey() string
	id() int64
	form() any
	// describePending renders a pending approvalTool call for the client.
	describePending(call ChatToolCall) agentPendingQuery
}

// toolArgString extracts one string argument from a tool call ("" if absent
// or malformed).
func toolArgString(call ChatToolCall, key string) string {
	var args map[string]any
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return ""
	}
	v, _ := args[key].(string)
	return v
}

// pendingCalls returns every unanswered call of the named tool, in transcript
// order.
func pendingCalls(messages []ChatMessage, tool string) []ChatToolCall {
	var out []ChatToolCall
	for _, m := range messages {
		if m.Role != "assistant" {
			continue
		}
		for _, c := range m.ToolCalls {
			if c.Function.Name != tool {
				continue
			}
			if p := pendingToolCall(messages, c.ID); p != nil {
				out = append(out, *p)
			}
		}
	}
	return out
}

func pendingFor(t agentTarget, messages []ChatMessage) []agentPendingQuery {
	var out []agentPendingQuery
	for _, c := range pendingCalls(messages, t.approvalTool()) {
		out = append(out, t.describePending(c))
	}
	return out
}

// resolveApprovalsFor applies the user's verdicts to the pending
// approval-tool calls named by approvals: approved ones run (the ONLY place
// they ever run), denied ones get a denial message. The tool-role results are
// appended to *transcript. It reports whether anything is still pending, and
// errors if a verdict does not match a genuine pending call.
func resolveApprovalsFor(ctx context.Context, t agentTarget, transcript *[]ChatMessage, approvals []agentApproval) (stillPending bool, err error) {
	for _, ap := range approvals {
		call := pendingToolCall(*transcript, ap.ToolCallID)
		if call == nil || call.Function.Name != t.approvalTool() {
			return false, fmt.Errorf("approval %q does not match a pending query", ap.ToolCallID)
		}
		var content string
		if ap.Approved {
			content = t.runApproved(ctx, *call)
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
	return pendingFor(t, *transcript) != nil, nil
}

// runAgentLoop drives one /api/.../agent/chat request against t: resolves any
// approvals carried on the request, then runs LLM turns — executing tool
// calls and persisting after each change — until the model stops calling
// tools, the cap is hit, or an approval is needed. It writes the response.
func (s *Server) runAgentLoop(w http.ResponseWriter, r *http.Request, apiKey string, t agentTarget, transcript []ChatMessage, approvals []agentApproval) {
	ctx := r.Context()
	paused := func() {
		writeJSON(w, http.StatusOK, map[string]any{
			"messages":         transcript,
			"form":             t.form(),
			t.idKey():          t.id(),
			"stopped":          false,
			"awaitingApproval": true,
			"pendingQueries":   pendingFor(t, transcript),
		})
	}

	if len(approvals) > 0 {
		stillPending, err := resolveApprovalsFor(ctx, t, &transcript, approvals)
		if err != nil {
			http.Error(w, jsonError(err), http.StatusBadRequest)
			return
		}
		if stillPending {
			paused()
			return
		}
	}

	appendToolResult := func(call ChatToolCall, result string) {
		transcript = append(transcript, ChatMessage{
			Role:       "tool",
			ToolCallID: call.ID,
			Name:       call.Function.Name,
			Content:    &result,
		})
	}

	stopped := false
	for i := 0; i < agentMaxToolCalls; i++ {
		withSnapshot := appendEphemeralContext(transcript, t.ephemeral(ctx))
		assistant, err := s.callDeepInfra(ctx, apiKey, t.systemPrompt(), t.tools(), withSnapshot)
		if err != nil {
			http.Error(w, jsonError(err), http.StatusBadGateway)
			return
		}
		transcript = append(transcript, assistant)
		if len(assistant.ToolCalls) == 0 {
			stopped = true
			break
		}

		// Approval-tool calls are set aside; everything else runs now. Runs
		// of the batch tool are applied atomically.
		needApproval := false
		rest := []ChatToolCall{}
		for _, call := range assistant.ToolCalls {
			if call.Function.Name == t.approvalTool() {
				needApproval = true
				continue
			}
			rest = append(rest, call)
		}
		for j := 0; j < len(rest); {
			call := rest[j]
			if t.batchTool() != "" && call.Function.Name == t.batchTool() {
				k := j
				for k < len(rest) && rest[k].Function.Name == t.batchTool() {
					k++
				}
				batch := rest[j:k]
				results, changed := t.executeBatch(ctx, batch)
				if changed {
					if err := t.persist(ctx); err != nil {
						writeErr(w, err)
						return
					}
				}
				for m, call := range batch {
					appendToolResult(call, results[m])
				}
				j = k
				continue
			}
			result, changed := t.execute(ctx, call)
			if changed {
				if err := t.persist(ctx); err != nil {
					writeErr(w, err)
					return
				}
			}
			appendToolResult(call, result)
			j++
		}
		if needApproval {
			paused()
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"messages": transcript,
		"form":     t.form(),
		t.idKey():  t.id(),
		"stopped":  stopped,
	})
}
