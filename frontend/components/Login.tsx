import { useEffect, useRef, useState } from "preact/hooks"
import type { User } from "../types"
import { login, signup } from "./lib/api"
import { SiteFooter } from "./SiteFooter"

interface LoginProps {
	mode: "login" | "signup"
	onAuthenticated: (user: User) => void
}

export function Login({ mode, onAuthenticated }: LoginProps) {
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
			setError(err instanceof Error ? err.message : "Something went wrong")
		} finally {
			setLoading(false)
		}
	}

	return (
		<div class="h-100 overflow-auto bg-body">
			<div class="container py-5 vstack gap-4" style={{ maxWidth: "26rem" }}>
				<div class="vstack gap-1">
					<h1 class="h3 mb-0 d-flex align-items-center gap-2">
						<img src="/static/brand/logo.svg" alt="" width="30" height="30" />
						<span class="fs-4 fw-bold">DashQL</span>
					</h1>
					<p class="text-body-secondary mb-0">
						{mode === "login"
							? "Log in to continue"
							: "Create an account to continue"}
					</p>
				</div>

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
							value={password}
							onInput={(e) => setPassword((e.target as HTMLInputElement).value)}
						/>
					</div>

					{error && (
						<div class="alert alert-danger py-2 mb-0 small">{error}</div>
					)}

					<div class="text-center">
						{mode === "login" ? (
							<a class="small text-decoration-none" href="/signup">
								Need an account? Sign up
							</a>
						) : (
							<a class="small text-decoration-none" href="/login">
								Already have an account? Log in
							</a>
						)}
					</div>

					<button type="submit" class="btn btn-primary" disabled={loading}>
						{loading ? "Please wait…" : mode === "login" ? "Log in" : "Sign up"}
					</button>
				</form>

				<SiteFooter />
			</div>
		</div>
	)
}
