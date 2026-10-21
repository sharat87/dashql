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
	wide,
	children,
}: {
	signedIn: boolean
	// The landing page's wider column; the policy pages read better narrow.
	wide?: boolean
	children: ComponentChildren
}) {
	return (
		<div class="h-100 overflow-auto bg-body d-flex flex-column">
			<div
				class="container py-4 vstack gap-4"
				style={{ maxWidth: wide ? "52rem" : "44rem" }}
			>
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
		<PublicShell signedIn={false} wide>
			<div class="landing vstack mt-3">
				<header class="vstack gap-4">
					<h1 class="landing-title">
						Dashboards and scheduled jobs over{" "}
						<span class="landing-accent">your data</span>.
					</h1>
					<p class="landing-lead">
						Your Postgres, the APIs you use, or both. Describe what you want and
						the agent writes it in SQL and JavaScript, checks that it runs, and
						asks before it changes your data.
					</p>
					<div class="d-flex flex-wrap gap-2">
						<a role="button" class="btn btn-primary landing-cta" href="/signup">
							<i class="bi bi-person-plus" />
							Sign up
						</a>
					</div>
				</header>

				{/* The agent building a dashboard from one request, sped up through
				    the wait: silent, looping, and the finished dashboard as the
				    still until it plays. Recorded in the marketing workspace
				    (marketing/README.md says how). */}
				<div class="landing-frame">
					<div class="landing-frame-bar" aria-hidden="true">
						<span />
						<span />
						<span />
					</div>
					<video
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
				</div>

				{builds.map((b) => (
					<section key={b.kind} class="vstack gap-3">
						<h2 class="landing-heading">
							<span class="landing-badge">
								<i class={`bi ${b.icon}`} />
							</span>
							{b.title}
						</h2>
						<p class="landing-lead">{b.what}</p>
						<ul class="list-unstyled vstack gap-3 mb-0">
							{landingExamples
								.filter((e) => e.kind === b.kind)
								.map((e) => (
									<li key={e.text} class="landing-prompt">
										{e.text}
									</li>
								))}
						</ul>
					</section>
				))}

				<section class="vstack gap-3 align-items-start">
					<h2 class="landing-heading">Ask for yours.</h2>
					<a role="button" class="btn btn-primary landing-cta" href="/signup">
						<i class="bi bi-person-plus" />
						Sign up
					</a>
					<p class="small text-body-secondary mb-0">
						To use a database, DashQL connects to it over the internet, so it
						has to accept connections from DashQL. Read how it handles your data
						in <a href="/security">Security</a> and{" "}
						<a href="/privacy">Privacy</a>.
					</p>
				</section>
			</div>
		</PublicShell>
	)
}

// The three things DashQL builds, each with what it is in a sentence; the
// landing page lists each one's example requests (lib/examples.ts) under it.
const builds: {
	kind: ExampleKind
	icon: string
	title: string
	what: string
}[] = [
	{
		kind: "dashboard",
		icon: "bi-table",
		title: "Dashboards",
		what: "Tables from a SQL query or from any API, with notes in between. Sort, filter, export to CSV, and act on rows with a click. Readable on a phone.",
	},
	{
		kind: "script",
		icon: "bi-clock-history",
		title: "Scheduled scripts",
		what: "JavaScript that runs on a schedule or when an email arrives, with your databases and API keys at hand. A failed run emails you.",
	},
	{
		kind: "api",
		icon: "bi-plug",
		title: "Endpoints",
		what: "One SQL statement on your Postgres becomes an HTTP endpoint with its own key. No backend to deploy.",
	},
]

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
