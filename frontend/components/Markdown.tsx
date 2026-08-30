import DOMPurify from "dompurify"
import type { Tokens } from "marked"
import { marked } from "marked"
import { highlightSql } from "./lib/sql"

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

// Fenced code blocks tagged with a SQL-ish language always get SQL
// highlighting. Untagged fences are highlighted too when their content looks
// like SQL (this is a SQL-writing chat, so most bare code blocks are queries).
const SQL_LANGS = new Set(["sql", "postgres", "postgresql", "pgsql"])

// A SQL statement almost always starts with one of these keywords (possibly a
// leading comment or whitespace).
const SQL_LEAD =
	/^\s*(?:--[^\n]*(?:\n|$)|\[[^\]]*\])*\s*(select|with|insert|update|delete|create|alter|drop|truncate|set|grant|revoke|explain|analyze|merge|values)\b/i

function looksLikeSql(text: string): boolean {
	return SQL_LEAD.test(text)
}

function renderCode({ text, lang }: Tokens.Code): string {
	const isSqlLang = lang != null && SQL_LANGS.has(lang.toLowerCase())
	if (isSqlLang || (lang == null && looksLikeSql(text))) {
		// Solo emit our own <span> classes on the code; the code element tags
		// the block for the .sql-highlight styling. highlightSql escapes all
		// input text, so this markup is safe to hand to DOMPurify.
		return `<pre><code class="sql-highlight">${highlightSql(text)}</code></pre>`
	}
	// Default marked behavior: escape the text and wrap in a language-tagged
	// code block.
	const langAttr = lang ? ` class="language-${escapeHtml(lang)}"` : ""
	return `<pre><code${langAttr}>${escapeHtml(text)}</code></pre>`
}

function escapeHtml(s: string): string {
	return s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;")
}

// Register the SQL-aware code renderer once, at module load. `marked.use`
// (unlike passing a bare object as the parse `renderer` option) merges the
// override into the full default renderer, so every other token still renders
// normally.
marked.use({ renderer: { code: renderCode } })

function renderMarkdown(source: string): string {
	const cached = htmlCache.get(source)
	if (cached !== undefined) return cached

	// marked.parse is synchronous unless the input contains async extensions;
	// with { async: false } it returns a plain string.
	const html = DOMPurify.sanitize(marked.parse(source, { async: false }), {
		// DOMPurify's default allow-list is "anything that can't run
		// script", which still includes forms, inputs, images and styles.
		// Chat content is model output that may be echoing whatever it read
		// from the user's database, so it must not be able to render a
		// same-origin "re-enter your password" form, fire an <img> beacon,
		// or restyle the page. Prose, links, lists, tables and code are all
		// it needs.
		FORBID_TAGS: [
			"form",
			"input",
			"button",
			"select",
			"textarea",
			"img",
			"style",
			"svg",
			"math",
		],
		FORBID_ATTR: ["style", "action", "srcset", "formaction"],
	})
	htmlCache.set(source, html)
	return html
}

// `class` adds to the base `markdown` class (e.g. `markdown-doc` for a
// dashboard widget, whose headings are document-sized).
export function Markdown({
	text,
	class: cls,
}: {
	text: string
	class?: string
}) {
	const html = renderMarkdown(text)
	return (
		<div
			class={cls ? `markdown ${cls}` : "markdown"}
			dangerouslySetInnerHTML={{ __html: html }}
		/>
	)
}
