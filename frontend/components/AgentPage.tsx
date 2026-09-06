import { useEffect, useRef, useState } from "preact/hooks"
import type {
	AgentApproval,
	AgentPendingQuery,
	AgentThread,
	ChatMessage,
} from "../types"
import { AgentChat, type ProgressStep } from "./AgentChat"
import { deleteThread, getThread, listThreads, threadChat } from "./lib/api"
import { relativeTime } from "./lib/time"

// The Agents page: the global agent, which works across the whole workspace
// (dashboards, scripts, APIs, databases) rather than inside one entity's
// editor. A thread list on the left, the conversation on the right — the
// usual chat layout. /agent is a fresh thread (it gets its own URL once the
// first message creates it); /agent/{id} is an existing one.
//
// The server owns every transcript: a turn sends only the new message (or
// the approval verdicts) and streams back what the agent is doing, step by
// step, until the transcript arrives whole. Reload mid-turn and the thread
// shows its last saved state; the turn finishes on the server regardless.
export function AgentPage({ threadId: routeId }: { threadId?: number }) {
	const [threads, setThreads] = useState<AgentThread[]>([])
	const [threadsLoaded, setThreadsLoaded] = useState(false)
	// Phone only: the thread list shown in place of the chat.
	const [listOpen, setListOpen] = useState(false)

	// The open thread (0 while new) and its conversation. Starts at 0 even on
	// /agent/{id} so the route effect below loads the thread on mount.
	const [threadId, setThreadId] = useState(0)
	const [title, setTitle] = useState("")
	const [messages, setMessages] = useState<ChatMessage[]>([])
	const [labels, setLabels] = useState<Record<string, string>>({})
	const [pendingApproval, setPendingApproval] = useState<
		AgentPendingQuery[] | null
	>(null)
	const [loading, setLoading] = useState(!!routeId)
	const [sending, setSending] = useState(false)
	const [progress, setProgress] = useState<ProgressStep[]>([])
	const [error, setError] = useState("")
	// The in-flight turn, so a stream's events are ignored once the user has
	// moved to another thread (the turn still finishes on the server).
	const activeTurn = useRef<object | null>(null)

	useEffect(() => {
		let cancelled = false
		listThreads()
			.then((ts) => {
				if (cancelled) return
				setThreads(ts)
				setThreadsLoaded(true)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(err instanceof Error ? err.message : "Failed to load threads")
				setThreadsLoaded(true)
			})
		return () => {
			cancelled = true
		}
	}, [])

	// Follow the route: a different thread loads; /agent resets to a fresh
	// one. A new thread landing on its own URL (see runTurn) is already the
	// open one and loads nothing.
	useEffect(() => {
		setListOpen(false)
		if ((routeId ?? 0) === threadId) return
		activeTurn.current = null
		setSending(false)
		setProgress([])
		setError("")
		setPendingApproval(null)
		if (!routeId) {
			setThreadId(0)
			setTitle("")
			setMessages([])
			setLabels({})
			setLoading(false)
			return
		}
		setThreadId(routeId)
		setLoading(true)
		let cancelled = false
		getThread(routeId)
			.then((d) => {
				if (cancelled) return
				setTitle(d.thread.title)
				setMessages(d.messages)
				setLabels(d.labels)
				setPendingApproval(
					d.pendingQueries && d.pendingQueries.length > 0
						? d.pendingQueries
						: null,
				)
				setLoading(false)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(err instanceof Error ? err.message : "Failed to load thread")
				setLoading(false)
			})
		return () => {
			cancelled = true
		}
	}, [routeId])

	// Moves the URL without a page load and tells the router (App listens
	// for popstate), so the sidebar and the route-following effect above
	// see the new path.
	function go(to: string) {
		window.history.pushState({}, "", to)
		window.dispatchEvent(new PopStateEvent("popstate"))
	}

	async function runTurn(body: {
		message?: string
		approvals?: AgentApproval[]
	}) {
		if (sending) return
		setError("")
		setSending(true)
		setProgress([])
		let id = threadId
		const turn = {}
		activeTurn.current = turn
		try {
			await threadChat(
				{
					threadId: id || undefined,
					...body,
					clientTimezone: Intl.DateTimeFormat().resolvedOptions().timeZone,
				},
				(ev) => {
					if (activeTurn.current !== turn) return
					switch (ev.type) {
						case "thread":
							if (id === 0) {
								// The first message created the thread: give it its
								// URL and a place at the top of the list.
								id = ev.thread.id
								setThreadId(id)
								setTitle(ev.thread.title)
								setThreads((ts) => [ev.thread, ...ts])
								window.history.replaceState({}, "", `/agent/${id}`)
								window.dispatchEvent(new PopStateEvent("popstate"))
							}
							break
						case "thinking":
						case "tool":
							setProgress((p) => [...p, { kind: ev.type, text: ev.text }])
							break
						case "done":
							setMessages(ev.messages)
							setLabels(ev.labels)
							setPendingApproval(
								ev.awaitingApproval && ev.pendingQueries?.length
									? ev.pendingQueries
									: null,
							)
							if (!ev.stopped && !ev.awaitingApproval)
								setError("The agent stopped after too many steps.")
							setThreads((ts) => {
								const cur = ts.find((t) => t.id === id)
								if (!cur) return ts
								return [
									{ ...cur, updatedAt: new Date().toISOString() },
									...ts.filter((t) => t.id !== id),
								]
							})
							break
						case "error":
							if (ev.messages) setMessages(ev.messages)
							if (ev.labels) setLabels(ev.labels)
							setError(ev.error)
							break
					}
				},
			)
		} catch (err) {
			if (activeTurn.current === turn)
				setError(err instanceof Error ? err.message : "Agent request failed")
		} finally {
			if (activeTurn.current === turn) {
				activeTurn.current = null
				setSending(false)
				setProgress([])
			}
		}
	}

	function send(text: string) {
		const t = text.trim()
		if (!t || sending) return
		setMessages((ms) => [...ms, { role: "user", content: t }])
		runTurn({ message: t })
	}

	function resolve(approvedIds: ReadonlySet<string>, reason = "") {
		if (!pendingApproval || pendingApproval.length === 0) return
		const approvals: AgentApproval[] = pendingApproval.map((p) => ({
			toolCallId: p.toolCallId,
			approved: approvedIds.has(p.toolCallId),
			reason: approvedIds.has(p.toolCallId) ? undefined : reason || undefined,
		}))
		runTurn({ approvals })
	}

	async function remove(t: AgentThread) {
		if (!window.confirm(`Delete the thread “${t.title || "Untitled"}”?`)) return
		try {
			await deleteThread(t.id)
			setThreads((ts) => ts.filter((x) => x.id !== t.id))
			if (t.id === threadId) go("/agent")
		} catch (err) {
			window.alert(err instanceof Error ? err.message : "Delete failed")
		}
	}

	return (
		<div class="h-100 d-flex min-h-0">
			{/* Thread list: a column on desktop, a toggled panel on a phone. */}
			<aside
				class={`thread-list flex-column border-end bg-body-tertiary flex-shrink-0 min-h-0 ${
					listOpen ? "d-flex" : "d-none"
				}`}
			>
				<div class="d-flex align-items-center justify-content-between gap-2 p-3 pb-2">
					<span class="small text-uppercase text-body-secondary">Threads</span>
					<a role="button" class="btn-outline-primary small" href="/agent">
						<i class="bi bi-plus-lg" />
						New
					</a>
				</div>
				<div class="flex-fill overflow-auto px-2 pb-2 vstack gap-1">
					{!threadsLoaded ? (
						<span class="small text-body-tertiary px-2">Loading…</span>
					) : threads.length === 0 ? (
						<p class="small text-body-tertiary px-2 mb-0">
							No threads yet. Ask something to start one.
						</p>
					) : (
						threads.map((t) => (
							<div
								key={t.id}
								class={`d-flex align-items-center rounded ${
									t.id === threadId ? "bg-primary-subtle" : ""
								}`}
							>
								<a
									class={`nav-link py-1 ps-2 flex-fill text-decoration-none ${
										t.id === threadId ? "text-primary-emphasis" : ""
									}`}
									style={{ minWidth: 0 }}
									href={`/agent/${t.id}`}
									title={t.title}
								>
									<div class="text-truncate">{t.title || "Untitled"}</div>
									<div class="small text-body-tertiary">
										{relativeTime(t.updatedAt)}
									</div>
								</a>
								<button
									type="button"
									class="btn btn-link small text-body-tertiary flex-shrink-0"
									aria-label="Delete thread"
									title="Delete thread"
									onClick={() => remove(t)}
								>
									<i class="bi bi-trash3" />
								</button>
							</div>
						))
					)}
				</div>
			</aside>

			{/* The conversation. */}
			<div
				class={`flex-fill flex-column min-h-0 ${listOpen ? "d-none" : "d-flex"} d-lg-flex`}
				style={{ minWidth: 0 }}
			>
				<div class="d-flex align-items-center gap-2 border-bottom px-3 py-2 flex-shrink-0">
					<button
						type="button"
						class="btn btn-outline-secondary small d-lg-none"
						onClick={() => setListOpen(true)}
					>
						<i class="bi bi-list-ul" />
						Threads
					</button>
					<span class="text-truncate fw-bold" style={{ minWidth: 0 }}>
						{threadId ? title || "Untitled" : "New thread"}
					</span>
				</div>
				{loading ? (
					<div class="flex-fill d-flex align-items-center justify-content-center">
						<div class="spinner-border text-primary" role="status" />
					</div>
				) : (
					<AgentChat
						messages={messages}
						sending={sending}
						error={error}
						onSend={send}
						pendingApproval={pendingApproval}
						onSubmitApprovals={(ids) => resolve(ids)}
						onDenyAll={(reason) => resolve(new Set(), reason)}
						progress={progress}
						labels={labels}
						intro="Ask about anything in your workspace, or tell me what to build or change: a dashboard over some table, a script that runs nightly, an API that records something, a schema change. I read and edit everything myself and ask before running SQL, running a script, or deleting anything."
						placeholder="What do you want to know or do?"
					/>
				)}
			</div>
		</div>
	)
}
