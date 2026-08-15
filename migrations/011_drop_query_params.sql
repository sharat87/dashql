-- Params are no longer stored: a query's params are a pure function of its
-- SQL (the $placeholder names), derived at read time (see paramsFromSQL).
-- There is nothing to author, set, or preserve — the SQL is the sole source —
-- so the column is dead weight. Drop it from both entities.
ALTER TABLE dashboards DROP COLUMN IF EXISTS params;
ALTER TABLE apis DROP COLUMN IF EXISTS params;
