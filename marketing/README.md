# Marketing assets

Screenshots of a real local instance, and drafts. Nothing here is built or
served.

- `demo-shop.sql`: the fake coffee shop the screenshots show. Every name is
  generated.
- `*.png`: taken in the `demo@dashql.local` workspace (dev build; password
  `devdevdev`), with `demo_shop` added as the database titled `Shop`. The
  GitHub one reads live public data, so it changes as the repos do.
  Everything in them was built by the agent from one or two plain requests.
- `blog-agent-guardrails.md`: a draft post on what keeps the agent safe to
  hand real work.

To retake them:

    createdb demo_shop && psql demo_shop -f marketing/demo-shop.sql
    make dev   # sign up demo@dashql.local, add demo_shop as "Shop"

The landing page's video is `frontend/assets/landing/agent-demo.mp4`
(poster `agent-demo.jpg`, the last frame). It was recorded with
`playwright-cli video-start` at 1280×800 on `/d/new` in the demo workspace,
asking for "A dashboard of my GitHub repos (I'm sharat87): stars, language
and open issues for each, most-starred first. They're public, no token
needed.", then clicking Done. ffmpeg cut the agent's wait to a sixth
(about 20s to 3s) and encoded H.264, CRF 28, no audio. The agent answers
the same request differently from run to run, so check the result before
replacing the clip.

| File | What it shows |
| --- | --- |
| `landing.png` | The signed-out landing page |
| `dashboard-from-api.png` | A dashboard of `sharat87`'s GitHub repos, stars and open PRs, from GitHub's public API with no database |
| `agent-builds-dashboard.png` | One request → a three-table sales dashboard |
| `dashboard-actions.png` | The chase list, with per-row edit |
| `dashboard-phone.png` | The same dashboard at phone width |
| `agent-asks-approval.png` | The agent asking before it creates a table |
| `script-scheduled.png` | A daily FX-rates script, its first run and schedule |
| `api-from-sql.png` | An HTTP endpoint from one SELECT, key and curl example |
