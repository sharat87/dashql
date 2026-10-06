import type { ComponentChildren } from "preact"
import { useId } from "preact/hooks"

interface TabDef {
	/** Stable identifier for the tab; also used as the aria id suffix. */
	key: string
	/** Button label shown in the tab bar. */
	label: string
	/**
	 * Extra wrapper classes for the tab body, e.g. "container py-4" for a
	 * scrollable form panel or "d-flex flex-column" for a stacked view. The
	 * component always appends `flex-grow-1 min-h-0` (so the active body fills
	 * the pane and scrolls) plus the `d-none`/visible toggle.
	 */
	bodyClass?: string
	/** Body content. Kept mounted even when inactive (hidden with `d-none`). */
	children: ComponentChildren
}

interface TabsProps {
	/** aria-label for the tablist. */
	label: string
	tabs: TabDef[]
	/** The active tab's key; the parent owns it. */
	activeKey: string
	/** Fired when a tab is clicked; receives the clicked tab's key. */
	onTabChange: (key: string) => void
}

/**
 * A tab bar whose bodies switch without unmounting. All bodies stay in the DOM
 * (the inactive ones are hidden with `d-none`), so per-body state — form
 * scroll position, a preview's run state, an agent chat's composer text —
 * survives switching.
 * The parent owns the active tab (`activeKey` + `onTabChange`), so other parts
 * of the UI can switch it.
 *
 * Renders the standard Bootstrap nav-tabs bar plus matched bodies used by the
 * dashboard editor (form + preview on the left, schema + agent on the right).
 * A tab button is an in-page action (a real `<button>`, not navigation), so it
 * swaps the visible body rather than changing the URL.
 */
export function Tabs({ label, tabs, activeKey, onTabChange }: TabsProps) {
	const baseId = useId()
	// When the key changes to something not in the current tab set
	// (e.g. the tab list swaps), fall back to the first tab so we don't point
	// at a body that no longer exists.
	const activeTab = tabs.some((t) => t.key === activeKey)
		? activeKey
		: tabs[0]?.key

	return (
		<>
			<div
				class="nav nav-tabs flex-shrink-0 pt-1 px-1 gap-1"
				role="tablist"
				aria-label={label}
			>
				{tabs.map((tab) => {
					const selected = tab.key === activeTab
					return (
						<button
							type="button"
							role="tab"
							id={`${baseId}-${tab.key}-tab`}
							class={`nav-link${selected ? " active" : ""}`}
							aria-selected={selected}
							aria-controls={`${baseId}-${tab.key}-panel`}
							onClick={() => onTabChange(tab.key)}
						>
							{tab.label}
						</button>
					)
				})}
			</div>
			{tabs.map((tab) => {
				const selected = tab.key === activeTab
				return (
					<div
						role="tabpanel"
						id={`${baseId}-${tab.key}-panel`}
						aria-labelledby={`${baseId}-${tab.key}-tab`}
						class={`${tab.bodyClass ?? ""} flex-grow-1 min-h-0${
							selected ? "" : " d-none"
						}`}
					>
						{tab.children}
					</div>
				)
			})}
		</>
	)
}
