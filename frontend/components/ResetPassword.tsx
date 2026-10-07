import { useEffect, useRef, useState } from "preact/hooks"
import type { User } from "../types"
import { AuthShell } from "./AuthShell"
import { resetPassword } from "./lib/api"
import { usePageTitle } from "./lib/title"

interface ResetPasswordProps {
	onAuthenticated: (user: User) => void
}

// The /reset?token=... page reached from a reset email. A successful reset
// also signs the user in (the server sets the session cookie), so on success
// this hands the user up to App exactly like Login does.
export function ResetPassword({ onAuthenticated }: ResetPasswordProps) {
	usePageTitle("Reset password")
	// The token is read once, on mount: the page is only ever reached by a
	// link, and route matching in App ignores the query string. It is then
	// dropped from the address bar and history — it is a live secret until
	// the form is submitted, and it must not linger in a shared browser.
	const [token] = useState(() => {
		const t = new URLSearchParams(window.location.search).get("token") ?? ""
		window.history.replaceState(null, "", window.location.pathname)
		return t
	})

	// Focus the first field on mount. With no token there is no form, so the
	// ref is simply unset and this is a no-op.
	const passwordRef = useRef<HTMLInputElement>(null)
	useEffect(() => {
		passwordRef.current?.focus()
	}, [])

	const [password, setPassword] = useState("")
	const [confirm, setConfirm] = useState("")
	const [error, setError] = useState("")
	const [loading, setLoading] = useState(false)

	async function handleSubmit(e: Event) {
		e.preventDefault()
		setError("")
		if (password !== confirm) {
			setError("New password and confirmation do not match.")
			return
		}
		setLoading(true)
		try {
			onAuthenticated(await resetPassword(token, password))
		} catch (err) {
			setError(err instanceof Error ? err.message : "Something went wrong")
		} finally {
			setLoading(false)
		}
	}

	if (!token) {
		return (
			<AuthShell subtitle="Choose a new password">
				<div class="vstack gap-3">
					<p class="mb-0">This link is missing its token.</p>
					<div>
						<a class="small text-decoration-none" href="/forgot">
							Request a new reset link
						</a>
					</div>
				</div>
			</AuthShell>
		)
	}

	return (
		<AuthShell subtitle="Choose a new password">
			<form onSubmit={handleSubmit} class="vstack gap-3">
				<div>
					<label class="form-label" for="new-password">
						New password
					</label>
					<input
						id="new-password"
						ref={passwordRef}
						type="password"
						class="form-control"
						autocomplete="new-password"
						required
						minLength={4}
						value={password}
						onInput={(e) => setPassword((e.target as HTMLInputElement).value)}
					/>
				</div>

				<div>
					<label class="form-label" for="confirm-password">
						Confirm new password
					</label>
					<input
						id="confirm-password"
						type="password"
						class="form-control"
						autocomplete="new-password"
						required
						value={confirm}
						onInput={(e) => setConfirm((e.target as HTMLInputElement).value)}
					/>
				</div>

				{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}

				<button
					type="submit"
					class="btn btn-primary"
					disabled={loading || !password || !confirm}
				>
					<i class="bi bi-key" />
					{loading ? "Please wait…" : "Set password"}
				</button>
			</form>
		</AuthShell>
	)
}
