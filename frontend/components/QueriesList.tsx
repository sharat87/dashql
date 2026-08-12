import type { QueryKind } from "../types"

// The kind badge per AGENTS.md: a small, adaptive (bg-body-tertiary) pill with
// a concise label mapping select → dashboard and write → API.
export function KindBadge({ kind }: { kind: QueryKind }) {
	return (
		<span class="badge bg-body-tertiary text-body-secondary border">
			{kind === "select" ? "dashboard" : "API"}
		</span>
	)
}
