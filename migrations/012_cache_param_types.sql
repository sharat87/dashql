-- Params are a pure function of the SQL for the NAMES (derived at read time),
-- but the per-param TYPE is inferred from the target database's schema at save
-- time (prepare the statement, read the parameter OIDs, map to a coarse display
-- category) and cached here so the run form can render the right input widget
-- (checkbox / date picker / number / text) without a round-trip per view. The
-- cached type is a UI hint only — run correctness never depends on it (Postgres
-- coerces the bound string at bind time regardless), so a stale type (the target
-- schema changed without a re-save) only degrades the widget, never the data.
ALTER TABLE dashboards ADD COLUMN IF NOT EXISTS params jsonb NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE apis ADD COLUMN IF NOT EXISTS params jsonb NOT NULL DEFAULT '[]'::jsonb;
