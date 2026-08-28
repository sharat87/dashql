import { useEffect, useRef, useState } from "preact/hooks"
import type {
	AgentApproval,
	AgentPendingQuery,
	ChatMessage,
	Database,
	Param,
	SchemaTable,
} from "../types"
import { AgentChat } from "./AgentChat"
import {
	agentChat,
	createDashboard,
	deleteDashboard,
	getDashboard,
	getDashboardChat,
	getSchema,
	listDatabases,
	saveDashboardChat,
	updateDashboard,
} from "./lib/api"
import { autoResize } from "./lib/autoResize"
import { paramsFromDashboardCode } from "./lib/dashboardCode"
import { titleSlug } from "./lib/slug"
import { submitSqlForm } from "./lib/sqlShortcut"
import { PreviewDashboard } from "./PreviewDashboard"
import { Tabs } from "./Tabs"

// Dashboard detail route: /d/{id}/{title-slug} (id is the key; the
// slug is presentational).
function detailRoute(id: number, title: string): string {
	return `/d/${id}/${titleSlug(title)}`
}

// Dashboard edit route: the form, under the same id/slug as the detail page.
function editRoute(id: number, title: string): string {
	return `/d/${id}/${titleSlug(title)}/edit`
}

// pendingQueriesFromTranscript reconstructs the set of execute_sql awaiting a
// user verdict from a saved chat transcript. A paused turn is persisted with
// the assistant's execute_sql tool calls sitting unanswered at the tail (no
// answering tool-role message), so on a page refresh the in-memory
// pendingApproval state is gone but the transcript still records what must be
// decided. This mirrors the server's pendingSQLQueries/pendingToolCall so the
// client and server agree on exactly which queries are pending: an execute_sql
// call is dismissed as soon as ANY tool-role message carrying its id exists.
// Returns the pending queries in transcript order, or null when none.
function pendingQueriesFromTranscript(
	messages: ChatMessage[],
): AgentPendingQuery[] | null {
	// Every tool_call_id answered by a tool-role message anywhere in the
	// transcript (the Go server's pendingToolCall scans the whole transcript,
	// not just after the call, before clearing pending state).
	const answered = new Set<string>()
	for (const m of messages) {
		if (m.role === "tool" && m.tool_call_id) answered.add(m.tool_call_id)
	}

	const pending: AgentPendingQuery[] = []
	for (const m of messages) {
		if (m.role !== "assistant") continue
		for (const tc of m.tool_calls ?? []) {
			if (tc.function.name !== "execute_sql" || answered.has(tc.id)) continue
			let sql = ""
			try {
				const args = JSON.parse(tc.function.arguments) as {
					sql?: unknown
				}
				if (typeof args.sql === "string") sql = args.sql
			} catch {
				// unparseable arguments leave the SQL empty; the approval list
				// still shows the row so the user can deny it
			}
			pending.push({ toolCallId: tc.id, sql })
		}
	}
	return pending.length > 0 ? pending : null
}

// dashboardApprovalKey is the sessionStorage marker we write the instant the
// user submits an approval verdict (Approve / Deny all) and clear once its
// resume request returns. Its whole job is to let the next page load tell
// "the user already decided" apart from "the user never got here" — a reload
// mid-flight otherwise rebuilds an identical, pristine approval card for a
// decision that was already made and then lost with the aborted request. On
// reload we detect the marker and fail loudly ("that query never ran, approve
// again") instead of silently pretending the card is untouched.
function dashboardApprovalKey(dashboardId: number): string {
	return `dashql:agent-approval-inflight:${dashboardId}`
}

// The Agent tab's form is committed by the server after it runs the tool loop;
// the client no longer executes tools. This file owns only the manual form
// editing (the code textarea re-derives params for preview while typing).

interface DashboardFormProps {
	mode: "create" | "edit"
	// The id of the dashboard being edited. Only present for edit mode.
	editId?: string
}

// Handles both /d/new (create) and /d/{id}/{slug}/edit (edit). A dashboard is
// authored as JS and currently returns one table widget, so there is no kind
// selector and no name field. Create does POST, edit does PUT.
export function DashboardForm({ mode, editId }: DashboardFormProps) {
	const [title, setTitle] = useState("")
	const [description, setDescription] = useState("")
	const [code, setCode] = useState("")
	const [params, setParams] = useState<Param[]>([])
	const [databaseId, setDatabaseId] = useState<number | "">("")
	const [databases, setDatabases] = useState<Database[]>([])
	const [databasesLoaded, setDatabasesLoaded] = useState(false)
	// Whether the user has interacted with the database select. The red invalid
	// highlight is only shown after they've touched it (or tried to submit), so
	// the freshly-opened form doesn't start out scaring the user with a red box.
	const [databaseTouched, setDatabaseTouched] = useState(false)

	const [loading, setLoading] = useState(mode === "edit")
	const [saving, setSaving] = useState(false)
	const [deleting, setDeleting] = useState(false)
	// Save error from the server's save-time verification (the inference Parse
	// that doubles as the verify): null = not run / passed, or a string = the
	// query error the server surfaced. Shown with a "Fix it" button that hands
	// the error to the agent.
	const [verifyOutcome, setVerifyOutcome] = useState<string | null>(null)
	const [error, setError] = useState("")

	// Schema of the database currently selected in the Database dropdown.
	const [schema, setSchema] = useState<SchemaTable[] | null>(null)
	const [schemaLoading, setSchemaLoading] = useState(false)
	const [schemaError, setSchemaError] = useState("")

	// Agent chat tab: the transcript, whether a request is in flight, and any
	// surfaced error. The chat UI lives in AgentChat; the transcript and the
	// send/tool loop live here so they survive tab switches. In edit mode the
	// transcript is loaded from and saved to the server; in create mode it just
	// lives in state until the dashboard is created.
	const [chatMessages, setChatMessages] = useState<ChatMessage[]>([])
	const [chatSending, setChatSending] = useState(false)
	const [chatError, setChatError] = useState("")
	// The agent's pending execute_sql awaiting user consent, as one approval
	// list (several queries can be pending together). When non-empty the turn
	// is paused and the chat UI shows an approval card per query; a single
	// submit sends a verdict for each (checked → approve, unchecked → deny),
	// resuming the turn via the `approvals` field. Cleared when the turn
	// resumes and the server keeps going.
	const [pendingApproval, setPendingApproval] = useState<
		AgentPendingQuery[] | null
	>(null)
	// The id of the dashboard the agent is editing. In create mode this starts
	// 0 and flips to the id the server creates on the agent's first persisted
	// edit; in edit mode it's the route id. Used both to tell the server which
	// dashboard to edit and, after an agent-created dashboard, to swap the URL.
	const [agentDashboardId, setAgentDashboardId] = useState<number>(
		mode === "edit" && editId ? Number(editId) : 0,
	)
	// Which tab of the right-hand pane is showing. Controlled — the "Fix it"
	// button switches to the Agent tab programmatically; see handleFixIt.
	const [activeTab, setActiveTab] = useState<"agent" | "schema">("agent")
	// Which tab of the left pane is showing. A new dashboard has nothing to
	// preview, so it opens on the form; an existing one opens on its preview.
	const [leftTab, setLeftTab] = useState<"preview" | "details">(
		mode === "create" ? "details" : "preview",
	)

	// The first focusable input once the form is ready (not while loading).
	const firstFieldRef = useRef<HTMLInputElement>(null)

	// The dashboard code editor textarea, auto-resized to fit its content.
	const codeRef = useRef<HTMLTextAreaElement>(null)

	// Focus the Title field once the form is ready (not while loading).
	useEffect(() => {
		if (!loading) firstFieldRef.current?.focus()
	}, [loading])

	// Grow/shrink the code editor to fit its content: once the loaded value is
	// ready, and again whenever the code changes — including when the agent
	// rewrites it programmatically, which the onInput handler never sees. The
	// editor sits in the Details tab, which may be
	// hidden (display: none measures 0), so it also re-runs when that tab
	// is shown — autoResize itself no-ops while hidden.
	useEffect(() => {
		const el = codeRef.current
		if (!loading && el) autoResize(el)
	}, [loading, code, leftTab])

	// Load the available databases into the selector.
	useEffect(() => {
		let cancelled = false
		listDatabases()
			.then((ds) => {
				if (cancelled) return
				setDatabases(ds)
				setDatabasesLoaded(true)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(
					err instanceof Error ? err.message : "Failed to load databases",
				)
				setDatabasesLoaded(true)
			})
		return () => {
			cancelled = true
		}
	}, [])

	// Load the existing dashboard (and its Agent chat transcript) when editing.
	// Both must resolve before the loading gate is lifted; a failed chat load
	// surfaces through the same error state as any other load failure. In
	// create mode there is no chat to load — it lives in state for now.
	useEffect(() => {
		if (mode !== "edit" || !editId) return
		let cancelled = false
		Promise.all([getDashboard(editId), getDashboardChat(editId)])
			.then(([d, msgs]) => {
				if (cancelled) return
				setTitle(d.title)
				setDescription(d.description)
				setCode(d.code ?? "")
				setParams(d.params ?? [])
				setDatabaseId(d.databaseId ?? "")
				setChatMessages(msgs)
				// A paused turn survives a page refresh as unanswered
				// execute_sql calls in the stored transcript. Reconstruct the
				// approval list (and lock the composer) so the user can resume
				// with approve/deny instead of a stranded "Wants to run" line.
				const pending = pendingQueriesFromTranscript(msgs)
				setPendingApproval(pending)
				// A verdict may have been in flight when this page vanished (the
				// user clicked Approve, then reloaded before the request landed).
				// No durable record of that verdict exists, and the server never
				// got it — so the query did NOT run. The approval card below is a
				// genuinely fresh decision, but the user deserves to know their
				// last one was silently dropped: fail loudly, don't pretend.
				if (
					pending &&
					sessionStorage.getItem(dashboardApprovalKey(Number(editId))) !== null
				) {
					sessionStorage.removeItem(dashboardApprovalKey(Number(editId)))
					setChatError(
						"An approval you submitted was lost when this page reloaded — " +
							"the query below never ran. Review and approve it again.",
					)
				}
				setLoading(false)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(
					err instanceof Error ? err.message : "Failed to load dashboard",
				)
				setLoading(false)
			})
		return () => {
			cancelled = true
		}
	}, [mode, editId])

	// Fetch the schema for the database selected in the dropdown, and show it
	// in the right-hand pane so the dashboard author can reference the tables /
	// columns while writing dashboard code. Only fires when a concrete database is chosen.
	useEffect(() => {
		if (!databaseId) {
			setSchema(null)
			setSchemaError("")
			setSchemaLoading(false)
			return
		}

		let cancelled = false
		setSchemaLoading(true)
		setSchemaError("")

		getSchema({ databaseId })
			.then((tables) => {
				if (cancelled) return
				setSchema(tables)
				setSchemaLoading(false)
			})
			.catch((err) => {
				if (cancelled) return
				setSchema(null)
				setSchemaError(
					err instanceof Error ? err.message : "Couldn't load schema",
				)
				setSchemaLoading(false)
			})

		return () => {
			cancelled = true
		}
	}, [databaseId])

	// runAgentTurn drives the Agent chat, sending one transcript to the server
	// (which owns the whole tool loop) and committing the returned form and
	// transcript wholesale — no local tool mutation here. It is the single path
	// for a fresh user message (approvals undefined, messages staged by
	// sendChat) and for resuming a paused turn from the approval list
	// (approvals set): both re-send this turn's transcript, so the verdicts
	// resolve the pending execute_sql in it and the loop keeps going.
	async function runAgentTurn(
		messages: ChatMessage[],
		approvals?: AgentApproval[],
	) {
		if (chatSending) return
		setChatError("")
		setChatSending(true)
		try {
			const res = await agentChat({
				messages,
				form: { title, description, code, params, databaseId },
				dashboardId: agentDashboardId,
				approvals,
			})

			// The dashboard the agent acted on — in create mode the server may
			// have just created it on the agent's first persisted edit.
			const resolvedId = res.dashboardId || agentDashboardId

			// Commit the server's full transcript and resulting form.
			setChatMessages(res.messages)
			setTitle(res.form.title ?? "")
			setDescription(res.form.description ?? "")
			setCode(res.form.code ?? "")
			setParams(res.form.params ?? [])
			// The backend uses 0 for "no database"; keep the client's "" sentinel.
			setDatabaseId(res.form.databaseId ? res.form.databaseId : "")

			// In create mode the agent just created the dashboard: remember its
			// id and swap the URL to the new edit route without pushing to
			// history, so a refresh lands on the right page.
			if (resolvedId && agentDashboardId === 0) {
				setAgentDashboardId(resolvedId)
				history.replaceState(
					null,
					"",
					editRoute(resolvedId, res.form.title ?? title),
				)
			}

			// A paused turn: park the pending query list for the approval card
			// and stop — the transcript needs the user's verdicts before the
			// loop can continue. Persist what exists so far, then wait.
			if (res.awaitingApproval && res.pendingQueries) {
				const queries =
					res.pendingQueries.length > 0 ? res.pendingQueries : null
				setPendingApproval(queries)
				if (resolvedId) {
					try {
						await saveDashboardChat(String(resolvedId), res.messages)
					} catch (err) {
						setChatError(
							err instanceof Error ? err.message : "Failed to save chat",
						)
					}
				}
				return
			}
			setPendingApproval(null)

			if (!res.stopped) {
				setChatError("agent stopped after too many steps")
			}

			// Persist the transcript against the dashboard the agent edited
			// (streams it even for a just-created one). A failed save is surfaced
			// inline, never thrown.
			if (resolvedId) {
				try {
					await saveDashboardChat(String(resolvedId), res.messages)
				} catch (err) {
					setChatError(
						err instanceof Error ? err.message : "Failed to save chat",
					)
				}
			}
		} catch (err) {
			// An agentChat request failed: surface inline and keep the transcript
			// as-is (the user message stays).
			setChatError(err instanceof Error ? err.message : "Agent request failed")
		} finally {
			// Any resume request that made it back clears the in-flight approval
			// marker; one that never returns (page reloaded) leaves it for the
			// next load to detect and report loudly.
			if (approvals) {
				sessionStorage.removeItem(dashboardApprovalKey(agentDashboardId))
			}
			setChatSending(false)
		}
	}

	// sendChat starts a fresh turn from the composer by staging the user's new
	// message onto the current transcript and running the turn.
	async function sendChat(userText: string) {
		const text = userText.trim()
		if (!text || chatSending) return
		const userMsg: ChatMessage = { role: "user", content: text }
		const transcript = [...chatMessages, userMsg]
		setChatMessages(transcript)
		await runAgentTurn(transcript)
	}

	// submitApprovals resumes a paused turn with the user's verdicts for every
	// pending query in the list: each checked query is approved (runs
	// read-only), each unchecked one is denied. The server applies them all and
	// continues the loop from the parked transcript.
	async function submitApprovals(approvedIds: ReadonlySet<string>) {
		const pending = pendingApproval
		if (!pending || pending.length === 0) return
		const approvals: AgentApproval[] = pending.map((p) => ({
			toolCallId: p.toolCallId,
			approved: approvedIds.has(p.toolCallId),
			// No reason for the unchecked ones — the agent just reads "denied".
		}))
		// Mark this verdict as in-flight so a reload before it lands can report
		// it loudly instead of rebuilding a pristine approve card for a decision
		// the user already made. Cleared by runAgentTurn's finally once any
		// response returns.
		sessionStorage.setItem(dashboardApprovalKey(agentDashboardId), "1")
		// runAgentTurn takes the verdict list directly; passing { approvals }
		// here would re-wrap it so the wire sends an object instead of the
		// []agentApproval the server expects.
		await runAgentTurn(chatMessages, approvals)
	}

	// denyAll resumes a paused turn denying every pending query. It carries the
	// user's optional reason as guidance for the agent's next attempt.
	async function denyAll(reason: string) {
		const pending = pendingApproval
		if (!pending || pending.length === 0) return
		const approvals: AgentApproval[] = pending.map((p) => ({
			toolCallId: p.toolCallId,
			approved: false,
			reason,
		}))
		// Same in-flight marker as submitApprovals: if this Deny is lost to a
		// reload, the next load reports it loudly rather than silently undoing it.
		sessionStorage.setItem(dashboardApprovalKey(agentDashboardId), "1")
		await runAgentTurn(chatMessages, approvals)
	}

	async function handleSave(e: Event) {
		e.preventDefault()
		setError("")
		setVerifyOutcome(null)

		if (databaseId === "") {
			setDatabaseTouched(true)
			setError("Choose a database to run this dashboard against")
			return
		}

		// Saving IS the verify now: the server evaluates the dashboard code and
		// verifies the returned table SQL against the target database, and a
		// syntax/column/table error fails the save with the Postgres message.
		// Route that to the Fix-it banner so the author can hand it to the agent;
		// other failures land there too.
		const spec = {
			title,
			description,
			databaseId,
			code,
		}
		setSaving(true)
		try {
			// The dashboard being saved. In create mode the agent may already
			// have created it (agentDashboardId set), in which case this is an
			// update, not a fresh create — we must not mint a duplicate row.
			let id: number
			if (mode === "create") {
				if (agentDashboardId !== 0) {
					await updateDashboard(agentDashboardId, spec)
					id = agentDashboardId
				} else {
					const res = await createDashboard(spec)
					id = res.dashboard.id
				}
			} else if (editId) {
				await updateDashboard(editId, spec)
				id = Number(editId)
			} else {
				return
			}

			// Persist any Agent chat transcript before leaving. A failure here
			// must NOT block navigation — log and move on.
			if (chatMessages.length > 0) {
				try {
					await saveDashboardChat(String(id), chatMessages)
				} catch (err) {
					console.error("Failed to save agent chat", err)
				}
			}
			window.location.assign(detailRoute(id, title))
		} catch (err) {
			setVerifyOutcome(
				err instanceof Error ? err.message : "Failed to save dashboard",
			)
		} finally {
			setSaving(false)
		}
	}

	// "fix it" in the verification error: hand the dashboard code and the failure over to
	// the agent tab so it can repair the query. Switches to the Agent tab and
	// sends a prompt containing the specific verify error; the agent has the
	// selected database's schema, so it can act on it.
	async function handleFixIt() {
		if (!verifyOutcome) return
		setActiveTab("agent")
		await sendChat(
			`Saving this dashboard failed with: ${verifyOutcome}\n\nPlease fix the dashboard code so it runs. I'll save after you're done.`,
		)
	}

	async function handleDelete() {
		if (!editId) return
		if (!window.confirm("Delete this dashboard?")) return
		setDeleting(true)
		try {
			await deleteDashboard(editId)
			// Dashboards live in the sidebar, so go home.
			window.location.assign("/databases")
		} catch (err) {
			setError(
				err instanceof Error ? err.message : "Failed to delete dashboard",
			)
			setDeleting(false)
		}
	}

	if (loading) {
		return (
			<div class="h-100 d-flex align-items-center justify-content-center bg-body">
				<div class="spinner-border text-primary" role="status" />
			</div>
		)
	}

	return (
		<div class="h-100 overflow-auto">
			<div class="query-form-split">
				{/* Left pane: the dashboard form plus a live preview of the
					current (unsaved) dashboard code, as two tabs. */}
				<div class="query-form-pane d-flex flex-column">
					<Tabs
						label="Form tabs"
						activeKey={leftTab}
						onTabChange={(k) => setLeftTab(k as "preview" | "details")}
						tabs={[
							{
								key: "preview",
								label: "Preview",
								bodyClass: "d-flex flex-column",
								children: (
									<PreviewDashboard
										databaseId={databaseId}
										code={code}
										params={params}
									/>
								),
							},
							{
								key: "details",
								label: "Dashboard Details",
								bodyClass: "container py-4",
								children: (
									<>
										<h1 class="h3 mb-4">
											{mode === "create" ? "New dashboard" : "Edit dashboard"}
										</h1>

										<form onSubmit={handleSave} class="vstack gap-4">
											{error && (
												<div class="alert alert-danger py-2 mb-0">{error}</div>
											)}

											{mode === "create" &&
												databases.length === 0 &&
												databasesLoaded && (
													<div class="alert alert-warning py-2 mb-0 small">
														No databases configured yet.{" "}
														<a href="/databases/new" class="alert-link">
															Add a database
														</a>{" "}
														first — every dashboard runs against one.
													</div>
												)}

											<div>
												<label class="form-label" for="dashboard-title">
													Title
												</label>
												<input
													id="dashboard-title"
													type="text"
													ref={firstFieldRef}
													class="form-control"
													value={title}
													required
													placeholder="e.g. Errors by level"
													onInput={(e) =>
														setTitle((e.target as HTMLInputElement).value)
													}
												/>
											</div>

											<div>
												<label class="form-label" for="dashboard-description">
													Description
												</label>
												<textarea
													id="dashboard-description"
													class="form-control"
													rows={2}
													value={description}
													placeholder="What does this dashboard show? (optional)"
													onInput={(e) =>
														setDescription(
															(e.target as HTMLTextAreaElement).value,
														)
													}
												/>
											</div>

											<div>
												<label class="form-label" for="dashboard-database">
													Database
												</label>
												<select
													id="dashboard-database"
													class={`form-select${databaseTouched && databaseId === "" ? " is-invalid" : ""}`}
													value={databaseId}
													required
													onChange={(e) => {
														setDatabaseId(
															Number((e.target as HTMLSelectElement).value),
														)
														setDatabaseTouched(true)
													}}
												>
													<option value="" disabled>
														{databases.length === 0 && !databasesLoaded
															? "Loading databases…"
															: "Choose a database…"}
													</option>
													{databases.map((d) => (
														<option key={d.id} value={d.id}>
															{d.title}
														</option>
													))}
												</select>
												<div class="form-text">
													The Postgres connection this dashboard runs against.
												</div>
											</div>

											<div>
												<label class="form-label" for="dashboard-code">
													Code
												</label>
												<textarea
													id="dashboard-code"
													ref={codeRef}
													class="form-control font-monospace"
													rows={6}
													value={code}
													required
													spellcheck={false}
													placeholder={
														"function main() {\n  return sqlToTable(`SELECT level, count(*) FROM logs GROUP BY level`)\n}"
													}
													onInput={(e) => {
														const el = e.target as HTMLTextAreaElement
														const nextCode = el.value
														setCode(nextCode)
														setParams(paramsFromDashboardCode(nextCode))
														autoResize(el)
													}}
													onKeyDown={(e) => submitSqlForm(e)}
												/>
												<div class="form-text">
													Define <code>main()</code> and return{" "}
													<code>sqlToTable(...)</code>.
												</div>
											</div>

											<section class="vstack gap-2">
												<header class="d-flex align-items-center">
													<span class="col-form-label pt-0 mb-0">
														Parameters
													</span>
												</header>

												{params.length === 0 ? (
													<p class="text-body-secondary small mb-0">
														No parameters yet. Put a <code>$placeholder</code>{" "}
														inside the SQL you pass to <code>sqlToTable()</code>
														.
													</p>
												) : (
													<p class="text-body-secondary small mb-0">
														Derived from the <code>$placeholders</code> in the
														SQL passed to <code>sqlToTable()</code> — one per
														placeholder, nothing to set.
													</p>
												)}

												<div class="d-flex flex-wrap gap-2">
													{params.map((p) => (
														<span
															key={p.name}
															class="border rounded px-2 py-1 d-inline-flex align-items-center gap-2"
														>
															<span class="font-monospace small fw-bold">
																${p.name}
															</span>
															{p.type && (
																<span class="text-body-secondary small">
																	{p.type}
																</span>
															)}
														</span>
													))}
												</div>
											</section>

											{verifyOutcome && (
												<div class="alert alert-danger py-2 mb-0 d-flex flex-wrap gap-2 align-items-center">
													<span class="flex-grow-1">
														<i class="bi bi-x-circle" />
														{verifyOutcome}
													</span>
													<button
														type="button"
														class="btn small btn-outline-danger text-nowrap"
														onClick={() => void handleFixIt()}
													>
														<i class="bi bi-wrench-adjustable" />
														Fix it
													</button>
												</div>
											)}

											<div class="d-flex flex-wrap gap-2 align-items-center">
												<button
													type="submit"
													class="btn btn-primary"
													disabled={saving}
												>
													<i class="bi bi-check-lg" />
													{saving ? "Saving…" : "Save"}
												</button>
												<a
													role="button"
													class="btn-outline-secondary"
													href={
														mode === "edit" && editId
															? detailRoute(Number(editId), title)
															: "/"
													}
												>
													<i class="bi bi-x-lg" />
													Cancel
												</a>
												{mode === "edit" && editId && (
													<>
														<span class="flex-grow-1" />
														<button
															type="button"
															class="btn btn-outline-danger"
															disabled={deleting}
															onClick={() => void handleDelete()}
														>
															<i class="bi bi-trash3" />
															{deleting ? "Deleting…" : "Delete"}
														</button>
													</>
												)}
											</div>
										</form>
									</>
								),
							},
						]}
					/>
				</div>

				<div class="query-form-divider" aria-hidden="true" />

				{/* Right pane: the selected database's schema, plus the Agent
					chat, as two tabs. */}
				<div class="query-form-pane d-flex flex-column">
					<Tabs
						label="Detail tabs"
						activeKey={activeTab}
						onTabChange={(k) => setActiveTab(k as "agent" | "schema")}
						tabs={[
							{
								key: "agent",
								label: "Agent",
								bodyClass: "d-flex flex-column",
								children: (
									<AgentChat
										messages={chatMessages}
										sending={chatSending}
										error={chatError}
										onSend={sendChat}
										pendingApproval={pendingApproval}
										onSubmitApprovals={submitApprovals}
										onDenyAll={denyAll}
										intro="Ask me to write or tweak the dashboard code. I can see the schema of the selected database, and I can inspect data with queries you approve."
										placeholder="Ask me to write or tweak the dashboard code…"
									/>
								),
							},
							{
								key: "schema",
								label: "Schema",
								bodyClass: "container py-4",
								children: (
									<>
										{!databaseId && (
											<div class="text-body-secondary small">
												Choose a database to see its schema here.
											</div>
										)}
										{databaseId && schemaLoading && (
											<div class="d-flex align-items-center gap-2 text-body-secondary small">
												<div
													class="spinner-border spinner-border-sm text-primary"
													role="status"
												/>
												Loading schema…
											</div>
										)}
										{databaseId && !schemaLoading && schemaError && (
											<div class="text-danger small">{schemaError}</div>
										)}
										{databaseId &&
											!schemaLoading &&
											!schemaError &&
											schema &&
											schema.length === 0 && (
												<div class="text-body-secondary small">
													No tables found.
												</div>
											)}
										{databaseId &&
											!schemaLoading &&
											!schemaError &&
											schema &&
											schema.length > 0 && (
												<div class="vstack gap-4">
													{schema.map((t) => (
														<div key={`${t.schema}.${t.name}`}>
															<div class="small fw-bold text-body-secondary mb-1">
																{t.schema}.{t.name}
															</div>
															<pre
																class="p-3 bg-body-secondary rounded mb-0 overflow-auto"
																style={{ fontSize: ".8rem" }}
															>
																{t.ddl}
															</pre>
														</div>
													))}
												</div>
											)}
									</>
								),
							},
						]}
					/>
				</div>
			</div>
		</div>
	)
}
