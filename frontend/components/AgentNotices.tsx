import type { AgentThread } from "../types"
import { threadHref } from "./lib/agentWatch"

// The stack of "the agent finished" notices, pinned to the bottom-right
// corner over whatever page is open: one per turn that ended while its
// thread wasn't on screen. Each stays until it is opened or dismissed —
// the point is that it is still there when the user looks back.
export function AgentNotices({
	notices,
	onDismiss,
}: {
	notices: AgentThread[]
	onDismiss: (id: number) => void
}) {
	if (notices.length === 0) return null
	return (
		<div
			class="position-fixed bottom-0 end-0 vstack gap-2 p-3 d-print-none"
			style={{ zIndex: 1045, width: "min(100%, 24rem)" }}
			aria-live="polite"
		>
			{notices.map((t) => (
				<div
					key={t.id}
					class="d-flex align-items-center gap-2 border rounded bg-body shadow-lg p-2"
					role="status"
				>
					<i class="bi bi-stars text-primary flex-shrink-0" />
					<div class="flex-grow-1" style={{ minWidth: 0 }}>
						<div class="small text-body-secondary">The agent finished</div>
						<div class="text-truncate">{t.title || "Untitled"}</div>
					</div>
					<a
						role="button"
						class="btn-outline-secondary small text-nowrap"
						href={threadHref(t)}
						onClick={() => onDismiss(t.id)}
					>
						<i class="bi bi-box-arrow-up-right" />
						Open
					</a>
					<button
						type="button"
						class="btn-close flex-shrink-0"
						aria-label="Dismiss"
						onClick={() => onDismiss(t.id)}
					/>
				</div>
			))}
		</div>
	)
}
