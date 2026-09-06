package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

// agentTarget is the thing an agent chat edits — a dashboard, a script or an
// API. The loop in runAgentLoop is the same for all three: snapshot the target into the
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
	// needsApproval reports whether the named tool is never run autonomously:
	// the loop pauses on it and the user's verdicts arrive on a resume request.
	needsApproval(tool string) bool
	// batchTool names the tool whose consecutive calls in one message are
	// applied atomically via executeBatch ("" for none).
	batchTool() string
	executeBatch(ctx context.Context, calls []ChatToolCall) ([]string, bool)
	// execute applies one tool call; it reports the tool result and whether
	// the target changed (and so must be persisted).
	execute(ctx context.Context, call ChatToolCall) (string, bool)
	// runApproved runs an approved consent-gated call and returns its result.
	runApproved(ctx context.Context, call ChatToolCall) string
	// persist saves the target (creating it on first change when id() == 0).
	persist(ctx context.Context) error
	// idKey is the response field carrying id() ("dashboardId"/"scriptId"/
	// "apiId").
	idKey() string
	id() int64
	form() any
	// describePending renders a pending consent-gated call for the client.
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

// pendingCalls returns every unanswered call of a tool matching want, in
// transcript order.
func pendingCalls(messages []ChatMessage, want func(tool string) bool) []ChatToolCall {
	var out []ChatToolCall
	for _, m := range messages {
		if m.Role != "assistant" {
			continue
		}
		for _, c := range m.ToolCalls {
			if !want(c.Function.Name) {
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
	for _, c := range pendingCalls(messages, t.needsApproval) {
		out = append(out, t.describePending(c))
	}
	return out
}

// resolveApprovalsFor applies the user's verdicts to the pending
// approval-tool calls named by approvals: approved ones run (the ONLY place
// they ever run), denied ones get a denial message. The tool-role results are
// appended to *transcript. It reports whether anything is still pending, and
// errors if a verdict does not match a genuine pending call.
func resolveApprovalsFor(ctx context.Context, t agentTarget, transcript *[]ChatMessage, approvals []agentApproval, progress agentProgress) (stillPending bool, err error) {
	for _, ap := range approvals {
		call := pendingToolCall(*transcript, ap.ToolCallID)
		if call == nil || !t.needsApproval(call.Function.Name) {
			return false, fmt.Errorf("approval %q does not match a pending query", ap.ToolCallID)
		}
		var content string
		if ap.Approved {
			progress.tool(t, *call)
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

// callDescriber is implemented by a target that can label a tool call for
// the user ("Creating dashboard “Sales”"): the label streams as progress
// while a turn runs and annotates the call in the rendered transcript. A
// target without it is labelled by the client from the tool's name.
type callDescriber interface {
	describeCall(call ChatToolCall) string
}

// agentProgress receives what a turn is doing as it happens — an LLM call in
// flight, or a tool about to run — so the client can show progress
// iteration by iteration instead of a single spinner. nil means nobody is
// listening.
type agentProgress func(kind, text string)

func (p agentProgress) thinking() {
	if p != nil {
		p("thinking", "")
	}
}

func (p agentProgress) tool(t agentTarget, call ChatToolCall) {
	if p == nil {
		return
	}
	label := call.Function.Name
	if d, ok := t.(callDescriber); ok {
		if l := d.describeCall(call); l != "" {
			label = l
		}
	}
	p("tool", label)
}

// agentTurn is what one run of the loop produced: the transcript as it now
// stands (also on error — every tool that ran is in it, so the caller can
// persist it), whether the model finished on its own, and whether the turn
// paused on a tool that needs the user's consent.
type agentTurn struct {
	Transcript       []ChatMessage
	Stopped          bool
	AwaitingApproval bool
}

// statusError carries the HTTP status an agent-turn failure maps to: a
// verdict that matches nothing is the client's fault (400), an upstream
// failure is a bad gateway (502). Anything else is a plain error (500).
type statusError struct {
	status int
	err    error
}

func (e *statusError) Error() string { return e.err.Error() }
func (e *statusError) Unwrap() error { return e.err }

// writeAgentErr writes an agent-turn error with its status.
func writeAgentErr(w http.ResponseWriter, err error) {
	var se *statusError
	if errors.As(err, &se) {
		http.Error(w, jsonError(se.err), se.status)
		return
	}
	writeErr(w, err)
}

// runAgentTurn drives one request against t: resolves any approvals carried
// on it, then runs LLM rounds — executing tool calls and persisting after
// each change — until the model stops calling tools, maxRounds is hit, or a
// tool needs approval. progress (may be nil) hears each step as it starts.
// The returned transcript is complete up to the point of failure.
func (s *Server) runAgentTurn(ctx context.Context, apiKey string, t agentTarget, transcript []ChatMessage, approvals []agentApproval, maxRounds int, progress agentProgress) (agentTurn, error) {
	if len(approvals) > 0 {
		stillPending, err := resolveApprovalsFor(ctx, t, &transcript, approvals, progress)
		if err != nil {
			return agentTurn{Transcript: transcript}, &statusError{http.StatusBadRequest, err}
		}
		if stillPending {
			return agentTurn{Transcript: transcript, AwaitingApproval: true}, nil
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

	for i := 0; i < maxRounds; i++ {
		withSnapshot := appendEphemeralContext(transcript, t.ephemeral(ctx))
		progress.thinking()
		assistant, err := s.callDeepInfra(ctx, apiKey, t.systemPrompt(), t.tools(), withSnapshot)
		if err != nil {
			return agentTurn{Transcript: transcript}, &statusError{http.StatusBadGateway, err}
		}
		transcript = append(transcript, assistant)
		if len(assistant.ToolCalls) == 0 {
			return agentTurn{Transcript: transcript, Stopped: true}, nil
		}

		// Approval-gated calls are set aside; everything else runs now. Runs
		// of the batch tool are applied atomically.
		needApproval := false
		rest := []ChatToolCall{}
		for _, call := range assistant.ToolCalls {
			if t.needsApproval(call.Function.Name) {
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
				for _, c := range batch {
					progress.tool(t, c)
				}
				results, changed := t.executeBatch(ctx, batch)
				if changed {
					if err := t.persist(ctx); err != nil {
						return agentTurn{Transcript: transcript}, err
					}
				}
				for m, call := range batch {
					appendToolResult(call, results[m])
				}
				j = k
				continue
			}
			progress.tool(t, call)
			result, changed := t.execute(ctx, call)
			if changed {
				if err := t.persist(ctx); err != nil {
					return agentTurn{Transcript: transcript}, err
				}
			}
			appendToolResult(call, result)
			j++
		}
		if needApproval {
			return agentTurn{Transcript: transcript, AwaitingApproval: true}, nil
		}
	}
	return agentTurn{Transcript: transcript}, nil
}

// runAgentLoop is the per-entity agents' request handler: one turn, then
// the whole transcript, the resulting form and the target's id as one JSON
// response (the client commits them wholesale).
func (s *Server) runAgentLoop(w http.ResponseWriter, r *http.Request, apiKey string, t agentTarget, transcript []ChatMessage, approvals []agentApproval) {
	res, err := s.runAgentTurn(r.Context(), apiKey, t, transcript, approvals, agentMaxToolCalls, nil)
	if err != nil {
		writeAgentErr(w, err)
		return
	}
	body := map[string]any{
		"messages": res.Transcript,
		"form":     t.form(),
		t.idKey():  t.id(),
		"stopped":  res.Stopped,
	}
	if res.AwaitingApproval {
		body["awaitingApproval"] = true
		body["pendingQueries"] = pendingFor(t, res.Transcript)
	}
	writeJSON(w, http.StatusOK, body)
}

// applyReplacements applies a run of consecutive replace-tool calls (each an
// exact-once `old` → `new`) to src, in order, and returns the resulting text.
// Every match is found against the evolving copy — never against the original
// — so a replacement may target text an earlier one in the batch introduced,
// and the target is left untouched until the caller verifies the combined
// result. On the first failure it returns per-call result strings (the
// specific error, and "not applied" for every other call in the batch — the
// ones before it included, since nothing is applied) and ok=false; on success
// results is nil.
func applyReplacements(src string, calls []ChatToolCall) (string, []string, bool) {
	fail := func(i int, msg string) (string, []string, bool) {
		results := make([]string, len(calls))
		// The batch is all-or-nothing, so EVERY call in it reports a failure —
		// the ones before i matched their text but are rolled back with the
		// rest. Leaving those blank would read to the model as success.
		for j := 0; j < i; j++ {
			results[j] = "error: not applied (a later replacement in this batch failed)"
		}
		results[i] = msg
		for j := i + 1; j < len(results); j++ {
			results[j] = "error: not applied (an earlier replacement failed)"
		}
		return src, results, false
	}
	work := src
	for i, call := range calls {
		var args map[string]any
		if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
			return fail(i, "error: invalid arguments")
		}
		old, ok1 := args["old"].(string)
		replacement, ok2 := args["new"].(string)
		if !ok1 || !ok2 {
			return fail(i, "error: missing old/new")
		}
		count, idx := countReplacements(old, work)
		switch count {
		case 0:
			return fail(i, "error: old not found")
		case 1:
			work = work[:idx] + replacement + work[idx+len(old):]
		default:
			return fail(i, "error: old appears more than once")
		}
	}
	return work, nil, true
}

// sameResult fills a result string for every call in a batch (the batch is
// all-or-nothing, so each call reports the same outcome).
func sameResult(n int, msg string) []string {
	results := make([]string, n)
	for i := range results {
		results[i] = msg
	}
	return results
}
