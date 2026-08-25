// Auto-grow a <textarea> to fit its content, contracting as content shrinks.
//
// The textarea's `rows` attribute (set by the caller) provides the minimum
// height — set rows to however many lines you want as a floor. Resetting
// height to "auto" lets the browser collapse it back down, then scrollHeight
// reflects the true content height (accounting for wrapped lines at narrow
// phone widths), so we grow it to fit. We use scrollHeight rather than
// counting "\n" because SQL lines wrap and span more than one rendered row.
//
// scrollHeight includes padding but not the top/bottom border. On a
// border-box element (Bootstrap's form-control) setting height to scrollHeight
// alone leaves the outer height short by the border, which shows as a 2–3px
// vertical scrollbar. offsetHeight - clientHeight measures exactly the border
// height, so we add it back to land flush against the content.
export function autoResize(el: HTMLTextAreaElement): void {
	// A textarea inside a hidden tab body (display: none) measures 0; sizing
	// it then would pin it to a sliver. Leave it — the caller re-runs this
	// when the tab shows.
	if (el.offsetParent === null) return
	el.style.height = "auto"
	const borderY = el.offsetHeight - el.clientHeight
	el.style.height = `${el.scrollHeight + borderY}px`
}
