import type { ComponentChildren } from "preact"
import { LEGAL_UPDATED, PRIVACY, SECURITY, TERMS } from "./legal"
import { type ExampleKind, landingExamples } from "./lib/examples"
import { usePageTitle } from "./lib/title"
import { Markdown } from "./Markdown"
import { SiteFooter } from "./SiteFooter"

// The pages anyone can read, signed in or not: the landing page a signed-out
// visitor gets at `/`, and the three policy pages. They share one chrome — a
// top bar with the wordmark and the way in, a narrow column, the footer —
// and render outside the app shell.

const LEGAL_PAGES: Record<string, { title: string; text: string }> = {
	"/privacy": { title: "Privacy Policy", text: PRIVACY },
	"/terms": { title: "Terms of Service", text: TERMS },
	"/security": { title: "Security", text: SECURITY },
}

export function isLegalPath(path: string): boolean {
	return path in LEGAL_PAGES
}

function PublicShell({
	signedIn,
	children,
}: {
	signedIn: boolean
	children: ComponentChildren
}) {
	return (
		<div class="h-100 overflow-auto bg-body d-flex flex-column">
			<div class="container py-4 vstack gap-4" style={{ maxWidth: "44rem" }}>
				<nav class="d-flex flex-wrap align-items-center gap-2">
					<a
						href="/"
						class="d-flex align-items-center gap-2 text-decoration-none text-body"
					>
						<img src="/static/brand/logo.svg" alt="" width="26" height="26" />
						<span class="h5 mb-0 fw-bold">DashQL</span>
					</a>
					<span class="flex-grow-1" />
					{signedIn ? (
						<a role="button" class="btn small btn-primary" href="/">
							<i class="bi bi-arrow-right" />
							Open DashQL
						</a>
					) : (
						<>
							<a
								role="button"
								class="btn small btn-outline-secondary"
								href="/login"
							>
								<i class="bi bi-box-arrow-in-right" />
								Log in
							</a>
							<a role="button" class="btn small btn-primary" href="/signup">
								<i class="bi bi-person-plus" />
								Sign up
							</a>
						</>
					)}
				</nav>
				{children}
				<SiteFooter />
			</div>
		</div>
	)
}

// What a signed-out visitor sees at `/`: what DashQL is, in as few words as
// will do, and the way in.
export function LandingPage() {
	usePageTitle("Dashboards and scheduled jobs over your data")
	return (
		<PublicShell signedIn={false}>
			<header class="vstack gap-3">
				<h1 class="h3 mb-0 fw-bold">
					Dashboards and scheduled jobs over your data.
				</h1>
				<p class="text-body-secondary mb-0">
					Your Postgres, the APIs you use, or both. Write them in SQL and
					JavaScript, or describe what you want and the agent builds it.
				</p>
				<div class="d-flex flex-wrap gap-2">
					<a role="button" class="btn btn-primary" href="/signup">
						<i class="bi bi-person-plus" />
						Sign up
					</a>
				</div>
			</header>

			{/* The agent building a dashboard from one request, sped up through
			    the wait: silent, looping, and the finished dashboard as the
			    still until it plays. Recorded in the marketing workspace
			    (marketing/README.md says how). */}
			<video
				class="w-100 h-auto border rounded"
				src="/static/landing/agent-demo.mp4"
				poster="/static/landing/agent-demo.jpg"
				width={1280}
				height={800}
				autoplay
				muted
				loop
				playsInline
				aria-label="Typing a request for a dashboard of GitHub repos, and the agent building it"
			/>

			<section class="vstack gap-2">
				<h2 class="h6 mb-0 fw-semibold">Things you can ask for</h2>
				<ul class="list-unstyled vstack gap-2 mb-0">
					{landingExamples.map((e) => (
						<li key={e.text} class="d-flex gap-2">
							<i class={`bi ${exampleIcon[e.kind]} text-primary`} />
							<span>“{e.text}”</span>
						</li>
					))}
				</ul>
			</section>

			<section class="vstack gap-3">
				<Feature icon="bi-table" title="Dashboards">
					Tables from a SQL query, or from whatever your code fetches, with
					notes in between. Filters, sorting, CSV export, and edit, delete and
					one-click actions on database rows. Readable on a phone.
				</Feature>
				<Feature icon="bi-clock-history" title="Scripts">
					JavaScript on a schedule or triggered by an email, with{" "}
					<code>fetch</code>, your databases, and your API keys or Dropbox and
					Google accounts at hand. A failed run emails you.
				</Feature>
				<Feature icon="bi-plug" title="APIs">
					One SQL statement on your Postgres becomes an endpoint with its own
					key, for your apps to read and write through. No backend to deploy.
				</Feature>
				<Feature icon="bi-stars" title="The agent">
					Describe what you want. It writes the SQL or the code, checks that it
					runs and fixes what breaks. It asks before it changes data, runs a
					script or deletes anything.
				</Feature>
			</section>

			<p class="small text-body-secondary mb-0">
				To use a database, DashQL connects to it over the internet, so it has to
				accept connections from DashQL. Read how it handles your data in{" "}
				<a href="/security">Security</a> and <a href="/privacy">Privacy</a>.
			</p>
		</PublicShell>
	)
}

// The icon an example wears: what it builds, as the features below name it.
const exampleIcon: Record<ExampleKind, string> = {
	dashboard: "bi-table",
	script: "bi-clock-history",
	api: "bi-plug",
}

function Feature({
	icon,
	title,
	children,
}: {
	icon: string
	title: string
	children: ComponentChildren
}) {
	return (
		<div class="d-flex gap-3">
			<i class={`bi ${icon} fs-4 text-primary`} />
			<div class="vstack gap-1">
				<h2 class="h6 mb-0 fw-semibold">{title}</h2>
				<p class="mb-0 text-body-secondary">{children}</p>
			</div>
		</div>
	)
}

// /privacy, /terms and /security.
export function LegalPage({
	path,
	signedIn,
}: {
	path: string
	signedIn: boolean
}) {
	const page = LEGAL_PAGES[path]
	usePageTitle(page.title)
	return (
		<PublicShell signedIn={signedIn}>
			<article class="vstack gap-2">
				<h1 class="h3 mb-0">{page.title}</h1>
				<p class="small text-body-secondary mb-0">Updated {LEGAL_UPDATED}</p>
				<Markdown text={page.text} class="markdown-doc" />
			</article>
		</PublicShell>
	)
}
