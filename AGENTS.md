# AGENTS.md

Operating principles for working in this repo. Read this every session. The
owner has built software this way for 20+ years; follow it, don't fight it.

## Keeping the docs true

`AGENTS.md` and `README.md` are the two documents this repo relies on:
`AGENTS.md` is what you are told to read every session, and `README.md` is
how a person learns what the product is. Both are load-bearing, so **a change
that makes either one wrong is not finished until that file is fixed in the
same commit.** Never leave it for later — later means a confidently wrong doc,
which is worse than a missing one, and worse still here because the agent
reads these files to decide what to do.

Update the docs when a change touches any of:

- **An entity or its authoring model** — what a dashboard, script, API or
  database *is*, what its code returns, how it is verified on save.
- **The sandbox surface** — a global added to or removed from `internal/jsrun`
  (the "exactly these globals, nothing else" claim is a promise, and a stale
  list silently breaks it), or a change to the limits.
- **A trigger** — a new way something runs (schedule, manual, email, webhook).
- **An environment variable** — the count and the list in *Environment*, the
  README's env table, and the Dockerfile run example all have to agree.
- **Auth, hardening, or a stored secret** — especially anything that changes
  whether a secret is hashed or stored as itself, which is the kind of trade
  that must stay written down where it can be argued with.
- **The API contract** — a new endpoint, a changed shape, a changed status.
- **What is stored, kept or sent to a third party** — the public policy
  pages (`frontend/components/legal.ts`) promise it to users.
- **A retired feature.** This is the one that rots hardest: deleting the code
  is only half of it. Grep both files for the feature's name, its tables, and
  its columns, and remove what no longer exists.

Two habits that keep this cheap:

- When a migration reverses an earlier decision (024 un-hashed the API keys,
  025 made dashboards JavaScript, 027 dropped `dashboards.database_id`, 032
  retired the per-entity agents), the docs describing the old decision are
  now wrong *by construction*. Fix them as part of writing the migration.
- Prefer claims that stay true — point at the file that owns a rule rather
  than restating it — but keep the specific numbers (8 env vars, 20 runs,
  1000 rows, 30s) precise. A number is checkable, which is exactly why it
  must be right.

Doc-only drift is worth a commit of its own; don't bundle it into unrelated
work.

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
- `build.mjs` empties `frontend/dist` and builds it from scratch. The script
  and stylesheet are named by a hash of their contents (`main-<hash>.js`,
  `styles-<hash>.css`), and `frontend/index.html` names them as
  `/static/main.js` and `/static/styles.css`, which the build rewrites (a
  missing reference fails it). The server caches the hashed names for a
  year, `immutable` (`hashedAsset`, `server.go`), and sends everything else
  under `/static/`, and the page itself, `no-cache`. That is why a new asset
  with a fixed name revalidates instead of going stale.
- `go build ./...`, `go vet ./...`, `gofmt -w .`, `biome format` all must pass.

## Databases & migrations

- All schema + seed changes go through numbered, embedded SQL migrations
  (`migrations/*.sql`) run automatically at startup, tracked in
  `migration_log`. Never `CREATE TABLE` from Go; never hand-`INSERT`/`UPDATE`
  a running instance.
- `migration_log` and the `update_updated_at()` trigger are created in
  `001_init.sql`. Each table gets its own `{table}_updated_at` trigger.
- The DB owns `updated_at` via trigger. Go code never sets it.
- **Every table has `created_at` and `updated_at`, and `updated_at` is set by
  a trigger function. No exceptions, and never drop them** — not even when
  nothing reads them today (migration 042 brought the ten tables that had
  skipped this into line). A new table gets both columns
  and its own trigger in the migration that creates it. Hiding a column from
  the API is fine; removing it from the schema is not.
- `filename.sql` (not a numbered prefix) is the convention.

## Auth

- In-house: email + password (bcrypt, minimum 4 characters — the one rule,
  in `hashPassword`), session cookie renewed per request. The `sessions`
  row stores only the sha256 of the cookie token (`token_hash`, like
  `email_tokens`) — the plaintext exists nowhere but the browser. API keys
  are the deliberate exception: `apis.api_key` holds the key as issued
  (migration 024) so an endpoint's page can show it at any time, which means
  a reader of that table holds working keys. The credentials the server
  has to present cannot be hashed, so they are encrypted at rest instead
  (`internal/server/secretbox.go`, AES-256-GCM under `SECRETS_KEY`):
  `databases.password`, `connections.secret` and `connections.access_token`.
  A stored value is `v1:` + base64(nonce ‖ ciphertext), the empty string
  included; `openSecret` refuses anything else rather than read it as
  plaintext, and `SealStoredSecrets` seals what an older build left plain,
  at every boot. It guards a read of the database or a backup, not a
  compromised server (which holds the key). There is no key rotation:
  losing or changing the key loses every stored credential. The cookie is
  `HttpOnly`,
  `SameSite=Lax`, and `Secure` whenever `BASE_URL` is https (or the request
  itself was).
- Hardening that applies to every request lives in one file,
  `internal/server/hardening.go`, wired at the top of `ServeHTTP`: security
  headers (CSP locked to self + Google Fonts, `frame-ancestors 'none'`,
  `nosniff`, `Referrer-Policy`, HSTS when `BASE_URL` is https), a 4 MiB
  request-body cap on `/api/*`, and a same-origin check (`Origin` /
  `Sec-Fetch-Site`) on every state-changing `/api/*` call except the two
  that are never cookie-authorized: the key-authed `/api/q/*` and the
  Svix-signed `/api/inbound/*`. Adding an external asset host means editing
  the CSP there.
- Rate limits (`internal/server/ratelimit.go`, in-memory fixed windows):
  login 20/min per IP, signup 30/hour per IP, forgot 30/hour per IP and
  5/hour per email,
  resend-verification 5/hour per user, team invites 20/hour per inviting
  user, change-password 10/hour per user
  (it checks the current password, so a stolen cookie must not make it an
  unthrottled oracle). IP means the first
  `X-Forwarded-For` entry when it is an IP, else `RemoteAddr` (`clientIP`).
  Production sits behind Railway's edge, which drops a client's own
  `X-Forwarded-For` and writes the real address first. Without that
  proxy, `RemoteAddr` would be the proxy for everyone. The trust is in the
  edge: a server reached directly lets a client choose its own key with the
  header. Over the limit is a `429`.
- Signup is open to any email address. What keeps an account out until it is
  real is verification, below.
- **Teams own everything** (migration 047). Databases, dashboards, APIs,
  scripts, connections and agent threads carry `team_id`, never `user_id`;
  a user reaches them through `team_members` (`role` is `editor` or
  `viewer`). Signup creates the account's **personal team** (`teams.name`
  is the email, `teams.personal_user_id` the account) with the account as
  its one editor, in the same transaction (`createUser`, `auth.go`).
  Deleting a user deletes their personal team through that column's
  cascade, and the team takes everything it owns; their other memberships
  just go. Every request resolves its team once, beside the user, in
  `ServeHTTP` (`resolveTeam`, read with `currentTeam(r)`), and every query
  scopes by that id. The team is the one the `X-Dashql-Team` header names
  (a team the user isn't in is a `404`), else the one the `dashql_team`
  cookie names (set by switching, creating or joining a team; a cookie
  naming a team they aren't in is ignored, so leaving or a deleted team
  can't lock anyone out), else their personal team. A cross-team id is a `404`, indistinguishable
  from a missing one (`ownership_test.go`). Paths with no session use the
  row's own team: the public API the api's, the scheduler and inbound mail
  the script's, an OAuth callback the team its consent was started for.
  Tests make users with `insertTestUser` and act as them with
  `withTestUser` (their personal team); `teamOf(uid)` is that team.
- **Members and invites** (`teams.go`). Any editor invites by email as
  editor or viewer, changes roles, removes members, revokes invites,
  renames the team and deletes it (typing its name); anyone can leave. Every
  management call checks `requireEditor` (a `403` for a viewer). The rules,
  each in one place: a team always keeps an editor and a personal team keeps
  its owner (`lastEditorErr` — demoting, removing or the leaving of either
  is a `409`, decided with the team row locked so two demotions can't race);
  a personal team is deleted only with its account (`409`). Deleting a team
  takes everything it owns. An invite (`team_invites`, migration 048) stores
  only the sha256 of its link's token, like `email_tokens`, lasts 7 days, and
  is one per team and address (inviting again replaces the row and its
  link). The link is `/invite?token=`; accepting needs a session as that
  very address — signing in, or signing up (a signup carrying a live invite
  for its address is born verified and sends no verification mail) — adds
  the membership with the invite's role, deletes the invite, marks the
  address verified (the link proved the inbox, so accept is open to an
  unverified session) and switches the browser to the team. A send failure
  is a `500` and leaves no invite. The sidebar's team switcher shows only
  for a user in more than one team.
- **Roles are enforced in one place** (`roles.go`). `ServeHTTP` sends every
  state-changing `/api/` call (`isStateChanging`) from a session through
  `requireEditor` — a viewer gets `403 {"error":"only an editor of this team
  can do that"}` before any handler runs — unless `viewerMayCall` lets it
  through: running what is saved (`POST /api/scripts/{id}/run`,
  `/api/dashboards/{id}/run`, `/export`, `/action`), the DDL read `POST
  /api/databases/schema`, and the calls that aren't about the current
  team's work (`teamlessWrites`: auth, creating and switching teams,
  leaving, invites). So a new write endpoint is editor-only by default;
  letting a viewer call it means adding it there. `roles_test.go` keeps the
  list honest: `writeRoutes` names every write route and whether a viewer
  may call it, `TestViewerRefusedEveryWrite` walks them as a viewer (each a
  403 that changed nothing), and `TestEveryRouteIsClassified` parses the
  package for every `"/api/…"` literal and every `HasSuffix(r.URL.Path, …)`
  and fails on one no listed route mentions — add a route to `writeRoutes`
  or `readRoutes` when you add an endpoint. The one GET that writes, the
  OAuth callback, finishes a flow only while its starter is still an editor
  of its team. Reads are open to every member, narrowed for a viewer where
  the answer is a credential or config they can't use: an API's `apiKey` is
  omitted, and a database is only `{id, title, counts, lastCheck}` (no
  `host`, `port`, `database`, `user`; `Database.forViewer`). Check the role
  in a handler with `isEditor`/`requireEditor`; it isn't in the request
  context. The client reads it from `/api/auth/me` (`useCanEdit`,
  `lib/session.ts`) and hides what a viewer can't do: create, edit and
  delete controls, the Form tab, the agent's input, the console, database
  and connection management, the API key. Code and transcripts stay
  readable.
- Email verification: a new signup gets a session immediately but is gated —
  while `users.email_verified_at` is NULL, every `/api/*` call except
  `me`/`logout`/`resend-verification` returns `403 {"error":"email not
  verified"}` (see the allow-list next to `isPublicPath` in `server.go`), and
  the client shows only a "check your inbox" page. Accounts that existed
  before migration 020 are grandfathered as verified. In `-tags dev` builds
  any `@dashql.local` signup is created already-verified (no mail can reach
  a `.local` address) — see `dev_account_dev.go`. `dev@dashql.local`'s
  password on this machine is `devdevdev`; log in with it to drive the
  local instance in a browser. `demo@dashql.local` (also `devdevdev`) is the
  clean workspace the marketing screenshots are taken in (`marketing/`).
- Forgot-password: `/forgot` emails a one-shot link to `/reset?token=`.
  Consuming it sets the password, marks the email verified, and deletes
  every other session for that user. Change-password does the same to
  every session but the one that made the change.
- The verification gate is read from `users` on every request
  (`loadSession` joins it), never from the cookie or the client, so a
  login from any browser is held at it, and verifying opens every session
  at once. `TestUnverifiedAccountIsGatedEverywhere` (auth_gate_test.go)
  drives that end to end with real cookies.
- Both flows share `email_tokens` (sha256 of the token, a `purpose`, an
  expiry: verify 24h, reset 1h; one live token per user+purpose) in
  `internal/server/email_tokens.go`. All outbound mail — these two and a
  script's failure notice (see *Scripts*) and a team invite — goes out through Resend's HTTP
  API in `internal/server/email.go` — plain text, no SDK. For verify and
  reset a send failure is a 500, never swallowed. Link URLs are built from
  `BASE_URL`, never from the request's `Host` header — `/forgot` is public,
  so a request-derived origin would let anyone mail the owner a reset link
  pointing at their own domain.

## API contract

- `/api/*` returns JSON — **including every error** (the two answers that
  aren't are a dashboard's CSV export and the OAuth callback's redirect, both
  below). Write responses with
  `writeJSON` / `writeJSONError` (helpers.go), never `http.Error` or
  `http.NotFound`: those force `Content-Type: text/plain` and silently
  overwrite one set beforehand, so the body looks like JSON while the header
  says otherwise. `http.Error` is correct only on the non-API static-shell
  paths, which really are text. `TestAPIErrorsAreJSON` (hardening_test.go)
  and `TestUnknownAPIPathIsJSON404` (session_test.go) pin this.
- Auth'd endpoints return `401` when signed out; the client bounces to
  `/login`.
- A write a viewer may not make is a `403` `{"error":"only an editor of
  this team can do that"}`, whatever the id (see *Auth*, `roles.go`). For a
  viewer, `GET /api/apis/{id}` carries no `apiKey`, and `GET
  /api/databases[/{id}]` no `host`, `port`, `database` or `user`.
- `POST /api/q/{name}` (the public API, read or write) authenticates by Bearer key
  first — the api row is looked up by the key, then the name is
  compared — so a missing/wrong key is `401` for every name (no
  enumeration) and only a valid key can get a `404` for a wrong name.
- The production static handler (`staticfs_prod.go`) serves files only: no
  directory listings, no `.map` source maps.
- `GET /api/auth/me` is safe signed-out (returns 401 → client treats as null).
- Endpoints:
  - `POST /api/auth/signup` `{email, password, invite?}`
  - `POST /api/auth/login` `{email, password}`
  - `POST /api/auth/logout`
  - `GET /api/auth/me` → `{user: {id, email, emailVerified}, team, teams}`,
    a team being `{id, name, role, personal, current}`: `team` the one the
    request acts in, `teams` every one the user is in, personal first
  - Teams (`teams.go`; see *Auth*): `POST /api/teams` `{name}` → `{team}`
    (a new team, the caller its editor, switched to), `POST
    /api/teams/switch` `{teamId}` → `{team}` (sets the `dashql_team`
    cookie; a team the caller isn't in is a `404`), `GET /api/team` →
    `{team, members: [{userId, email, role, joinedAt, owner}], invites:
    [{id, email, role, invitedBy, expiresAt, createdAt}]}` (the current
    team, any member), and for editors only (`403` otherwise): `PUT
    /api/team` `{name}`, `DELETE /api/team` `{confirm}` (the name, exactly;
    a personal team is a `409`), `POST /api/team/invites` `{email, role}` →
    `{invite}` (a member already is a `409`, over the limit a `429`), `DELETE
    /api/team/invites/{id}`, `PUT /api/team/members/{userId}` `{role}`,
    `DELETE /api/team/members/{userId}`; and `POST /api/team/leave` for
    anyone. Losing the last editor or a personal team's owner is a `409`.
  - `POST /api/invites/preview` `{token}` (public) → `{team, email, role,
    invitedBy}`, and `POST /api/invites/accept` `{token}` → `{team}`
    (unverified allowed; another address is a `403`, a dead link a `400`)
  - `POST /api/auth/change-password` `{currentPassword, newPassword}`
    (signs out every other session)
  - `POST /api/auth/verify` `{token}` (public; no session created)
  - `POST /api/auth/resend-verification` (session, unverified allowed)
  - `POST /api/auth/forgot` `{email}` (public; always `{ok:true}`)
  - `POST /api/auth/reset` `{token, password}` → `{user}` (public; logs in)
  - `GET /api/health`
  - `POST /api/inbound/email` — Resend's inbound webhook. Public: no session,
    exempt from the same-origin check, authorized ONLY by its Svix
    signature. Runs the script whose `email_token` matches the recipient.
  - Scripts: `GET|POST /api/scripts`, `GET|PUT|DELETE /api/scripts/{id}`,
    `POST /api/scripts/{id}/run` (background; poll `GET /api/scripts/{id}/runs`,
    where an email-triggered run carries its `email` receipt),
    `GET /api/scripts/{id}/emails` (the script's inbound mail receipts,
    newest first, last 20 — including mail skipped while it was disabled),
    `GET|PUT /api/scripts/{id}/storage` (`{storage}`, every `$storage` key
    as stored; the PUT takes `{values}` and sets keys like `$storage.set`,
    null clearing one). Nothing runs unsaved script code: Run now runs what
    is saved.
  - APIs: `GET|POST /api/apis`, `GET|PUT|DELETE /api/apis/{id}`,
    `POST /api/apis/{id}/regenerate-key`, `GET /api/apis/{id}/calls` (the
    endpoint's receipts, newest first, last 20). An API is one statement,
    and its `kind` (derived from the SQL's first keyword, `apiSQLKind` in
    `apis.go`, never stored) decides what `POST /api/q/{name}` answers —
    same Bearer key, same JSON body binding the `$names` either way:
    INSERT/UPDATE/DELETE is a **write**, `{ok, rowsAffected}`;
    SELECT/WITH/VALUES/TABLE is a **read**, `{columns, rows, truncated}`
    with rows as objects keyed by column (values JSON-natural, as a
    script's `db` query sees them), at most 1000 (`apiReadMaxRows`) —
    `truncated: true` past that — and two columns sharing a name is a
    400. Anything else fails the save. A read runs wrapped as a derived
    table in a READ ONLY transaction (`runApiRead`), so it can never
    write: a data-modifying `WITH … INSERT` fails the save (Prepared in
    that wrapped form, `inferApiParams`) and would fail the call too, and
    a side effect like `nextval` fails the call. Every `POST /api/q/{name}`
    leaves a receipt (`api_calls`, migration 036) from the moment the key
    resolved to an api — status, error, the JSON body as sent (kept up to
    64 KB), and in `rows_affected` the rows a write affected or the rows a
    read returned; a wrong key has no api to attach to and leaves
    nothing. A valid key with the wrong name is a JSON 404 naming the
    right path.
  - Dashboards: `GET|POST /api/dashboards`, `GET|PUT|DELETE /api/dashboards/{id}`
    (the GET carries `widgets`, the evaluated layout — or, when the saved
    code does not evaluate just now, `evalError` in their place: the row is
    still answered so the page opens and the code can be fixed; reading the
    row never runs the code, `fetchDashboard` vs `fetchEvaluatedDashboard`),
    `POST /api/dashboards/{id}/run` `{widget, params?, sort?, offset?}`
    (one table per call, named by its widget `id`; read-only, a page of 100
    rows — `maxDashboardRows`, echoed as `limit` in the answer),
    `POST /api/dashboards/{id}/export` `{widget, params?, sort?}` (that
    table, every row, as a `text/csv` attachment named
    `{title-slug}-{position}.csv` — the one `/api/*` success body that is not
    JSON; every refusal before the first byte is still a JSON error, and a
    failure mid-stream aborts the connection rather than ending the file
    early), `POST /api/dashboards/{id}/action` `{widget, action, rows}` (runs a
    table's `delete` or `update` statement, or the one-click action whose
    label `action` is, from the SAVED code on rows sent as column → value:
    one transaction, each row must affect exactly one database row or
    nothing changes and it is a `409`; update takes one row, delete and a
    one-click action up to 100). In all three `widget` is the table's `id` from
    `widgets`, never its position: an id the saved code no longer produces
    is a `412` (the page's copy is stale — the client refetches on it), a
    markdown or data widget's id a `400`, as is a missing one. There is no
    endpoint that runs unsaved code: the page only ever shows the saved
    dashboard. A dashboard's JSON carries no
    database id — `databases` lists the titles its code names.
  - Databases: `GET|POST /api/databases` (each with `lastCheck`, below),
    `GET|PUT|DELETE /api/databases/{id}`,
    `POST /api/databases/schema` `{databaseId}` (DDL dump: tables with constraints, indexes
    and triggers, then trigger functions — `kind` is `table` or `function`),
    `POST /api/databases/{id}/query` `{sql}` (the page's SQL console: the
    owner's own SQL, any statements, read-write, one transaction, 60s —
    `runDatabaseSQL` in `agent_sql.go`, the executor `execute_sql` uses too;
    `database_console.go`). It answers the LAST statement's result:
    `{columns, rows, truncated, command, rowsAffected, statements}`, rows as
    arrays of Postgres text (null for NULL), at most 1000 (`truncated` past
    that), each cell cut at 10000 chars; `columns` is empty for a statement
    without rows. Any failure is a `400` with the message and rolls the whole
    call back; another team's database is a `404`.
    `POST /api/databases/{id}/test` connects and pings now, within 10s
    together (`databaseTestTimeout` — the dial's own 5s timeout does not
    cover the ping), and answers `{ok, error, checkedAt}` — a connection
    that fails or times out is still a `200`, `ok: false` with the error;
    another team's database is a `404`. A
    database's status is `lastCheck` (`{at, error}`, error null when it
    connected; null when never tried) on the list and the GET, the row in
    `database_checks` (migration 046, `database_checks.go`) — a table of its
    own so `databases.updated_at` still means "config edited". Every
    connection goes through `connectDatabase`, which records the outcome
    (error as the user sees it, cut at 500 chars) on a context detached from
    the request; a failure to record is logged, never returned. An
    unchanged outcome is written at most once a minute
    (`databaseCheckThrottle` — a dashboard connects per table per view); a
    failure that is the caller's own cancellation or deadline, or a row
    that was not found, records nothing. A test, a create and an update
    (whose ping just connected with the new settings) write regardless of
    the throttle.
  - Connections: `GET /api/connections` (`{connections, providers}` —
    `providers` is every OAuth provider with `configured` and `env`, the
    two variables that configure it), `POST
    /api/connections` `{title, secret}` (a key connection; the key is at
    least 8 characters), `GET|PUT|DELETE /api/connections/{id}` (the PUT
    takes `{title, secret?}`, a blank secret keeping the stored one and a
    secret on an OAuth connection a `400`; a DELETE while code uses it is a
    `409`), `POST /api/connections/oauth/start` `{provider, title}` or
    `{provider, connectionId}`, plus an optional `returnTo` (a path on this
    site; anything else is a `400`) → `{url}` (the provider's consent page),
    and `GET /api/connections/oauth/callback` — where the provider sends the
    browser back. That one is the only `/api/` GET that writes and the only
    answer that is a redirect: a `302` to `returnTo` (default
    `/connections`) on success, to `/connections?error=` on failure. No response ever carries a secret. See
    *Connections*.
  - The agent's threads: `GET /api/agent/threads` (`?focusKind=&focusId=`
    filters to the threads opened from one entity's page),
    `GET|DELETE /api/agent/threads/{id}`,
    `POST /api/agent/threads/chat` `{threadId?, message?, approvals?,
    focus?, clientTimezone?}` — exactly one of `message` (a new turn; no
    `threadId` creates the thread, titled from the message, about `focus`
    `{kind, id}` when given) and `approvals` (resumes a paused turn) — plus
    `POST /api/agent/threads/{id}/stop`. **A thread has ONE description,
    `threadState` (`threads.go`)**: `{thread, messages, senders, pendingQueries,
    labels, progress}` — the row (`running`, `lastError`: how the last
    turn ended when it did not end well, and `startedBy`: the email of who
    started it, null once that account is gone), the transcript, who sent
    each message (`senders[i]` the email for a user message, else null), the consent-gated
    calls awaiting a verdict, a human label per tool call id, and the step
    a running turn is on. The GET answers it, and the chat's response — a
    stream of newline-delimited JSON — is made of it: a `state` event is
    `threadState` exactly as a GET would answer at that moment, sent first
    (the message is saved, the thread running), after every checkpoint, and
    last, with `running` false; between them `progress` events
    (`{progress}`) name the step just started. There is no `done` or
    `error` event and no flag a live client gets that a reload does not: a
    failed, stopped or paused turn is a state like any other. The client
    mirrors this (`lib/useThread.ts`): opening a thread, following one by
    polling and a turn's own stream all land in one `apply`, so the pane
    after a refresh is the pane before it. Keep it that way — a new thing
    the chat shows goes into `threadState`, never into an event or into
    client memory. The two exceptions are the page's own: the message just
    typed (shown until the first state confirms it) and the error of a
    request refused before any turn ran (a 4xx/5xx JSON reply, after which
    the client re-reads the thread). The server owns the transcript.
    A turn runs detached
    from the request (10 min cap), is serialised per thread (a second
    message while one runs is a `409`), marks the thread `running`
    (`running_since`) and checkpoints the transcript after every round, so
    a reload mid-turn shows the turn so far (the client polls the GET until
    it ends, and does the same if its stream is cut), a stop cancels it (the
    transcript is closed out: unanswered non-consent calls get a "stopped"
    result), and `RepairThreads` at boot closes out whatever a restart
    interrupted. `lastError` is `agent_threads.last_error` (migration 039):
    the upstream or save error, a stop, the round limit, a restart; the
    next turn's start clears it. Every turn's end raises the client-side `dashql:changed`
    event, which the sidebar and every list and entity page refetch on
    (`useLoad`, `lib/useLoad.ts`). The app shell watches every
    thread (`useAgentWatch`, `lib/agentWatch.ts`): it reads the list on load,
    when a turn starts or ends here, and every 3s while any runs. The
    sidebar's Agent link spins while one does, as does each dashboard,
    script or API a running thread is focused on, and a turn that ends on a
    thread no mounted pane has open (`markViewing`, held by `useThread`),
    and whose end no pane showed (`markEndedHere`: a create page moves to
    the new entity as the turn ends, unmounting the pane that showed it),
    leaves a notice (`AgentNotices.tsx`) linking to the focused entity's
    edit page, or `/agent/{id}`.
  - `GET /api/agent/usage` → `{spentUsd, budgetUsd}`, the team's agent
    spend against its budget (see *The agent*), `budgetUsd` null on the
    paid plan. A chat message from an account that has spent it is a `403`
    before anything is saved.

## Dashboards (JavaScript that describes widgets)

- A dashboard's `code` defines `function main()` (async allowed) returning
  its widgets — one, or an array rendered top to bottom. Three kinds: a
  table the server runs, ``sqlToTable(db`Title`, sql)`` →
  `{type:"table", db, sql}`; rows the code computed itself,
  `rowsToTable(rows)` → `{type:"data", columns, rows}` (array of plain
  objects, capped at 1000 — for HTTP APIs and JS post-processing; columns
  in first-seen key order, which is deterministic because `res.json()`
  parses with goja's `JSON.parse`, never through a Go map); and a
  block of markdown, `markdown(text)` → `{type:"markdown", text}`
  (headings, notes; rendered client-side by the same sanitised `Markdown`
  component the chat uses). Every widget carries an `id`, derived, never
  authored (`widgetID`, `dashboard_runtime.go`): a 12-hex hash of the
  dashboard's code, the widget's position and what the code said it is. It
  is the same on every evaluation of one saved version and gone with the
  next, so a page showing an older version cannot run, export or — the
  case that matters — delete from whatever table now sits in the same
  place; its ids match nothing. (The agent's `run_dashboard` still takes a
  position: it evaluates and runs in one call.) A table may take actions,
  ``sqlToTable(db`T`, sql, {actions: {delete, update, "Mark as paid": sql}})``
  (`dashboard_actions.go`): `delete` and `update` are the two special keys,
  and any other key is a one-click button labelled by the key
  (`tableButton`, at most 40 characters) that runs on the rows it is pressed
  for, with no form and no confirmation. The third argument is the table's options
  object, and any future table option becomes a key in it, not another
  argument. Each action is one write statement whose `$names` are columns of the table,
  bound from the row acted on. What the page is sent is narrower than what
  the code returned (`dashboardWidget.MarshalJSON`): a table's `db`, `sql`
  and action statements never leave the server — the page gets `id`,
  `canDelete`, `canEdit`, `edit` and `buttons` (the labels). (The same GET still carries the
  dashboard's `code`, which holds all of it — a viewer reads code too, by
  design.) The widget also carries `edit`, which is
  derived, never authored: the update's `$names` before `WHERE`, which are
  the edit form's fields. The view shows a checkbox column and, at `lg`
  width, per-row buttons (one-click actions, edit, delete). On a phone you
  select rows, and the sticky selection bar offers Edit (one row), the
  one-click actions and Delete. Every delete is
  confirmed in a dialog, because there is no undo. Actions are the
  dashboard's only writes: the code's `db` handle and `/run` stay
  read-only. The
  agent's prompt says when to add actions (the user asked to manage,
  delete or edit) and when to only offer them in one line (the user only
  asked to see rows). The code runs in the scripts' jsrun sandbox
  (`internal/server/dashboard_runtime.go`) — `fetch`, `sleep`, `console`,
  ``connection`Title` `` (see *Connections*) and ``db`Title` `` with
  `.query` only, on a read-only session (`dashboardDBProvider`); the whole evaluation is capped at 30s
  (`dashboardEvalLimits`) and happens on every view, on save, and when the
  agent verifies an edit — so dashboard code must stay fast. SQL tables are
  still executed by Go afterwards: one table per `/run` call (`widget`
  index), read-only, `$name` params, server-side sort/paging, the 100-row
  cap — each `/run` re-evaluates the code (once: `openDashboardTable`, which
  `/export` and `/action` begin with too), so a mixed fetch+SQL dashboard
  repeats its fetches per table. Params are the union of every table's
  `$names`, one shared input per name; a name two tables type differently
  fails the save. There is no `database_id` column (dropped in migration
  027); `dashboard_databases` mirrors `script_databases` — synced from the
  code on every save, and it drives the databases page's count, the delete
  guard, and the rename rewrite (`renameDatabaseInCode` covers scripts and
  dashboards).
- Saving verifies: the code must evaluate, every table's ``db`Title` `` must
  resolve (400 otherwise, team-scoped so another team's title is just
  unknown), and every table's SQL must Parse against its database — as must
  its actions, each `$name` of which must be a column of the table. The one
  exception: an evaluation that failed after asking for a connection that
  does not exist (`noticingConnections` → `missingConnectionsError`) saves
  unverified, with no params, because code is written before the
  connection it asks for. The view shows the "no connection titled …" error
  until it is added, and the agent's tool result says the save is
  unverified and to `request_connection`. The
  form and the agent's tools save through the one function that does this
  (`saveDashboard`).
- The view page is a fixed header + shared param form with one scrolling
  pane of widgets beneath; each SQL table runs, sorts and pages on its own,
  and data/markdown widgets render straight from the evaluated layout. Each
  table (SQL or data) sits in its own `.table-responsive` box, so a wide one
  scrolls sideways alone; vertical scrolling stays the pane's alone — a
  table never gets a vertical scrollbar of its own. A cell whose value is one
  http(s) URL renders as a link opening in a new tab (`withLink`); any
  other scheme stays text.
  What is on screen is in the URL (`lib/urlState.ts`, written with
  `replaceState`): the params the tables last ran with as `p.{name}`
  (applied values, not ones still being typed; defaults are left out) and
  each table's sort and page as `t{position}={col}.{dir}.{offset}`. A
  reload, a bookmark or a shared link shows the same view. Every
  `dashql:changed` (an agent turn's end, a Form save) reloads the row
  (`DashboardDetail.tsx`): new code restarts every table from its first
  page, and unchanged code re-runs each as it stands — same params, sort
  and page — because the turn may have changed the data instead (an
  approved `execute_sql`). That is why the agent has no "refresh the view"
  tool. A table whose delete or edit dialog is open waits for it to close,
  since the dialog holds row positions of the page on screen.
- Export (`dashboard_export.go`): each table's footer has a CSV button. A
  SQL table downloads through `/export` — `/run`'s read-only transaction,
  params and sort, no paging, rows streamed through `encoding/csv` as they
  are read, capped at 100000 (`maxExportRows`). The cap refuses, never
  truncates: a bounded count in the same transaction 400s a bigger table
  before any CSV is written. A data widget's CSV is built client-side from
  the rows in hand, in the order shown (`toCsv` in `DashboardView.tsx`).
  Print is the browser's own: the header's Print button calls
  `window.print()`, and the `@media print` block at the end of
  `styles.sass` hides everything marked `d-print-none` (the app sidebar,
  the edit sidebar, buttons, pagers, selection controls) and lets the
  one-viewport shell grow so the widgets print in full. A new control on
  the view page needs `d-print-none`.
- There is no separate edit page: `/d/{id}/{slug}/edit` is the same live
  view with the edit sidebar beside it (`DashboardSidebar.tsx`: Agent,
  Schema, Form) — see *The agent* for how that sidebar works.

## Scripts (scheduled JavaScript)

- `internal/jsrun` runs user JS in goja. goja has no host access of its own;
  the sandbox is exactly the globals installed there (`console`, `fetch`,
  `sleep`, `btoa`/`atob`, `db`, `$storage`, `connection`) — nothing else, and no filesystem
  ever. Every run is bounded (wall-clock timeout, response size, log size).
  `fetch` (`doFetch`, shared with dashboards) is binary-safe both ways: a
  request body is a string or bytes (an `ArrayBuffer` or a view over one,
  `binaryBody`), and a response reads as `text()`, `json()`, `bytes()` (a
  `Uint8Array`) or `base64()`. There is no `FormData`, `Blob` or
  `TextEncoder` — bytes are `Uint8Array`, and that is the whole binary model.
  goja has no `Intl`, so `Number.prototype.toLocaleString` is the
  sandbox's own (`numberLocaleString`): en-US digit grouping, at most 3
  decimals, `minimumFractionDigits` / `maximumFractionDigits` honoured, any
  locale accepted and ignored. Goja's own threw on `toLocaleString("en-US")`.
  A script is `main(event)`; what it returns is captured on the run
  (`script_runs.result`, migration 029) and shown beside the log, so a script
  can surface a count or a summary without printing it.
- A script reaches the owner's configured databases with the template tag
  ``db`Title` `` — read-write, by title only, never credentials; `query` gives
  rows as plain objects, `exec` a row count, and both are bounded (30s per
  statement, 10000 rows per query). The title must be a literal: the server
  scans the source for the tag (`codeRef.titles`, `code_links.go`) to keep `script_databases`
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
- A failed run nobody watched mails every editor of the script's team, one
  mail each, and no viewer (`failureRecipients`, `internal/server/script_failure_email.go`, called from `recordScriptRun`,
  which every trigger finishes through, for a run whose status is `error`).
  The rule, in `shouldEmailFailure`: trigger `schedule` or `email` (never `manual` — whoever ran
  it is looking), and only the first failure of a streak — the script's
  previous finished non-manual run was `ok`, or there is none. A schedule
  failing every minute mails once; the next failure after a success mails
  again. Runs `RepairScriptRuns` closes out at boot mail nothing (but count
  as errors for the streak). The mail (subject `Script “{title}” failed`)
  carries the trigger, start time in UTC, the error, the last 2000 bytes of
  log, and two `BASE_URL` links: `/scripts/{id}` and
  `/scripts/{id}/edit?fix={runId}`, which on load sends that run to the
  agent exactly as the run's own "Send to agent" does (and drops `fix` from
  the URL; a run no longer among the last 20 shows an error line instead).
  The run's outcome is recorded first and the send happens in a goroutine,
  so mail never changes or delays a run's status; a send failure is logged
  (`FAILURE EMAIL NOT SENT`, with script and run id) and dropped — no
  retry.
- `$storage` (migration 030, `internal/server/script_storage.go`) is a
  script's own key/value store — JSON state carried across runs, so a script
  never has to put its bookkeeping in one of the owner's real databases.
  `$storage.set({k: v})` writes, `$storage.get("k")` reads,
  `$storage.set({k: null})` clears. Keys are scoped per script
  (`PRIMARY KEY (script_id, name)`). JSON null is the single "absent" state:
  a never-set key and a null-valued key both read back as `null`, and there
  is no way to store a NULL distinct from "never set" — by design.
  `$storage` is NOT where credentials go any more — that is a connection
  (see *Connections*), which every script shares. It is still plaintext
  (`script_storage.value`), shown on the script page's Storage section and
  read into a transcript by the agent's `get_script_storage`, so anything a
  script does keep there is visible to both.
- A script can be triggered by **inbound email** (migration 028,
  `internal/server/inbound_email.go`). `scripts.email_token` is a unique
  random local-part; the address is `{token}@in.sharats.me`, with the domain
  compiled into the binary (`inboundEmailDomain`) and never stored.
  Resend POSTs to `/api/inbound/email`, which is unauthenticated by design —
  its ONLY authorization is the Svix signature checked in the handler against
  `RESEND_WEBHOOK_SECRET`, so it is exempted from the session gate and the
  same-origin check like `/api/q/*`. Resend delivers at-least-once, so the
  `inbound_emails` table dedupes on `email_id`: the row is inserted before
  the script runs and its UNIQUE violation IS the dedupe (nothing in memory
  to lose on restart, correct across instances). The row is also the
  receipt (migrations 034, 035), written for EVERY verified delivery:
  `script_id`, the envelope (`sender`, `recipients`, `subject`), `run_id`
  once a run starts, and `skipped` — `''` when it ran, `script disabled`
  when the address resolved to a paused script (no run), `no script has
  this address` when nothing owns the token (`script_id` NULL; only the
  newest 100 such rows are kept, since a catch-all domain can be sent
  anything). So a run traces back to its message, and "the mail never got
  here" is answerable from the database. The body is never stored; it lives
  at Resend and is fetched by `email_id` (`fetchReceivedEmail`, base URL in
  `resendReceivingURL`) both before the run and later by the agent's
  `get_email`. The script page lists, under the email trigger, only the receipts whose run is not already in its Runs list, and
  shows the envelope on each email run. `main(event)` receives
  `{type:"email", from, to, subject, text, html, attachments}` — attachments
  carry `filename`, `contentType`, `size` and three async methods, `text()`,
  `base64()` and `bytes()`, that fetch the content on demand — once, cached — through
  `fetchReceivedAttachment` (Resend answers with a signed `download_url`;
  10 MB cap, `inboundAttachmentMax`); a synthetic event's attachments have
  no content unless `run_script` was given `text`. A body fetch that fails
  leaves a placeholder receipt (`skipped` starts `body fetch failed`),
  which the retry's claim replaces — the only receipt a claim overwrites.
  `script_runs.trigger` is
  `schedule` | `manual` | `email`. Regenerating mints a new token and orphans
  the old, like `apis.api_key`.
- The agent sees a database's schema one way
  (`internal/server/schema_context.go`): a compact index in its ephemeral
  context each turn — one line per table with column names and `col→table`
  foreign keys, names only above 300 tables — and one tool,
  `get_table_schema(database, tables[])`, returning the full DDL of the
  named tables. Nothing dumps every table's DDL into a prompt; the human
  Schema pane (`POST /api/databases/schema`) is the only full dump.

## Connections (credentials code uses by name)

- A connection (migration 040, `internal/server/connections.go`) is a named,
  workspace-level credential. Code reaches it with the template tag
  ``connection`Title` `` — a literal title, like ``db`Title` `` — and
  `await c.token()`, which resolves to the string to authenticate with now.
  Two kinds: `key`, a secret the owner pasted, and `oauth`, a grant from a
  provider. The server only supplies the token: calling the service is the
  code's job, with `fetch`. Scripts and dashboards both have the tag.
- **A stored secret, encrypted and write-only.** `connections.secret`
  is the key, or the OAuth refresh token — encrypted, not hashed, since the
  server has to present it (see *Auth*) — and `access_token`, encrypted
  too, caches the current access token. Unlike
  `apis.api_key` and `$storage`, nothing shows it again: no endpoint returns
  it, the page can only replace a key, and the agent gets titles (and an
  OAuth connection's provider and account) in its catalog, never a value,
  and has no tool that reads or writes one (`request_connection` only asks
  the user to).
- **Scrubbing** (`runSecrets`, `internal/jsrun`): every secret a run was
  handed is replaced by `[connection Title]` in that run's log, error and
  returned value, so it does not land in `script_runs`, in a dashboard's
  widgets or in a transcript. It matches the secret verbatim — an encoding
  of it (base64 for a Basic header) is not caught — and it does not stop
  code sending a token somewhere with `fetch`: a connection is as trusted as
  the code that names it. A key must be at least 8 characters
  (`connectionKeyMin`) so scrubbing cannot eat ordinary log text.
- `script_connections` / `dashboard_connections` mirror the `*_databases`
  tables: synced from the code on every save (`syncCodeLinks`, `code_links.go`,
  which does both) and, for code that named a title before it existed,
  when a connection or database is created or renamed to it
  (`linkNamedCode`), they
  drive the page's counts, the delete guard (`409`) and the rewrite of the
  tag on a rename (`renameConnectionInCode`). Their foreign keys to
  `databases` and `connections` (and `apis.database_id`) are `DEFERRABLE
  INITIALLY DEFERRED` (migration 045): a team's delete (and so a user's,
  through their personal team) cascades to its databases and its code by
  separate paths, and checked mid-statement
  the links refused it. At commit they still refuse a database or
  connection deleted alone while in use. An unknown title is a runtime
  error, not a failed save.
- OAuth (`connection_oauth.go`): a provider is an entry in `oauthProviders`
  — Dropbox, and Google with the whole-Drive scope (which the Sheets API
  accepts; `drive.file` cannot write into a folder the owner made by hand).
  `start` stores the sha256 of a random `state` in
  `connection_oauth_states` (10 minutes, one-shot, bound to the user) and
  answers the consent URL; the callback spends the state, exchanges the
  code, requires a refresh token, names the account (Dropbox's
  `get_current_account`; the email in Google's `id_token`) and writes the
  connection. Consent always asks which account to grant (Dropbox's
  `force_reauthentication`, Google's `select_account`), because a workspace
  may hold several accounts of one provider and a signed-in browser would
  otherwise grant the same one again. Neither duplicate is refused: the
  page flags connections sharing an account (`sharedAccount`,
  `lib/connections.tsx`, also on the chat's card), and a reconnect whose
  account changed lands on `/connections?warning=` saying from what to
  what. The redirect URI is `{BASE_URL}/api/connections/oauth/callback`
  and must be registered in each provider's app. `token()` hands out the
  cached access token while it has more than 2 minutes left
  (`accessTokenSlack`) and otherwise refreshes under the row's lock, so
  concurrent runs make one exchange. A refresh the provider refuses fails
  the `token()` call with a message to reconnect.
- The agent sets one up from the chat with `request_connection(title,
  provider)` — `key`, or an OAuth provider — which writes nothing: the chat
  renders that tool call as a card (`ConnectCard.tsx`) whose state is the
  live connections list, so it reads "Connected" once a connection with the
  title exists and a reload shows the same card. An OAuth card's button
  starts the flow with `returnTo` set to the current page (migration 041),
  so consent comes back to the chat; a key card posts the key straight to
  `POST /api/connections`, so it never enters the transcript — which is why
  the prompt forbids asking for a key in chat. The tool refuses an
  unconfigured provider (no card; it tells the user which variables the
  server needs) and the catalog lists what is connectable. It does not wait:
  code naming a connection that does not exist yet saves, so the agent
  writes the code first and requests the connection last.
- The page is `/connections` (`ConnectionsPage.tsx`): the list and ONE
  New connection button, whose dialog first asks what the connection holds
  — an API key, or one row per OAuth provider (`.choice` radio rows; an
  unconfigured provider is a disabled row naming its `env` variables). A
  new provider is a row in that dialog, never another button on the page.
  Each row's single Edit dialog holds the rest: rename and, for a key, a
  replacement key in one form, Reconnect for an OAuth grant, and Delete
  (disabled while code uses it; the server's `409` is the real guard).

## The agent

- There is ONE agent (`internal/server/global_agent.go`), for the whole
  workspace. Its threads (`threads.go`, table `agent_threads`, messages in
  `llm_messages.thread_id`) belong to the team, like what the agent works
  on: they are listed and fetched by `team_id`. `agent_threads.user_id` is
  who started one and each user message records who sent it
  (`llm_messages.user_id`, `ChatMessage.UserID`, never sent to the model);
  both go NULL when that account is deleted, and the thread stays. The
  list shows who started each thread and the transcript who sent each
  message; any editor can continue any thread of the team. The
  threads are listed on the Agents page
  (`frontend/components/AgentPage.tsx`) and, focused on an entity, in the
  Agent tab of the edit sidebar (`EntityAgentPane.tsx`, below). The
  conversation state is `lib/useThread.ts` in both places. There are no
  per-entity agents any more (retired in migration 032).
- Tools work on ids: `get_dashboard` / `get_script` / `get_script_runs` /
  `get_api` reads (an email-triggered run carries its message's id and
  envelope; `get_inbound_emails(script?)` lists a script's receipts with
  what each did, or — without a script — mail no script owns; `get_email(id)`
  fetches the body from Resend, allowed only for a message that ran one of
  the user's scripts, each body part cut at 20000 chars), `create_*` /
  `update_*` / `replace_in_code(kind, id)`
  edits that go through the same verify-then-persist functions the forms
  use — `saveDashboard`, `saveScript` (`jsrun.Check` plus schedule
  validation) and `saveApi` (SQL prepared via `inferApiParams`, never
  executed), each of which verifies and then writes the row, its links and
  its code version in one transaction; a refusal is a `saveError`, a 400
  (409 for a taken API name) to a form and an `error:` result to the
  agent — `get_table_schema` by database title, `query_sql` (ONE statement
  in a READ ONLY transaction, 60s, 20 rows — ungated because Postgres
  refuses any write in it; one statement because it goes over the extended
  protocol, where the simple protocol would let `COMMIT; DELETE …` escape
  the transaction; `queryDatabaseSQL`, `agent_sql.go`), the consent-gated
  `execute_sql` (any SQL, DDL included, one transaction per call, 60s), `run_script`, `set_script_storage` and
  `delete_*`. The debugging reads: `run_dashboard(id, widget, params)`
  runs one widget as the view page would (read-only, 20 rows) — save-time
  verification only parses SQL; `get_script_run(run)` is one run in full
  (log tail 20000, result, receipt) where `get_script_runs` shows tails;
  `get_script_storage(id)` every `$storage` key; `get_api_calls(id)` an
  endpoint's receipts; `get_code_history(kind, id)` / `get_code_version`
  the saved versions (`code_versions`, migration 037: written by every save
  path whose code changed — `recordCodeVersion` in the three save functions —
  last 20 per entity, cascade-deleted with it; restoring is an ordinary
  `update_*` with an old version's code). Every tool persists its own
  effect; the loop persists nothing. The prompt (`threadSystemPrompt`'s
  WORKSPACE rules) tells it that a reported problem is a request to fix:
  a bug in saved code with one obvious fix is fixed in the same turn,
  wherever the bug is, and a backfill of stored data is proposed as an
  `execute_sql` for approval; it explains and waits only when there are
  several reasonable fixes or the user asked how something works. Database connections
  are never created or edited by it (credentials stay on the Databases
  page), but `delete_database` exists and is consent-gated like the other
  `delete_*` — it refuses while any dashboard, script or API still uses the
  connection.
- Its ephemeral context is the workspace catalog: the time (UTC and the
  browser's zone, sent as `clientTimezone`), the signed-in user's email
  (`Talking to:`, so "my Dropbox" can be matched against a connection's
  account — a match is a signal, a mismatch is not, since people sign up
  with different addresses), every database with its
  schema index, then one line per dashboard, script and API with its id
  (a script's last run, an API's last call), and every connection by title
  — never its secret — so listing questions need no tool. A thread's *focus* (`focus_kind`,
  `focus_id`, set when opened from an entity's page) adds `# FOCUS` with
  that entity's full contents, so "this dashboard" means the one on
  screen. A create page (a dashboard's, script's or API's — a database
  focus with id 0 is a `400`) opens a thread with focus id 0; the first entity
  the agent creates of that kind becomes the focus and the page moves to
  it. Every turn's end raises `dashql:changed`, and the pages refetch.
- Dashboards, scripts and APIs have no separate edit page. `/{entity}/{id}/edit`
  is the entity's own page with a sidebar beside it (`EditSidebar.tsx` has
  the shared parts; `DashboardSidebar` / `ScriptSidebar` / `ApiSidebar` the
  tabs): Agent, a reference tab (Schema, or the sandbox Docs for scripts),
  and Form. The header's Edit button opens it and becomes Done, which
  closes it; the URL, not localStorage, says whether it is open, so a plain
  link always opens clean. The agent writes the saved row directly, so the
  page refetches after every turn and simply shows the new version —
  nothing is pending, so there is nothing to save. The Form tab is the one
  draft (`useDraft`): hand edits are unsaved until its Save (which verifies
  like any save), the page never previews them, and a newer version of the
  row replaces the form's fields unless they hold edits, in which case it is
  offered. Closing the sidebar with a dirty form asks first. `…/new` is the
  same page with nothing to show yet. A database's page
  (`DatabaseForm.tsx`) is a DB client instead: its left pane has two tabs,
  Console (the default — `DatabaseConsole.tsx`, the SQL console above, its
  results in the dashboards' `DataWidget`) and Connection (the form), beside
  a collapsible agent pane (inline in `DatabaseForm.tsx`, shown or hidden
  by `useAgentPane`) whose Schema tab refetches after every agent turn
  (`useSchema`, on `dashql:changed`) and every console run (its `reload`). The agent's focus on
  a database tells it about the console, so a query the user wants to run
  themselves comes back as a sql block to paste — it never writes into the
  console. `/databases/new` stays the plain form. The agent never edits a
  connection, so that form really is the only editor.
- The loop (`internal/server/agent_loop.go`) drives the one target,
  `threadTarget` (ephemeral context, how a call applies), with the prompt,
  the tools and `needsApproval(tool)` beside it in `global_agent.go`; consecutive `replace_in_code` calls apply as a
  batch. A tool is declared once, as an entry of `agentTools`
  (`global_agent.go`): its name, description and schema, whether it is
  consent-gated, how it runs and how a call is labelled — the list sent to
  the model, the dispatch, the gate and the labels all derive from that
  table, so a new tool is one entry (`TestAgentToolTable` pins the names
  and the gated set). Consent-gated tools never run without an approval
  on a resume request, and the loop is the ONE place that holds:
  `runAgentTurn` sets a gated call aside and `resolveApprovals` runs it
  only on a verdict for a pending gated call. `execute` does not check
  again; `TestGatedToolsWaitForApproval` pins it for every gated tool. `runAgentTurn` runs one turn and reports progress
  (an LLM call in flight, a tool about to run — labelled by the target's
  `describeCall`) to a callback, which the chat endpoint keeps as the
  turn's current step and streams.
- **Scope and budget** (`agent_budget.go`). The prompt's SCOPE rule keeps
  the agent to the workspace: it declines general-purpose requests. That
  is a prompt rule, so it can be talked past. The bound that holds is money.
  The stream asks for usage (`stream_options.include_usage`), and every
  round's DeepInfra `estimated_cost` is a row in `agent_usage` (migration
  043) charged to the team, recording the user whose turn it was
  (`user_id`, NULL once that account is gone: a departure refunds
  nothing). A call that comes back without a cost is a failure,
  never a free call. `runAgentTurn` checks the team's total before every
  round, and at `agentBudgetUSD` ($5, lifetime, not monthly) the turn ends
  with that error. A turn overshoots by at most the round in flight.
  `teams.plan` (migration 044 put it on users, 047 moved it) is `free` or
  `paid`. A paid team has no cap, though its spend is still recorded.
  There is no billing, so the owner sets `paid` by hand in the database.
  Deleting a thread refunds nothing (`thread_id` goes NULL).
- Each LLM round is one call to DeepInfra (`callDeepInfra`, `agent.go`),
  always streamed (`stream: true`) — not for the UI, which still sees the
  round as one step, but so a long answer is told apart from a stalled
  connection. An attempt fails after 90s with no bytes at all
  (`agentChatIdleTimeout`, headers included) or 5 minutes in total
  (`agentChatTimeout`); a stream that ends before `[DONE]` or a finish
  reason, or carries no choice at all, is a failure, never a truncated or
  empty message. A failed attempt is retried twice, after 3s and then 10s
  (`agentChatRetryDelays`), except a 4xx other than 429 and a stream past
  16 MiB (`agentChatMaxStream`), which no retry can fix. Only then does
  the turn end with the error.

## Environment

- Minimal env vars. `.env` holds `DB_URL`, `DEEPINFRA_API_KEY` + `AGENT_MODEL`
  (agent chat: the key and the model id every agent uses), `RESEND_API_KEY`
  + `RESEND_FROM` (verification, reset, team-invite and script-failure mail), `RESEND_WEBHOOK_SECRET`
  (the Svix secret for the inbound-email webhook — a different secret from
  the sending key, and that endpoint's only authorization), and `BASE_URL`
  (the public origin, used for emailed links), and `SECRETS_KEY` (32
  random bytes, base64: the key database passwords and connection secrets
  are encrypted under, see *Auth*). All eight are
  required at boot — the server refuses to start without them, and also
  refuses a `BASE_URL` that isn't an absolute http(s) origin or a
  `RESEND_FROM` that isn't a parseable address, or a `SECRETS_KEY` that
  isn't 32 bytes of base64. The API keys are
  presence-checked only (validating them means calling the provider), as is
  `AGENT_MODEL` — there is no default model and no fallback. `PORT`
  overrides the listen port (default `7050`). Four more are optional, in
  pairs: `DROPBOX_CLIENT_ID` + `DROPBOX_CLIENT_SECRET` and
  `GOOGLE_CLIENT_ID` + `GOOGLE_CLIENT_SECRET`, the OAuth app registered
  with each provider. A pair that is unset leaves that provider unoffered
  on the Connections page — said there, not hidden — and half a pair
  refuses the start (`CheckOAuthEnv`). They are optional because a server
  that connects nothing needs no OAuth app; that is the one exception to
  "required at boot". Every new env var needs
  explicit approval, and must be added to this list, the README's env table,
  and the Dockerfile run example in the same commit.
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
- List pages (Databases, Connections, Dashboards, Scripts, APIs) run the full width of the
  content area (`container px-4 py-4`, no `maxWidth`), like a dashboard's
  results table. Forms and detail pages stay in a narrow column.
- `/` is the home page (`HomePage.tsx`), where a login lands: "Needs
  attention" — every enabled script whose latest run failed, with its error
  and a `/scripts/{id}/edit?fix={runId}` link — then the dashboards and
  scripts side by side. It reads only the two list endpoints (the scripts
  list's `lastRun` carries the run's `id` and `error` for it) and refetches
  on `dashql:changed`. Databases live at `/databases` only.
- Signed out, `/` is the landing page instead (`LandingPage`,
  `PublicPages.tsx`): what DashQL is, in a few lines, and the way in, with
  a 14-second silent loop of the agent building a dashboard from one request
  (`frontend/assets/landing/`, served from `/static/landing/`), and six
  things to ask for. Those, and the starters a fresh chat offers (on the
  create pages and a new thread on the Agents page; picking one fills the
  composer, unsent; the ones that need a database name the user's first and
  are left out without one), live in ONE file, `lib/examples.ts`. Every
  prompt in it was sent word for word in a fresh workspace and built what it
  says; its phrasing is load-bearing ("at 7" became 7 UTC, "an expenses
  table" made the agent stop and ask), so a changed or added prompt is sent
  again, in a fresh account, before it ships. Keep the page short. It is
  the one page that sells rather than works, so its look (big type, the
  video framed as a browser window with a shadow, requests as large italic
  quotes) is a block of its own in `styles.sass` (`.landing*`), the
  exception to utility classes; it uses the colour roles, so dark mode
  holds. `/privacy`, `/terms` and `/security` (`LegalPage`) read the same
  signed in or out. Their text is `frontend/components/legal.ts`, and every
  claim in it describes what the code does: what is stored, which third
  party receives what (DeepInfra gets what the agent reads), how long things
  are kept. A change to any of those fixes `legal.ts` in the same commit,
  like these docs, and bumps `LEGAL_UPDATED`.
- When a form is opened, focus its first input once it's ready (not while the
  edit-mode loading gate is up). Wire a ref on the first field and focus it in
  a `useEffect` gated on `!loading`; see `DatabaseForm`, or `useFocusWhen`
  (`EditSidebar.tsx`), which the three Form tabs use.
- No switch/toggle widgets. For binary settings use radio buttons with concise
  help text, or plain checkboxes.
- No Bootstrap cards (`.card`, `card-body`). Use document-style section
  headers with content beneath.
- The primary interaction surface must never scroll where the controls are.
- A reload shows what was on screen. What a page shows comes from the
  server, through ONE loader used by the first load and every refresh
  (`useLoad`, `lib/useLoad.ts`, for every list and entity page; the chat's
  `apply`); view state worth keeping — a
  filter, a sort, a page — goes in the URL (`lib/urlState.ts`), never only
  in component state. What may stay in memory is a draft the user has not
  submitted, and then leaving asks first (`useConfirmDiscard`) or the
  draft is remembered in the browser (the SQL console's text). A
  background refresh that fails says so on the page (`useLoad`'s `stale`,
  shown by `StaleNotice`) instead of leaving old data looking
  current.
- Every page names itself in the browser tab with `usePageTitle`
  (`frontend/components/lib/title.ts`) → "{title} · DashQL": a static name
  for list and auth pages, the entity's saved title on its own page (null
  while it loads). A new page calls it before any early return.

## General

- Single, obvious, light. If it isn't providing value today, it shouldn't exist.
- Fail early and loudly. Validate prerequisites. No hidden fallbacks, no
  silently swallowed errors — propagate or fail.
- The path for the `<a href>` approach is wired globally: `App.tsx` holds
  the same-origin click interceptor, and routing is `navigate` / `usePath`
  in `frontend/components/lib/router.ts` (pushState). Code that moves to
  another page of the app calls `navigate`; a full-page `window.location`
  is only for leaving it (a provider's consent page) and the 401 bounce to
  `/login`.
- Always commit your work. Don't ask. Please never leave the working copy dirty
  when ending your turn. If there's a follow-up correction from the user, you
  can always amend that commit. But unless explicitly clearly requested, always
  commit.
