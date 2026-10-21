import type { Database } from "../../types"

// Things to ask the agent for: the landing page's examples and the starters a
// fresh chat offers. Every one of them was sent, word for word, to the agent
// in a fresh workspace (a new account and the shop database of
// marketing/demo-shop.sql) and built what it says — saved, then checked by
// evaluating the dashboard, running the script or calling the endpoint.
// The agent reads loose wording differently from run to run ("at 7" became
// 7 UTC, "an expenses table" made it stop and ask), so the precise phrasing is
// load-bearing: change one, and send it again before shipping it.

export type ExampleKind = "dashboard" | "script" | "api"

export interface Example {
	kind: ExampleKind
	text: string
}

// The landing page's six, one per thing DashQL does. Named for real (a GitHub
// account, a site) because they read as what a person would ask; the shop
// ones assume its orders table.
export const landingExamples: Example[] = [
	{
		kind: "dashboard",
		text: "My GitHub repos (I'm sharat87): stars, language and open issues for each, most-starred first.",
	},
	{
		kind: "dashboard",
		text: "Orders still pending after 2 days, with a Mark as paid button on each.",
	},
	{
		kind: "script",
		text: "Every morning at 7am my time, fetch the USD to EUR and INR rates and keep them in a new table.",
	},
	{
		kind: "script",
		text: "Every hour, check that sharats.me answers with a 200, and fail the run if it doesn't so I get an email.",
	},
	{
		kind: "script",
		text: "When I forward an email with a CSV of expenses (date, description, amount), add its rows to a new expenses table.",
	},
	{
		kind: "api",
		text: "An endpoint my site's contact form can POST name, email and message to, saved in a new messages table.",
	},
]

// starters are what a fresh chat offers for `kind` (or, on the Agents page,
// for anything): ones that work in any workspace, as sent. Those that need a
// database name the user's first one, and are left out when there is none.
export function starters(
	kind: ExampleKind | "any",
	databases: Database[],
): string[] {
	const db = databases[0]?.title
	const all: (Example & { needsDatabase?: boolean })[] = [
		{
			kind: "dashboard",
			text: "The golang org's GitHub repos: stars, language and open issues for each, most-starred first.",
		},
		{
			kind: "dashboard",
			needsDatabase: true,
			text: `How many rows each table in ${db} has, biggest first.`,
		},
		{
			kind: "script",
			text: "Every hour, check that example.com answers with a 200, and fail the run if it doesn't so I get an email.",
		},
		{
			kind: "script",
			needsDatabase: true,
			text: "Every morning at 7am my time, fetch the USD to EUR and INR rates and keep them in a new table.",
		},
		{
			kind: "script",
			needsDatabase: true,
			text: "When I forward an email with a CSV of expenses (date, description, amount), add its rows to a new expenses table.",
		},
		{
			kind: "api",
			needsDatabase: true,
			text: "An endpoint my site's contact form can POST name, email and message to, saved in a new messages table.",
		},
	]
	const usable = all.filter((e) => !e.needsDatabase || db)
	if (kind !== "any")
		return usable.filter((e) => e.kind === kind).map((e) => e.text)
	// The Agents page: one of each kind there is.
	const seen = new Set<ExampleKind>()
	return usable
		.filter((e) => !seen.has(e.kind) && seen.add(e.kind))
		.map((e) => e.text)
}
