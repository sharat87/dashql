# DashQL

A superlightweight webapp that turns your data into things you can use every
day: dashboards to read, scheduled jobs to keep it moving, and endpoints
your apps read and write through. The data can be the Postgres databases you
already run, any HTTP API your code can reach, or both: a dashboard of your
GitHub repos with their stars and open PRs needs no database at all. No new
service per app, no SDK, no queue.

You connect your databases and your API keys or accounts once. After that
everything is authored inside the product, in SQL and JavaScript, with an
assistant that can write it for you. The one part that is Postgres only is
an API endpoint, which is a SQL statement.

Signed out, `/` is a short landing page: a clip of the agent at work and six
requests it builds from as written (`frontend/components/lib/examples.ts`,
which also holds the starters a fresh chat offers). The Privacy, Terms and Security
pages (`/privacy`, `/terms`, `/security`, text in
`frontend/components/legal.ts`) are public.

Signing in lands on **Home**: the enabled scripts whose last run failed,
each with its error and a "Fix with agent" link that hands that run to the
agent, then your dashboards and your scripts.

## The four things you build

### Databases

The Postgres connections everything else runs against — host, port, database,
user, password. DashQL verifies the connection before saving, so a typo fails
at setup rather than on first use.

Nothing else in the app stores a connection: dashboards and scripts name a
database by **title**, with a template tag — ``db`Analytics` `` — and never
touch credentials. Renaming a database rewrites the tag everywhere it is
used, and a database still referenced by something can't be deleted.

The list shows each database's **status**: whether the last attempt at
connecting to it — by a dashboard, a script, an API, the console, anything —
worked, when, and the error if it didn't. **Test all** connects to every
database now and updates the column as each answers.

A database's page is a small DB client. Its **Console** tab runs whatever SQL
you type (Run, or Cmd/Ctrl+Enter) — any statements, read-write, in one
transaction, 60s, up to 1000 rows of the last statement's result — with the
agent and the schema beside it, so you can ask for a query and paste it in.
The **Connection** tab is the connection form.

### Dashboards — JavaScript that describes widgets

A dashboard is a `function main()` (async allowed) returning one widget or an
array of them, rendered top to bottom:

```js
function main() {
  return [
    markdown("## Errors\nLast 24h, newest first."),
    sqlToTable(db`Analytics`, `
      SELECT created_at, level, message FROM errors
      WHERE ($level::text IS NULL OR level = $level)
      ORDER BY created_at DESC
    `),
  ]
}
```

Three widget kinds:

- ``sqlToTable(db`Title`, sql, options?)`` — a table the server runs for
  you: read-only, server-side sorting and paging, `$name` bind params, and
  optionally delete, edit and one-click actions on its rows (below).
- `rowsToTable(rows)` — rows your code computed itself (an HTTP API, some
  post-processing in JS). An array of plain objects, capped at 1000. Its
  columns are the objects' keys in the order your code has them, so put the
  one that names the row first.
- `markdown(text)` — headings and notes, rendered client-side.

**Parameters are derived, never declared.** Every `$name` in every table's SQL
becomes one input on a form shared by the whole dashboard. There is no
parameter schema to write and nothing to keep in sync — the SQL is the sole
source. An omitted optional parameter binds as SQL `NULL`, which is why the
`($level::text IS NULL OR ...)` idiom above is the natural way to write an
optional filter: clearing the input widens the query instead of breaking it.

Params are bound through pgx placeholders, never concatenated.

**A table can act on its rows.** Give `sqlToTable` actions in its third
argument, the table's options, and the view grows the controls for them:

```js
sqlToTable(db`MyData`, `SELECT id, content, created_at FROM messages`, {
  actions: {
    delete: `DELETE FROM messages WHERE id = $id`,
    update: `UPDATE messages SET content = $content WHERE id = $id`,
    "Mark as read": `UPDATE messages SET read_at = now() WHERE id = $id`,
  },
})
```

Each action is one write statement whose `$names` are columns of the table,
filled from the row acted on. `delete` adds a checkbox per row and a delete
button. Every delete is confirmed first, because there is no undo. `update`
adds an edit form: the `$names` before `WHERE` are its fields, prefilled from
the row. Any other key is a one-click button labelled by the key, for a
fixed change with nothing to type. It runs at once, with no form and no
confirmation, so destructive changes belong in `delete`. On a wide screen
each row has its own buttons. On a phone you select rows instead, and a bar
at the bottom offers Edit (one row selected), the one-click actions and
Delete. All rows of an action run in one transaction, and each
must change exactly one database row, or nothing is changed. That catches a
`WHERE` that isn't really the key, and a row someone already deleted.
Everything else about a dashboard stays read-only: actions run only through
their own endpoint, and only as the saved code declares them.

**Take it with you.** Every table has a CSV link in its footer. For a SQL
table it downloads every row, not just the page on screen: the same params
and sort, run read-only on the server, up to 100,000 rows. A table with more
rows than that is refused, not cut short — narrow it with a param. A
`rowsToTable` table downloads the rows already on the page, in the order
shown. The Print button (or the browser's own print) prints the dashboard
alone: the navigation, the sidebar and every control drop away, and the
widgets print in full rather than clipped to one screen.

Saving verifies the dashboard: the code must evaluate, every ``db`Title` ``
must resolve to one of your databases, every table's SQL must parse against
its database, and so must its actions, whose `$names` must be columns of the
table. A dashboard that needs a connection you haven't added yet still saves,
and shows which one to connect until you do. The code is re-evaluated on every view, so keep it
fast — a 30s cap is enforced.

### Scripts — scheduled JavaScript

A script is `function main(event)` run on a schedule, on demand, or when an
email arrives. It runs in a goja sandbox with no host access of its own: the
only globals are `console`, `fetch`, `sleep`, `btoa`/`atob`, `db`, and
`$storage` and `connection`. No filesystem, ever. Every run is bounded — wall-clock timeout,
response size, log size. `fetch` carries binary both ways: a request body
is a string or bytes (a `Uint8Array` or `ArrayBuffer`), and a response
reads as `text()`, `json()`, `bytes()` or `base64()` — so a script can hand
a file to one HTTP API and store the result with another.

```js
async function main(event) {
  const since = (await $storage.get("cursor")) ?? "1970-01-01"
  const rows = await db`Analytics`.query(
    `SELECT id, email FROM signups WHERE created_at > $1`, since)
  for (const r of rows) await fetch("https://crm.example/hook", {
    method: "POST", body: JSON.stringify(r) })
  await $storage.set({ cursor: new Date().toISOString() })
  return `synced ${rows.length}`
}
```

- ``db`Title` `` here is **read-write**: `.query` returns rows as plain
  objects, `.exec` a row count. Both are bounded (30s per statement, 10000
  rows per query). The title must be a literal — the server scans the source
  for the tag to track which databases a script uses.
- `$storage` is the script's own key/value store, a piece of JSON state
  carried across runs so a script never has to pollute one of your real
  databases with its own bookkeeping. `$storage.set({k: v})` writes,
  `$storage.get("k")` reads, and `$storage.set({k: null})` clears — a key
  that was never set also reads back as `null`.
- **Schedules are 5-field cron, always UTC.** You don't write cron; the agent
  does, converting "every weekday at 7pm my time" using your browser's
  timezone. The UI shows the next three fire times in local time.
- **Email triggers**: a script can mint a unique address,
  `{token}@in.sharats.me`, and a message sent there runs it with an `event` of
  `{type: "email", from, to, subject, text, html, attachments}` (attachment
  `text()` / `base64()` / `bytes()` fetch an attachment's content on demand, so a CSV
  or a PDF in the mail is usable). Delivery is deduped, so a webhook retry
  can't double-fire.
  Every delivery leaves a receipt — the message that ran, the one skipped
  because the script was disabled, or one sent to an address no script
  owns — listed on the script's page, so "did my mail arrive?" has an
  answer. Regenerating the address orphans the old one.
- The last 20 runs per script are kept, with their logs and result, and the
  last 20 versions of the code, so a change can be undone.
- **Failure mail**: when a scheduled or email-triggered run fails, every
  editor of the script's team gets an
  email with the error, the end of the log, a link to the script, and a link
  that opens it with that run already handed to the agent to fix. Only the
  first failure of a streak mails — a schedule broken every minute sends one
  email, not hundreds — and a run you started by hand never does.

### APIs — endpoints that read or write

An API is a single SQL statement exposed at `POST /api/q/{name}`, guarded by a
Bearer key, callable by any of your apps without a browser session. The JSON
body supplies the `$name` params either way; what comes back depends on the
statement.

A **write** is an `INSERT`/`UPDATE`/`DELETE`, and answers the rows it affected:

```sh
curl -X POST https://your-host/api/q/errors \
  -H "Authorization: Bearer <api_key>" \
  -H "Content-Type: application/json" \
  -d '{"level":"error","message":"boom"}'
# {"ok":true,"rowsAffected":1}
```

A **read** is a `SELECT` (or `WITH … SELECT`, `VALUES`, `TABLE`), and answers
its rows as objects keyed by column — at most 1000, with `truncated: true`
when there were more (take `$limit`/`$offset` params to page):

```sh
curl -X POST https://your-host/api/q/recent-errors \
  -H "Authorization: Bearer <api_key>" \
  -H "Content-Type: application/json" \
  -d '{"level":"error"}'
# {"columns":["id","message"],"rows":[{"id":7,"message":"boom"}],"truncated":false}
```

A read runs in a read-only transaction, so it can never change anything: a
`WITH` that hides an `INSERT` is refused when you save it. Each API has its own key, so you
can revoke one app's access without touching the others. Every call leaves a
receipt on the endpoint's page — when, the status, the error, the body your
app actually sent, the rows written or returned — so a field name typo is
found there, not guessed at.

The key is **checked before the name**: without a valid key every name answers
401, so your endpoints can't be enumerated; a valid key naming a different API
gets a 404. Dashboards are never exposed this way.

The key is stored as issued rather than hashed, so an endpoint's page can show
it at any time (migration 024). The trade is deliberate and worth stating: a
reader of the `apis` table holds working keys. Sessions and email tokens
remain hashed, and database passwords and connection secrets are encrypted —
this is the one secret in the schema stored as itself.

## Connections — credentials code uses by name

A connection is a named credential for somebody else's service, set up once
on the Connections page and used by any script or dashboard:

```js
const res = await fetch("https://api.dropboxapi.com/2/files/list_folder", {
  method: "POST",
  headers: {
    Authorization: "Bearer " + (await connection`Dropbox`.token()),
    "Content-Type": "application/json",
  },
  body: JSON.stringify({ path: "" }),
})
```

- A **key** connection is an API key you paste. An **OAuth** connection is a
  grant from Dropbox or Google (Drive, which the Sheets API accepts too):
  the server keeps the refresh token and hands code a current access token.
  Either way `token()` is just the string to authenticate with — DashQL does
  not wrap the service's API; the code calls it with `fetch`.
- One provider can hold several accounts — yours and a partner's Dropbox,
  each its own connection. Connecting always asks which account to grant,
  even when your browser is already signed in to one. The Connections page
  flags two connections granted by the same account, and a Reconnect that
  comes back as a different account goes through but says so, since
  everything using that connection now reaches the new account.
- The secret is **never shown again** once saved, and the agent sees
  connection names only. The server has to present it, so it cannot be
  hashed; it is stored encrypted under `SECRETS_KEY` instead (see *Auth*).
- A token that code prints, throws or returns is replaced by
  `[connection Title]` in the run's log, error and result. That catches the
  token verbatim, not an encoding of it — and code that holds a token can
  still send it anywhere with `fetch`, so a connection is as trusted as the
  code you let use it.
- When the agent writes code that needs a connection you don't have, it
  shows a card in the chat: a Connect button for Dropbox or Google, or a
  field for an API key that goes straight to the server — so a key is never
  pasted into the conversation.
- Like ``db`Title` ``, the title is a literal, so the page knows what uses
  each connection, refuses to delete one in use, and rewrites the code when
  one is renamed.

## The agent

One assistant for the whole workspace, on its own page and in a sidebar beside
every dashboard, script and API (their Edit button opens it). The agent saves
as it goes, so the page beside it simply shows the new version after each turn;
the sidebar's Form tab is there for editing by hand. It knows your catalog — every database with a compact schema index,
and every dashboard, script and API with its id — so it answers questions
about what you have without a single tool call, and it can fetch full table
DDL on demand.

It creates and edits dashboards, scripts and APIs through the *same*
verify-then-persist path the forms use, so it cannot save something the UI
would have rejected. Changing things needs your explicit approval before it
runs: `execute_sql` (any SQL, DDL included), running a script, setting a
script's `$storage`, and deleting anything. Reading doesn't: `query_sql`
runs one statement in a read-only transaction, so Postgres itself refuses
any write in it. It never creates or edits a database connection — credentials stay
on the Databases page — though with your approval it can remove one nothing
uses any more.

It is equipped to debug, not just to write: it can run a dashboard's widget
to see the numbers it shows, read a script run in full and the script's
`$storage`, see what an API's callers actually sent, and pull an inbound
email back from Resend (only for mail that ran one of your scripts) to
replay it after a fix. Every save keeps a version of the code, so "put it
back" is a question it can answer.

A turn runs detached from the request, so closing the tab doesn't lose it; the
transcript is checkpointed after every round, and a restart mid-turn is closed
out cleanly at boot. You can leave a page while the agent works: the sidebar's
Agent link spins while any turn runs, as does each dashboard, script or API
the agent is working on, a turn that ends while you're elsewhere
leaves a notice in the corner linking back to it, and coming back shows the
turn so far, or its answer.

It works on the workspace and nothing else: its prompt has it decline
general-purpose requests. That is a prompt rule, and a determined user can
talk past one, so the real bound is money. Every LLM call is charged to
the team at DeepInfra's own price for it (`agent_usage`, which also records
who made it), and a team gets **$5 of agent use in total** (`agentBudgetUSD`,
`agent_budget.go`). That is a lifetime figure, not a monthly one, and it
applies to the `free` plan. A team whose `teams.plan` is `paid` has no cap. Once it is spent the agent
refuses new turns, while everything already built keeps running. The
Account page shows the spend.

## Auth

Email + password, bcrypt, an in-house session cookie renewed per request. The
`sessions` row stores only the cookie token's sha256 — the plaintext exists
nowhere but the browser.

The credentials the server has to present — a database's password, a
connection's key or refresh token, and its cached access token — can't be
hashed, so they are encrypted at rest with AES-256-GCM under `SECRETS_KEY`
(`internal/server/secretbox.go`). A leaked backup or a read of the database
yields ciphertext. It does not guard against a compromised server, which
holds the key. Rows from before encryption are sealed at boot; after that a
value that isn't sealed is refused, never read as plaintext. Lose or change
the key and every stored password and secret must be entered again — there
is no rotation yet.

Everything you make belongs to a team. Signup creates your personal team,
with you as its only member; deleting an account deletes its personal team
and everything in it. You can create more teams and invite people to them
by email from the Team page, as an **editor** or a **viewer**: the invite
link (valid 7 days) asks them to sign in or sign up with that address.
Editors manage the members — change roles, remove someone, revoke an
invite, rename the team or delete it (typing its name) — and anyone can
leave. A team always keeps at least one editor, and a personal team can't
be deleted or lose its owner. Someone in more than one team switches
between them in the sidebar. The agent's chats belong to the team too:
every member sees every thread, who started it and who said what, and any
editor can carry one on.

**Editors** can do everything. **Viewers** can see and run everything but
change nothing: they open dashboards, scripts and APIs and read their code,
runs, logs and versions; run scripts; use a dashboard's tables, including
its row actions (delete, edit, one-click buttons); see databases and
connections by name and status; and read the agent's chats. They can't
create, edit, rename or delete anything, use a database's SQL console, test
a database or see its connection settings, add or reconnect a connection,
see or regenerate an API key, set a script's `$storage`, mint an email
address for a script, talk to the agent or manage members. The server
enforces it — a viewer's attempt is refused with a 403 — and the UI hides
the controls.

Signup is open to anyone. A new account can do nothing until it verifies its
email: every API call except "who am I", sign out and resend is refused. The
check is made against the database on every request, so signing in from
another browser gets no further. Forgot-password mails a one-shot link that
also verifies the address and drops every other session; changing the
password drops every session but the current one. Login, signup,
forgot-password, resend-verification and change-password are rate limited
(`internal/server/ratelimit.go`).

Hardening that applies to every request lives in one file,
`internal/server/hardening.go`: CSP, `frame-ancestors 'none'`, `nosniff`,
`Referrer-Policy`, HSTS on https, a 4 MiB body cap on `/api/*`, and a
same-origin check on every state-changing API call.

## Tech stack

- **Backend:** Go (current stable), standard `net/http`, `pgx/v5`. No
  framework, no ORM, no DI container, no codegen.
- **Database:** Postgres. Schema changes go through numbered, embedded SQL
  migrations (`migrations/*.sql`) run automatically at startup and tracked in
  `migration_log`. The DB owns `updated_at` via a trigger.
- **Scripts/dashboards:** `dop251/goja` for the JS sandbox, `robfig/cron` for
  schedules.
- **Frontend:** Preact + TypeScript/TSX, esbuild, hand-rolled routing. Styling
  is a hand-rolled `frontend/styles.sass` using Bootstrap-flavoured utility
  class names — **Bootstrap itself is not a dependency**; a utility exists
  only if `styles.sass` defines it.
- **Email:** Resend's HTTP API, outbound and inbound. No SDK.

## Run locally

Requires Postgres at `localhost:5432` with a `dashql` database.

```sh
make dev            # sources .env, runs migrations, starts server on :7050
make test           # go vet + go test, needs DB_URL
```

Edit `frontend/`, then `node build.mjs` to rebuild the bundle — `make dev`
builds it once and does not watch. Each build replaces `frontend/dist`
entirely and names the script and stylesheet by content hash, so browsers
cache them for good and a new build is picked up on the next load.

### Environment

All eight are required at boot; the server refuses to start without them, and
there are no defaults or fallbacks.

| Variable | What it is |
| --- | --- |
| `DB_URL` | Postgres connection string for DashQL's own database. |
| `BASE_URL` | The public origin. Emailed links are built from this, never from the request's `Host` header. Must be an absolute http(s) origin; https here also turns on HSTS and `Secure` cookies. |
| `DEEPINFRA_API_KEY` | The agent's LLM provider key. |
| `AGENT_MODEL` | Which model the agent talks to. No default — a silent fallback would mean a deploy running something nobody picked. |
| `RESEND_API_KEY` | Sending verification, reset, team-invite and script-failure mail, and fetching inbound email bodies and attachments (for a run, and for the agent's `get_email`). |
| `RESEND_FROM` | Sender address; parsed at boot, so a malformed one fails here rather than on first signup. |
| `RESEND_WEBHOOK_SECRET` | Svix secret for the inbound-email webhook — distinct from the sending key. It is the webhook's *only* authorization. |
| `SECRETS_KEY` | 32 random bytes, base64 (`openssl rand -base64 32`): the key database passwords and connection secrets are encrypted under. Checked at boot. Losing it loses every stored credential. |

`PORT` overrides the listen port (default `7050`). API keys are
presence-checked only, since validating them means calling the provider.

Four more are optional, in pairs — each pair is the OAuth app you registered
with a provider, and turns on connecting that provider on the Connections
page. Half a pair refuses the start.

| Variable | What it is |
| --- | --- |
| `DROPBOX_CLIENT_ID`, `DROPBOX_CLIENT_SECRET` | Your Dropbox app's key and secret. |
| `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET` | Your Google OAuth client (type "Web application"), with the Drive API enabled. |

Register `{BASE_URL}/api/connections/oauth/callback` as the redirect URI in
each app.

There is no dotenv library — the shell sources `.env` before startup. Adding a
new environment variable needs explicit approval.

## Self-hosting & Docker

For a guided setup — generating a persistent `SECRETS_KEY`, writing `.env` and
`compose.yaml` with Postgres, health checks, and backup/restore notes — see
[`self-hosting-instructions.md`](self-hosting-instructions.md), or hand it to an
interactive coding agent:

```sh
claude "Read self-hosting-instructions.md and help me set up DashQL"
```

A multi-stage `Dockerfile` builds the frontend bundle first, then compiles the
Go server with the embedded `frontend/dist` assets.

Generate `SECRETS_KEY` **once**, store it in a persistent `.env` file (and back
it up — regenerating it makes stored database passwords and connection secrets
unreadable), then pass it into the container:

```sh
# Run once and save the output in your .env file (never regenerate it):
openssl rand -base64 32

docker build -t dashql .
docker run --rm -p 7050:7050 \
  -e DB_URL=postgres://... \
  -e BASE_URL=http://localhost:7050 \
  -e DEEPINFRA_API_KEY=... \
  -e AGENT_MODEL=... \
  -e RESEND_API_KEY=... \
  -e RESEND_FROM='DashQL <noreply@example.com>' \
  -e RESEND_WEBHOOK_SECRET=... \
  -e SECRETS_KEY=<your-saved-key> \
  dashql
# optional, to offer Dropbox and Google on the Connections page:
#   -e DROPBOX_CLIENT_ID=... -e DROPBOX_CLIENT_SECRET=... \
#   -e GOOGLE_CLIENT_ID=... -e GOOGLE_CLIENT_SECRET=...
```

The container defaults to `PORT=7050`; set `-e PORT=...` if your platform
injects a different port. `GET /api/health` returns `200 {"status":"ok"}`.

## Layout

```
cmd/server/          entrypoint (env checks, DB connect, migrations, listen)
internal/db/         pgx pool connect
internal/jsrun/      the goja sandbox: globals, limits, $storage, events
internal/server/     handlers, auth, hardening, the agent, the scheduler,
                     inbound email, and CRUD for each entity
migrations/          numbered embedded SQL migrations + runner
frontend/            Preact app, compiled to frontend/dist
scripts/serve.sh     the local launcher
```

## Keeping this file honest

This README and `AGENTS.md` are part of the change, not a chore after it. When
a change alters what the product *is* — an entity, a trigger, a sandbox
global, an environment variable, an auth rule, a stored secret — update the
docs **in the same commit**. `AGENTS.md` has the full rule and the specific
claims that need checking.

A stale doc is worse than a missing one: it is confidently wrong, and both
people and the agent read these files to decide what to do.

## Philosophy

See `AGENTS.md`. Single, obvious, light. Fail fast, no hidden fallbacks. If it
isn't providing value today, it shouldn't exist.

## License

MIT — see [`LICENSE`](LICENSE).
