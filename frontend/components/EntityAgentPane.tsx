import { useEffect, useState } from "preact/hooks"
import type { ComponentChildren } from "preact"
import type { AgentThread, ThreadFocus } from "../types"
import { AgentChat } from "./AgentChat"
import { listThreads } from "./lib/api"
import { Tabs } from "./Tabs"
import { useThread } from "./lib/useThread"

interface EntityAgentPaneProps {
	// The entity this page is about; id 0 on a create page.
	focus: ThreadFocus
	intro: string
	placeholder: string
	// Fired after a turn on an existing entity: the agent may have changed
	// the row, so the page reloads it. (A page that refetches on
	// CHANGED_EVENT, which every turn raises, needs none.)
	onChanged?: () => void
	// Fired when a create-page thread's turn created the entity: the page
	// moves to it.
	onCreated?: (id: number) => void
	// A message the page wants sent on the user's behalf (a "Fix it" button);
	// sent once, then onPromptSent fires so the page clears it.
	prompt?: string
	onPromptSent?: () => void
}

// The agent pane of an entity's edit page: the global agent, focused on the
// entity (its threads are the ones opened from this page; the newest is
// open, and a select switches between them). A create page always starts a
// fresh thread — nothing exists yet to have history.
export function EntityAgentPane({
	focus,
	intro,
	placeholder,
	onChanged,
	onCreated,
	prompt,
	onPromptSent,
}: EntityAgentPaneProps) {
	const [threads, setThreads] = useState<AgentThread[]>([])
	const [loaded, setLoaded] = useState(focus.id === 0)
	const chat = useThread({
		focus,
		onCreated: (t) => setThreads((ts) => [t, ...ts]),
		onTurnEnd: (t) => {
			if (focus.id === 0) {
				if (t.focusId) onCreated?.(t.focusId)
				return
			}
			setThreads((ts) => [t, ...ts.filter((x) => x.id !== t.id)])
			onChanged?.()
		},
	})

	useEffect(() => {
		if (focus.id === 0) return
		let cancelled = false
		listThreads(focus)
			.then((ts) => {
				if (cancelled) return
				setThreads(ts)
				setLoaded(true)
				if (ts.length > 0) chat.open(ts[0].id)
			})
			.catch(() => {
				if (cancelled) return
				setLoaded(true)
			})
		return () => {
			cancelled = true
		}
	}, [focus.kind, focus.id])

	// A prompt handed in by the page goes out as soon as the pane can take it
	// — not while the thread waits on approvals, which the server would
	// refuse; it stays queued until they are answered.
	useEffect(() => {
		if (!prompt || !loaded || chat.loading || chat.sending) return
		if (chat.pendingApproval && chat.pendingApproval.length > 0) return
		chat.send(prompt)
		onPromptSent?.()
	}, [prompt, loaded, chat.loading, chat.sending, chat.pendingApproval])

	if (!loaded) {
		return (
			<div class="flex-grow-1 d-flex align-items-center justify-content-center">
				<div class="spinner-border text-primary" role="status" />
			</div>
		)
	}

	return (
		<div class="d-flex flex-column flex-grow-1 min-h-0">
			{threads.length > 0 && (
				<div class="d-flex align-items-center gap-2 px-3 py-2 border-bottom flex-shrink-0">
					<select
						class="form-select flex-grow-1"
						style={{ minWidth: 0 }}
						value={chat.thread?.id ?? 0}
						disabled={chat.sending}
						onChange={(e) =>
							chat.open(Number((e.target as HTMLSelectElement).value))
						}
					>
						{!chat.thread && <option value={0}>New thread</option>}
						{threads.map((t) => (
							<option key={t.id} value={t.id}>
								{t.title || "Untitled"}
							</option>
						))}
					</select>
					<button
						type="button"
						class="btn btn-outline-secondary small text-nowrap"
						disabled={chat.sending || !chat.thread}
						onClick={() => chat.open(0)}
					>
						<i class="bi bi-plus-lg" />
						New
					</button>
				</div>
			)}
			{chat.loading ? (
				<div class="flex-grow-1 d-flex align-items-center justify-content-center">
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
					intro={intro}
					placeholder={placeholder}
				/>
			)}
		</div>
	)
}

const PANE_KEY = "dashql:agent-pane"

// useAgentPane remembers whether the database form's agent pane is shown, across
// pages and reloads.
export function useAgentPane(): [boolean, () => void] {
	const [shown, setShown] = useState(() => {
		try {
			return localStorage.getItem(PANE_KEY) !== "hidden"
		} catch {
			return true
		}
	})
	return [
		shown,
		() => {
			const next = !shown
			setShown(next)
			try {
				localStorage.setItem(PANE_KEY, next ? "shown" : "hidden")
			} catch {
				// A browser without storage just forgets the choice.
			}
		},
	]
}

// AgentPaneClose is the close button at the top right of an edit page's
// agent pane; AgentPaneOpener the chat bubble pinned to the screen's top
// right while the pane is hidden. The pane's parent is position-relative.
function AgentPaneClose({ onClose }: { onClose: () => void }) {
	return (
		<button
			type="button"
			class="btn-close agent-pane-close"
			aria-label="Hide the agent"
			title="Hide the agent"
			onClick={onClose}
		/>
	)
}

function AgentPaneOpener({ onOpen }: { onOpen: () => void }) {
	return (
		<button
			type="button"
			class="btn btn-primary agent-pane-open d-print-none"
			aria-label="Show the agent"
			title="Show the agent"
			onClick={onOpen}
		>
			<i class="bi bi-chat-dots-fill" />
		</button>
	)
}

// AgentSplitPane is the right half of the database form (dashboards, scripts
// and APIs use the edit sidebar instead, EditSidebar.tsx): the divider (or,
// while the pane is hidden, the opener bubble) and the pane itself, with the
// agent as the first tab (`children` is its EntityAgentPane) and one other
// tab beside it (the schema). `shown`/`onToggle` come from
// useAgentPane, which the page keeps so it can also reveal the pane itself.
// A sibling of the form's pane inside `.query-form-split`.
export function AgentSplitPane({
	shown,
	onToggle,
	label,
	activeKey,
	onTabChange,
	other,
	children,
}: {
	shown: boolean
	onToggle: () => void
	// aria-label of the tab list.
	label: string
	activeKey: string
	onTabChange: (key: string) => void
	other: {
		key: string
		label: string
		bodyClass?: string
		children: ComponentChildren
	}
	children: ComponentChildren
}) {
	return (
		<>
			{shown ? (
				<div class="query-form-divider" aria-hidden="true" />
			) : (
				<AgentPaneOpener onOpen={onToggle} />
			)}

			{shown && (
				<div class="query-form-pane d-flex flex-column position-relative">
					<AgentPaneClose onClose={onToggle} />
					<Tabs
						label={label}
						activeKey={activeKey}
						onTabChange={onTabChange}
						tabs={[
							{
								key: "agent",
								label: "Agent",
								bodyClass: "d-flex flex-column",
								children,
							},
							other,
						]}
					/>
				</div>
			)}
		</>
	)
}
