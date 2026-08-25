-- Scripts: a piece of JavaScript owned by a user, run on a cron schedule (or
-- by hand) inside the goja sandbox (internal/jsrun). `schedule` is a 5-field
-- cron expression ('' = manual only) evaluated in the server's local time
-- zone; `next_run_at` is the precomputed next fire time the scheduler polls
-- on, maintained by Go whenever the schedule/enabled flag changes and after
-- each scheduled run. It is NULL when the script has no schedule or is
-- disabled, so the partial index below only ever holds the live candidates.

CREATE TABLE scripts (
    id bigserial PRIMARY KEY,
    title text NOT NULL,
    description text NOT NULL DEFAULT '',
    code text NOT NULL,
    schedule text NOT NULL DEFAULT '',
    enabled boolean NOT NULL DEFAULT true,
    next_run_at timestamptz,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_scripts_user_id ON scripts(user_id);
CREATE INDEX idx_scripts_due ON scripts(next_run_at) WHERE next_run_at IS NOT NULL;

CREATE TRIGGER scripts_updated_at
BEFORE UPDATE ON scripts
FOR EACH ROW EXECUTE FUNCTION update_updated_at();

-- One row per execution. `log` is the captured console output and `error`
-- the thrown error / timeout message (both capped by the runtime). A row is
-- inserted as 'running' when the run starts and finalized when it ends, so an
-- in-flight run is visible in the UI. Only the most recent runs per script
-- are retained (pruned by the scheduler after each run).
CREATE TABLE script_runs (
    id bigserial PRIMARY KEY,
    script_id bigint NOT NULL REFERENCES scripts(id) ON DELETE CASCADE,
    trigger text NOT NULL CHECK (trigger IN ('schedule', 'manual')),
    status text NOT NULL CHECK (status IN ('running', 'ok', 'error')),
    started_at timestamptz NOT NULL DEFAULT NOW(),
    finished_at timestamptz,
    log text NOT NULL DEFAULT '',
    error text NOT NULL DEFAULT ''
);

CREATE INDEX idx_script_runs_script_id ON script_runs(script_id, id DESC);
