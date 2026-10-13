import { useEffect, useRef, useState } from "preact/hooks"
import type {
	AgentApproval,
	AgentPendingQuery,
	AgentThread,
	ChatMessage,
	ThreadFocus,
} from "../../types"
import type { ProgressStep } from "../AgentChat"
import { announceTurnStarted, markViewing } from "./agentWatch"
import { announceChanged, getThread, stopThread, threadChat } from "./api"

// How often a thread that is running elsewhere (another tab, before a
// reload) is re-read to follow its progress.
const FOLLOW_INTERVAL_MS = 2000

interface UseThreadOptions {
	// The entity a NEW thread is about (an edit page's agent pane); absent
	// on the Agents page.
	focus?: ThreadFocus
	// Fired when the first message creates the thread.
	onCreated?: (thread: AgentThread) => void
	// Fired when a turn ends (done or error), with the thread as the server
	// now has it — a create-page thread's focus is set by the turn that
	// created the entity.
	onTurnEnd?: (thread: AgentThread) => void
}

// useThread owns one conversation with the agent: which thread is open, its
// transcript and labels, a paused turn's approval list, and the in-flight
// turn's progress. The server owns the transcript — a turn sends only the
// new message (or the verdicts) and streams back what the agent does, step
// by step, until the transcript arrives whole (see threadChat). A thread
// whose turn is running without this client (it was started before a
// reload, or in another tab) is followed by polling until it ends, and
// either can be stopped.
export function useThread(opts: UseThreadOptions) {
	const [thread, setThread] = useState<AgentThread | null>(null)
	const [messages, setMessages] = useState<ChatMessage[]>([])
	const [labels, setLabels] = useState<Record<string, string>>({})
	const [pendingApproval, setPendingApproval] = useState<
		AgentPendingQuery[] | null
	>(null)
	const [loading, setLoading] = useState(false)
	const [sending, setSending] = useState(false)
	const [progress, setProgress] = useState<ProgressStep[]>([])
	const [error, setError] = useState("")
	// The in-flight turn (and load), so a stream's events are ignored once
	// the user has moved to another thread — the turn still finishes on the
	// server.
	const active = useRef<object | null>(null)

	// The open thread is on screen: a turn that ends on it raises no notice
	// (see useAgentWatch). Leaving the page releases it, and the turn's end
	// is then announced wherever the user is.
	const threadId = thread?.id
	useEffect(() => (threadId ? markViewing(threadId) : undefined), [threadId])

	// open loads thread id, or resets to a fresh (unsaved) thread for 0.
	function open(id: number) {
		const token = {}
		active.current = token
		setSending(false)
		setProgress([])
		setError("")
		setPendingApproval(null)
		if (!id) {
			setThread(null)
			setMessages([])
			setLabels({})
			setLoading(false)
			return
		}
		setLoading(true)
		const apply = (d: Awaited<ReturnType<typeof getThread>>) => {
			setThread(d.thread)
			setMessages(d.messages)
			setLabels(d.labels)
			// How the last turn ended is the thread's, not this page's: a
			// reload (or a turn followed by polling) shows it too.
			setError(d.thread.lastError ?? "")
			setPendingApproval(
				d.pendingQueries && d.pendingQueries.length > 0
					? d.pendingQueries
					: null,
			)
		}
		// follow re-reads a running thread until its turn ends, showing the
		// checkpointed transcript as it grows and what the server says it
		// is doing.
		const follow = () => {
			setSending(true)
			const tick = () => {
				if (active.current !== token) return
				getThread(id)
					.then((d) => {
						if (active.current !== token) return
						apply(d)
						if (d.thread.running) {
							setProgress([{ kind: "tool", text: d.progress || "Working…" }])
							setTimeout(tick, FOLLOW_INTERVAL_MS)
							return
						}
						setSending(false)
						setProgress([])
						announceChanged()
						opts.onTurnEnd?.(d.thread)
					})
					.catch((err: unknown) => {
						if (active.current !== token) return
						setSending(false)
						setProgress([])
						setError(
							err instanceof Error
								? err.message
								: "Failed to follow the thread",
						)
					})
			}
			setTimeout(tick, FOLLOW_INTERVAL_MS)
		}
		getThread(id)
			.then((d) => {
				if (active.current !== token) return
				apply(d)
				setLoading(false)
				if (d.thread.running) {
					setProgress([{ kind: "tool", text: d.progress || "Working…" }])
					follow()
				}
			})
			.catch((err: unknown) => {
				if (active.current !== token) return
				setError(err instanceof Error ? err.message : "Failed to load thread")
				setLoading(false)
			})
	}

	async function runTurn(body: {
		message?: string
		approvals?: AgentApproval[]
	}) {
		if (sending) return
		setError("")
		setSending(true)
		setProgress([])
		const turn = {}
		active.current = turn
		let current = thread
		try {
			await threadChat(
				{
					threadId: current?.id,
					focus: current ? undefined : opts.focus,
					...body,
				},
				(ev) => {
					if (active.current !== turn) return
					switch (ev.type) {
						case "thread":
							announceTurnStarted()
							if (!current) {
								current = ev.thread
								setThread(ev.thread)
								opts.onCreated?.(ev.thread)
							}
							break
						case "thinking":
						case "tool":
							setProgress((p) => [...p, { kind: ev.type, text: ev.text }])
							break
						case "done":
							current = ev.thread
							setThread(ev.thread)
							setMessages(ev.messages)
							setLabels(ev.labels)
							setPendingApproval(
								ev.awaitingApproval && ev.pendingQueries?.length
									? ev.pendingQueries
									: null,
							)
							setError(ev.thread.lastError ?? "")
							break
						case "error":
							if (ev.thread) {
								current = ev.thread
								setThread(ev.thread)
							}
							if (ev.messages) {
								setMessages(ev.messages)
								// An approval that ran before the failure is
								// no longer pending; keeping its card would
								// lock the prompt behind a dead button.
								setPendingApproval(
									ev.pendingQueries?.length ? ev.pendingQueries : null,
								)
							}
							if (ev.labels) setLabels(ev.labels)
							setError(ev.error)
							break
					}
				},
			)
		} catch (err) {
			if (active.current === turn)
				setError(err instanceof Error ? err.message : "Agent request failed")
		} finally {
			if (active.current === turn) {
				setSending(false)
				setProgress([])
				announceChanged()
				if (current) opts.onTurnEnd?.(current)
			}
		}
	}

	// stop cancels the running turn on the server; the stream (or the
	// follow poll) reports how it ended.
	function stop() {
		if (!thread || !sending) return
		stopThread(thread.id).catch((err: unknown) => {
			setError(err instanceof Error ? err.message : "Failed to stop")
		})
	}

	function send(text: string) {
		const t = text.trim()
		if (!t || sending) return
		setMessages((ms) => [...ms, { role: "user", content: t }])
		runTurn({ message: t })
	}

	// Resume a paused turn with a verdict for every pending call: checked →
	// approved, the rest denied (with the optional reason on a deny-all).
	function resolve(approvedIds: ReadonlySet<string>, reason = "") {
		if (!pendingApproval || pendingApproval.length === 0) return
		const approvals: AgentApproval[] = pendingApproval.map((p) => ({
			toolCallId: p.toolCallId,
			approved: approvedIds.has(p.toolCallId),
			reason: approvedIds.has(p.toolCallId) ? undefined : reason || undefined,
		}))
		runTurn({ approvals })
	}

	return {
		thread,
		messages,
		labels,
		pendingApproval,
		loading,
		sending,
		progress,
		error,
		open,
		send,
		stop,
		submitApprovals: (ids: ReadonlySet<string>) => resolve(ids),
		denyAll: (reason: string) => resolve(new Set(), reason),
	}
}
