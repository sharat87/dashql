# DashQL

> Product idea TBD — this file is being drafted by the owner in parallel with
> the scaffold. Once written, the real feature build-out begins. For now this
> is a runnable shell: auth (signup/login/logout) and a home placeholder.

## Tech stack

- **Backend:** Go (current stable), standard `net/http`, `pgx/v5` for Postgres.
  No web framework, no ORM, no DI container, no codegen.
- **Database:** Postgres. Schema and seed changes go through numbered, embedded
  SQL migrations that run automatically at server startup, tracked in a
  `migration_log` table. The DB owns `updated_at` via a trigger.
- **Frontend:** Preact + TypeScript/TSX, Bootstrap 5 (via SCSS), bundled with
  esbuild. Hand-rolled routing.
- **Auth:** in-house. Email + password (bcrypt), signup and login pages, a
  session cookie stored in a DB row, renewed per request.
- **Signup allowlist:** only `shrikantsharat.k@gmail.com` may sign up, enforced
  in `internal/server/allowlist.go` — the single obvious place to relax it.
  No forgot-password, no email verification (deliberate, later).

## Run locally

Requires Postgres running at `localhost:5432` with a `dashql` database (the
`pg` Docker container used by the owner's other projects, or any Postgres).

```sh
make dev            # or: pnpm install && node build.mjs && scripts/serve.sh
```

`scripts/serve.sh` sources `.env`, runs migrations, and starts the server in a
tmux window on port `7030`. The dev server rebuilds the frontend only on
`make dev` (build.mjs `--watch`); edit `frontend/` then run `node build.mjs`.

Environment: `.env` holds `DB_URL`. `PORT` overrides the listen port.

## Layout

```
cmd/server/          entrypoint (env checks, DB connect, migrations, listen)
internal/db/         pgx pool connect
internal/server/     handlers, auth, routing
migrations/          numbered embedded SQL migrations + runner
frontend/            Preact app, compiled to frontend/dist
scripts/serve.sh     the local launcher
```

## Philosophy

See `AGENTS.md`. Single, obvious, light. Fail fast. No hidden fallbacks.
