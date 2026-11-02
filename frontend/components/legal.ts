// The text of the public policy pages (/privacy, /terms, /security), as
// markdown rendered by LegalPage. Every claim here describes what the code
// does today; a change to what is stored, sent to a third party or kept for
// how long makes these wrong, and they are fixed in the same commit, like
// AGENTS.md and README.md.

// Bump when a page's substance changes.
export const LEGAL_UPDATED = "2 November 2026"

export const CONTACT = "admin@sharats.me"

export const PRIVACY = `
DashQL is a hosted service run by an individual, [Shri](https://sharats.me)
("we"). This page says what DashQL keeps about you, where it goes, and how to
get it removed.

## What we store

- **Your account:** your email address and a bcrypt hash of your password.
  Your password itself is never stored.
- **Your teams:** the teams you belong to, their names and your role in
  each, and pending invites: the invited email address, the role, who sent
  it and when it expires (the link's token is stored only as a hash). The
  other members of a team see your email address and role, and every
  member sees the team's agent conversations and who wrote each message.
- **What you build:** your database connections (host, port, database
  name, user and password), dashboards, scripts, APIs and their code, the
  last 20 saved versions of each, and each script's \`$storage\` values.
- **Connections:** API keys you paste and OAuth refresh tokens from the
  providers you connect (Dropbox, Google). We use them only when your code
  asks for them.
- **Activity:** the last 20 runs of each script (log, result, error), the
  last 20 calls to each API (including the request body, up to 64 KB),
  receipts for email sent to your scripts (sender, recipients, subject — not
  the body), the time and error message of the last attempt at connecting to
  each of your databases, and your conversations with the agent, including whatever the
  agent read while working.
- **Sessions:** a cookie that keeps you signed in for 30 days. We store only
  a hash of it. A second cookie remembers which of your teams you last
  switched to. DashQL sets no other cookies and has no analytics or
  tracking.

We don't sell your data, and we don't use it for anything but running
DashQL for you.

## Your databases

DashQL connects to the databases you configure in order to run what you
build on them. Query results pass through our servers to your browser. We
don't copy your data elsewhere, except for the activity listed above and what
the agent reads (below).

## Third parties

- **DeepInfra** runs the language model behind the agent. When you talk to the
  agent, your messages go to DeepInfra. So does the context the agent needs:
  your workspace catalog, table and column names, the code of what you're
  working on, and the results of any query or run the agent makes. Don't use
  the agent on data you can't send to a third-party AI provider.
- **Resend** sends DashQL's email (verification, password reset, team
  invites to the address you invite, script failure notices) and receives email sent to your scripts' addresses. Those
  emails' bodies and attachments stay with Resend. DashQL fetches them when a
  script runs.
- **Railway** hosts DashQL's servers and its database.
- **Google Fonts** serves the typeface, so your browser requests it from
  Google.
- **Dropbox and Google** are involved only if you connect them, and only
  with the access you grant.

## Keeping and deleting

Your account and everything in it are kept until you ask us to delete it.
Deleting a dashboard, script, API or agent conversation in the app removes
it immediately. To delete your whole account, or to get a copy of your data,
email [${CONTACT}](mailto:${CONTACT}) from your account's address.

## Changes

If this policy changes in a way that matters, we'll email you before it
takes effect.

Questions: [${CONTACT}](mailto:${CONTACT}).
`

export const TERMS = `
These terms are between you and Shri ("we"), who runs DashQL. By creating an
account you agree to them.

## The service

DashQL lets you build dashboards, scheduled scripts and HTTP endpoints over
your data, from Postgres databases you connect and services your code calls,
with an AI agent that can write them for you. It is early software, offered as it is. Features may change or go away.

## Your account

You need a real email address you can verify. Keep your password to
yourself. You're responsible for what happens under your account,
including what your scripts and APIs do and who you give your API keys to.

## Your data and your databases

What you build and the data in your databases stay yours. You give us
permission to store, run and transmit it only as needed to provide DashQL
(see the [Privacy Policy](/privacy)). Only connect databases and accounts you
are allowed to use. DashQL runs the SQL and code you, or the agent with your
approval, ask it to run. Some of that changes data, and we can't undo it.
Keep your own backups.

## The agent

The agent can be wrong. Read what it proposes before you approve a SQL
statement, a script run or a deletion. A free account has a fixed amount
of agent use, shown on your Account page. When it runs out, the agent stops
answering. Everything you've built keeps working. The agent is for working
on your DashQL workspace, not for general use.

## Acceptable use

Don't use DashQL to:

- break the law or infringe anyone's rights;
- send spam or attack other systems (scripts and APIs included);
- get around the agent's limits or the service's security; or
- put unreasonable load on the service.

We may suspend accounts that do.

## No warranty

DashQL is provided "as is", without warranties of any kind. We don't
promise it will be available, error-free or suitable for any purpose. To the
extent the law allows, we aren't liable for indirect or consequential
losses, or for lost data or profits. Our total liability is limited to the
amount you paid us in the past twelve months.

## Ending

You can stop using DashQL whenever you like, and ask us to delete your
account. We may end the service or your account. If we end the service,
we'll tell you in advance so you can take your work with you.

## Governing law

These terms are governed by the laws of India, and disputes under them go
to the courts of India.

## Changes

We may update these terms. If a change matters, we'll email you before it
takes effect. Using DashQL after that means you accept it.

Questions: [${CONTACT}](mailto:${CONTACT}).
`

export const SECURITY = `
This page describes how DashQL protects your account and what it keeps,
including where it falls short today.

## Accounts

- Passwords are hashed with bcrypt. Session cookies are \`HttpOnly\`,
  \`SameSite=Lax\` and \`Secure\`, and only a SHA-256 hash of each one is stored.
- Every new account must verify its email address before it can do
  anything.
- Login, signup, password changes, password-reset, verification and
  team-invite emails are rate limited.
- Resetting or changing your password signs you out everywhere else.

## Secrets the server has to use

Some secrets have to be usable by the server, so they can't be hashed:

- **Database passwords** for the databases you connect, and **connection
  secrets** (the API keys you paste, OAuth refresh tokens and the access
  tokens they are exchanged for) are encrypted at rest with AES-256-GCM.
  Someone who reads our database or a backup of it gets only ciphertext;
  the key is held separately, by the server. The app never shows a
  connection secret again once saved, and it is scrubbed from script logs
  and results.
- **Your APIs' keys** are stored in their original form, so an API's page
  can show its key at any time.

We recommend connecting DashQL with a database user that has only the
privileges your dashboards and scripts need. Use a read-only user where
that's enough.

## Running your code

Scripts and dashboards run in a JavaScript sandbox with no filesystem access
and no access to the server. Each run is bounded in time, response size and
log size. Code reaches your databases and connections only by name, never
by credentials. A dashboard's code reads through read-only database sessions.
Its only writes are the delete and edit actions you define on a table.

## The agent

The agent's edits go through the same checks as the forms. SQL that
changes your database, running a script and deleting anything each wait
for your approval. The agent reads data without asking, one statement at a
time, in a read-only transaction that the database itself keeps from
writing. The agent never sees a connection's secret or a database's
password.

## The web app

Every response carries a strict Content Security Policy, \`frame-ancestors
'none'\`, \`nosniff\`, a referrer policy and HSTS. State-changing requests
must come from DashQL's own pages. Request bodies are size-capped.

## Reporting a problem

If you find a security issue, please email
[${CONTACT}](mailto:${CONTACT}). We'll reply and fix it as fast as we can.
`
