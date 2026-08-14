import { useEffect, useRef } from "preact/hooks"
import type { ChatMessage } from "../types"
import { Markdown } from "./Markdown"

interface AgentChatProps {
	messages: ChatMessage[]
	sending: boolean
	error: string
	onSend: (text: string) => void
}

// Presentational chat UI for the Agent tab of the dashboard form: the message
// thread on top and a pinned composer at the bottom. The transcript, the tool
// loop, and the sending/error state all live in DashboardForm so they survive
// tab switches; this component only renders what it's told.
export function AgentChat({
	messages,
	sending,
	error,
	onSend,
}: AgentChatProps) {
	const textareaRef = useRef<HTMLTextAreaElement>(null)
	const threadRef = useRef<HTMLDivElement>(null)

	// Autofocus the prompt input when the Agent tab opens (it is the default
	// tab of the dashboard form and stays mounted while the pane is visible).
	useEffect(() => {
		textareaRef.current?.focus()
	}, [])

	// Keep the thread pinned to its latest message: on every new message (or
	// the Thinking… indicator appearing), scroll the thread to the bottom.
	useEffect(() => {
		const el = threadRef.current
		if (el) el.scrollTop = el.scrollHeight
	}, [messages, sending])

	function submit() {
		const ta = textareaRef.current
		if (!ta || sending) return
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
						Ask me to write or tweak the SQL — I can see the schema of the
						selected database.
					</p>
				) : (
					messages.map((m, i) => <MessageBubble key={i} msg={m} />)
				)}
				{sending && (
					<div class="d-flex align-items-center gap-2 text-body-secondary small">
						<span
							class="spinner-border spinner-border-sm text-primary"
							role="status"
						/>
						Thinking…
					</div>
				)}
			</div>

			{error && (
				<div class="alert alert-danger py-2 small mb-0 mx-3">{error}</div>
			)}

			{/* Composer */}
			<div class="d-flex gap-2 p-3 border-top align-items-start">
				<textarea
					ref={textareaRef}
					class="form-control flex-grow-1"
					rows={2}
					placeholder="Ask me to write or tweak the SQL…"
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
					disabled={sending}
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

function MessageBubble({ msg }: { msg: ChatMessage }) {
	// Tool-role results are not rendered as bubbles — the assistant's activity
	// line already acknowledges the edit.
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
