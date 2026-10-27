import { useEffect, useState } from "preact/hooks"
import type { InvitePreview, User } from "../types"
import { AuthShell } from "./AuthShell"
import { acceptInvite, previewInvite } from "./lib/api"
import { errorMessage } from "./lib/errors"
import { usePageTitle } from "./lib/title"
import { readQuery } from "./lib/urlState"
import { useLogout } from "./lib/useLogout"

interface InvitePageProps {
	// The signed-in user, verified or not; null when signed out.
	user: User | null
	onLoggedOut: () => void
}

// The /invite?token=... page reached from an invite email. It says what the
// invite is for, read from the server (public, so it works signed out), and
// the way to take it: Accept when signed in as the invited address, a sign
// out when signed in as another, and log in / sign up links that carry the
// token (Login accepts it once signed in) when signed out. The token stays
// in the URL: the page is read-only until Accept, and a reload shows it
// again.
export function InvitePage({ user, onLoggedOut }: InvitePageProps) {
	usePageTitle("Team invite")
	const [token] = useState(() => readQuery("token") ?? "")
	const [preview, setPreview] = useState<InvitePreview | null>(null)
	const [loadError, setLoadError] = useState("")
	const [accepting, setAccepting] = useState(false)
	const [acceptError, setAcceptError] = useState("")
	const [loggingOut, handleLogout] = useLogout(onLoggedOut)

	useEffect(() => {
		if (!token) return
		previewInvite(token)
			.then(setPreview)
			.catch((err: unknown) =>
				setLoadError(errorMessage(err, "Failed to read the invite")),
			)
		// Mount-only: the token is fixed for the life of the page.
	}, [])

	async function accept() {
		setAccepting(true)
		setAcceptError("")
		try {
			await acceptInvite(token)
			// The session now acts in the invite's team: start the app over.
			window.location.assign("/")
		} catch (err) {
			setAcceptError(errorMessage(err, "Failed to accept the invite"))
			setAccepting(false)
		}
	}

	if (!token) {
		return (
			<AuthShell subtitle="Join a team">
				<p class="mb-0">This link is missing its token.</p>
			</AuthShell>
		)
	}

	if (loadError) {
		return (
			<AuthShell subtitle="Join a team">
				<div class="vstack gap-3">
					<div class="alert alert-danger py-2 mb-0 small">{loadError}</div>
					<p class="text-body-secondary small mb-0">
						Ask whoever invited you to send a new one.
					</p>
					<div>
						<a class="small text-decoration-none" href="/">
							Go to DashQL
						</a>
					</div>
				</div>
			</AuthShell>
		)
	}

	if (!preview) {
		return (
			<AuthShell subtitle="Join a team">
				<p class="text-body-secondary mb-0">Reading the invite…</p>
			</AuthShell>
		)
	}

	const auth = new URLSearchParams({ invite: token, email: preview.email })
	return (
		<AuthShell subtitle="Join a team">
			<div class="vstack gap-3">
				<p class="mb-0">
					{preview.invitedBy ? <strong>{preview.invitedBy}</strong> : "Someone"}{" "}
					invited <strong>{preview.email}</strong> to join{" "}
					<strong>{preview.team}</strong> as{" "}
					{preview.role === "editor" ? "an editor" : "a viewer"}.
				</p>

				{acceptError && (
					<div class="alert alert-danger py-2 mb-0 small">{acceptError}</div>
				)}

				{user === null ? (
					<div class="d-flex flex-wrap align-items-center gap-2">
						<a role="button" class="btn-primary" href={`/signup?${auth}`}>
							<i class="bi bi-person-plus" />
							Sign up
						</a>
						<a
							role="button"
							class="btn-outline-secondary"
							href={`/login?${auth}`}
						>
							<i class="bi bi-box-arrow-in-right" />
							Log in
						</a>
					</div>
				) : user.email.toLowerCase() === preview.email.toLowerCase() ? (
					<div>
						<button
							type="button"
							class="btn btn-primary"
							disabled={accepting}
							onClick={accept}
						>
							<i class="bi bi-check-lg" />
							{accepting ? "Joining…" : `Join ${preview.team}`}
						</button>
					</div>
				) : (
					<div class="vstack gap-3">
						<p class="mb-0">
							You're signed in as <strong>{user.email}</strong>. Log out, then
							log in or sign up as {preview.email} to accept it.
						</p>
						<div>
							<button
								type="button"
								class="btn btn-outline-secondary"
								onClick={handleLogout}
								disabled={loggingOut}
							>
								<i class="bi bi-door-closed" />
								Log out
							</button>
						</div>
					</div>
				)}
			</div>
		</AuthShell>
	)
}
