import type { ComponentChildren } from "preact"
import { useEffect, useRef, useState } from "preact/hooks"
import type { Param, ThreadFocus } from "../types"
import { EntityAgentPane } from "./EntityAgentPane"
import { announceChanged } from "./lib/api"
import { errorMessage } from "./lib/errors"
import { navigate } from "./lib/router"
import { useCanEdit } from "./lib/session"
import { Tabs } from "./Tabs"

// The shape every entity page with an agent shares (dashboards, scripts,
// APIs): the entity's own page, and — at its /edit URL — a sidebar beside it
// with the agent, a reference tab and the form. The agent writes the saved
// row directly and every turn raises CHANGED_EVENT, which the page refetches
// on, so the page always shows what is saved; there is no edit mode. The
// Form tab is the one draft (useDraft).

// SidebarPage lays out `main` and, while `editing`, the sidebar beside it
// (stacked beneath on a phone). `main` is always the first child, so opening
// or closing the sidebar never remounts it. The sidebar's X is a link to
// `closeHref`; `onClose` may veto it (a dirty form).
export function SidebarPage({
	editing,
	closeHref,
	onClose,
	main,
	sidebar,
}: {
	editing: boolean
	closeHref: string
	onClose: (e: Event) => void
	main: ComponentChildren
	sidebar: ComponentChildren
}) {
	return (
		<div class="h-100 overflow-auto">
			<div class="split-page">
				<div class="split-pane d-flex flex-column">{main}</div>
				{editing && (
					<>
						<div class="split-divider d-print-none" aria-hidden="true" />
						<div class="split-pane d-flex flex-column position-relative d-print-none">
							<a
								class="btn-close agent-pane-close d-block"
								href={closeHref}
								aria-label="Close the sidebar"
								title="Close the sidebar"
								onClick={onClose}
							/>
							{sidebar}
						</div>
					</>
				)}
			</div>
		</div>
	)
}

// EntitySidebar is the sidebar itself, the same three tabs for every kind:
// the agent focused on this entity (id 0 on a create page — the page moves to
// `editHref` of whatever the agent creates), a reference tab, and the form.
// `prompt` is a message the page hands the agent (a run's "Send to agent", a
// failed save's "Fix it"): it switches to the Agent tab and is sent once,
// then onPromptSent clears it. `form` is told whether its tab is showing.
// A viewer can't save, so the form gives way to a read-only Code tab
// showing `source` (the saved code), open first, and the agent's threads
// can be read but not posted to (AgentChat).
export function EntitySidebar({
	focus,
	editHref,
	intro,
	placeholder,
	starters,
	prompt,
	onPromptSent,
	reference,
	form,
	source,
}: {
	focus: ThreadFocus
	editHref: (id: number) => string
	intro: string
	placeholder: string
	starters?: string[]
	prompt?: string
	onPromptSent?: () => void
	reference: { label: string; bodyClass: string; children: ComponentChildren }
	form: (active: boolean) => ComponentChildren
	source: string
}) {
	const canEdit = useCanEdit()
	const [tab, setTab] = useState<"agent" | "reference" | "form">(
		canEdit ? "agent" : "form",
	)
	useEffect(() => {
		if (prompt) setTab("agent")
	}, [prompt])
	return (
		<Tabs
			label="Sidebar tabs"
			activeKey={tab}
			onTabChange={(k) => setTab(k as typeof tab)}
			tabs={[
				{
					key: "agent",
					label: "Agent",
					bodyClass: "d-flex flex-column",
					children: (
						<EntityAgentPane
							focus={focus}
							prompt={prompt}
							onPromptSent={onPromptSent}
							onCreated={(id) => navigate(editHref(id))}
							intro={intro}
							placeholder={placeholder}
							starters={starters}
						/>
					),
				},
				{ key: "reference", ...reference },
				canEdit
					? {
							key: "form",
							label: "Form",
							bodyClass: "container py-4",
							children: form(tab === "form"),
						}
					: {
							key: "form",
							label: "Code",
							bodyClass: "container py-4",
							children: (
								<pre class="bg-body-secondary rounded p-3 font-monospace small overflow-auto mb-0">
									{source}
								</pre>
							),
						},
			]}
		/>
	)
}

// EditToggle is the page header's Edit button: it opens the sidebar, and
// while it is open it is Done, which closes it. A viewer gets Code instead:
// the same sidebar, read-only.
export function EditToggle({
	editing,
	viewHref,
	editHref,
	onClose,
}: {
	editing: boolean
	viewHref: string
	editHref: string
	onClose: (e: Event) => void
}) {
	const canEdit = useCanEdit()
	if (!canEdit) {
		return editing ? (
			<a role="button" class="btn-outline-secondary small" href={viewHref}>
				<i class="bi bi-x-lg" />
				Close code
			</a>
		) : (
			<a role="button" class="btn-outline-secondary small" href={editHref}>
				<i class="bi bi-code-slash" />
				Code
			</a>
		)
	}
	return editing ? (
		<a
			role="button"
			class="btn-primary small"
			href={viewHref}
			onClick={onClose}
		>
			<i class="bi bi-check-lg" />
			Done
		</a>
	) : (
		<a role="button" class="btn-outline-secondary small" href={editHref}>
			<i class="bi bi-pencil" />
			Edit
		</a>
	)
}

// useConfirmDiscard is the close links' onClick: with unsaved edits in the
// form, closing asks first — and so does leaving the page.
export function useConfirmDiscard(): [
	(dirty: boolean) => void,
	(e: Event) => void,
] {
	const [dirty, setDirty] = useState(false)
	// A reload or a closed tab would drop the edits just the same, so the
	// browser asks too (its own wording; it shows nothing when clean).
	useEffect(() => {
		if (!dirty) return
		const warn = (e: BeforeUnloadEvent) => e.preventDefault()
		window.addEventListener("beforeunload", warn)
		return () => window.removeEventListener("beforeunload", warn)
	}, [dirty])
	return [
		setDirty,
		(e: Event) => {
			if (
				dirty &&
				!window.confirm("Discard the unsaved changes in the form?")
			) {
				e.preventDefault()
			}
		},
	]
}

type Fields = Record<string, string | number | boolean>

// useDraft holds a form's fields as a draft of the saved row. `fromRow`
// picks the fields out of a row (or gives the empty ones when there is
// none). A new version of the row replaces the fields unless they hold
// edits; then `stale` is true and `load` takes it. `saved` marks the
// fields as what was just saved, so the reload that follows is quiet.
export function useDraft<R, F extends Fields>(
	row: R | null,
	fromRow: (row: R | null) => F,
	onDirty: (dirty: boolean) => void,
) {
	const current = fromRow(row)
	const [base, setBase] = useState(current)
	const [fields, setFields] = useState(current)

	const differs = (a: F, b: F) => Object.keys(a).some((k) => a[k] !== b[k])
	const dirty = differs(fields, base)
	const stale = differs(current, base)

	function load() {
		setBase(current)
		setFields(current)
	}

	useEffect(() => {
		if (stale && !dirty) load()
	}, [row])

	useEffect(() => onDirty(dirty), [dirty])

	return {
		fields,
		set: (patch: Partial<F>) => setFields((f) => ({ ...f, ...patch })),
		dirty,
		stale,
		load,
		saved: () => setBase(fields),
	}
}

// DraftNotice says the saved row changed under a dirty form, and offers it.
export function DraftNotice({
	stale,
	dirty,
	onLoad,
}: {
	stale: boolean
	dirty: boolean
	onLoad: () => void
}) {
	if (!stale || !dirty) return null
	return (
		<div class="alert alert-warning py-2 mb-0 d-flex flex-wrap gap-2 align-items-center">
			<span class="flex-grow-1">
				This changed since you started editing here (the agent, most likely).
				Saving would overwrite that.
			</span>
			<button
				type="button"
				class="btn small btn-outline-secondary text-nowrap"
				onClick={onLoad}
			>
				<i class="bi bi-arrow-repeat" />
				Load it
			</button>
		</div>
	)
}

// FormButtons is a draft form's footer: Save (Create without a row), Revert,
// and whatever else the form puts at the far end.
export function FormButtons({
	creating,
	saving,
	dirty,
	onRevert,
	children,
}: {
	creating: boolean
	saving: boolean
	dirty: boolean
	onRevert: () => void
	children?: ComponentChildren
}) {
	return (
		<div class="d-flex flex-wrap gap-2 align-items-center">
			<button
				type="submit"
				class="btn btn-primary"
				disabled={saving || (!creating && !dirty)}
				title="Save (Cmd/Ctrl+S)"
			>
				<i class="bi bi-check-lg" />
				{saving ? "Saving…" : creating ? "Create" : "Save"}
			</button>
			{!creating && (
				<button
					type="button"
					class="btn btn-outline-secondary"
					disabled={!dirty}
					onClick={onRevert}
				>
					<i class="bi bi-arrow-counterclockwise" />
					Revert
				</button>
			)}
			{children}
		</div>
	)
}

// NewEntityNotice fills a create page's main pane until the entity exists.
export function NewEntityNotice({
	title,
	children,
}: {
	title: string
	children: ComponentChildren
}) {
	return (
		<div class="container py-4 vstack gap-2">
			<h1 class="h3 mb-0">{title}</h1>
			<p class="text-body-secondary mb-0">{children}</p>
		</div>
	)
}

// EntityLoading is an entity page before its first load has answered.
export function EntityLoading() {
	return (
		<div class="h-100 d-flex align-items-center justify-content-center bg-body">
			<div class="spinner-border text-primary" role="status" />
		</div>
	)
}

// EntityLoadError is an entity page whose first load failed: the reason and
// the way back to the list.
export function EntityLoadError({
	error,
	backHref,
	backLabel,
}: {
	error: string
	backHref: string
	backLabel: string
}) {
	return (
		<div class="h-100 overflow-auto">
			<div class="container py-5 vstack gap-3">
				<div class="alert alert-danger py-2 mb-0">{error}</div>
				<a
					role="button"
					class="btn-outline-secondary align-self-start"
					href={backHref}
				>
					<i class="bi bi-arrow-left" />
					{backLabel}
				</a>
			</div>
		</div>
	)
}

// StaleNotice says a background refresh failed (useLoad's `stale`), so the
// page is showing what it last loaded.
export function StaleNotice({
	stale,
	class: cls = "",
}: {
	stale: string
	class?: string
}) {
	if (!stale) return null
	return <div class={`alert alert-warning py-2 small mb-0 ${cls}`}>{stale}</div>
}

// useFocusWhen gives a ref whose element is focused whenever `active` turns
// true — a form's first field, when its tab is shown.
export function useFocusWhen<E extends HTMLElement>(active: boolean) {
	const ref = useRef<E>(null)
	useEffect(() => {
		if (active) ref.current?.focus()
	}, [active])
	return ref
}

// useSaveDraft is a draft form's Save. With a row, `save` updates it, marks
// the draft as saved and announces the change, so the page reloads; without
// one it creates the entity and moves to the edit page `create` answers.
// Saving IS the verify: a refusal comes back as `error`.
export function useSaveDraft(draft: { saved: () => void }, fallback: string) {
	const [saving, setSaving] = useState(false)
	const [error, setError] = useState("")
	async function save(
		update: (() => Promise<unknown>) | null,
		create: () => Promise<string>,
	) {
		setError("")
		setSaving(true)
		try {
			if (update) {
				await update()
				draft.saved()
			} else {
				navigate(await create())
			}
			announceChanged()
		} catch (err) {
			setError(errorMessage(err, fallback))
		} finally {
			setSaving(false)
		}
	}
	return { saving, error, setError, save }
}

// ParamChips lists an entity's $params, each with its inferred type.
// `sigil` is true where the name is shown as written in SQL ($name).
export function ParamChips({
	params,
	sigil = false,
}: {
	params: Param[]
	sigil?: boolean
}) {
	return (
		<div class="d-flex flex-wrap gap-2">
			{params.map((p) => (
				<span
					key={p.name}
					class="border rounded px-2 py-1 d-inline-flex align-items-center gap-2"
				>
					<span class="font-monospace small fw-bold">
						{sigil && "$"}
						{p.name}
					</span>
					{p.type && <span class="text-body-secondary small">{p.type}</span>}
				</span>
			))}
		</div>
	)
}

// NoDatabasesNotice tells a create form there is nothing to run against yet.
export function NoDatabasesNotice({ what }: { what: string }) {
	return (
		<div class="alert alert-warning py-2 mb-0 small">
			No databases configured yet.{" "}
			<a href="/databases/new" class="alert-link">
				Add a database
			</a>{" "}
			first — every {what} runs against one.
		</div>
	)
}
