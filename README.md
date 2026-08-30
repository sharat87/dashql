# DashQL

A superlightweight webapp that turns configured SQL queries into things you
can use every day:

- **Configure Postgres databases** you manage, and run queries against any of
  them — not just one hard-wired connection.
- **SELECT queries become browsable dashboards** — declare a query and its
  parameters, and DashQL runs it against the chosen database and renders the
  result as an inspectable, paged table you can read from your phone.
- **INSERT / UPDATE queries become tiny APIs.** Give a query an API key and it
  becomes a POST endpoint your other apps can call to write rows.

DashQL is built as the author's **error-reporting and feedback-collection
service**: each of his small web apps POSTs incidents, messages, and feedback
to a DashQL `write` query, and he watches the trail through a `select`
dashboard. No new service per app, no SDK, no queue — just one SQL statement
per thing you want to capture, and one more to see it.

## One idea, two kinds of query

A *query* is a SQL template plus a schema of named parameters that runs
against one of your configured databases. The same parameter mechanism powers
both faces of the app:

- A `select` query is a **dashboard**. It binds its declared parameters, runs
  the `SELECT` against its database, and renders the rows as a table (paged
  when there are many). Responses are also filterable by re-running with
  different parameter values.
- A `write` query is an **API**. It binds its declared parameters, runs the
  `INSERT`/`UPDATE` against its database, and is callable over HTTP by anyone
  holding the API key.

Parameters use `$name` placeholders in the template, declared as JSON:

```json
[{"name":"level","type":"text","required":false,"default":"error"}]
```

Types: `text`, `number`, `bool`, `date`. Parameters are bound through pgx
placeholders — never concatenated — so a template cannot inject SQL even
though it is admin-authored. Missing required parameters fail loudly with a
400. An optional parameter a request omits (and that has no default) binds as
SQL `NULL`, so the natural way to write an optional filter is:

```sql
SELECT * FROM errors
WHERE ($level::text IS NULL OR level = $level)
ORDER BY created_at DESC
```

Clearing the filter in the dashboard (or an API client omitting the field)
binds `$level` to `NULL`, which the `IS NULL` branch handles — no broken SQL,
no hidden fallbacks.

## The two sides of the app

### Admin (browser, session auth)

The admin signs in with email + password (an in-house session cookie) and
manages everything from a single-page app with a persistent sidebar (a drawer
on phones). The sidebar groups three things — **Databases**, **APIs**, and the
**dashboards** listed inline, each clickable to view:

- **Databases**: configure the Postgres connections your queries run against
  (host, port, database, user, password). DashQL verifies the connection
  before saving, so a typo fails at setup, not on first query.
- **Create / edit / delete** dashboards and APIs: name, title, the SQL
  template, the parameter schema, and which database it runs against.
- **Run a dashboard** live: enter parameter values, hit run, browse the
  resulting table.
- **Wire up an API**: copy the POST endpoint and the API key (shown once at
  creation, or by regenerating — only its hash is stored, so it can't be
  recovered later).

### Public API (API-key auth)

Write queries are callable by any of your apps without a browser session:

```sh
curl -X POST https://your-host/api/q/errors \
  -H "Authorization: Bearer <api_key>" \
  -H "Content-Type: application/json" \
  -d '{"level":"error","url":"https://app.example/x","message":"boom"}'
```

The key is a long random token; DashQL stores only its SHA-256 hash. Each
`write` query has its own key, so you can revoke one app's access without
touching the others (regenerate the key). The key is checked before the
name: without a valid key every name answers 401, so the set of endpoints
can't be enumerated; a valid key whose api has a different name gets 404.
Dashboards are never exposed as write APIs.

## Tech stack

- **Backend:** Go (current stable), standard `net/http`, `pgx/v5` for
  Postgres. No framework, no ORM, no DI container, no codegen.
- **Database:** Postgres. Schema + seed changes go through numbered, embedded
  SQL migrations (`migrations/*.sql`) run automatically at startup, tracked
  in `migration_log`. The DB owns `updated_at` via a trigger.
- **Frontend:** Preact + TypeScript/TSX, Bootstrap 5 via SCSS, esbuild,
  hand-rolled routing.

## Run locally

Requires Postgres at `localhost:5432` with a `dashql` database.

```sh
make dev            # sources .env, runs migrations, starts server on :7050
```

Edit `frontend/` then `node build.mjs` to rebuild the bundle (no watch loop;
see AGENTS.md). `.env` holds `DB_URL`; `PORT` overrides the listen port.

## Docker

A multi-stage `Dockerfile` builds the frontend bundle first, then compiles the
Go server with the embedded `frontend/dist` assets.

```sh
docker build -t dashql .
docker run --rm -p 7050:7050 \
  -e DB_URL=postgres://... \
  -e DEEPINFRA_API_KEY=... \
  -e AGENT_MODEL=deepseek-ai/DeepSeek-V4-Flash-0731 \
  -e RESEND_API_KEY=... \
  -e RESEND_FROM='DashQL <noreply@example.com>' \
  -e BASE_URL=http://localhost:7050 \
  dashql
```

The container defaults to `PORT=7050`; set `-e PORT=...` if your platform
injects a different port.

## Layout

```
cmd/server/          entrypoint (env checks, DB connect, migrations, listen)
internal/db/         pgx pool connect
internal/server/     handlers, auth, databases (CRUD), queries (CRUD, run, public API)
migrations/          numbered embedded SQL migrations + runner
frontend/            Preact app, compiled to frontend/dist
scripts/serve.sh     the local launcher
```

## Signup

Only `shrikantsharat.k@gmail.com` may sign up, enforced in
`internal/server/allowlist.go` — the single obvious place to relax it. No
forgot-password, no email verification (deliberate, later).

## Philosophy

See `AGENTS.md`. Single, obvious, light. Fail fast, no hidden fallbacks.
