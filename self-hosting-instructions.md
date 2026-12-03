# Self-Hosting DashQL

This guide is written so you can either follow it yourself or hand it to an interactive coding agent:

```sh
claude "Read self-hosting-instructions.md and help me set up DashQL"
```

## Instructions for an agent

If you are an AI coding agent guiding the user through this file:

- **Work interactively.** Ask one small group of questions at a time rather than dumping everything at once.
- **Never overwrite an existing `.env` or regenerate an existing `SECRETS_KEY`** without explicit confirmation. Losing or rotating `SECRETS_KEY` makes every stored database password and connection secret unreadable.
- **Never commit `.env`** (it is already in `.gitignore` and `.dockerignore`). Set `chmod 600 .env` after writing it.
- **Don't echo secrets back** in logs or summaries once written to `.env`.
- Before finishing, verify the server boots cleanly, passes `GET /api/health`, and remind the user to back up both Postgres and `SECRETS_KEY`.

---

## 1. Choose a deployment shape

Ask the user where they are running DashQL:

1. **Single host / VPS / local server with Docker Compose (recommended)** — run DashQL alongside a dedicated Postgres container with a persistent volume.
2. **Managed platform (Railway, Fly, Render, etc.) or existing Postgres** — build/deploy using the included `Dockerfile` and set the environment variables in the platform's dashboard.

---

## 2. Gather configuration

DashQL requires **8 environment variables** at boot and refuses to start if any are missing or invalid. There is no dotenv loader in the binary — Docker Compose (`env_file`) or the host shell supplies them.

| Variable | Notes |
| --- | --- |
| `DB_URL` | Postgres connection string for DashQL's own database (migrations run automatically at startup). With Compose, generate a strong password and point at the `postgres` service, e.g. `postgres://dashql:<password>@postgres:5432/dashql?sslmode=disable`. |
| `BASE_URL` | Public origin, e.g. `https://dashql.example.com` (or `http://localhost:7050` for local testing). Emailed links are built from this. Using `https://` enables HSTS and `Secure` cookies. |
| `SECRETS_KEY` | 32 random bytes, base64-encoded. Generate **once** with `openssl rand -base64 32`. **Persist and back it up** — changing or losing it makes all stored database passwords and connection secrets unreadable. |
| `DEEPINFRA_API_KEY` | DeepInfra API key for the workspace agent. |
| `AGENT_MODEL` | Model ID on DeepInfra (no default; e.g. `deepseek-ai/DeepSeek-V4-Flash-0731` or another tool-calling model). |
| `RESEND_API_KEY` | Resend API key for signup verification, password resets, and script failure mail. |
| `RESEND_FROM` | Verified sender address, e.g. `DashQL <noreply@example.com>`. Parsed at boot. |
| `RESEND_WEBHOOK_SECRET` | Resend inbound webhook signing secret (Svix). Required at boot. If you don't use inbound email triggers yet, you can set a non-empty placeholder now and replace it later when configuring inbound mail. |

**Optional OAuth pairs** (omit unless you want Dropbox or Google Drive/Sheets on the Connections page; setting only one half of a pair refuses startup):

- `DROPBOX_CLIENT_ID`, `DROPBOX_CLIENT_SECRET`
- `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET`

Register `{BASE_URL}/api/connections/oauth/callback` as the redirect URI in each provider's app settings.

---

## 3. Create `.env` and `compose.yaml` (Docker Compose path)

If using Docker Compose:

1. Generate `SECRETS_KEY` (unless `.env` already has one) and a Postgres password (if spinning up Postgres in Compose):
   ```sh
   openssl rand -base64 32
   ```
2. Write `.env` with the 8 required variables (plus `POSTGRES_PASSWORD` for the Postgres container and any optional OAuth pairs), then run `chmod 600 .env`.
3. Write a `compose.yaml` in the repo root (local to the deployment — do not commit secrets):

```yaml
services:
  postgres:
    image: postgres:17-alpine
    restart: unless-stopped
    environment:
      POSTGRES_USER: dashql
      POSTGRES_PASSWORD: ${POSTGRES_PASSWORD}
      POSTGRES_DB: dashql
    volumes:
      - pgdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U dashql -d dashql"]
      interval: 5s
      timeout: 5s
      retries: 10

  dashql:
    build: .
    restart: unless-stopped
    env_file: .env
    depends_on:
      postgres:
        condition: service_healthy
    ports:
      - "127.0.0.1:${PORT:-7050}:${PORT:-7050}"
    healthcheck:
      test: ["CMD-SHELL", "wget -qO- http://127.0.0.1:${PORT:-7050}/api/health >/dev/null || exit 1"]
      interval: 30s
      timeout: 5s
      retries: 3
      start_period: 15s

volumes:
  pgdata:
```

> **Reverse proxy & TLS:** Bind DashQL to `127.0.0.1:7050` and terminate HTTPS in front of it with Caddy, nginx, or a tunnel, setting `BASE_URL=https://your-domain`. DashQL's rate limiter trusts the first `X-Forwarded-For` IP, so configure your reverse proxy to replace any client-supplied `X-Forwarded-For` header with the real client IP.

---

## 4. Start and verify

```sh
docker compose up -d --build
docker compose logs -f dashql
```

Confirm:

1. Migrations ran cleanly and the server logged `Server listening on http://localhost:7050`.
2. Health check succeeds:
   ```sh
   curl -fsS http://127.0.0.1:7050/api/health
   # {"status":"ok"}
   ```
3. Open `BASE_URL`, sign up, and verify your email address via the link sent by Resend.

**Removing the $5 agent spend cap on your own team:** New teams start on the `free` plan, which has a $5 lifetime agent budget. For your own self-hosted personal team, lift the cap in Postgres:

```sh
docker compose exec postgres psql -U dashql -d dashql \
  -c "UPDATE teams SET plan = 'paid' WHERE personal_user_id = (SELECT id FROM users WHERE email = 'you@example.com');"
```

---

## 5. Single-deployment defaults to know about

- **Inbound email domain:** `inboundEmailDomain` in `internal/server/inbound_email.go` is hardcoded to `in.sharats.me`. If you want email-triggered scripts on your own domain, update that constant before building the image, configure Resend inbound routing for your domain, and point its webhook at `{BASE_URL}/api/inbound/email`.
- **Public copy:** If exposing the instance beyond yourself, review `frontend/components/legal.ts` and `frontend/components/SiteFooter.tsx` for contact and operator details.

---

## 6. Backups, restores, and upgrades

### Backups

You need **both** of the following to restore a working instance:

1. **Your Postgres database:**
   ```sh
   docker compose exec -T postgres pg_dump -U dashql -Fc dashql > dashql-$(date +%F).dump
   ```
2. **Your `SECRETS_KEY`** (stored safely in a password manager or secret vault, separate from the DB dump). Without the exact `SECRETS_KEY`, stored database passwords and connection secrets in the dump cannot be decrypted.

### Restore

1. Restore the dump into Postgres:
   ```sh
   docker compose exec -T postgres pg_restore -U dashql -d dashql --clean --if-exists < dashql-YYYY-MM-DD.dump
   ```
2. Ensure `.env` contains the **original** `SECRETS_KEY`.
3. Restart DashQL (`docker compose up -d dashql`).

### Upgrades

Back up Postgres first, then pull and rebuild:

```sh
git pull
docker compose up -d --build
```

Schema migrations run automatically on startup.

---

## 7. Health monitoring

Point any uptime monitor at `GET {BASE_URL}/api/health`. It is public (no auth) and responds `200 OK` with `{"status":"ok"}`.
