import { useEffect, useRef, useState } from "preact/hooks"
import { AuthShell } from "./AuthShell"
import { forgotPassword } from "./lib/api"
import { usePageTitle } from "./lib/title"
import { errorMessage } from "./lib/errors"

// The /forgot page: one email field that asks the server for a reset link.
// The confirmation is deliberately the same whether or not the address has an
// account (the server answers ok either way), so nothing here leaks which
// emails are registered.
export function ForgotPassword() {
	usePageTitle("Forgot password")
	const emailRef = useRef<HTMLInputElement>(null)
	useEffect(() => {
		emailRef.current?.focus()
	}, [])

	const [email, setEmail] = useState("")
	const [error, setError] = useState("")
	const [loading, setLoading] = useState(false)
	const [sent, setSent] = useState(false)

	async function handleSubmit(e: Event) {
		e.preventDefault()
		setError("")
		setLoading(true)
		try {
			await forgotPassword(email)
			setSent(true)
		} catch (err) {
			setError(errorMessage(err, "Something went wrong"))
		} finally {
			setLoading(false)
		}
	}

	return (
		<AuthShell subtitle="Reset your password">
			{sent ? (
				<div class="vstack gap-3">
					<p class="mb-0">
						If that address has an account, a reset link is on its way. Check
						your inbox.
					</p>
					<div>
						<a class="small text-decoration-none" href="/login">
							Back to log in
						</a>
					</div>
				</div>
			) : (
				<form onSubmit={handleSubmit} class="vstack gap-3">
					<div>
						<label class="form-label" for="email">
							Email
						</label>
						<input
							id="email"
							ref={emailRef}
							type="email"
							class="form-control"
							autocomplete="email"
							required
							value={email}
							onInput={(e) => setEmail((e.target as HTMLInputElement).value)}
						/>
					</div>

					{error && (
						<div class="alert alert-danger py-2 mb-0 small">{error}</div>
					)}

					<button type="submit" class="btn btn-primary" disabled={loading}>
						<i class="bi bi-envelope" />
						{loading ? "Please wait…" : "Send reset link"}
					</button>

					<div>
						<a class="small text-decoration-none" href="/login">
							Back to log in
						</a>
					</div>
				</form>
			)}
		</AuthShell>
	)
}
