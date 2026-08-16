import { useEffect, useMemo, useRef, useState } from "preact/hooks"
import type { AgentPendingQuery, ChatMessage } from "../types"
import { formatAndHighlightSql } from "./lib/sql"
import { Markdown } from "./Markdown"

interface AgentChatProps {
	messages: ChatMessage[]
	sending: boolean
	error: string
	onSend: (text: string) => void
	// A pending execute_sql awaiting the user's consent. When present the turn
	// is paused: the SQL is shown and Approve/Deny let the user continue.
	pendingApproval: AgentPendingQuery | null
	onApprove: () => void
	onDeny: (reason: string) => void
}

// Presentational chat UI for the Agent tab of the dashboard form: the message
// thread on top and a pinned composer at the bottom. The transcript, the tool
// loop, and the sending/error state all live in DashboardForm so they survive
// tab switches; this component only renders what it's told. The pendingQuery
// approval card is the one interactive element beyond the composer.
export function AgentChat({
	messages,
	sending,
	error,
	onSend,
	pendingApproval,
	onApprove,
	onDeny,
}: AgentChatProps) {
	const textareaRef = useRef<HTMLTextAreaElement>(null)
	const threadRef = useRef<HTMLDivElement>(null)

	// Autofocus the prompt input when the Agent tab opens (it is the default
	// tab of the dashboard form and stays mounted while the pane is visible).
	useEffect(() => {
		textareaRef.current?.focus()
	}, [])

	// Keep the thread pinned to its latest message: on every new message (or
	// the Thinking… indicator or an approval card), scroll to the bottom.
	useEffect(() => {
		const el = threadRef.current
		if (el) el.scrollTop = el.scrollHeight
	}, [messages, sending, pendingApproval])

	function submit() {
		const ta = textareaRef.current
		if (!ta || sending || pendingApproval) return
		const text = ta.value.trim()
		if (!text) return
		onSend(text)
		ta.value = ""
	}

	return (
		// flex-grow fills the pane's height (which is fixed on lg+), so only the
		// thread scrolls and the composer stays pinned; min-h-0 lets the thread
		// shrink to that height instead of blowing the pane out. On small screens
		// the pane has no fixed height so this just grows naturally and the page
		// scrolls.
		<div class="d-flex flex-column flex-grow-1 min-h-0">
			{/* Message thread. flex-grow-1 + min-h-0 lets this scroll instead of
					the composer falling off the edge. */}
			<div
				ref={threadRef}
				class="flex-grow-1 min-h-0 overflow-y-auto px-3 py-3 vstack gap-2"
			>
				{messages.length === 0 && !sending ? (
					<p class="text-body-secondary small mb-0">
						Ask me to write or tweak the SQL. I can see the schema of the
						selected database, and I can inspect data with queries you approve
						one at a time.
					</p>
				) : (
					messages.map((m, i) => <MessageBubble key={i} msg={m} />)
				)}
				{sending && !pendingApproval && (
					<div class="d-flex align-items-center gap-2 text-body-secondary small">
						<span
							class="spinner-border spinner-border-sm text-primary"
							role="status"
						/>
						Thinking…
					</div>
				)}
				{pendingApproval && (
					<ApprovalCard
						query={pendingApproval}
						busy={sending}
						onApprove={onApprove}
						onDeny={onDeny}
					/>
				)}
			</div>

			{error && (
				<div class="alert alert-danger py-2 small mb-0 mx-3">{error}</div>
			)}

			{/* Composer. Disabled while a query awaits approval so the transcript
					stays on a single branch until the user decides. */}
			<div class="d-flex gap-2 p-3 border-top align-items-start">
				<textarea
					ref={textareaRef}
					class="form-control flex-grow-1"
					rows={2}
					disabled={!!pendingApproval}
					placeholder={
						pendingApproval
							? "Waiting for your approval of the query above…"
							: "Ask me to write or tweak the SQL…"
					}
					onKeyDown={(e) => {
						if (e.key === "Enter" && !e.shiftKey) {
							e.preventDefault()
							submit()
						}
					}}
				/>
				<button
					type="button"
					class="btn btn-primary text-nowrap"
					disabled={sending || !!pendingApproval}
					onClick={submit}
				>
					<i class="bi bi-send" />
				</button>
			</div>
		</div>
	)
}

// A short human label for a tool call, shown as muted activity under an
// assistant message.
function toolActivityLabel(name: string, argsJson: string): string {
	switch (name) {
		case "set_title":
			return "Set title"
		case "set_description":
			return "Set description"
		case "set_sql":
			return "Rewrote SQL"
		case "replace_in_sql":
			return "Edited SQL"
		case "execute_sql": {
			try {
				const args = JSON.parse(argsJson) as { sql?: unknown }
				if (typeof args.sql === "string")
					return `Wants to run: ${args.sql.trim()}`
			} catch {
				// fall through to the generic label
			}
			return "Wants to run a query"
		}
		case "set_param": {
			try {
				const args = JSON.parse(argsJson) as { name?: unknown }
				if (typeof args.name === "string") return `Set param $${args.name}`
			} catch {
				// fall through to the generic label
			}
			return "Set param"
		}
		default:
			return `Call ${name}`
	}
}

// ApprovalCard is the inline consent prompt for a pending execute_sql: it shows
// the exact query the agent wants to run and the two verdicts. Deny optionally
// collects a short reason the agent reads as guidance.
function ApprovalCard({
	query,
	busy,
	onApprove,
	onDeny,
}: {
	query: AgentPendingQuery
	busy: boolean
	onApprove: () => void
	onDeny: (reason: string) => void
}) {
	const [reason, setReason] = useState("")
	const [denying, setDenying] = useState(false)

	function confirmDeny() {
		onDeny(reason.trim())
	}

	// Format + highlight once per query (pure over the SQL string).
	const sqlHtml = useMemo(() => formatAndHighlightSql(query.sql), [query.sql])

	// Deny button toggles into an inline reason input before committing.
	return (
		<div class="border rounded px-3 py-2 bg-body-secondary">
			<div class="d-flex align-items-center gap-2 small text-body-secondary mb-1">
				<i class="bi bi-shield-lock" />
				<span>I want to run this query — approve it?</span>
			</div>
			<pre
				class="sql-highlight bg-body p-2 rounded mb-2 overflow-auto small"
				style={{ whiteSpace: "pre-wrap" }}
				dangerouslySetInnerHTML={{ __html: sqlHtml }}
			/>
			{!denying ? (
				<div class="d-flex gap-2">
					<button
						type="button"
						class="btn btn-sm btn-success"
						disabled={busy}
						onClick={onApprove}
					>
						<i class="bi bi-check-lg me-1" />
						Approve &amp; run
					</button>
					<button
						type="button"
						class="btn btn-sm btn-outline-danger"
						disabled={busy}
						onClick={() => setDenying(true)}
					>
						<i class="bi bi-x-lg me-1" />
						Deny
					</button>
				</div>
			) : (
				<div class="vstack gap-2">
					<input
						class="form-control form-control-sm"
						placeholder="Optional reason (tells the agent what's not allowed)…"
						value={reason}
						onChange={(e) => setReason((e.target as HTMLInputElement).value)}
						onKeyDown={(e) => {
							if (e.key === "Enter") {
								e.preventDefault()
								confirmDeny()
							}
						}}
					/>
					<div class="d-flex gap-2">
						<button
							type="button"
							class="btn btn-sm btn-danger"
							disabled={busy}
							onClick={confirmDeny}
						>
							Deny &amp; tell agent
						</button>
						<button
							type="button"
							class="btn btn-sm btn-outline-secondary"
							disabled={busy}
							onClick={() => setDenying(false)}
						>
							Cancel
						</button>
					</div>
				</div>
			)}
		</div>
	)
}

function MessageBubble({ msg }: { msg: ChatMessage }) {
	// Tool-role results are not rendered as bubbles — the assistant's activity
	// line already acknowledges the edit (and execute_sql results surface via
	// the approval/result flow).
	if (msg.role === "tool") return null

	if (msg.role === "user") {
		return (
			<div class="d-flex justify-content-end">
				<div
					class="bg-primary-subtle rounded px-3 py-2 text-break"
					style={{ maxWidth: "85%" }}
				>
					<Markdown text={msg.content} />
				</div>
			</div>
		)
	}

	// assistant
	const toolCalls = msg.tool_calls ?? []
	return (
		<div class="d-flex flex-column gap-1">
			{msg.content && (
				<div
					class="bg-body-secondary rounded px-3 py-2 text-break"
					style={{ maxWidth: "85%" }}
				>
					<Markdown text={msg.content} />
				</div>
			)}
			{toolCalls.map((tc, i) => (
				<div key={i} class="small text-body-secondary">
					<i class="bi bi-wrench-adjustable me-1" />
					{toolActivityLabel(tc.function.name, tc.function.arguments)}
				</div>
			))}
		</div>
	)
}
