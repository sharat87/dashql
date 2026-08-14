import DOMPurify from "dompurify"
import { marked } from "marked"

// Render an arbitrary string as sanitized markdown. Content (e.g. from the
// agent LLM) is parsed with `marked` and the resulting HTML is run through
// DOMPurify before being injected, so only safe, allowed markup reaches the
// DOM — no raw <script>, event handlers, or javascript: URLs.
//
// `marked.parse` and DOMPurify are pure over their input, so we cache the
// rendered+sanitized result per distinct source string to avoid re-parsing on
// every render. The cache is bounded-ish: chat transcripts are short-lived
// per session and render only while visible.
const htmlCache = new Map<string, string>()

function renderMarkdown(source: string): string {
	const cached = htmlCache.get(source)
	if (cached !== undefined) return cached

	// marked.parse is synchronous unless the input contains async extensions;
	// with { async: false } it returns a plain string.
	const html = DOMPurify.sanitize(marked.parse(source, { async: false }))
	htmlCache.set(source, html)
	return html
}

export function Markdown({ text }: { text: string }) {
	const html = renderMarkdown(text)
	return <div class="markdown" dangerouslySetInnerHTML={{ __html: html }} />
}
