# AGENTS.md

Operating principles for working in this repo. Read this every session. The
owner has built software this way for 20+ years; follow it, don't fight it.

## Build & run

- Backend: Go standard `net/http` + `pgx/v5`. No framework, no ORM.
- Frontend: Preact + TS/TSX, esbuild. Hand-rolled routing. Styling is a
  hand-rolled `frontend/styles.sass` with Bootstrap-flavoured utility class
  names — Bootstrap itself is NOT a dependency (only `bootstrap-icons` is), so
  a utility only exists if `styles.sass` defines it; grep before using one.
- Run: `make dev` (installs frontend deps, builds dist, sources `.env`, starts
  server via `scripts/serve.sh` in a tmux window on port `7050`).
- Frontend isn't rebuilt in a watch loop by `make dev` (build.mjs is invoked
  once). Edit `frontend/`, rerun `node build.mjs`, then reload.
- `go build ./...`, `go vet ./...`, `gofmt -w .`, `biome format` all must pass.

## Databases & migrations

- All schema + seed changes go through numbered, embedded SQL migrations
  (`migrations/*.sql`) run automatically at startup, tracked in
  `migration_log`. Never `CREATE TABLE` from Go; never hand-`INSERT`/`UPDATE`
  a running instance.
- `migration_log` and the `update_updated_at()` trigger are created in
  `001_init.sql`. Each table that needs it gets its own `updated_at` trigger.
- The DB owns `updated_at` via trigger. Go code never sets it.
- `filename.sql` (not a numbered prefix) is the convention.

## Auth

- In-house: email + password (bcrypt, minimum 4 characters — the one rule,
  in `hashPassword`), session cookie renewed per request. The `sessions`
  row stores only the sha256 of the cookie token (`token_hash`, like
  `email_tokens`) — the plaintext exists nowhere but the browser. API keys
  are the deliberate exception: `apis.api_key` holds the key as issued
  (migration 024) so an endpoint's page can show it at any time, which means
  a reader of that table holds working keys. The cookie is `HttpOnly`,
  `SameSite=Lax`, and `Secure` whenever `BASE_URL` is https (or the request
  itself was).
- Hardening that applies to every request lives in one file,
  `internal/server/hardening.go`, wired at the top of `ServeHTTP`: security
  headers (CSP locked to self + Google Fonts, `frame-ancestors 'none'`,
  `nosniff`, `Referrer-Policy`, HSTS when `BASE_URL` is https), a 4 MiB
  request-body cap on `/api/*`, and a same-origin check (`Origin` /
  `Sec-Fetch-Site`) on every state-changing `/api/*` call except the
  key-authed `/api/q/*`. Adding an external asset host means editing the
  CSP there.
- Rate limits (`internal/server/ratelimit.go`, in-memory fixed windows):
  login 20/min per IP, forgot 30/hour per IP and 5/hour per email,
  resend-verification 5/hour per user. IP means `RemoteAddr` — behind a
  proxy that is one address for everyone, on purpose (`X-Forwarded-For` is
  client-controlled). Over the limit is a `429`.
- Signup allowlist: only `shrikantsharat.k@gmail.com` can sign up, enforced in
  `internal/server/allowlist.go` — the ONE obvious place to relax it. Removing
  that restriction is a one-line change.
- Email verification: a new signup gets a session immediately but is gated —
  while `users.email_verified_at` is NULL, every `/api/*` call except
  `me`/`logout`/`resend-verification` returns `403 {"error":"email not
  verified"}` (see the allow-list next to `isPublicPath` in `server.go`), and
  the client shows only a "check your inbox" page. Accounts that existed
  before migration 020 are grandfathered as verified. In `-tags dev` builds
  `dev@dashql.local` is created already-verified (no mail can reach a
  `.local` address) — see `allowlist_dev.go`. Its password on this machine is
  `devdevdev`; log in with it to drive the local instance in a browser.
- Forgot-password: `/forgot` emails a one-shot link to `/reset?token=`.
  Consuming it sets the password, marks the email verified, and deletes
  every other session for that user.
- Both flows share `email_tokens` (sha256 of the token, a `purpose`, an
  expiry: verify 24h, reset 1h; one live token per user+purpose) in
  `internal/server/email_tokens.go`. Mail goes out through Resend's HTTP API
  in `internal/server/email.go` — plain text, no SDK. A send failure is a
  500, never swallowed. Link URLs are built from `BASE_URL`, never from the
  request's `Host` header — `/forgot` is public, so a request-derived origin
  would let anyone mail the owner a reset link pointing at their own domain.

## API contract

- `/api/*` returns JSON. Auth'd endpoints return `401` when signed out; the
  client bounces to `/login`.
- `POST /api/q/{name}` (public write API) authenticates by Bearer key
  first — the api row is looked up by the key, then the name is
  compared — so a missing/wrong key is `401` for every name (no
  enumeration) and only a valid key can get a `404` for a wrong name.
- The production static handler (`staticfs_prod.go`) serves files only: no
  directory listings, no `.map` source maps.
- `GET /api/auth/me` is safe signed-out (returns 401 → client treats as null).
- Endpoints:
  - `POST /api/auth/signup` `{email, password}`
  - `POST /api/auth/login` `{email, password}`
  - `POST /api/auth/logout`
  - `GET /api/auth/me` → `{user: {id, email, emailVerified}}`
  - `POST /api/auth/change-password` `{currentPassword, newPassword}`
  - `POST /api/auth/verify` `{token}` (public; no session created)
  - `POST /api/auth/resend-verification` (session, unverified allowed)
  - `POST /api/auth/forgot` `{email}` (public; always `{ok:true}`)
  - `POST /api/auth/reset` `{token, password}` → `{user}` (public; logs in)
  - `GET /api/health`
  - Scripts: `GET|POST /api/scripts`, `GET|PUT|DELETE /api/scripts/{id}`,
    `POST /api/scripts/{id}/run` (background; poll `GET /api/scripts/{id}/runs`),
    `POST /api/scripts/test` `{code}` (synchronous, unsaved code),
    `POST /api/scripts/agent/chat` (coding agent; same protocol as
    `/api/agent/chat`), `GET|PUT /api/scripts/{id}/chat`.
  - APIs: `GET|POST /api/apis`, `GET|PUT|DELETE /api/apis/{id}`,
    `POST /api/apis/{id}/regenerate-key`,
    `POST /api/apis/agent/chat` (same protocol as `/api/agent/chat`),
    `GET|PUT /api/apis/{id}/chat`.
  - Dashboards: `GET|POST /api/dashboards`, `GET|PUT|DELETE /api/dashboards/{id}`
    (the single response carries `widgets`, the evaluated layout),
    `POST /api/dashboards/{id}/run` `{widget?, params?, sort?, limit?, offset?}`
    (one table per call, by index into `widgets`; paged, read-only),
    `POST /api/dashboards/preview` (same plus `code`, `values`; unsaved code),
    `POST /api/dashboards/layout` `{code, params}` → `{widgets, params}`
    (evaluates only, touches no database), `POST /api/agent/chat` (the
    dashboard agent), `GET|PUT /api/dashboards/{id}/chat`. A dashboard's
    JSON carries no database id — `databases` lists the titles its code
    names.
  - Databases: `GET|POST /api/databases`, `GET|PUT|DELETE /api/databases/{id}`,
    `POST /api/databases/schema` (DDL dump: tables with constraints, indexes
    and triggers, then trigger functions — `kind` is `table` or `function`),
    `POST /api/databases/agent/chat` `{messages, databaseId, approvals?}`
    (same protocol; no form), `GET|PUT /api/databases/{id}/chat`.
  - The global agent's threads: `GET /api/agent/threads`,
    `GET|DELETE /api/agent/threads/{id}` (the GET carries `messages`,
    `pendingQueries` and `labels`, a human label per tool call id),
    `POST /api/agent/threads/chat` `{threadId?, message?, approvals?,
    clientTimezone?}` — exactly one of `message` (a new turn; no `threadId`
    creates the thread, titled from the message) and `approvals` (resumes
    a paused turn). Unlike every other chat endpoint the server owns the
    transcript and the response is a stream of newline-delimited JSON
    events: `thread` first, then `thinking` / `tool` (`text` is the label)
    as the turn progresses, and `done` (transcript, `awaitingApproval`,
    `pendingQueries`, `labels`) or `error` last. A turn runs detached from
    the request (10 min cap) and is serialised per thread (a second message
    while one runs is a `409`).

## Dashboards (JavaScript that describes widgets)

- A dashboard's `code` defines `function main()` (async allowed) returning
  its widgets — one, or an array rendered top to bottom. Three kinds: a
  table the server runs, ``sqlToTable(db`Title`, sql)`` →
  `{type:"table", db, sql}`; rows the code computed itself,
  `rowsToTable(rows)` → `{type:"data", columns, rows}` (array of plain
  objects, capped at 1000 — for HTTP APIs and JS post-processing); and a
  block of markdown, `markdown(text)` → `{type:"markdown", text}`
  (headings, notes; rendered client-side by the same sanitised `Markdown`
  component the chat uses). The code runs in the scripts' jsrun sandbox
  (`internal/server/dashboard_runtime.go`) — `fetch`, `sleep`, `console`,
  and ``db`Title` `` with `.query` only, on a read-only session
  (`dashboardDBProvider`); the whole evaluation is capped at 30s
  (`dashboardEvalLimits`) and happens on every view, on save, and when the
  agent verifies an edit — so dashboard code must stay fast. SQL tables are
  still executed by Go afterwards: one table per `/run` call (`widget`
  index), read-only, `$name` params, server-side sort/paging, the 100-row
  cap — each `/run` re-evaluates the code, so a mixed fetch+SQL dashboard
  repeats its fetches per table. Params are the union of every table's
  `$names`, one shared input per name; a name two tables type differently
  fails the save. There is no `database_id` column (dropped in migration
  027); `dashboard_databases` mirrors `script_databases` — synced from the
  code on every save, and it drives the databases page's count, the delete
  guard, and the rename rewrite (`renameDatabaseInCode` covers scripts and
  dashboards).
- Saving verifies: the code must evaluate, every table's ``db`Title` `` must
  resolve (400 otherwise, user-scoped so another user's title is just
  unknown), and every table's SQL must Parse against its database. The
  dashboard agent applies the same verification to every edit, sees every
  database's schema under `# DATABASES` each turn, and its `execute_sql`
  takes the database title.
- The view page is a fixed header + shared param form with one scrolling
  pane of widgets beneath; each SQL table runs, sorts and pages on its own,
  and data/markdown widgets render straight from the evaluated layout. The
  edit page's preview is agent-first: it lays out via
  `/api/dashboards/layout` when the Preview tab is active and the code has
  changed (an agent commit, a tab switch) — never debounced on keystrokes,
  since typing code by hand is not a primary channel.

## Scripts (scheduled JavaScript)

- `internal/jsrun` runs user JS in goja. goja has no host access of its own;
  the sandbox is exactly the globals installed there (`console`, `fetch`,
  `sleep`, `btoa`/`atob`, `db`) — nothing else, and no filesystem ever. Every
  run is bounded (wall-clock timeout, response size, log size).
- A script reaches the owner's configured databases with the template tag
  ``db`Title` `` — read-write, by title only, never credentials; `query` gives
  rows as plain objects, `exec` a row count, and both are bounded (30s per
  statement, 10000 rows per query). The title must be a literal: the server
  scans the source for the tag (`codeDatabaseRefs`) to keep `script_databases`
  in sync, which drives the databases page's script count, the delete guard,
  and the rewrite of the tag when a database is renamed. jsrun stays
  driver-free — the provider lives in `internal/server/script_db.go`.
- The scheduler (`internal/server/scheduler.go`) is a 20s poll over
  `scripts.next_run_at`, claimed with `FOR UPDATE SKIP LOCKED`. Cron is
  5-field (robfig/cron parser), ALWAYS UTC — no per-script zone. Users
  don't write cron; the agent does, converting "7pm my time" using the
  browser's zone sent each turn as `clientTimezone`. Reads return
  `nextRuns` (next 3 fire times), which the UI shows in local time.
- Only the last 20 runs per script are kept.
- Every agent sees a database's schema the same way
  (`internal/server/schema_context.go`): a compact index in its ephemeral
  context each turn — one line per table with column names and `col→table`
  foreign keys, names only above 300 tables — and one tool,
  `get_table_schema(tables[])` (plus `database` title for the dashboard and
  script agents), returning the full DDL of the named tables. Nothing dumps
  every table's DDL into a prompt; the human Schema pane
  (`POST /api/databases/schema`) is the only full dump.
- The agent loop (`internal/server/agent_loop.go`) is generic over an
  `agentTarget`; dashboards, scripts, APIs, databases and the global agent
  each implement it (prompt, tools, how a tool applies, what "verify"
  means). `needsApproval(tool)` names the consent-gated tools; they never
  run without an approval on a resume request. `runAgentTurn` runs one
  turn and reports progress (an LLM call in flight, a tool about to run —
  labelled by the target's optional `describeCall`) to a callback; the
  per-entity handlers wrap it into one JSON response, the global agent
  streams it. Client side, `lib/useAgentChat.ts` owns the turn/approval
  state for the per-entity agents; `AgentPage.tsx` owns it for threads.
- The global agent (`internal/server/global_agent.go`, threads in
  `threads.go`, the Agents page `frontend/components/AgentPage.tsx`) is one
  assistant for the whole workspace, with the per-entity agents' knowledge
  folded into one prompt and tools that work on ids: `get_*` reads, `create_*`
  / `update_*` / `replace_in_code(kind, id)` edits that go through the same
  verify-then-persist functions the forms use (`verifyDashboardCode`,
  `jsrun.Check` + schedule validation, prepared API SQL), `get_table_schema`
  by database title, and the consent-gated `execute_sql` (any SQL, one
  transaction, like the database agent), `run_script` and `delete_*`.
  There is no form and nothing the loop persists: every tool persists its
  own effect. Its ephemeral context is the workspace catalog — every
  database with its schema index, then one line per dashboard, script and
  API with its id — so listing questions need no tool. Database
  connections are not created or edited by it (credentials stay on the
  Databases page). The per-entity agents are slated for retirement in its
  favour.
- The API agent (`internal/server/api_agent.go`) is the dashboard agent
  pointed at a write statement: an edit is verified by preparing it (the
  same Parse that create/update use — it writes nothing), and the only tool
  that executes anything is the read-only `execute_sql`, so the endpoint's
  own INSERT/UPDATE/DELETE is never run to "try it". It is also the one
  agent that never creates its row: creating an API mints the one-time key
  the user must see, so in create mode it fills the form in and the user's
  own submit creates the endpoint.
- The database agent (`internal/server/database_agent.go`, on a saved
  database's edit page only) edits no row at all: its one tool is the
  consent-gated `execute_sql`, which here runs ANY SQL — DDL included — but
  only the exact text the user approved, one transaction per call (several
  statements allowed, all-or-nothing, 60s). The live schema index rides
  along every turn, so a change is visible the turn after it runs;
  `get_table_schema` gives a table's full DDL. Transcripts live in
  `llm_messages.database_id`.

## Environment

- Minimal env vars. `.env` holds `DB_URL`, `DEEPINFRA_API_KEY` + `AGENT_MODEL`
  (agent chat: the key and the model id every agent uses),
  `RESEND_API_KEY` + `RESEND_FROM` (verification and reset mail), and
  `BASE_URL` (the public origin, used for emailed links). All six are
  required at boot — the server refuses to start without them, and also
  refuses a `BASE_URL` that isn't an absolute http(s) origin or a
  `RESEND_FROM` that isn't a parseable address. The API keys are
  presence-checked only (validating them means calling the provider), as is
  `AGENT_MODEL` — there is no default model and no fallback. `PORT`
  overrides the listen port (default `7050`). Every new env var needs
  explicit approval.
- No dotenv library — shell sources `.env` before startup.

## UI / engineering principles (the part that matters)

- **Desktop is the primary target.** Authoring — writing SQL, editing
  scripts, configuring databases, working with the agent — happens on a
  desktop. Design those surfaces for a wide screen and a mouse.
- **Phone is secondary but must not be broken.** It is expected to be used
  for *viewing*: dashboards, script run histories, checking whether a job
  ran. Those pages need to work well at 375px; form/editor pages need to
  be usable there, not polished.
- Never size anything with `vh` — use `dvh` for the app shell and `h-100`
  inside it. `100vh` on a phone is the viewport with chrome retracted.
- Things that share a screen shrink for each other (`flex: 0 1 auto` +
  `max-height: 100%`) instead of each claiming a slice of the viewport.
- Custom `:hover` styling needs a reset in a `@media (hover: none)` block
  (see `frontend/styles.sass`) so it doesn't stick on touch.
- Check the 375px width before shipping a bar/row of controls on a view
  page.
- Prefer Bootstrap utility classes inline; avoid custom CSS classes unless
  utilities can't express the layout.
- No hardcoded light-theme classes (`bg-white`, `text-dark`) — use adaptive
  ones (`bg-body`, `bg-body-secondary`).
- Don't use Bootstrap grid rows/columns (`.row`, `.col-*`, `g-*`) to lay out a
  page — they force fixed width fractions at hard breakpoints. Use
  `d-flex flex-wrap gap-*`. Reach for `.row`/`.col` only when flex genuinely
  can't.
- Any element that navigates to another page must be an `<a href>`, never a
  `<button onClick={navigate(...)}>`. A `<button>` is only for in-page actions.
  A button-styled link is `<a role="button" class="btn-*">` — plain `a.btn`
  gets none of the button styling (the sass keys off `role="button"`).
- Every button carries a `bootstrap-icons` glyph before its label
  (`<i class="bi bi-check-lg" />` then the text; the button's own `gap`
  spaces them, so no `me-*`). That includes button-styled links. Tabs and the
  modal close button are the exceptions — a tab is not a button, and
  `.btn-close` is already a glyph.
- List pages (Databases, Dashboards, Scripts, APIs) run the full width of the
  content area (`container px-4 py-4`, no `maxWidth`), like a dashboard's
  results table. Forms and detail pages stay in a narrow column.
- When a form is opened, focus its first input once it's ready (not while the
  edit-mode loading gate is up). Wire a ref on the first field and focus it in
  a `useEffect` gated on `!loading`; see `DatabaseForm` / `QueryForm`.
- No switch/toggle widgets. For binary settings use radio buttons with concise
  help text, or plain checkboxes.
- No Bootstrap cards (`.card`, `card-body`). Use document-style section
  headers with content beneath.
- The primary interaction surface must never scroll where the controls are.

## General

- Single, obvious, light. If it isn't providing value today, it shouldn't exist.
- Fail early and loudly. Validate prerequisites. No hidden fallbacks, no
  silently swallowed errors — propagate or fail.
- The path for the `<a href>` approach is wired globally in `App.tsx`
  (global same-origin click interceptor + pushState routing).
- Always commit your work. Don't ask. Please never leave the working copy dirty
  when ending your turn. If there's a follow-up correction from the user, you
  can always amend that commit. But unless explicitly clearly requested, always
  commit.
