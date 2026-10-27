package server

import (
	"context"
	"fmt"
)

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

// pendingApprovals describes every consent-gated call still awaiting the
// user's verdict.
func pendingApprovals(t *threadTarget, messages []ChatMessage) []agentPendingQuery {
	var out []agentPendingQuery
	for _, c := range pendingCalls(messages, needsApproval) {
		out = append(out, t.describePending(c))
	}
	return out
}

// resolveApprovals applies the user's verdicts to the pending
// approval-tool calls named by approvals: approved ones run (the ONLY place
// they ever run), denied ones get a denial message. The tool-role results are
// appended to *transcript. It reports whether anything is still pending, and
// errors if a verdict does not match a genuine pending call.
func resolveApprovals(ctx context.Context, t *threadTarget, transcript *[]ChatMessage, approvals []agentApproval, progress agentProgress) (stillPending bool, err error) {
	for _, ap := range approvals {
		call := pendingToolCall(*transcript, ap.ToolCallID)
		if call == nil || !needsApproval(call.Function.Name) {
			return false, fmt.Errorf("approval %q does not match a pending query", ap.ToolCallID)
		}
		var content string
		if ap.Approved {
			progress(t.callLabel(*call))
			content = t.execute(ctx, *call)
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
	return pendingApprovals(t, *transcript) != nil, nil
}

// agentProgress receives what a turn is doing as it happens — the label of
// the step just started: an LLM call in flight, or a tool about to run — so
// the client can show progress iteration by iteration instead of a single
// spinner.
type agentProgress func(label string)

// progressThinking is the label of an LLM call in flight.
const progressThinking = "Thinking…"

// agentOutcome is how one run of the loop ended.
type agentOutcome int

const (
	// turnRoundLimit: the rounds ran out with the model still calling tools.
	turnRoundLimit agentOutcome = iota
	// turnFinished: the model answered without calling a tool.
	turnFinished
	// turnAwaitingApproval: the turn paused on a tool that needs the user's
	// consent.
	turnAwaitingApproval
	// turnInterrupted: the context was cancelled — a stop, or the deadline.
	turnInterrupted
)

// agentTurn is what one run of the loop produced: the transcript as it now
// stands (also on error — every tool that ran is in it, so the caller can
// persist it) and how the turn ended. On an error the outcome means nothing.
type agentTurn struct {
	Transcript []ChatMessage
	Outcome    agentOutcome
}

// agentCheckpoint persists the transcript as it grows — after the verdicts
// are resolved, after every assistant message, after every round's tool
// results — so a reload, a stop or a crash mid-turn loses at most the step
// in flight.
type agentCheckpoint func(transcript []ChatMessage) error

// runAgentTurn drives one request against t: resolves any approvals carried
// on it, then runs LLM rounds — executing tool calls as they come — until
// the model stops calling tools, threadMaxRounds is hit, a tool needs
// approval, or the user's agent budget is spent (checked before every
// round, and every round's cost recorded after it). progress hears each step as it starts. The returned transcript
// is complete up to the point of failure (a verdict that matches nothing, or
// an upstream failure).
func runAgentTurn(ctx context.Context, t *threadTarget, transcript []ChatMessage, approvals []agentApproval, progress agentProgress, checkpoint agentCheckpoint) (agentTurn, error) {
	save := func() error { return checkpoint(transcript) }
	end := func(o agentOutcome) agentTurn { return agentTurn{Transcript: transcript, Outcome: o} }
	if len(approvals) > 0 {
		stillPending, err := resolveApprovals(ctx, t, &transcript, approvals, progress)
		if err != nil {
			return end(turnRoundLimit), err
		}
		if err := save(); err != nil {
			return end(turnRoundLimit), err
		}
		if stillPending {
			return end(turnAwaitingApproval), nil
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

	for i := 0; i < threadMaxRounds; i++ {
		if ctx.Err() != nil {
			return end(turnInterrupted), nil
		}
		if err := t.s.checkAgentBudget(ctx, t.teamID); err != nil {
			return end(turnRoundLimit), err
		}
		withSnapshot := appendEphemeralContext(transcript, t.ephemeral(ctx))
		progress(progressThinking)
		assistant, usage, err := callDeepInfra(ctx, threadSystemPrompt(), threadTools(), withSnapshot)
		if err != nil {
			if ctx.Err() != nil {
				return end(turnInterrupted), nil
			}
			return end(turnRoundLimit), err
		}
		// Charged even if the turn is being stopped: the call was paid for.
		if err := t.s.recordAgentUsage(context.WithoutCancel(ctx), t.teamID, t.userID, t.threadID, usage); err != nil {
			return end(turnRoundLimit), err
		}
		transcript = append(transcript, assistant)
		if len(assistant.ToolCalls) == 0 {
			return end(turnFinished), save()
		}
		// The assistant's calls are persisted before they run; a crash here
		// leaves them unanswered, which RepairThreads closes out at boot.
		if err := save(); err != nil {
			return end(turnRoundLimit), err
		}

		// Approval-gated calls are set aside; everything else runs now. Runs
		// of the batch tool are applied atomically.
		needApproval := false
		rest := []ChatToolCall{}
		for _, call := range assistant.ToolCalls {
			if needsApproval(call.Function.Name) {
				needApproval = true
				continue
			}
			rest = append(rest, call)
		}
		for j := 0; j < len(rest); {
			call := rest[j]
			if call.Function.Name == toolReplaceInCode {
				k := j
				for k < len(rest) && rest[k].Function.Name == toolReplaceInCode {
					k++
				}
				batch := rest[j:k]
				for _, c := range batch {
					progress(t.callLabel(c))
				}
				results := t.executeBatch(ctx, batch)
				for m, call := range batch {
					appendToolResult(call, results[m])
				}
				j = k
				continue
			}
			progress(t.callLabel(call))
			appendToolResult(call, t.execute(ctx, call))
			j++
		}
		if err := save(); err != nil {
			return end(turnRoundLimit), err
		}
		if needApproval {
			return end(turnAwaitingApproval), nil
		}
	}
	return end(turnRoundLimit), nil
}

// closeOutInterrupted answers every unanswered tool call that is not waiting
// for the user's consent with reason, so a transcript cut short — a stop, a
// deadline, a restart — is still a valid conversation for the next turn.
// Consent-gated calls stay pending: they are the user's to answer.
func closeOutInterrupted(transcript []ChatMessage, reason string) []ChatMessage {
	for _, c := range pendingCalls(transcript, func(tool string) bool { return !needsApproval(tool) }) {
		content := "error: " + reason
		transcript = append(transcript, ChatMessage{
			Role:       "tool",
			ToolCallID: c.ID,
			Name:       c.Function.Name,
			Content:    &content,
		})
	}
	return transcript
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
func applyReplacements(src string, calls []threadArgs) (string, []string, bool) {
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
	for i, args := range calls {
		if args == nil {
			return fail(i, "error: invalid arguments")
		}
		old, ok1 := args.str("old")
		replacement, ok2 := args.str("new")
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
