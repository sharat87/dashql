-- Inbound email: each script may have a unique, randomly-generated email
-- address ({token}@<receiving domain>) that triggers a run when a message
-- arrives for it. `email_token` is the local-part Resend hands back in the
-- webhook's `to` field; it is nullable (a script is scheduled/manual until
-- one is generated) and unique so the webhook resolves token -> script
-- unambiguously. Regenerating mints a new token and orphans the old, the
-- same way `apis.api_key` works.
ALTER TABLE scripts ADD COLUMN email_token text;
CREATE UNIQUE INDEX idx_scripts_email_token ON scripts(email_token) WHERE email_token IS NOT NULL;

-- A run can now be started by an incoming email in addition to the scheduler
-- and the manual "run now" button.
ALTER TABLE script_runs DROP CONSTRAINT script_runs_trigger_check;
ALTER TABLE script_runs ADD CONSTRAINT script_runs_trigger_check
    CHECK (trigger IN ('schedule', 'manual', 'email'));

-- Dedupe receipts for inbound email. Resend delivers webhooks at-least-once:
-- every retry of a message posts the same `email_id`. A row here (inserted
-- atomically before the script runs) means "we have already handled this
-- message", so its UNIQUE violation is the whole dedupe story — no in-memory
-- set to lose on restart, correct across every server instance.
CREATE TABLE inbound_emails (
    id bigserial PRIMARY KEY,
    email_id text NOT NULL UNIQUE,
    received_at timestamptz NOT NULL DEFAULT NOW()
);
