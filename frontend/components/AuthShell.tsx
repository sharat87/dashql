import type { ComponentChildren } from "preact"
import { SiteFooter } from "./SiteFooter"

interface AuthShellProps {
	// The grey line under the wordmark saying what this page is for.
	subtitle: string
	children: ComponentChildren
}

// The chrome shared by every page outside the app shell (log in, sign up,
// forgot/reset password, email verification): a narrow centred column with
// the logo and wordmark, a one-line subtitle, the page's own content, and the
// footer. The column sits vertically centred (`my-auto` inside a flex
// column) on a tall viewport and simply scrolls on a short one — nothing
// here is sized to the viewport.
export function AuthShell({ subtitle, children }: AuthShellProps) {
	return (
		<div class="h-100 overflow-auto bg-body d-flex flex-column">
			<div
				class="container py-5 my-auto vstack gap-4"
				style={{ maxWidth: "26rem" }}
			>
				<div class="vstack gap-1">
					<h1 class="h3 mb-0 d-flex align-items-center gap-2">
						<img src="/static/brand/logo.svg" alt="" width="30" height="30" />
						<span class="fs-4 fw-bold">DashQL</span>
					</h1>
					<p class="text-body-secondary mb-0">{subtitle}</p>
				</div>

				{children}

				<SiteFooter />
			</div>
		</div>
	)
}
