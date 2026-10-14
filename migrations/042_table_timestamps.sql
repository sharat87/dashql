-- Every table has created_at and updated_at, and updated_at is set by a
-- trigger (AGENTS.md, "Databases & migrations"). Ten tables predate the rule
-- or skipped it; this brings them into line. Nothing is dropped or renamed:
-- a table that already keeps its own timestamp (script_runs.started_at,
-- inbound_emails.received_at, api_calls.called_at, code_versions.saved_at)
-- keeps it, because the code reads it, and the new created_at is backfilled
-- from it.
--
-- Each table: add the columns, backfill from what the row already knows, and
-- only then create the trigger — a trigger created first would stamp every
-- backfilled row with the time of this migration.

-- migration_log: the runner only inserts (migration_name), so the trigger
-- never fires for it — including for this migration's own row.
ALTER TABLE migration_log ADD COLUMN updated_at timestamptz NOT NULL DEFAULT NOW();
UPDATE migration_log SET updated_at = created_at;
CREATE TRIGGER migration_log_updated_at
BEFORE UPDATE ON migration_log
FOR EACH ROW EXECUTE FUNCTION update_updated_at();

ALTER TABLE llm_messages ADD COLUMN updated_at timestamptz NOT NULL DEFAULT NOW();
UPDATE llm_messages SET updated_at = created_at;
CREATE TRIGGER llm_messages_updated_at
BEFORE UPDATE ON llm_messages
FOR EACH ROW EXECUTE FUNCTION update_updated_at();

ALTER TABLE script_runs
    ADD COLUMN created_at timestamptz NOT NULL DEFAULT NOW(),
    ADD COLUMN updated_at timestamptz NOT NULL DEFAULT NOW();
UPDATE script_runs SET created_at = started_at, updated_at = COALESCE(finished_at, started_at);
CREATE TRIGGER script_runs_updated_at
BEFORE UPDATE ON script_runs
FOR EACH ROW EXECUTE FUNCTION update_updated_at();

-- The link tables never recorded when a link was made; the owning row's last
-- save is when it was last synced, which is the closest true answer.
ALTER TABLE script_databases
    ADD COLUMN created_at timestamptz NOT NULL DEFAULT NOW(),
    ADD COLUMN updated_at timestamptz NOT NULL DEFAULT NOW();
UPDATE script_databases l SET created_at = s.updated_at, updated_at = s.updated_at
FROM scripts s WHERE s.id = l.script_id;
CREATE TRIGGER script_databases_updated_at
BEFORE UPDATE ON script_databases
FOR EACH ROW EXECUTE FUNCTION update_updated_at();

ALTER TABLE dashboard_databases
    ADD COLUMN created_at timestamptz NOT NULL DEFAULT NOW(),
    ADD COLUMN updated_at timestamptz NOT NULL DEFAULT NOW();
UPDATE dashboard_databases l SET created_at = d.updated_at, updated_at = d.updated_at
FROM dashboards d WHERE d.id = l.dashboard_id;
CREATE TRIGGER dashboard_databases_updated_at
BEFORE UPDATE ON dashboard_databases
FOR EACH ROW EXECUTE FUNCTION update_updated_at();

ALTER TABLE email_tokens ADD COLUMN updated_at timestamptz NOT NULL DEFAULT NOW();
UPDATE email_tokens SET updated_at = created_at;
CREATE TRIGGER email_tokens_updated_at
BEFORE UPDATE ON email_tokens
FOR EACH ROW EXECUTE FUNCTION update_updated_at();

ALTER TABLE inbound_emails
    ADD COLUMN created_at timestamptz NOT NULL DEFAULT NOW(),
    ADD COLUMN updated_at timestamptz NOT NULL DEFAULT NOW();
UPDATE inbound_emails SET created_at = received_at, updated_at = received_at;
CREATE TRIGGER inbound_emails_updated_at
BEFORE UPDATE ON inbound_emails
FOR EACH ROW EXECUTE FUNCTION update_updated_at();

-- script_storage has had updated_at and its trigger since 030; a key's first
-- write was never recorded, so its last one stands in. The trigger is
-- switched off for the backfill so it does not restamp updated_at.
ALTER TABLE script_storage ADD COLUMN created_at timestamptz NOT NULL DEFAULT NOW();
ALTER TABLE script_storage DISABLE TRIGGER script_storage_updated_at;
UPDATE script_storage SET created_at = updated_at;
ALTER TABLE script_storage ENABLE TRIGGER script_storage_updated_at;

ALTER TABLE api_calls
    ADD COLUMN created_at timestamptz NOT NULL DEFAULT NOW(),
    ADD COLUMN updated_at timestamptz NOT NULL DEFAULT NOW();
UPDATE api_calls SET created_at = called_at, updated_at = called_at;
CREATE TRIGGER api_calls_updated_at
BEFORE UPDATE ON api_calls
FOR EACH ROW EXECUTE FUNCTION update_updated_at();

ALTER TABLE code_versions
    ADD COLUMN created_at timestamptz NOT NULL DEFAULT NOW(),
    ADD COLUMN updated_at timestamptz NOT NULL DEFAULT NOW();
UPDATE code_versions SET created_at = saved_at, updated_at = saved_at;
CREATE TRIGGER code_versions_updated_at
BEFORE UPDATE ON code_versions
FOR EACH ROW EXECUTE FUNCTION update_updated_at();
