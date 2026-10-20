// The one footer line, shared by every page outside the app shell.
export function SiteFooter() {
	return (
		<footer class="text-body-secondary small text-center mt-3 pt-1 border-top d-flex flex-wrap justify-content-center gap-2">
			<span>
				<a href="/">DashQL</a>
				{" · Built by "}
				<a href="https://sharats.me">Shri</a>
			</span>
			<span>
				<a href="/privacy">Privacy</a>
				{" · "}
				<a href="/terms">Terms</a>
				{" · "}
				<a href="/security">Security</a>
			</span>
		</footer>
	)
}
