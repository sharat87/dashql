import { useEffect, useState } from "preact/hooks"
import type { User } from "../types"
import { AuthShell } from "./AuthShell"
import { logout, resendVerification, verifyEmail } from "./lib/api"
import { usePageTitle } from "./lib/title"

interface VerifyEmailProps {
	// Whether a session exists. The success state differs: signed in, App
	// takes over (refetches the user and lands in the app); signed out, this
	// page shows a "log in" link since verifying doesn't start a session.
	signedIn: boolean
	onVerified: () => void
}

// The /verify?token=... page reached from a verification email. It fires the
// verify call as soon as it mounts — there's nothing for the user to fill in.
export function VerifyEmail({ signedIn, onVerified }: VerifyEmailProps) {
	usePageTitle("Verify email")
	const [status, setStatus] = useState<
		"verifying" | "missing" | "verified" | "error"
	>("verifying")
	const [error, setError] = useState("")

	useEffect(() => {
		const token = new URLSearchParams(window.location.search).get("token")
		// Drop the token from the address bar and history right away: it is
		// a secret, and nothing else on this page needs the query string.
		window.history.replaceState(null, "", window.location.pathname)
		if (!token) {
			setStatus("missing")
			return
		}
		verifyEmail(token)
			.then(() => {
				setStatus("verified")
				if (signedIn) onVerified()
			})
			.catch((err) => {
				setError(err instanceof Error ? err.message : "Something went wrong")
				setStatus("error")
			})
		// Mount-only: the token is fixed for the life of the page.
	}, [])

	return (
		<AuthShell subtitle="Verify your email">
			{status === "verifying" && (
				<p class="text-body-secondary mb-0">Verifying your email…</p>
			)}

			{status === "missing" && (
				<div class="vstack gap-3">
					<p class="mb-0">This link is missing its token.</p>
					<div>
						<a class="small text-decoration-none" href="/login">
							Back to log in
						</a>
					</div>
				</div>
			)}

			{status === "error" && (
				<div class="vstack gap-3">
					<div class="alert alert-danger py-2 mb-0 small">{error}</div>
					<p class="text-body-secondary small mb-0">
						You can request a new link from the app after logging in.
					</p>
					<div>
						<a class="small text-decoration-none" href="/login">
							Back to log in
						</a>
					</div>
				</div>
			)}

			{status === "verified" && (
				<div class="vstack gap-3">
					<div class="alert alert-success py-2 mb-0 small" role="status">
						<i class="bi bi-check-circle" />
						Email verified.
					</div>
					{!signedIn && (
						<div>
							<a class="small text-decoration-none" href="/login">
								Log in
							</a>
						</div>
					)}
				</div>
			)}
		</AuthShell>
	)
}

interface VerifyPendingProps {
	user: User
	onLoggedOut: () => void
}

// The gate shown to a signed-in user whose email isn't verified yet. It
// replaces the whole app shell — no sidebar, no pages — because every other
// /api call is refused server-side until the link in the email is opened.
export function VerifyPending({ user, onLoggedOut }: VerifyPendingProps) {
	usePageTitle("Check your inbox")
	const [sending, setSending] = useState(false)
	const [sent, setSent] = useState(false)
	const [error, setError] = useState("")
	const [loggingOut, setLoggingOut] = useState(false)

	// "Sent." is a brief acknowledgement, not a permanent state.
	useEffect(() => {
		if (!sent) return
		const t = setTimeout(() => setSent(false), 3000)
		return () => clearTimeout(t)
	}, [sent])

	async function handleResend() {
		setError("")
		setSending(true)
		try {
			await resendVerification()
			setSent(true)
		} catch (err) {
			setError(err instanceof Error ? err.message : "Something went wrong")
		} finally {
			setSending(false)
		}
	}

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
		<AuthShell subtitle="Verify your email">
			<div class="vstack gap-3">
				<p class="mb-0">
					We sent a verification link to <strong>{user.email}</strong>. Open it
					to finish setting up your account.
				</p>

				{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}

				<div class="d-flex flex-wrap align-items-center gap-2">
					<button
						type="button"
						class="btn btn-primary"
						onClick={handleResend}
						disabled={sending}
					>
						<i class="bi bi-envelope" />
						{sending ? "Sending…" : "Resend email"}
					</button>
					{sent && (
						<span class="small text-success" role="status">
							Sent.
						</span>
					)}
					<span class="flex-grow-1" />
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
		</AuthShell>
	)
}
