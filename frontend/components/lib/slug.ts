// titleSlug derives a URL slug from a dashboard's display title, the way
// StackOverflow/Notion do it: the numeric id is the real key and the slug is
// presentational, so it is generated on the fly from the title rather than
// stored. Lowercased, non-alphanumerics collapse to dashes, and it is truncated
// so URLs stay short.
export function titleSlug(title: string): string {
	const slug = title
		.toLowerCase()
		.trim()
		.replace(/[^a-z0-9]+/g, "-")
		.replace(/^-+|-+$/g, "")
		.slice(0, 60)
	return slug || "dashboard"
}

// A dashboard's routes: /d/{id}/{title-slug} is the view, and /edit on the end
// is the same view with the sidebar (agent, schema, form) open beside it. The
// id is the key; the slug is presentational.
export function detailRoute(id: number, title: string): string {
	return `/d/${id}/${titleSlug(title)}`
}

export function editRoute(id: number, title: string): string {
	return `${detailRoute(id, title)}/edit`
}
