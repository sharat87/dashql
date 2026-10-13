import type { ComponentChildren } from "preact"
import { useEffect, useState } from "preact/hooks"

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
			<div class="query-form-split">
				<div class="query-form-pane d-flex flex-column">{main}</div>
				{editing && (
					<>
						<div class="query-form-divider d-print-none" aria-hidden="true" />
						<div class="query-form-pane d-flex flex-column position-relative d-print-none">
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

// EditToggle is the page header's Edit button: it opens the sidebar, and
// while it is open it is Done, which closes it.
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
