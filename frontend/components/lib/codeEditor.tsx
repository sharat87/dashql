import type { JSX } from "preact"
import { useEffect, useRef } from "preact/hooks"
import { autoResize } from "./autoResize"

// The shared code editor: a <textarea> that auto-grows to fit its content and
// gives every code field in the app the same keyboard behaviour — Tab indents
// (two spaces) instead of leaving the field, and Cmd/Ctrl+Enter / Cmd/Ctrl+S
// act. Plain, unmodified modifier combos (Ctrl+Tab, Alt+Tab, Cmd+Tab, …) are
// left alone so the browser keeps its own shortcuts.
//
// onRun fires on Cmd/Ctrl+Enter when provided (the script editor runs rather
// than saves). Cmd/Ctrl+S always submits the enclosing <form> via
// requestSubmit, running HTML5 constraint validation exactly like clicking the
// submit button. Shortcuts are ignored when Shift/Alt are held so they never
// collide with the browser's own tab-switching combos.

interface CodeEditorProps {
	value: string
	onInput: (value: string) => void
	// Fired on Cmd/Ctrl+Enter. Omit when Enter should do nothing special.
	onRun?: () => void
	// When this changes (e.g. the tab containing the editor becomes visible),
	// the editor re-measures its height. Hidden textareas (display: none)
	// measure 0, so a value-only effect misses the moment they reappear.
	rekey?: unknown
	id?: string
	class?: string
	rows?: number
	required?: boolean
	placeholder?: string
	spellcheck?: boolean
	autocomplete?: string
	autocapitalize?: "off" | "none" | "on" | "sentences" | "words" | "characters"
	style?: JSX.CSSProperties
}

export function CodeEditor(props: CodeEditorProps) {
	const { value, onInput, onRun, rekey, ...rest } = props
	const taRef = useRef<HTMLTextAreaElement | null>(null)

	// Grow/shrink to fit as the value changes — this catches both typing (via
	// onInput below) and programmatic rewrites (e.g. the agent setting code),
	// which an onInput handler never sees. autoResize no-ops while hidden.
	useEffect(() => {
		const el = taRef.current
		if (el) autoResize(el)
	}, [value, rekey])

	function handleInput(e: JSX.TargetedEvent<HTMLTextAreaElement>) {
		onInput(e.currentTarget.value)
		autoResize(e.currentTarget)
	}

	function handleKey(e: JSX.TargetedKeyboardEvent<HTMLTextAreaElement>) {
		// Tab indents — but only a bare Tab. Any modifier (Ctrl+Tab switches
		// browser tabs, Shift+Tab back-indents, Alt/Cmd+Tab are theirs too)
		// stays untouched so the browser handles it.
		if (
			e.key === "Tab" &&
			!e.shiftKey &&
			!e.altKey &&
			!e.metaKey &&
			!e.ctrlKey
		) {
			e.preventDefault()
			const el = e.currentTarget
			const { selectionStart: s, selectionEnd, value: v } = el
			onInput(`${v.slice(0, s)}  ${v.slice(selectionEnd)}`)
			requestAnimationFrame(() => {
				el.selectionStart = el.selectionEnd = s + 2
			})
			return
		}

		if (!(e.metaKey || e.ctrlKey)) return
		if (e.altKey || e.shiftKey) return
		if (e.key === "Enter") {
			if (!onRun) return
			e.preventDefault()
			onRun()
		} else if (e.key.toLowerCase() === "s") {
			e.preventDefault()
			e.currentTarget.form?.requestSubmit()
		}
	}

	return (
		<textarea
			ref={taRef}
			value={value}
			onInput={handleInput}
			onKeyDown={handleKey}
			{...rest}
		/>
	)
}
