# Letting an agent edit things that run: the guardrails that held up

*Draft. Every claim below is about how DashQL works today; check the details
against the code before publishing.*

I've been building [DashQL](https://dashql.sharats.me), a small hosted tool
for dashboards, scheduled scripts and HTTP endpoints over your data: the
Postgres databases you already run, the APIs you use, or both. A dashboard
of my GitHub repos with their stars and open PRs needs no database at all.
From early on, most of the authoring in it has been done by an agent: you
describe what you want, and it reads your schema or calls the API, writes
the SQL and JavaScript, saves it and checks that it works.

That means an LLM writes code that runs on a schedule, serves requests,
calls APIs with your credentials, and can change rows in someone's real
database. Most of the work wasn't in the
prompt. It was in deciding where the agent's power stops, and putting each
limit somewhere that can't be argued with. Here's what held up.

## 1. The agent saves through the same door as the form

Every entity (a dashboard, a script, an API) has exactly one save function,
and it verifies before it writes: a dashboard's code has to evaluate, every
table's SQL has to parse against its database, a script has to compile and
its cron expression has to make sense, an API's SQL is prepared (never
executed) to infer its parameters. The form calls that function. The
agent's `create_*` and `update_*` tools call the same function.

So the agent can't save anything a person couldn't have saved by hand. When
it gets something wrong, it gets the same error a person would, as a tool
result, and it fixes the mistake and tries again. In one of the screenshots
for this post it got three edits refused before the fourth went through.
That's the system working: nothing broken was ever saved.

The temptation is to give the agent its own faster, looser path ("it's just
going to fix it in the next step anyway"). Don't. The verification is the
contract, and it's cheap.

## 2. Consent is enforced in one place

Some tools need a human: running arbitrary SQL, running a script, deleting
anything. When the model calls one, the call is set aside unexecuted and the
turn pauses. The UI shows the exact SQL or action, and nothing runs until
the user approves it.

![The agent asking before it creates a table](agent-asks-approval.png)

The important part is *where* that's enforced. It would be easy to check
"is this approved?" inside each tool. Then every new tool is a chance to
forget. Instead the agent loop is the only place a gated call can run: it
sets gated calls aside, and the one function that resumes a turn runs a
call only when there's a verdict for a pending gated call. The tools
themselves don't check again. A single test walks the whole tool table and
asserts that every gated tool, called by the model, leaves the turn paused
with the call unanswered.

Tools are declared once, in one table: name, schema, whether they're gated,
how they run, how a call is labelled for the UI. The list sent to the model,
the dispatch, the gate and the labels are all derived from that table. A new
tool is one entry, and it can't be gated in one place and ungated in
another.

Where to draw the line took a correction. At first the one SQL tool was
gated, even for a harmless `SELECT`, and I watched the agent ask for
approval just to check whether a table existed. Now reading is its own
tool. It runs exactly one statement inside a `READ ONLY` transaction, so
the database itself refuses any write: an `INSERT`, a data-modifying CTE,
even `nextval`. It's one statement because with several, `COMMIT; DELETE
…` would end the read-only transaction and run the delete outside it. The
gate is still a tool name, checked in one place. The tool's own guarantee
is the database's.

## 3. Every save is a version

Every save path records the code if it changed: the last twenty versions per
entity. The agent has tools to read the history and fetch an old version, and
restoring is just an ordinary update with old code. So is "put it back the
way it was before you touched it".

That changes how bold the agent can be allowed to be. The prompt tells it
that when someone reports a problem, they want it fixed, not explained: if
there's one obvious fix, make it in the same turn and say what changed. That
would be reckless without versions. With them, a bad fix costs one sentence
to undo.

What versions *don't* cover is data. A fix to a script that wrote wrong rows
for a week doesn't repair the rows. So the rule is split: fix the code
directly, and propose the backfill as a single SQL statement for the user to
approve.

## 4. A stale page can't delete the wrong rows

Dashboards can have row actions: delete these rows, edit that one. The page
asks the server to run "the delete action of table N" on some rows. But the
agent might have rewritten the dashboard a second ago, and table N might now
be a different table on a different database.

So tables aren't addressed by position. Each one gets an id derived from a
hash of the dashboard's code, its position and what it is. It's stable for
one saved version and gone with the next. A page showing an older version
sends ids that match nothing, gets a 412, and reloads. The edit that made
the page stale is exactly the agent's, so this matters more with an agent
than without.

## 5. The agent never sees a secret

Scripts need credentials: an API key, a Dropbox or Google grant. These live
in *connections*, which code reaches by name and which resolve to a token
only at run time. The agent's context lists connections by title (and an
OAuth connection's account) and never a value, and it has no tool that reads
or writes one.

When the agent writes code that needs a connection that doesn't exist yet, it
saves the code anyway and asks the user to create the connection. The chat
shows a card for that. For an API key, the card posts the key straight to the
server, so the key never enters the transcript. For the same reason the
prompt forbids asking for a key in chat. Run logs and results are scrubbed of
any secret the run was handed, so a script that prints its token doesn't put
it in front of the agent the next time it debugs that run.

The scrubbing is verbatim, so a base64-encoded token slips through, and
nothing stops code from sending a token somewhere with `fetch`. A connection
is as trusted as the code that names it. I'd rather say so plainly than
pretend otherwise.

## 6. Money is the limit that holds

The agent is meant to work on your workspace, and the prompt says so:
decline general-purpose requests. That's a prompt rule, and a determined
user can talk past any prompt rule. So it isn't the real bound.

The real bound is a budget. The model provider reports what each call cost,
and every call is recorded against the account that made it. The total is
checked before every round of a turn, not just at the start, so a long turn
overshoots by at most one call. A call that comes back without a cost is
treated as a failure, never as free: if the provider ever stops reporting
cost, the agent stops rather than the budget silently going away.

Once you have that, the "can someone use this as a free chatbot?" question
has an answer with a dollar figure on it, and the prompt rule only has to be
good enough to stop accidents.

## 7. A reload shows the same thing

Last, a quieter one. An agent turn can take minutes. If its progress only
lives in the browser tab that started it, closing the tab loses it, and a
second tab shows something different from the first.

So a turn runs detached from the request, checkpoints the transcript after
every round, and the thread has exactly one description: the row, the
transcript, the calls awaiting approval, and the step in progress. The
initial load, the live stream and the poll after a reload all deliver that
same object. There's no "done" or "error" event that only a live client
gets. A failed, stopped or paused turn is a state like any other, so the page
after a refresh is the page before it. A restart mid-turn is closed out
cleanly at boot.

This sounds like plumbing, and it is. But it's what lets someone start a
turn on their laptop and check on it from their phone, and that is exactly
what an agent doing real work gets used for.

## What I'd tell someone starting

- Put the agent behind the same validation as your UI. No side doors.
- Enforce consent in the loop, once, and test it for every gated tool.
- Make every write undoable, or make it ask.
- Address things by content, not position, when an agent can change them
  under you.
- Keep secrets out of the model's context entirely, not just out of its
  answers.
- Bound cost with money, not with prompts.

None of this is clever. Most of it is deciding which of the agent's
mistakes are cheap, and making sure the expensive ones can't happen.

---

*DashQL is at [dashql.sharats.me](https://dashql.sharats.me). If you try
it, I'd like to hear what breaks.*
