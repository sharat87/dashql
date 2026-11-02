import { useEffect, useRef, useState } from "preact/hooks"
import type { User } from "../types"
import { changePassword, fetchAgentUsage } from "./lib/api"
import { useLoad } from "./lib/useLoad"
import { usePageTitle } from "./lib/title"
import { errorMessage } from "./lib/errors"

interface AccountPageProps {
	user: User
}

// The signed-in user's account page: the agent's spend against its budget,
// and the change-password form.
// A document-style page (section header, content beneath; no card), titled by
// the user's email so it reads as "this is you".
export function AccountPage({ user }: AccountPageProps) {
	usePageTitle("Account")
	const [current, setCurrent] = useState("")
	const [next, setNext] = useState("")
	const [confirm, setConfirm] = useState("")
	const [error, setError] = useState("")
	const [saved, setSaved] = useState(false)
	const [saving, setSaving] = useState(false)
	const usage = useLoad(fetchAgentUsage, "Failed to load agent usage")

	// Focus the first field on mount: there's no async loading gate here
	// (nothing to fetch), so a mount-time focus is enough.
	const currentRef = useRef<HTMLInputElement>(null)
	useEffect(() => {
		currentRef.current?.focus()
	}, [])

	async function handleSubmit(e: Event) {
		e.preventDefault()
		setError("")
		setSaved(false)
		if (next !== confirm) {
			setError("New password and confirmation do not match.")
			return
		}
		setSaving(true)
		try {
			await changePassword(current, next)
			setSaved(true)
			setCurrent("")
			setNext("")
			setConfirm("")
		} catch (err) {
			setError(errorMessage(err, "Failed to change password"))
		} finally {
			setSaving(false)
		}
	}

	return (
		<div class="container py-4 vstack gap-3" style={{ maxWidth: "40rem" }}>
			<header class="vstack gap-1">
				<div class="d-flex flex-wrap align-items-center gap-2">
					<h1 class="h3 mb-0">Account</h1>
					<span class="flex-grow-1" />
					<span class="small text-body-secondary text-truncate">
						{user.email}
					</span>
				</div>
			</header>

			<section class="vstack gap-1">
				<h2 class="h5 mb-0">Agent usage</h2>
				{usage.error ? (
					<div class="alert alert-danger py-2 mb-0 small">{usage.error}</div>
				) : usage.data ? (
					usage.data.budgetUsd === null ? (
						<p class="mb-0 small">
							${usage.data.spentUsd.toFixed(2)} used. Your plan has no limit.
						</p>
					) : (
						<p class="mb-0 small">
							${usage.data.spentUsd.toFixed(2)} of $
							{usage.data.budgetUsd.toFixed(2)} used. When it runs out the agent
							stops answering; everything you built keeps working.
						</p>
					)
				) : (
					<p class="mb-0 small text-body-secondary">Loading…</p>
				)}
			</section>

			<h2 class="h5 mb-0">Password</h2>

			{saved && (
				<div class="alert alert-success py-2 mb-0 small" role="status">
					<i class="bi bi-check-circle" />
					Password updated. Every other device has been signed out.
				</div>
			)}

			<form onSubmit={handleSubmit} class="vstack gap-3">
				{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}

				<div>
					<label class="form-label" for="current-password">
						Current password
					</label>
					<input
						id="current-password"
						ref={currentRef}
						type="password"
						class="form-control"
						autocomplete="current-password"
						required
						value={current}
						onInput={(e) => setCurrent((e.target as HTMLInputElement).value)}
					/>
				</div>

				<div>
					<label class="form-label" for="new-password">
						New password
					</label>
					<input
						id="new-password"
						type="password"
						class="form-control"
						autocomplete="new-password"
						required
						minLength={4}
						value={next}
						onInput={(e) => setNext((e.target as HTMLInputElement).value)}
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

				<div>
					<button
						type="submit"
						class="btn btn-primary"
						disabled={saving || !current || !next || !confirm}
					>
						<i class="bi bi-key" />
						{saving ? "Saving…" : "Update password"}
					</button>
				</div>
			</form>
		</div>
	)
}
