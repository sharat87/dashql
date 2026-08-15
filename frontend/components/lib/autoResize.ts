// Auto-grow a <textarea> to fit its content, contracting as content shrinks.
//
// The textarea's `rows` attribute (set by the caller) provides the minimum
// height — set rows to however many lines you want as a floor. Resetting
// height to "auto" lets the browser collapse it back down, then scrollHeight
// reflects the true content height (accounting for wrapped lines at narrow
// phone widths), so we grow it to fit. We use scrollHeight rather than
// counting "\n" because SQL lines wrap and span more than one rendered row.
export function autoResize(el: HTMLTextAreaElement): void {
	el.style.height = "auto"
	el.style.height = `${el.scrollHeight}px`
}
