// Submission shortcut for SQL textareas. Cmd+Enter and Cmd+s (Meta on Mac,
// Ctrl elsewhere) submit the <form> the textarea belongs to, so the user can
// save from the keyboard without reaching for the submit button. Wire this to
// the textarea's onKeyDown.
export function submitSqlForm(e: KeyboardEvent): void {
	const mod = e.metaKey || e.ctrlKey
	if (!mod) return
	if (e.key !== "Enter" && e.key.toLowerCase() !== "s") return

	e.preventDefault()
	// requestSubmit dispatches a real submit event (running HTML5 constraint
	// validation, e.g. the required SQL field) exactly like clicking the
	// submit button — this is what fires the form's onSubmit handler.
	e.currentTarget.form?.requestSubmit()
}
