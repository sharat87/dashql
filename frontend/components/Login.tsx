import { useEffect, useRef, useState } from "preact/hooks"
import type { User } from "../types"
import { AuthShell } from "./AuthShell"
import { login, signup } from "./lib/api"
import { usePageTitle } from "./lib/title"
import { errorMessage } from "./lib/errors"

interface LoginProps {
	mode: "login" | "signup"
	onAuthenticated: (user: User) => void
}

export function Login({ mode, onAuthenticated }: LoginProps) {
	usePageTitle(mode === "signup" ? "Sign up" : "Log in")
	// Login/signup remount on every switch (keyed by mode in App), so focusing
	// on mount is enough — no need to watch mode.
	const emailRef = useRef<HTMLInputElement>(null)
	useEffect(() => {
		emailRef.current?.focus()
	}, [])

	const [email, setEmail] = useState("")
	const [password, setPassword] = useState("")
	const [error, setError] = useState("")
	const [loading, setLoading] = useState(false)

	async function handleSubmit(e: Event) {
		e.preventDefault()
		setError("")
		setLoading(true)
		try {
			const user =
				mode === "login"
					? await login(email, password)
					: await signup(email, password)
			onAuthenticated(user)
		} catch (err) {
			setError(errorMessage(err, "Something went wrong"))
		} finally {
			setLoading(false)
		}
	}

	return (
		<AuthShell
			subtitle={
				mode === "login"
					? "Log in to continue"
					: "Create an account to continue"
			}
		>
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

				<div>
					<label class="form-label" for="password">
						Password
					</label>
					<input
						id="password"
						type="password"
						class="form-control"
						autocomplete={
							mode === "login" ? "current-password" : "new-password"
						}
						required
						minLength={mode === "signup" ? 4 : undefined}
						value={password}
						onInput={(e) => setPassword((e.target as HTMLInputElement).value)}
					/>
				</div>

				{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}

				<button type="submit" class="btn btn-primary" disabled={loading}>
					<i
						class={`bi ${mode === "login" ? "bi-box-arrow-in-right" : "bi-person-plus"}`}
					/>
					{loading ? "Please wait…" : mode === "login" ? "Log in" : "Sign up"}
				</button>

				{mode === "signup" && (
					<p class="small text-body-secondary mb-0">
						By signing up you agree to the <a href="/terms">Terms</a> and the{" "}
						<a href="/privacy">Privacy Policy</a>.
					</p>
				)}

				{/* Small links under the button, left-aligned like everything
				    else on the page; they wrap onto two lines on a narrow phone
				    rather than squeezing side by side. */}
				<div class="d-flex flex-wrap gap-3">
					{mode === "login" ? (
						<a class="small text-decoration-none" href="/signup">
							Need an account? Sign up
						</a>
					) : (
						<a class="small text-decoration-none" href="/login">
							Already have an account? Log in
						</a>
					)}
					<a class="small text-decoration-none" href="/forgot">
						Forgot password?
					</a>
				</div>
			</form>
		</AuthShell>
	)
}
