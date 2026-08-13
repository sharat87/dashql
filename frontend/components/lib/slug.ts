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
