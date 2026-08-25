import { useState } from "preact/hooks"
import type { AgentApproval, AgentPendingQuery, ChatMessage } from "../../types"

// One agent turn's result, as every agent chat endpoint returns it: the full
// transcript, the resulting form, the id of the row the agent edited (created
// on its first change when it started at 0), and whether the turn paused for
// approval.
export interface AgentTurn<F> {
	messages: ChatMessage[]
	form: F
	targetId: number
	stopped: boolean
	awaitingApproval?: boolean
	pendingQueries?: AgentPendingQuery[]
}

export interface UseAgentChatOptions<F> {
	// The id of the row being edited; 0 when it doesn't exist yet.
	initialId: number
	// Runs one turn: the transcript to send, the current target id, and any
	// approval verdicts resuming a paused turn. The caller closes over its
	// live form state here.
	run: (
		messages: ChatMessage[],
		targetId: number,
		approvals?: AgentApproval[],
	) => Promise<AgentTurn<F>>
	// Persists the transcript against the row.
	save: (id: number, messages: ChatMessage[]) => Promise<void>
	// Commits the form the server returned after a turn.
	onForm: (form: F) => void
	// Fired once when the agent creates the row (initialId was 0).
	onCreated: (id: number, form: F) => void
	// sessionStorage key marking an approval verdict in flight, so a reload
	// mid-request can report the lost verdict instead of silently re-asking.
	approvalKey: (id: number) => string
}

// pendingFromTranscript reconstructs the approval-tool calls still awaiting a
// verdict from a saved transcript (a paused turn is persisted with the
// assistant's calls unanswered at the tail). Mirrors the server's
// pendingToolCall: a call is settled as soon as ANY tool-role message with its
// id exists. Returns null when nothing is pending.
export function pendingFromTranscript(
	messages: ChatMessage[],
	tool: string,
	describe: (args: string, toolCallId: string) => AgentPendingQuery,
): AgentPendingQuery[] | null {
	const answered = new Set<string>()
	for (const m of messages) {
		if (m.role === "tool" && m.tool_call_id) answered.add(m.tool_call_id)
	}
	const pending: AgentPendingQuery[] = []
	for (const m of messages) {
		if (m.role !== "assistant") continue
		for (const tc of m.tool_calls ?? []) {
			if (tc.function.name === tool && !answered.has(tc.id)) {
				pending.push(describe(tc.function.arguments, tc.id))
			}
		}
	}
	return pending.length > 0 ? pending : null
}

// useAgentChat owns an agent conversation's client state: the transcript,
// in-flight/error flags, the pending approval list, and the id of the row the
// agent is editing. It drives turns through `run` (the server owns the tool
// loop) and commits what comes back wholesale. Shared by the script form; the
// dashboard form carries an older inline copy of the same logic.
export function useAgentChat<F>(opts: UseAgentChatOptions<F>) {
	const [messages, setMessages] = useState<ChatMessage[]>([])
	const [sending, setSending] = useState(false)
	const [error, setError] = useState("")
	const [pendingApproval, setPendingApproval] = useState<
		AgentPendingQuery[] | null
	>(null)
	const [targetId, setTargetId] = useState(opts.initialId)

	// load seeds the transcript from storage (edit mode) and restores a paused
	// turn's approval list. If a verdict was in flight when the page vanished,
	// the server never got it — say so rather than pretend.
	function load(msgs: ChatMessage[], pending: AgentPendingQuery[] | null) {
		setMessages(msgs)
		setPendingApproval(pending)
		if (pending && sessionStorage.getItem(opts.approvalKey(targetId))) {
			sessionStorage.removeItem(opts.approvalKey(targetId))
			setError(
				"Your last approve/deny was lost (the page was left before it was sent). Nothing ran — please decide again.",
			)
		}
	}

	async function runTurn(msgs: ChatMessage[], approvals?: AgentApproval[]) {
		if (sending) return
		setError("")
		setSending(true)
		try {
			const res = await opts.run(msgs, targetId, approvals)
			const id = res.targetId || targetId
			setMessages(res.messages)
			opts.onForm(res.form)
			if (id && targetId === 0) {
				setTargetId(id)
				opts.onCreated(id, res.form)
			}
			if (res.awaitingApproval && res.pendingQueries) {
				setPendingApproval(
					res.pendingQueries.length > 0 ? res.pendingQueries : null,
				)
			} else {
				setPendingApproval(null)
				if (!res.stopped) setError("agent stopped after too many steps")
			}
			if (id) {
				try {
					await opts.save(id, res.messages)
				} catch (err) {
					setError(err instanceof Error ? err.message : "Failed to save chat")
				}
			}
		} catch (err) {
			setError(err instanceof Error ? err.message : "Agent request failed")
		} finally {
			if (approvals) sessionStorage.removeItem(opts.approvalKey(targetId))
			setSending(false)
		}
	}

	async function send(text: string) {
		const t = text.trim()
		if (!t || sending) return
		const next = [...messages, { role: "user", content: t } as ChatMessage]
		setMessages(next)
		await runTurn(next)
	}

	// Resume a paused turn with a verdict for every pending call: checked →
	// approved, the rest denied (with the optional reason on a deny-all).
	async function resolve(approvedIds: ReadonlySet<string>, reason = "") {
		if (!pendingApproval || pendingApproval.length === 0) return
		const approvals: AgentApproval[] = pendingApproval.map((p) => ({
			toolCallId: p.toolCallId,
			approved: approvedIds.has(p.toolCallId),
			reason: approvedIds.has(p.toolCallId) ? undefined : reason || undefined,
		}))
		sessionStorage.setItem(opts.approvalKey(targetId), "1")
		await runTurn(messages, approvals)
	}

	return {
		messages,
		sending,
		error,
		pendingApproval,
		targetId,
		load,
		send,
		submitApprovals: (ids: ReadonlySet<string>) => resolve(ids),
		denyAll: (reason: string) => resolve(new Set(), reason),
	}
}
