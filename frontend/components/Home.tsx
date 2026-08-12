import type { User } from "../types"
import { SiteFooter } from "./SiteFooter"

interface HomeProps {
	user: User
}

// Home is the placeholder primary screen for now. The real feature set lands
// here once the product idea (README.md) is drafted.
export function Home({ user }: HomeProps) {
	return (
		<div class="h-100 overflow-auto">
			<div class="container py-5 vstack gap-4" style={{ maxWidth: "40rem" }}>
				<div class="vstack gap-1">
					<h1 class="h2 mb-0">
						Welcome,{" "}
						<span class="text-primary">{user.email.split("@")[0]}</span>
					</h1>
					<p class="text-body-secondary mb-0">
						This is the home screen shell. The real feature set is coming.
					</p>
				</div>
				<SiteFooter />
			</div>
		</div>
	)
}
