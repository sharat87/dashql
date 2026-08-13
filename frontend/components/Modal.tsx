import type { ComponentChildren } from "preact"
import { useEffect, useRef } from "preact/hooks"

interface ModalProps {
	/** Shows when non-empty. The title appears in the header next to the close (X) button. */
	title: string
	/** Called when the dialog is dismissed — via the X button, the Escape key, or the backdrop. */
	onClose: () => void
	/** Rendered inside the modal body. */
	children: ComponentChildren
	/** Optional action row shown at the bottom. When omitted the footer is hidden. */
	footer?: ComponentChildren
}

function restoreFocus(previous: Element | null) {
	if (previous instanceof HTMLElement) previous.focus()
}

/**
 * A shared Bootstrap-based modal dialog.
 *
 * - Closes on the Escape key.
 * - Closes on a backdrop click.
 * - Focuses the first focusable element inside when it opens (so text inputs
 *   are immediately ready to type into).
 * - Returns focus to whatever was focused before it opened.
 *
 * Use this everywhere a dialog is needed so Escape-close behavior is uniform
 * across the app. A modal should expose a single close affordance in the
 * header (the X); do not add a duplicate "Cancel" button in the footer.
 */
export function Modal({ title, onClose, children, footer }: ModalProps) {
	const previousFocus = useRef<Element | null>(null)
	const dialogRef = useRef<HTMLDivElement | null>(null)
	// Keep the latest onClose in a ref so the Escape listener below stays
	// stable across renders (e.g. while the user types inside the dialog) —
	// otherwise re-renders would tear down and re-apply the listener, briefly
	// dropping and restoring focus.
	const onCloseRef = useRef(onClose)
	onCloseRef.current = onClose

	// Remember focus and wire up the Escape key while the dialog is open.
	useEffect(() => {
		previousFocus.current = document.activeElement

		function onKeyDown(e: KeyboardEvent) {
			if (e.key === "Escape") {
				e.stopPropagation()
				onCloseRef.current()
			}
		}
		document.addEventListener("keydown", onKeyDown)
		return () => {
			document.removeEventListener("keydown", onKeyDown)
			restoreFocus(previousFocus.current)
		}
	}, [])

	// Focus the first focusable element (typically a text input) once mounted.
	// Scope to the body so the header's close (X) button doesn't win — the
	// first thing users type into should get focus.
	useEffect(() => {
		const dialog = dialogRef.current
		if (!dialog) return
		const body = dialog.querySelector<HTMLElement>(".modal-body")
		const scope = body ?? dialog
		const focusable = scope.querySelector<HTMLElement>(
			"input, button, textarea, select, [href], [tabindex]:not([tabindex='-1'])",
		)
		;(focusable ?? scope).focus()
	}, [])

	return (
		// The outer div is the click-to-dismiss backdrop: clicking it (not a
		// click bubbling up from inside the dialog) closes. Keyboard users
		// close via Escape, handled above, so no key handler is needed here.
		// biome-ignore lint/a11y/useKeyWithClickEvents: backdrop is a passive region, Escape covers keyboard.
		<div
			class="modal d-block"
			tabindex="-1"
			role="dialog"
			aria-modal="true"
			aria-label={title}
			style={{ backgroundColor: "rgba(0,0,0,0.5)" }}
			onClick={(e) => {
				// Close when the backdrop itself is clicked, not a click that
				// bubbled up from inside the dialog.
				if (e.target === e.currentTarget) onClose()
			}}
		>
			<div ref={dialogRef} class="modal-dialog modal-dialog-centered">
				<div class="modal-content">
					<div class="modal-header">
						<h5 class="modal-title">{title}</h5>
						<button
							type="button"
							class="btn-close"
							aria-label="Close"
							onClick={onClose}
						/>
					</div>
					<div class="modal-body vstack gap-3">{children}</div>
					{footer && <div class="modal-footer">{footer}</div>}
				</div>
			</div>
		</div>
	)
}
