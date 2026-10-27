import { useEffect, useRef, useState } from "preact/hooks"
import type { Me, TeamDetail, TeamRole } from "../types"
import { StaleNotice } from "./EditSidebar"
import {
	createTeam,
	deleteTeam,
	getTeam,
	inviteMember,
	leaveTeam,
	removeMember,
	renameTeam,
	revokeInvite,
	setMemberRole,
} from "./lib/api"
import { errorMessage } from "./lib/errors"
import { formatDateTime, relativeTime } from "./lib/time"
import { usePageTitle } from "./lib/title"
import { useLoad } from "./lib/useLoad"
import { Modal } from "./Modal"

// The Team page (/team): the team requests act in, its members and pending
// invites. Editors rename it, invite, change roles, remove members and
// revoke invites; viewers see the same lists read-only. Anyone but the
// owner of a personal team can leave it, and an editor can delete a shared
// team. Leaving, deleting or creating a team reloads the app at `/`, since
// what every page shows belongs to the team.
export function TeamPage({ me }: { me: Me }) {
	const load = useLoad(getTeam, "Failed to load the team")
	usePageTitle(load.data ? load.data.team.name : "Team")
	const [newTeam, setNewTeam] = useState(false)

	if (!load.loaded) {
		return (
			<div class="container py-4" style={{ maxWidth: "48rem" }}>
				<p class="text-body-tertiary small mb-0">Loading…</p>
			</div>
		)
	}
	if (!load.data) {
		return (
			<div class="container py-4" style={{ maxWidth: "48rem" }}>
				<div class="alert alert-danger py-2 mb-0 small">{load.error}</div>
			</div>
		)
	}

	const { team, members, invites } = load.data
	const editor = team.role === "editor"
	const self = members.find((m) => m.userId === me.user.id)

	return (
		<div class="container py-4 vstack gap-4" style={{ maxWidth: "48rem" }}>
			<StaleNotice stale={load.stale} />
			<TeamHeader
				detail={load.data}
				editor={editor}
				canLeave={!self?.owner}
				onRenamed={load.reload}
				onNewTeam={() => setNewTeam(true)}
			/>

			<Members
				detail={load.data}
				meId={me.user.id}
				editor={editor}
				onChanged={load.reload}
			/>

			{(editor || invites.length > 0) && (
				<Invites detail={load.data} editor={editor} onChanged={load.reload} />
			)}

			{editor && !team.personal && <DangerZone name={team.name} />}

			{newTeam && <NewTeamModal onClose={() => setNewTeam(false)} />}
		</div>
	)
}

// The page's header: the team's name (renamed in place by an editor), what
// kind of team it is, and the team-level actions.
function TeamHeader({
	detail,
	editor,
	canLeave,
	onRenamed,
	onNewTeam,
}: {
	detail: TeamDetail
	editor: boolean
	canLeave: boolean
	onRenamed: () => void
	onNewTeam: () => void
}) {
	const { team } = detail
	const [renaming, setRenaming] = useState(false)
	const [name, setName] = useState("")
	const [busy, setBusy] = useState(false)
	const [error, setError] = useState("")
	const nameRef = useRef<HTMLInputElement>(null)
	useEffect(() => {
		if (renaming) nameRef.current?.focus()
	}, [renaming])

	async function rename(e: Event) {
		e.preventDefault()
		setBusy(true)
		setError("")
		try {
			await renameTeam(name.trim())
			setRenaming(false)
			onRenamed()
		} catch (err) {
			setError(errorMessage(err, "Rename failed"))
		} finally {
			setBusy(false)
		}
	}

	async function leave() {
		if (
			!window.confirm(`Leave ${team.name}? You'll need a new invite to rejoin.`)
		)
			return
		setBusy(true)
		setError("")
		try {
			await leaveTeam()
			window.location.assign("/")
		} catch (err) {
			setError(errorMessage(err, "Leaving failed"))
			setBusy(false)
		}
	}

	return (
		<header class="vstack gap-2">
			{renaming ? (
				<form
					class="d-flex flex-wrap align-items-center gap-2"
					onSubmit={rename}
				>
					<input
						ref={nameRef}
						class="form-control w-auto flex-grow-1"
						aria-label="Team name"
						required
						value={name}
						onInput={(e) => setName((e.target as HTMLInputElement).value)}
					/>
					<button
						type="submit"
						class="btn btn-primary"
						disabled={busy || !name.trim()}
					>
						<i class="bi bi-check-lg" />
						{busy ? "Saving…" : "Save"}
					</button>
					<button
						type="button"
						class="btn btn-outline-secondary"
						disabled={busy}
						onClick={() => {
							setRenaming(false)
							setError("")
						}}
					>
						<i class="bi bi-x-lg" />
						Cancel
					</button>
				</form>
			) : (
				<div class="d-flex flex-wrap align-items-center gap-2">
					<h1 class="h3 mb-0 text-break">{team.name}</h1>
					{editor && (
						<button
							type="button"
							class="btn btn-link small text-body-secondary"
							aria-label="Rename team"
							title="Rename team"
							onClick={() => {
								setName(team.name)
								setRenaming(true)
							}}
						>
							<i class="bi bi-pencil" />
						</button>
					)}
					<span class="flex-grow-1" />
					<button
						type="button"
						class="btn-outline-secondary small"
						onClick={onNewTeam}
					>
						<i class="bi bi-plus-lg" />
						New team
					</button>
					{canLeave && (
						<button
							type="button"
							class="btn-outline-danger small"
							disabled={busy}
							onClick={leave}
						>
							<i class="bi bi-box-arrow-right" />
							Leave team
						</button>
					)}
				</div>
			)}
			<p class="text-body-secondary small mb-0">
				{team.personal ? "Your personal team. " : ""}
				You're {editor ? "an editor" : "a viewer"} here.
				{editor
					? " Editors invite and manage members."
					: " Only editors invite and manage members."}
			</p>
			{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}
		</header>
	)
}

// The members table. An editor changes roles and removes members here, but
// not their own row (they leave instead) nor the personal team's owner.
function Members({
	detail,
	meId,
	editor,
	onChanged,
}: {
	detail: TeamDetail
	meId: number
	editor: boolean
	onChanged: () => void
}) {
	const [busy, setBusy] = useState<number | null>(null)
	const [error, setError] = useState("")

	async function act(userId: number, run: () => Promise<void>) {
		setBusy(userId)
		setError("")
		try {
			await run()
			onChanged()
		} catch (err) {
			setError(errorMessage(err, "The change failed"))
		} finally {
			setBusy(null)
		}
	}

	return (
		<section class="vstack gap-2">
			<h2 class="h5 mb-0">Members</h2>
			{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}
			<div class="table-responsive">
				<table class="table table-sm align-middle mb-0">
					<thead>
						<tr class="small text-body-secondary">
							<th scope="col">Email</th>
							<th scope="col">Role</th>
							<th scope="col" class="text-nowrap">
								Joined
							</th>
							{editor && <th scope="col" />}
						</tr>
					</thead>
					<tbody>
						{detail.members.map((m) => {
							const manageable = editor && !m.owner && m.userId !== meId
							return (
								<tr key={m.userId}>
									<td class="text-break">
										{m.email}
										{m.userId === meId && (
											<span class="badge bg-body-secondary ms-2">you</span>
										)}
										{m.owner && (
											<span class="badge bg-body-secondary ms-2">owner</span>
										)}
									</td>
									<td>
										{manageable ? (
											<select
												class="form-select w-auto"
												aria-label={`Role of ${m.email}`}
												value={m.role}
												disabled={busy !== null}
												onChange={(e) => {
													const role = (e.target as HTMLSelectElement)
														.value as TeamRole
													act(m.userId, () => setMemberRole(m.userId, role))
												}}
											>
												<option value="editor">Editor</option>
												<option value="viewer">Viewer</option>
											</select>
										) : (
											<span class="small">{roleLabel(m.role)}</span>
										)}
									</td>
									<td
										class="small text-body-secondary text-nowrap"
										title={formatDateTime(m.joinedAt)}
									>
										{relativeTime(m.joinedAt)}
									</td>
									{editor && (
										<td class="text-end">
											{manageable && (
												<button
													type="button"
													class="btn-outline-danger small"
													disabled={busy !== null}
													onClick={() => {
														if (
															!window.confirm(
																`Remove ${m.email} from ${detail.team.name}?`,
															)
														)
															return
														act(m.userId, () => removeMember(m.userId))
													}}
												>
													<i class="bi bi-person-dash" />
													{busy === m.userId ? "Removing…" : "Remove"}
												</button>
											)}
										</td>
									)}
								</tr>
							)
						})}
					</tbody>
				</table>
			</div>
		</section>
	)
}

// Pending invites, and for an editor the form that sends one.
function Invites({
	detail,
	editor,
	onChanged,
}: {
	detail: TeamDetail
	editor: boolean
	onChanged: () => void
}) {
	const [email, setEmail] = useState("")
	const [role, setRole] = useState<TeamRole>("editor")
	const [sending, setSending] = useState(false)
	const [sent, setSent] = useState("")
	const [revoking, setRevoking] = useState<number | null>(null)
	const [error, setError] = useState("")

	async function invite(e: Event) {
		e.preventDefault()
		setSending(true)
		setError("")
		setSent("")
		try {
			const inv = await inviteMember(email.trim(), role)
			setSent(inv.email)
			setEmail("")
			onChanged()
		} catch (err) {
			setError(errorMessage(err, "The invite failed"))
		} finally {
			setSending(false)
		}
	}

	async function revoke(id: number) {
		setRevoking(id)
		setError("")
		setSent("")
		try {
			await revokeInvite(id)
			onChanged()
		} catch (err) {
			setError(errorMessage(err, "Revoking failed"))
		} finally {
			setRevoking(null)
		}
	}

	const now = Date.now()
	return (
		<section class="vstack gap-2">
			<h2 class="h5 mb-0">Invites</h2>
			{editor && (
				<form
					class="d-flex flex-wrap align-items-center gap-2"
					onSubmit={invite}
				>
					<input
						type="email"
						class="form-control w-auto flex-grow-1"
						placeholder="name@example.com"
						aria-label="Email to invite"
						autocomplete="off"
						required
						value={email}
						onInput={(e) => setEmail((e.target as HTMLInputElement).value)}
					/>
					<select
						class="form-select w-auto"
						aria-label="Role"
						value={role}
						onChange={(e) =>
							setRole((e.target as HTMLSelectElement).value as TeamRole)
						}
					>
						<option value="editor">Editor</option>
						<option value="viewer">Viewer</option>
					</select>
					<button
						type="submit"
						class="btn btn-primary"
						disabled={sending || !email.trim()}
					>
						<i class="bi bi-envelope" />
						{sending ? "Sending…" : "Invite"}
					</button>
				</form>
			)}
			{sent && (
				<div class="alert alert-success py-2 mb-0 small" role="status">
					<i class="bi bi-check-circle" />
					Invite sent to {sent}.
				</div>
			)}
			{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}
			{detail.invites.length === 0 ? (
				<p class="small text-body-secondary mb-0">No pending invites.</p>
			) : (
				<div class="table-responsive">
					<table class="table table-sm align-middle mb-0">
						<thead>
							<tr class="small text-body-secondary">
								<th scope="col">Email</th>
								<th scope="col">Role</th>
								<th scope="col" class="text-nowrap">
									Invited by
								</th>
								<th scope="col">Expires</th>
								{editor && <th scope="col" />}
							</tr>
						</thead>
						<tbody>
							{detail.invites.map((inv) => {
								const expired = new Date(inv.expiresAt).getTime() <= now
								return (
									<tr key={inv.id}>
										<td class="text-break">{inv.email}</td>
										<td class="small">{roleLabel(inv.role)}</td>
										<td class="small text-body-secondary text-break">
											{inv.invitedBy ?? "—"}
										</td>
										<td
											class={`small text-nowrap ${expired ? "text-danger" : "text-body-secondary"}`}
											title={formatDateTime(inv.expiresAt)}
										>
											{expired ? "Expired" : relativeTime(inv.expiresAt)}
										</td>
										{editor && (
											<td class="text-end">
												<button
													type="button"
													class="btn-outline-secondary small"
													disabled={revoking !== null}
													onClick={() => revoke(inv.id)}
												>
													<i class="bi bi-x-lg" />
													{revoking === inv.id ? "Revoking…" : "Revoke"}
												</button>
											</td>
										)}
									</tr>
								)
							})}
						</tbody>
					</table>
				</div>
			)}
		</section>
	)
}

// Deleting a shared team: everything in it goes, so the dialog asks for the
// team's name typed out.
function DangerZone({ name }: { name: string }) {
	const [open, setOpen] = useState(false)
	return (
		<section class="vstack gap-2">
			<h2 class="h5 mb-0">Delete team</h2>
			<p class="small text-body-secondary mb-0">
				Deletes the team and everything in it, for every member. There is no
				undo.
			</p>
			<div>
				<button
					type="button"
					class="btn-outline-danger"
					onClick={() => setOpen(true)}
				>
					<i class="bi bi-trash3" />
					Delete team
				</button>
			</div>
			{open && <DeleteTeamModal name={name} onClose={() => setOpen(false)} />}
		</section>
	)
}

function DeleteTeamModal({
	name,
	onClose,
}: {
	name: string
	onClose: () => void
}) {
	const [typed, setTyped] = useState("")
	const [busy, setBusy] = useState(false)
	const [error, setError] = useState("")

	async function submit(e: Event) {
		e.preventDefault()
		setBusy(true)
		setError("")
		try {
			await deleteTeam(typed)
			window.location.assign("/")
		} catch (err) {
			setError(errorMessage(err, "Delete failed"))
			setBusy(false)
		}
	}

	return (
		<Modal title="Delete team" onClose={onClose}>
			<form class="vstack gap-3" onSubmit={submit}>
				<p class="mb-0">
					This deletes <strong>{name}</strong> and everything in it, for every
					member. Type the team's name to confirm.
				</p>
				<input
					class="form-control"
					aria-label="Team name"
					autocomplete="off"
					value={typed}
					onInput={(e) => setTyped((e.target as HTMLInputElement).value)}
				/>
				{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}
				<button
					type="submit"
					class="btn btn-danger align-self-start"
					disabled={busy || typed !== name}
				>
					<i class="bi bi-trash3" />
					{busy ? "Deleting…" : "Delete team"}
				</button>
			</form>
		</Modal>
	)
}

// NewTeamModal names and creates a shared team, with the user as its
// editor; the server switches to it, so the app reloads at `/`.
export function NewTeamModal({ onClose }: { onClose: () => void }) {
	const [name, setName] = useState("")
	const [busy, setBusy] = useState(false)
	const [error, setError] = useState("")

	async function submit(e: Event) {
		e.preventDefault()
		setBusy(true)
		setError("")
		try {
			await createTeam(name.trim())
			window.location.assign("/")
		} catch (err) {
			setError(errorMessage(err, "Creating the team failed"))
			setBusy(false)
		}
	}

	return (
		<Modal title="New team" onClose={onClose}>
			<form class="vstack gap-3" onSubmit={submit}>
				<div>
					<label class="form-label" for="new-team-name">
						Name
					</label>
					<input
						id="new-team-name"
						class="form-control"
						required
						value={name}
						onInput={(e) => setName((e.target as HTMLInputElement).value)}
					/>
					<div class="form-text">
						You'll be its editor, and can invite others once it exists.
					</div>
				</div>
				{error && <div class="alert alert-danger py-2 mb-0 small">{error}</div>}
				<button
					type="submit"
					class="btn btn-primary align-self-start"
					disabled={busy || !name.trim()}
				>
					<i class="bi bi-plus-lg" />
					{busy ? "Creating…" : "Create team"}
				</button>
			</form>
		</Modal>
	)
}

function roleLabel(role: TeamRole): string {
	return role === "editor" ? "Editor" : "Viewer"
}
