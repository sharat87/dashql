import { useEffect, useRef, useState } from "preact/hooks"
import type {
	AgentApproval,
	AgentPendingQuery,
	AgentThread,
	ChatMessage,
	ThreadFocus,
	ThreadState,
} from "../../types"
import { announceTurnStarted, markEndedHere, markViewing } from "./agentWatch"
import { announceChanged, getThread, stopThread, threadChat } from "./api"
import { errorMessage } from "./errors"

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

// useThread owns one conversation with the agent: which thread is open and
// what the server says of it. Everything shown — the transcript, the labels,
// a paused turn's approval list, whether a turn is running and the step it
// is on, how the last one ended — is one ThreadState, and every route to it
// (opening the thread, following a turn by polling, a turn's own stream)
// lands in the same `apply`. So the pane after a reload is the pane before
// it: nothing here is remembered that the server could not tell again.
//
// The two things that are the page's own: the message just typed, shown
// before the server's first state confirms it, and the error of a request
// the server refused outright (no turn ran, so the thread has nothing to
// say about it).
export function useThread(opts: UseThreadOptions) {
	const [thread, setThread] = useState<AgentThread | null>(null)
	const [messages, setMessages] = useState<ChatMessage[]>([])
	// Who sent each message, index for index with `messages` (threadState's
	// `senders`). The message just typed has no entry until the server's
	// first state confirms it.
	const [senders, setSenders] = useState<(string | null)[]>([])
	const [labels, setLabels] = useState<Record<string, string>>({})
	const [pendingApproval, setPendingApproval] = useState<
		AgentPendingQuery[] | null
	>(null)
	const [loading, setLoading] = useState(false)
	const [sending, setSending] = useState(false)
	const [progress, setProgress] = useState("")
	const [error, setError] = useState("")
	// The open thread's current load, follow or turn, so what arrives for
	// one is ignored once the user has moved to another thread — the turn
	// still finishes on the server.
	const active = useRef<object | null>(null)

	// The open thread is on screen: a turn that ends on it raises no notice
	// (see useAgentWatch). Leaving the page releases it, and the turn's end
	// is then announced wherever the user is.
	const threadId = thread?.id
	useEffect(() => (threadId ? markViewing(threadId) : undefined), [threadId])

	function apply(d: ThreadState) {
		setThread(d.thread)
		setMessages(d.messages)
		setSenders(d.senders)
		setLabels(d.labels)
		setPendingApproval(d.pendingQueries?.length ? d.pendingQueries : null)
		setSending(d.thread.running)
		setProgress(d.progress)
		setError(d.thread.lastError ?? "")
	}

	function ended(th: AgentThread) {
		markEndedHere(th.id)
		announceChanged()
		opts.onTurnEnd?.(th)
	}

	// follow re-reads a thread whose turn runs without this client's stream
	// (started before a reload, in another tab, or the stream was cut) until
	// it ends. A failed read says so and tries again: the turn is still
	// running, and the next read that works replaces the line.
	function follow(id: number, token: object) {
		const tick = () => {
			if (active.current !== token) return
			getThread(id)
				.then((d) => {
					if (active.current !== token) return
					apply(d)
					if (d.thread.running) setTimeout(tick, FOLLOW_INTERVAL_MS)
					else ended(d.thread)
				})
				.catch((err: unknown) => {
					if (active.current !== token) return
					setError(errorMessage(err, "Failed to follow the thread"))
					setTimeout(tick, FOLLOW_INTERVAL_MS)
				})
		}
		setTimeout(tick, FOLLOW_INTERVAL_MS)
	}

	// load reads the thread and shows it, following it if a turn is running.
	async function load(id: number, token: object) {
		try {
			const d = await getThread(id)
			if (active.current !== token) return
			apply(d)
			if (d.thread.running) follow(id, token)
		} catch (err) {
			if (active.current !== token) return
			setSending(false)
			setError(errorMessage(err, "Failed to load thread"))
		}
	}

	// open loads thread id, or resets to a fresh (unsaved) thread for 0.
	function open(id: number) {
		const token = {}
		active.current = token
		setSending(false)
		setProgress("")
		setError("")
		setPendingApproval(null)
		if (!id) {
			setThread(null)
			setMessages([])
			setSenders([])
			setLabels({})
			setLoading(false)
			return
		}
		setLoading(true)
		load(id, token).then(() => {
			if (active.current === token) setLoading(false)
		})
	}

	async function runTurn(body: {
		message?: string
		approvals?: AgentApproval[]
	}) {
		if (sending) return
		setError("")
		setSending(true)
		setProgress("")
		const token = {}
		active.current = token
		const before = thread
		// The thread as of the stream's latest state; null until the first.
		let last: AgentThread | null = null
		let failure = ""
		try {
			await threadChat(
				{
					threadId: before?.id,
					focus: before ? undefined : opts.focus,
					...body,
				},
				(ev) => {
					if (active.current !== token) return
					if (ev.type === "progress") {
						setProgress(ev.progress)
						return
					}
					if (!last) {
						announceTurnStarted()
						if (!before) opts.onCreated?.(ev.thread)
					}
					last = ev.thread
					apply(ev)
				},
			)
		} catch (err) {
			failure = errorMessage(err, "Agent request failed")
		}
		if (active.current !== token) return
		const th = last as AgentThread | null
		if (th && !th.running) {
			ended(th)
			return
		}
		if (th) {
			// The stream ended before the turn did. The turn runs on; read
			// the thread like any other client would.
			follow(th.id, token)
			return
		}
		// The server refused the request, so no turn ran and the thread is
		// as it was — drop the message shown ahead of the server.
		if (before) await load(before.id, token)
		else {
			setMessages([])
			setSenders([])
		}
		if (active.current !== token) return
		setSending(false)
		setError(failure || "The agent did not answer.")
	}

	// stop cancels the running turn on the server; the stream (or the
	// follow poll) reports how it ended.
	function stop() {
		if (!thread || !sending) return
		stopThread(thread.id).catch((err: unknown) => {
			setError(errorMessage(err, "Failed to stop"))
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
		senders,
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
