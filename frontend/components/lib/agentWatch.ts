import { useEffect, useState } from "preact/hooks"
import type { AgentThread } from "../../types"
import { CHANGED_EVENT, listThreads } from "./api"
import { entities } from "./entities"

// How often the thread list is re-read while any turn is running.
const WATCH_INTERVAL_MS = 3000

// A turn was just accepted by the server (useThread raises it on the
// stream's first event), so the watcher starts following it.
const TURN_STARTED_EVENT = "dashql:turn-started"
export function announceTurnStarted() {
	window.dispatchEvent(new Event(TURN_STARTED_EVENT))
}

// The threads open in a mounted conversation right now (refcounted: the
// same thread can be open in two panes). A turn that ends on one of them
// needs no notice — its pane already shows the answer.
const viewing = new Map<number, number>()

export function markViewing(id: number): () => void {
	viewing.set(id, (viewing.get(id) ?? 0) + 1)
	return () => {
		const n = (viewing.get(id) ?? 1) - 1
		if (n > 0) viewing.set(id, n)
		else viewing.delete(id)
	}
}

// The threads whose turn just ended in front of the user: a pane showed
// the end (useThread's stream or follow). They need no notice even if that
// pane is gone by the time the watcher reads the list — a create page moves
// to the entity it just created as the turn ends, and the pane that showed
// the answer unmounts with it.
const seenEnded = new Set<number>()

export function markEndedHere(id: number) {
	seenEnded.add(id)
}

// threadHref is where a thread is read: the edit page of the entity it was
// opened from (whose agent pane opens its newest thread — the one that just
// ran), or the Agents page.
export function threadHref(t: AgentThread): string {
	if (!t.focusId || !t.focusKind) return `/agent/${t.id}`
	return entities[t.focusKind].editHref(t.focusId)
}

// useAgentWatch follows the agent's turns across the whole app, so leaving
// a page mid-turn loses nothing: the turn runs on at the server, `running`
// lists the threads still working, and `notices` collects each one that
// ends while nobody is looking at it. The list is read on mount, after
// every turn starts or ends here, and every few seconds while any turn
// runs (which also catches one started in another tab before a reload).
export function useAgentWatch() {
	const [running, setRunning] = useState<AgentThread[]>([])
	const [notices, setNotices] = useState<AgentThread[]>([])

	useEffect(() => {
		// The threads seen running by the last read; null before the first,
		// so turns that ended before this page loaded raise nothing.
		let prev: Set<number> | null = null
		let timer: ReturnType<typeof setTimeout> | undefined
		let seq = 0
		let stopped = false
		const load = () => {
			const n = ++seq
			clearTimeout(timer)
			listThreads()
				.then((ts) => {
					if (stopped || n !== seq) return
					const now = ts.filter((t) => t.running)
					const before = prev
					if (before) {
						const ended = ts.filter(
							(t) =>
								!t.running &&
								before.has(t.id) &&
								!viewing.has(t.id) &&
								!seenEnded.has(t.id),
						)
						for (const t of ts) if (!t.running) seenEnded.delete(t.id)
						if (ended.length > 0)
							setNotices((ns) => [
								...ended,
								...ns.filter((x) => !ended.some((e) => e.id === x.id)),
							])
					}
					prev = new Set(now.map((t) => t.id))
					setRunning(now)
					if (now.length > 0) timer = setTimeout(load, WATCH_INTERVAL_MS)
				})
				.catch(() => {
					// A failed read keeps following whatever was running; the
					// next read reports it.
					if (stopped || n !== seq) return
					if (prev && prev.size > 0) timer = setTimeout(load, WATCH_INTERVAL_MS)
				})
		}
		load()
		window.addEventListener(CHANGED_EVENT, load)
		window.addEventListener(TURN_STARTED_EVENT, load)
		return () => {
			stopped = true
			clearTimeout(timer)
			window.removeEventListener(CHANGED_EVENT, load)
			window.removeEventListener(TURN_STARTED_EVENT, load)
		}
	}, [])

	return {
		running,
		notices,
		dismiss: (id: number) => setNotices((ns) => ns.filter((t) => t.id !== id)),
	}
}
