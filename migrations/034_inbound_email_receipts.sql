-- Every inbound email receipt now records what it was and what it did, so an
-- email-triggered run can be traced back to its message: which script the
-- address resolved to, the run it started, and the envelope (sender,
-- recipients, subject) the webhook carried. The body is not stored — it stays
-- at Resend, fetched on demand by email_id (the agent's get_email tool), the
-- same way the webhook fetches it before a run.
--
-- script_id is nullable only for rows that predate this migration, which
-- have nothing to be backfilled from; every new receipt is claimed after the
-- address has resolved, so it always names a script. run_id goes NULL when
-- the run is pruned (only the last 20 per script are kept) — the receipt
-- outlives the run because it is also the dedupe record.
ALTER TABLE inbound_emails
    ADD COLUMN script_id bigint REFERENCES scripts(id) ON DELETE CASCADE,
    ADD COLUMN run_id bigint REFERENCES script_runs(id) ON DELETE SET NULL,
    ADD COLUMN sender text NOT NULL DEFAULT '',
    ADD COLUMN recipients text[] NOT NULL DEFAULT '{}',
    ADD COLUMN subject text NOT NULL DEFAULT '';

CREATE INDEX idx_inbound_emails_run_id ON inbound_emails(run_id) WHERE run_id IS NOT NULL;
