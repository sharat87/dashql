import { useState } from "preact/hooks"
import type { User } from "../types"
import { logout } from "./lib/api"

interface NavbarProps {
	user: User
	onLoggedOut: () => void
	onMenuClick: () => void
}

export function Navbar({ user, onLoggedOut, onMenuClick }: NavbarProps) {
	const [loggingOut, setLoggingOut] = useState(false)

	async function handleLogout() {
		setLoggingOut(true)
		try {
			await logout()
		} finally {
			// Log the user out client-side even if the request failed — an
			// already-dead session shouldn't strand the user on the page.
			onLoggedOut()
		}
	}

	return (
		<div class="navbar border-bottom px-2 px-sm-3 gap-1 gap-sm-2 bg-body-tertiary">
			{/* Mobile-only hamburger opens the drawer sidebar. */}
			<button
				type="button"
				class="btn btn-sm btn-outline-secondary d-lg-none"
				aria-label="Open navigation"
				onClick={onMenuClick}
			>
				<i class="bi bi-list" />
			</button>
			<a class="d-inline-flex align-items-center text-decoration-none" href="/">
				<img
					src="/static/brand/logo.svg"
					alt=""
					width="30"
					height="30"
					class="me-1"
				/>
				{/* The logo alone carries the brand on a phone; the wordmark is what
				    made the row overflow in the first place. */}
				<span class="fs-4 fw-bold d-none d-sm-inline">DashQL</span>
			</a>
			<span class="flex-fill" />
			<a
				class="small text-body-secondary align-self-center text-truncate flex-shrink-1 text-decoration-none"
				style={{ minWidth: 0 }}
				href="/account"
				title="Account settings"
			>
				<i class="bi bi-person-gear me-1" />
				{user.email}
			</a>
			<button
				type="button"
				class="btn btn-sm btn-outline-secondary"
				onClick={handleLogout}
				disabled={loggingOut}
			>
				<i class="bi bi-door-closed me-1" />
				Logout
			</button>
		</div>
	)
}
