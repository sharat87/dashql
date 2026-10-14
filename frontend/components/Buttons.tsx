import type { ComponentChildren } from "preact"
import { useState } from "preact/hooks"
import { announceChanged } from "./lib/api"
import { errorMessage } from "./lib/errors"
import { navigate } from "./lib/router"
import { Modal } from "./Modal"

// A copy-to-clipboard button with transient "copied" feedback.
export function CopyButton({ text }: { text: string }) {
	const [copied, setCopied] = useState(false)

	async function copy() {
		try {
			await navigator.clipboard.writeText(text)
		} catch {
			const ta = document.createElement("textarea")
			ta.value = text
			document.body.appendChild(ta)
			ta.select()
			document.execCommand("copy")
			document.body.removeChild(ta)
		}
		setCopied(true)
		window.setTimeout(() => setCopied(false), 2000)
	}

	return (
		<button
			type="button"
			class="btn btn-outline-secondary text-nowrap"
			onClick={copy}
		>
			<i class={`bi ${copied ? "bi-check-lg" : "bi-clipboard"}`} />
			{copied ? "Copied" : "Copy"}
		</button>
	)
}

// DeleteButton deletes the entity whose page this is: it asks first (the
// native dialog — there is no undo), then lands on `to`, the list the entity
// is gone from, and announces the change so the lists refetch. A failure is
// handed to `onError`, or alerted when the page has no place to show it.
export function DeleteButton({
	confirm,
	onDelete,
	to,
	onError,
	class: cls = "btn btn-outline-danger",
}: {
	confirm: string
	onDelete: () => Promise<void>
	to: string
	onError?: (message: string) => void
	class?: string
}) {
	const [busy, setBusy] = useState(false)
	return (
		<button
			type="button"
			class={cls}
			disabled={busy}
			onClick={async () => {
				if (!window.confirm(confirm)) return
				setBusy(true)
				try {
					await onDelete()
					navigate(to)
					announceChanged()
				} catch (err) {
					const message = errorMessage(err, "Delete failed")
					if (onError) onError(message)
					else window.alert(message)
					setBusy(false)
				}
			}}
		>
			<i class="bi bi-trash3" />
			{busy ? "Deleting…" : "Delete"}
		</button>
	)
}

// ConfirmDelete is the dialog guarding a delete that has no undo: what goes
// (`children`), and one Delete button. A failure — a server refusal — is
// shown in the dialog, which stays open; `onConfirm` closes it on success.
export function ConfirmDelete({
	title,
	onClose,
	onConfirm,
	children,
}: {
	title: string
	onClose: () => void
	onConfirm: () => Promise<void>
	children: ComponentChildren
}) {
	const [busy, setBusy] = useState(false)
	const [error, setError] = useState("")
	return (
		<Modal title={title} onClose={onClose}>
			<p class="mb-0">{children}</p>
			{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}
			<button
				type="button"
				class="btn btn-danger align-self-start"
				disabled={busy}
				onClick={async () => {
					setBusy(true)
					setError("")
					try {
						await onConfirm()
					} catch (err) {
						setError(errorMessage(err, "Delete failed"))
						setBusy(false)
					}
				}}
			>
				<i class="bi bi-trash3" />
				{busy ? "Deleting…" : "Delete"}
			</button>
		</Modal>
	)
}
