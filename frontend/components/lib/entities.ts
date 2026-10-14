import type { ThreadFocus } from "../../types"
import { getApi, getDashboard, getDatabase, getScript } from "./api"

// What the app knows about each kind of entity, in one place: its icon, the
// noun it goes by in a sentence, where its edit page lives (the page with
// the agent pane), and how to fetch one for its title.
export const entities: Record<
	ThreadFocus["kind"],
	{
		icon: string
		noun: string
		editHref: (id: number) => string
		fetch: (id: number) => Promise<{ title: string }>
	}
> = {
	dashboard: {
		icon: "bi-table",
		noun: "dashboard",
		editHref: (id) => `/d/${id}/edit`,
		fetch: getDashboard,
	},
	script: {
		icon: "bi-code-slash",
		noun: "script",
		editHref: (id) => `/scripts/${id}/edit`,
		fetch: getScript,
	},
	api: {
		icon: "bi-hdd-network",
		noun: "API",
		editHref: (id) => `/apis/${id}/edit`,
		fetch: getApi,
	},
	database: {
		icon: "bi-database",
		noun: "database",
		editHref: (id) => `/databases/${id}/edit`,
		fetch: getDatabase,
	},
}
