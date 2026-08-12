import { useEffect, useState } from "preact/hooks"
import type { Query, User } from "../types"
import { listQueries } from "./lib/api"
import { QueriesList } from "./QueriesList"
import { SiteFooter } from "./SiteFooter"

interface HomeProps {
	user: User
}

// Home is the signed-in landing page: a "DashQL" welcome heading, then the
// list of queries. `/queries` routes to the same list (aliased in App).
export function Home({ user }: HomeProps) {
	const [queries, setQueries] = useState<Query[]>([])
	const [loaded, setLoaded] = useState(false)
	const [error, setError] = useState("")

	useEffect(() => {
		let cancelled = false
		listQueries()
			.then((qs) => {
				if (cancelled) return
				setQueries(qs)
				setLoaded(true)
			})
			.catch((err: unknown) => {
				if (cancelled) return
				setError(err instanceof Error ? err.message : "Failed to load queries")
			})
		return () => {
			cancelled = true
		}
	}, [])

	return (
		<div class="h-100 overflow-auto">
			<div class="container py-5 vstack gap-4" style={{ maxWidth: "40rem" }}>
				<div class="vstack gap-1">
					<h1 class="h2 mb-0">DashQL</h1>
					<p class="text-body-secondary mb-0">
						Welcome back,{" "}
						<span class="text-primary">{user.email.split("@")[0]}</span>.
					</p>
				</div>

				<section class="vstack gap-2">
					<header class="d-flex flex-wrap align-items-center gap-2">
						<h2 class="h5 mb-0 flex-grow-1">Queries</h2>
						<a class="btn btn-primary btn-sm" href="/queries/new">
							New query
						</a>
					</header>
					{error ? (
						<div class="alert alert-danger py-2 mb-0 small">{error}</div>
					) : (
						<QueriesList queries={queries} loaded={loaded} />
					)}
				</section>

				<SiteFooter />
			</div>
		</div>
	)
}
