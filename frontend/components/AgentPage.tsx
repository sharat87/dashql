import { useEffect, useState } from "preact/hooks"
import type { AgentThread, ThreadFocus } from "../types"
import { AgentChat } from "./AgentChat"
import {
	deleteThread,
	getApi,
	getDashboard,
	getDatabase,
	getScript,
	listThreads,
} from "./lib/api"
import { relativeTime } from "./lib/time"
import { usePageTitle } from "./lib/title"
import { useThread } from "./lib/useThread"

// The icon marking a thread opened from an entity's page.
const focusIcons: Record<string, string> = {
	dashboard: "bi-table",
	script: "bi-code-slash",
	api: "bi-hdd-network",
	database: "bi-database",
}

// A human noun for each focus kind, and where its edit page lives — used to
// label and link the "linked to X" banner above the composer.
const focusNouns: Record<ThreadFocus["kind"], string> = {
	dashboard: "dashboard",
	script: "script",
	api: "API",
	database: "database",
}
const focusHrefs: Record<ThreadFocus["kind"], (id: number) => string> = {
	dashboard: (id) => `/d/${id}/edit`,
	script: (id) => `/scripts/${id}/edit`,
	api: (id) => `/apis/${id}/edit`,
	database: (id) => `/databases/${id}/edit`,
}
const focusFetchers: Record<
	ThreadFocus["kind"],
	(id: number) => Promise<{ title: string }>
> = {
	dashboard: getDashboard,
	script: getScript,
	api: getApi,
	database: getDatabase,
}

// The Agents page: every thread with the global agent, the ones opened from
// an entity's page included (marked with the entity's icon). A thread list
// on the left, the conversation on the right — the usual chat layout.
// /agent is a fresh thread (it gets its own URL once the first message
// creates it); /agent/{id} is an existing one. The conversation itself is
// useThread; the edit pages' agent pane (EntityAgentPane) shares it.
export function AgentPage({ threadId: routeId }: { threadId?: number }) {
	const [threads, setThreads] = useState<AgentThread[]>([])
	const [threadsLoaded, setThreadsLoaded] = useState(false)
	const [listError, setListError] = useState("")
	// Phone only: the thread list shown in place of the chat.
	const [listOpen, setListOpen] = useState(false)
	// The entity the open thread is linked to, if any — resolved by id so the
	// composer banner can name it (the thread itself only carries the id, and
	// that link is permanent, so it's worth surfacing even off the entity's
	// own page). null while there's no focus, or once resolving it fails
	// (most likely the entity was since deleted).
	const [focusEntity, setFocusEntity] = useState<{
		kind: ThreadFocus["kind"]
		id: number
		title: string
	} | null>(null)
	const [focusMissing, setFocusMissing] = useState(false)

	// Moves the URL without a page load and tells the router (App listens
	// for popstate), so the sidebar and the route-following effect below
	// see the new path.
	function go(to: string, replace = false) {
		if (replace) window.history.replaceState({}, "", to)
		else window.history.pushState({}, "", to)
		window.dispatchEvent(new PopStateEvent("popstate"))
	}

	const chat = useThread({
		onCreated: (t) => {
			// The first message created the thread: give it its URL and a
			// place at the top of the list.
			setThreads((ts) => [t, ...ts])
			go(`/agent/${t.id}`, true)
		},
		onTurnEnd: (t) =>
			setThreads((ts) => [
				{ ...t, updatedAt: new Date().toISOString() },
				...ts.filter((x) => x.id !== t.id),
			]),
	})
	const threadId = chat.thread?.id ?? 0
	// Only the thread the URL names: the previous one stays loaded until the
	// next arrives, and a failed load never replaces it.
	usePageTitle(
		chat.thread && chat.thread.id === routeId
			? `${chat.thread.title || "Untitled"} · Agent`
			: routeId === undefined
				? "Agent"
				: null,
	)

	// Resolve the open thread's focus (if any) to the entity's current title,
	// for the composer banner.
	const focusKind = chat.thread?.focusKind
	const focusId = chat.thread?.focusId
	useEffect(() => {
		setFocusMissing(false)
		if (!focusKind || !focusId) {
			setFocusEntity(null)
			return
		}
		let cancelled = false
		focusFetchers[focusKind](focusId)
			.then((e) => {
				if (!cancelled)
					setFocusEntity({ kind: focusKind, id: focusId, title: e.title })
			})
			.catch(() => {
				if (cancelled) return
				setFocusEntity(null)
				setFocusMissing(true)
			})
		return () => {
			cancelled = true
		}
	}, [focusKind, focusId])

	// The open thread's row follows the turn: a spinner while it runs (the
	// server's flag arrives with the turn's end).
	useEffect(() => {
		if (!threadId) return
		setThreads((ts) =>
			ts.map((t) => (t.id === threadId ? { ...t, running: chat.sending } : t)),
		)
	}, [chat.sending, threadId])

	// The list, re-read while any thread is running (a turn started in
	// another tab, or before a reload) so its spinner clears when it ends.
	const anyRunning = threads.some((t) => t.running)
	useEffect(() => {
		let cancelled = false
		const load = () =>
			listThreads()
				.then((ts) => {
					if (cancelled) return
					setThreads(ts)
					setThreadsLoaded(true)
				})
				.catch((err: unknown) => {
					if (cancelled) return
					setListError(
						err instanceof Error ? err.message : "Failed to load threads",
					)
					setThreadsLoaded(true)
				})
		load()
		const timer = anyRunning ? setInterval(load, 3000) : undefined
		return () => {
			cancelled = true
			if (timer) clearInterval(timer)
		}
	}, [anyRunning])

	// Follow the route: a different thread loads; /agent resets to a fresh
	// one. A new thread landing on its own URL (onCreated above) is already
	// the open one and loads nothing.
	useEffect(() => {
		setListOpen(false)
		if ((routeId ?? 0) === threadId) return
		chat.open(routeId ?? 0)
	}, [routeId])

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
					{listError && (
						<div class="alert alert-danger py-1 small mb-0">{listError}</div>
					)}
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
									<div class="text-truncate">
										{t.running && (
											<span
												class="spinner-border spinner-border-sm text-primary me-1"
												role="status"
												title="Working"
											/>
										)}
										{t.focusKind && (
											<i
												class={`bi ${focusIcons[t.focusKind]} me-1 text-body-tertiary`}
												title={`Opened from a ${t.focusKind}`}
											/>
										)}
										{t.title || "Untitled"}
									</div>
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
						{chat.thread ? chat.thread.title || "Untitled" : "New thread"}
					</span>
				</div>
				{chat.loading ? (
					<div class="flex-fill d-flex align-items-center justify-content-center">
						<div class="spinner-border text-primary" role="status" />
					</div>
				) : (
					<AgentChat
						messages={chat.messages}
						sending={chat.sending}
						error={chat.error}
						onSend={chat.send}
						fresh={!chat.thread}
						pendingApproval={chat.pendingApproval}
						onSubmitApprovals={chat.submitApprovals}
						onDenyAll={chat.denyAll}
						progress={chat.progress}
						labels={chat.labels}
						onStop={chat.stop}
						focusInfo={
							focusEntity
								? {
										icon: focusIcons[focusEntity.kind],
										label: `Linked to ${focusNouns[focusEntity.kind]} “${focusEntity.title || "Untitled"}”`,
										href: focusHrefs[focusEntity.kind](focusEntity.id),
									}
								: focusMissing && focusKind
									? {
											icon: focusIcons[focusKind],
											label: `Linked to a ${focusNouns[focusKind]} that's since been deleted`,
										}
									: null
						}
						intro="Ask about anything in your workspace, or tell me what to build or change: a dashboard over some table, a script that runs nightly, an API that records something, a schema change. I read and edit everything myself and ask before running SQL, running a script, or deleting anything."
						placeholder="What do you want to know or do?"
					/>
				)}
			</div>
		</div>
	)
}
