-- The code of a dashboard, script or API (its SQL) as it was at every save,
-- so "put it back the way it was" has an answer outside one agent thread.
-- A row is written whenever a save changes the code (create included), and
-- only the last 20 per entity are kept. Exactly one owner column is set,
-- each a cascading foreign key, so the database drops the history with the
-- entity — no cleanup code in four delete paths.
CREATE TABLE code_versions (
    id bigserial PRIMARY KEY,
    dashboard_id bigint REFERENCES dashboards(id) ON DELETE CASCADE,
    script_id bigint REFERENCES scripts(id) ON DELETE CASCADE,
    api_id bigint REFERENCES apis(id) ON DELETE CASCADE,
    code text NOT NULL,
    saved_at timestamptz NOT NULL DEFAULT NOW(),
    CHECK (num_nonnulls(dashboard_id, script_id, api_id) = 1)
);
CREATE INDEX idx_code_versions_dashboard ON code_versions(dashboard_id, id DESC) WHERE dashboard_id IS NOT NULL;
CREATE INDEX idx_code_versions_script ON code_versions(script_id, id DESC) WHERE script_id IS NOT NULL;
CREATE INDEX idx_code_versions_api ON code_versions(api_id, id DESC) WHERE api_id IS NOT NULL;
