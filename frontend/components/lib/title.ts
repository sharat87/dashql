import { useEffect } from "preact/hooks"

// The browser tab's title, set by every page: "{title} · DashQL", or just
// "DashQL" while there is nothing to name yet (an entity still loading).
// Each page calls this once, before any early return, so whichever page is
// mounted owns the tab; App's not-found and loading states call it too.
export function usePageTitle(title: string | null) {
	useEffect(() => {
		document.title = title ? `${title} · DashQL` : "DashQL"
	}, [title])
}
