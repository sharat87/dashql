import { useEffect, useRef, useState } from "preact/hooks"
import type { AgentPendingQuery, ChatMessage } from "../types"
import { ConnectCard } from "./ConnectCard"
import { memberLabel, useCanEdit, useMe } from "./lib/session"
import { formatAndHighlightSql } from "./lib/sql"
import { Markdown } from "./Markdown"

interface AgentChatProps {
	messages: ChatMessage[]
	// Who sent each message, index for index with `messages` (useThread);
	// shorter by the message just typed, until the server confirms it.
	senders: (string | null)[]
	sending: boolean
	error: string
	onSend: (text: string) => void
	// No thread is open yet: the pane is a fresh, unsaved one. Going back to
	// that state (a "New" button) puts the cursor in the composer.
	fresh: boolean
	// Consent-gated calls (SQL to execute, a script run, a delete) awaiting
	// the user's verdict. When present the turn is paused: every call is shown
	// in one list with a checkbox each, and a single submit (checked →
	// approve, unchecked → deny) lets the user continue.
	pendingApproval: AgentPendingQuery[] | null
	onSubmitApprovals: (approvedIds: ReadonlySet<string>) => void
	onDenyAll: (reason: string) => void
	// Empty-thread hint and composer placeholder — each page introduces the
	// agent in its own terms.
	intro: string
	placeholder: string
	// Example requests a fresh chat offers under the intro (lib/examples.ts).
	// Picking one fills the composer, unsent, to be edited or sent as is.
	starters?: string[]
	// The step the in-flight turn is on right now, shown with a spinner under
	// the transcript (which grows as the turn's steps are saved); empty
	// before the first one.
	progress: string
	// A label per tool call (by tool_call id) from the server, preferred over
	// the client's name-based guess when present.
	labels: Record<string, string>
	// Cancels the in-flight turn; while sending, this replaces the composer's
	// Send button.
	onStop: () => void
	// A small "linked to X" banner shown just above the composer, when the
	// thread was opened from an entity's page — the link is permanent, and
	// the global Agents page (unlike an entity's own agent pane) has no
	// other way to say what a thread is about.
	focusInfo?: { icon: string; label: string; href?: string } | null
}

// Presentational chat UI for an agent thread: the message thread on top and a
// pinned composer at the bottom. The transcript, the tool loop, and the
// sending/error state live in useThread (held by the page, so they survive
// tab switches); this component only renders what it's told. The pendingApproval
// approval list is the one interactive element beyond the composer. A viewer
// reads the transcript only: no composer, no verdicts, no Stop.
export function AgentChat({
	messages,
	senders,
	sending,
	error,
	onSend,
	fresh,
	pendingApproval,
	onSubmitApprovals,
	onDenyAll,
	intro,
	placeholder,
	starters,
	progress,
	labels,
	onStop,
	focusInfo,
}: AgentChatProps) {
	const me = useMe()
	const canEdit = useCanEdit()
	const textareaRef = useRef<HTMLTextAreaElement>(null)
	const threadRef = useRef<HTMLDivElement>(null)

	// Autofocus the prompt input when the chat mounts (the Agent tab is a
	// sidebar's default, and stays mounted while the pane is visible).
	useEffect(() => {
		textareaRef.current?.focus()
	}, [])

	// A "New" button resets the pane to a fresh thread without remounting
	// this component, so the focus it took has to be handed to the composer.
	useEffect(() => {
		if (fresh) textareaRef.current?.focus()
	}, [fresh])

	// Keep the thread pinned to its latest message: on every new message (or
	// the Thinking… indicator or an approval list), scroll to the bottom.
	useEffect(() => {
		const el = threadRef.current
		if (el) el.scrollTop = el.scrollHeight
	}, [messages, sending, pendingApproval, progress])

	// Tool results by the call they answer, so an activity line can show what
	// the tool actually returned.
	const results: Record<string, string> = {}
	for (const m of messages) {
		if (m.role === "tool" && m.tool_call_id) results[m.tool_call_id] = m.content
	}

	// The composer grows with what's typed; the style's max-height (25dvh)
	// caps it and it scrolls past that. The textarea is uncontrolled, so the
	// height is set imperatively.
	function autogrow(ta: HTMLTextAreaElement) {
		ta.style.height = "auto"
		ta.style.height = `${ta.scrollHeight}px`
	}

	function submit() {
		const ta = textareaRef.current
		if (!ta || sending || pendingApproval) return
		const text = ta.value.trim()
		if (!text) return
		onSend(text)
		ta.value = ""
		autogrow(ta)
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
				{messages.length === 0 && !sending && !canEdit ? (
					<p class="text-body-secondary small mb-0">
						No conversation here yet.
					</p>
				) : messages.length === 0 && !sending ? (
					<>
						<p class="text-body-secondary small mb-0">{intro}</p>
						{starters && starters.length > 0 && (
							<div class="vstack gap-2 align-items-start mt-1">
								<span class="small text-body-secondary">For example:</span>
								{starters.map((s) => (
									<button
										key={s}
										type="button"
										class="btn btn-outline-secondary small text-start justify-content-start align-items-start"
										onClick={() => {
											const ta = textareaRef.current
											if (!ta) return
											ta.value = s
											autogrow(ta)
											ta.focus()
										}}
									>
										<i class="bi bi-chat-left-text" />
										{s}
									</button>
								))}
							</div>
						)}
					</>
				) : (
					messages.map((m, i) => (
						<MessageBubble
							key={i}
							msg={m}
							// Past the end of `senders` is the message just typed.
							sender={i < senders.length ? memberLabel(senders[i], me) : "you"}
							labels={labels}
							results={results}
						/>
					))
				)}
				{sending && !pendingApproval && (
					<div class="d-flex align-items-center gap-2 text-body-secondary small">
						<span
							class="spinner-border spinner-border-sm text-primary"
							role="status"
						/>
						<span>{progress || "Thinking…"}</span>
					</div>
				)}
				{pendingApproval && (
					// Key the list by which queries are pending so a NEW approval
					// batch mounts a fresh ApprovalList. Otherwise the component is
					// reused (pendingApproval never drops to null between rounds)
					// and its useState seed — "all checked" — never re-runs, leaking
					// the previous round's selection and count into the next one.
					<ApprovalList
						key={pendingApproval.map((q) => q.toolCallId).join(",")}
						queries={pendingApproval}
						busy={sending}
						canEdit={canEdit}
						onSubmitApprovals={onSubmitApprovals}
						onDenyAll={onDenyAll}
					/>
				)}
			</div>

			{error && (
				<div class="alert alert-danger py-2 small mb-0 mx-3">{error}</div>
			)}

			{/* Composer. The textarea is disabled while queries await approval so
					the transcript stays on a single branch until the user decides; the
					send button itself is never disabled for that (it's needed as the
					Stop button through the busy approval round too — see onClick). */}
			<div class="border-top">
				{focusInfo && (
					<div class="px-3 pt-2 small text-body-secondary">
						{focusInfo.href ? (
							<a
								href={focusInfo.href}
								class="text-body-secondary d-inline-flex align-items-center gap-1"
							>
								<i class={`bi ${focusInfo.icon}`} />
								{focusInfo.label}
							</a>
						) : (
							<span class="d-inline-flex align-items-center gap-1">
								<i class={`bi ${focusInfo.icon}`} />
								{focusInfo.label}
							</span>
						)}
					</div>
				)}
				{!canEdit ? (
					<p class="small text-body-secondary mb-0 p-3">
						Viewers can read the team's agent chats but can't post.
					</p>
				) : (
					<div class="d-flex gap-2 p-3 align-items-start">
						<textarea
							ref={textareaRef}
							class="form-control flex-grow-1"
							rows={2}
							style={{ maxHeight: "25dvh", overflowY: "auto", resize: "none" }}
							onInput={(e) => autogrow(e.currentTarget)}
							disabled={!!pendingApproval}
							placeholder={
								pendingApproval
									? "Waiting for your approval above…"
									: placeholder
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
							disabled={!sending && !!pendingApproval}
							onClick={() => (sending ? onStop() : submit())}
						>
							<i class={`bi ${sending ? "bi-stop-fill" : "bi-send"}`} />
						</button>
					</div>
				)}
			</div>
		</div>
	)
}

// ApprovalList is the inline consent prompt for a paused turn's pending calls.
// It shows every call the agent wants to make with a checkbox each, so the user
// checks the ones to allow and submits once. While a submit is in flight (busy)
// the whole card flips to a working state — spinner + message — so it's obvious
// something is happening, instead of a frozen disabled button. A viewer sees
// the calls but no checkboxes or verdict buttons: only an editor decides.
function ApprovalList({
	queries,
	busy,
	canEdit,
	onSubmitApprovals,
	onDenyAll,
}: {
	queries: AgentPendingQuery[]
	busy: boolean
	canEdit: boolean
	onSubmitApprovals: (approvedIds: ReadonlySet<string>) => void
	onDenyAll: (reason: string) => void
}) {
	// Which queries are checked for approval. Default - checked. Persisted so
	// the working state (busy) can re-render the checked set while disabled.
	const [checked, setChecked] = useState<Set<string>>(
		() => new Set(queries.map((q) => q.toolCallId)),
	)
	const [denying, setDenying] = useState(false)
	const [reason, setReason] = useState("")

	const allChecked = queries.every((q) => checked.has(q.toolCallId))

	function toggleAll(next: boolean) {
		setChecked(
			next ? new Set(queries.map((q) => q.toolCallId)) : new Set<string>(),
		)
	}

	function toggleOne(id: string) {
		setChecked((prev) => {
			const next = new Set(prev)
			if (next.has(id)) {
				next.delete(id)
			} else {
				next.add(id)
			}
			return next
		})
	}

	return (
		<div class="border rounded px-3 py-2 bg-body-secondary">
			{/* Working state while a verdict is in flight: the old single-query
					card just disabled the button with no feedback, so the user had no
					idea anything was running. Now the whole card shows a spinner. */}
			{busy ? (
				<div class="d-flex align-items-center gap-2 text-body-secondary">
					<span
						class="spinner-border spinner-border-sm text-primary"
						role="status"
					/>
					<span>Running…</span>
				</div>
			) : (
				<>
					<div class="d-flex align-items-center gap-2 small text-body-secondary mb-1">
						<i class="bi bi-shield-lock" />
						<span>
							{canEdit
								? `I want to run ${queries.length > 1 ? "these" : "this"} — check what to approve:`
								: `Waiting for an editor to approve ${queries.length > 1 ? "these" : "this"}:`}
						</span>
					</div>

					<div class="vstack gap-2 mb-2">
						{canEdit && (
							<label
								class="form-check d-flex align-items-center gap-2 mb-0"
								style={{ cursor: "pointer" }}
							>
								<input
									type="checkbox"
									class="form-check-input mt-0"
									checked={allChecked}
									onChange={(e) =>
										toggleAll((e.target as HTMLInputElement).checked)
									}
								/>
								<span class="small fw-bold text-body-secondary">
									All {queries.length}
								</span>
							</label>
						)}
						{queries.map((q) => (
							<div key={q.toolCallId} class="border rounded px-2 py-1 bg-body">
								<label
									class="form-check d-flex align-items-start gap-2 mb-1"
									style={canEdit ? { cursor: "pointer" } : undefined}
								>
									<input
										type="checkbox"
										class="form-check-input mt-1"
										hidden={!canEdit}
										disabled={!canEdit}
										checked={checked.has(q.toolCallId)}
										onChange={() => toggleOne(q.toolCallId)}
									/>
									<span class="small text-body-secondary">
										{queries.length > 1
											? `${q.sql !== undefined ? "SQL" : "Action"} ${queries.indexOf(q) + 1}`
											: q.sql !== undefined
												? "SQL"
												: "Action"}
									</span>
									{q.database && (
										<span class="small text-body-tertiary">
											on {q.database}
										</span>
									)}
								</label>
								{q.sql !== undefined ? (
									<pre
										class="sql-highlight bg-body-secondary p-2 rounded mb-0 overflow-auto small"
										style={{
											whiteSpace: "pre-wrap",
											marginLeft: "1.5em",
										}}
										dangerouslySetInnerHTML={{
											__html: formatAndHighlightSql(q.sql),
										}}
									/>
								) : (
									<div class="small mb-1" style={{ marginLeft: "1.5em" }}>
										{q.label ?? "Run"}
									</div>
								)}
							</div>
						))}
					</div>

					{!canEdit ? null : !denying ? (
						<div class="d-flex flex-wrap gap-2">
							<button
								type="button"
								class="btn small btn-success"
								disabled={checked.size === 0}
								onClick={() => onSubmitApprovals(checked)}
							>
								<i class="bi bi-check-lg" />
								Approve &amp; run {checked.size > 0 ? `(${checked.size})` : ""}
							</button>
							<button
								type="button"
								class="btn small btn-outline-danger"
								onClick={() => setDenying(true)}
							>
								<i class="bi bi-x-lg" />
								Deny all
							</button>
						</div>
					) : (
						<div class="vstack gap-2">
							<input
								class="form-control form-control-sm"
								placeholder="Optional reason (tells the agent what's not allowed)…"
								value={reason}
								onChange={(e) =>
									setReason((e.target as HTMLInputElement).value)
								}
								onKeyDown={(e) => {
									if (e.key === "Enter") {
										e.preventDefault()
										onDenyAll(reason.trim())
									}
								}}
							/>
							<div class="d-flex gap-2">
								<button
									type="button"
									class="btn small btn-danger"
									onClick={() => onDenyAll(reason.trim())}
								>
									<i class="bi bi-send-x" />
									Deny all &amp; tell agent
								</button>
								<button
									type="button"
									class="btn small btn-outline-secondary"
									onClick={() => setDenying(false)}
								>
									<i class="bi bi-x-lg" />
									Cancel
								</button>
							</div>
						</div>
					)}
				</>
			)}
		</div>
	)
}

// The SQL text of an execute_sql call, or "" for any other tool.
function callSQL(name: string, argsJson: string): string {
	if (name !== "execute_sql") return ""
	try {
		const args = JSON.parse(argsJson) as { sql?: unknown }
		return typeof args.sql === "string" ? args.sql.trim() : ""
	} catch {
		return ""
	}
}

// The connection a request_connection call asks for, or null for any other
// tool (or arguments that do not parse).
function connectRequest(
	name: string,
	argsJson: string,
): { title: string; provider: string } | null {
	if (name !== "request_connection") return null
	try {
		const a = JSON.parse(argsJson)
		if (typeof a.title !== "string" || typeof a.provider !== "string")
			return null
		return { title: a.title.trim(), provider: a.provider }
	} catch {
		return null
	}
}

function MessageBubble({
	msg,
	sender,
	labels,
	results,
}: {
	msg: ChatMessage
	// Who sent a user message: "you", a teammate's email, or null when the
	// server can't say (an account since deleted).
	sender: string | null
	labels: Record<string, string>
	results: Record<string, string>
}) {
	// Tool-role results are not rendered as bubbles — the assistant's activity
	// line already acknowledges the edit (and execute_sql results surface via
	// the approval/result flow).
	if (msg.role === "tool") return null

	if (msg.role === "user") {
		return (
			<div class="d-flex flex-column align-items-end gap-1">
				{sender && (
					<span class="small text-body-tertiary text-break">
						{sender === "you" ? "You" : sender}
					</span>
				)}
				<div
					class="bg-primary-subtle rounded px-3 py-2 text-break"
					style={{ maxWidth: "85%" }}
				>
					<Markdown text={msg.content} />
				</div>
			</div>
		)
	}

	// assistant: its prose, then one activity line per tool call. A message
	// that only carries tool calls still shows its activity — otherwise a
	// multi-step turn reads as if nothing happened between two replies.
	const toolCalls = msg.tool_calls ?? []
	if (!msg.content && toolCalls.length === 0) return null
	return (
		<div class="d-flex flex-column gap-1">
			<div
				class="bg-body-tertiary rounded px-3 py-2 text-break"
				style={{ maxWidth: "85%" }}
			>
				{msg.content && <Markdown text={msg.content} />}
				{toolCalls.map((tc, i) => {
					// The server labels every call it knows (threadState.labels).
					const label = labels[tc.id] ?? `Call ${tc.function.name}`
					const result = results[tc.id]
					const failed =
						result !== undefined &&
						(result.startsWith("error") || result.startsWith("status: error"))
					const denied = result?.startsWith("denied") ?? false
					// SQL the agent ran (or asked to) opens to show the statement
					// itself, so the history says exactly what was approved or denied.
					const sql = callSQL(tc.function.name, tc.function.arguments)
					// A request for a connection is its own card, unless the tool
					// refused it (an unconfigured provider), which reads as a
					// failed step like any other.
					const connect = failed
						? null
						: connectRequest(tc.function.name, tc.function.arguments)
					if (connect) return <ConnectCard key={i} {...connect} />
					// A call with a result opens to show it; one still pending
					// (awaiting approval, or cut short) has nothing to show yet.
					if (result === undefined && !sql) {
						return (
							<div
								key={i}
								class="small text-body-secondary d-flex align-items-center gap-1"
							>
								<i class="bi bi-wrench-adjustable" />
								{label}
							</div>
						)
					}
					const icon = failed
						? "bi-exclamation-circle"
						: denied
							? "bi-x-circle"
							: "bi-wrench-adjustable"
					return (
						<details key={i} class="small text-body-secondary">
							<summary
								class={`d-flex align-items-center gap-1 ${failed ? "text-danger" : ""}`}
								style={{ cursor: "pointer" }}
							>
								<i class={`bi ${icon}`} />
								{label}
								{denied && " (denied)"}
							</summary>
							{sql && (
								<pre
									class="bg-body-secondary p-2 rounded mt-1 mb-0 overflow-auto"
									style={{ whiteSpace: "pre-wrap", maxHeight: "16rem" }}
								>
									{sql}
								</pre>
							)}
							{result !== undefined && (
								<pre
									class="bg-body-secondary p-2 rounded mt-1 mb-0 overflow-auto"
									style={{ whiteSpace: "pre-wrap", maxHeight: "16rem" }}
								>
									{result}
								</pre>
							)}
						</details>
					)
				})}
			</div>
		</div>
	)
}
