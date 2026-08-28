-- Dashboards are now authored in JavaScript, like scripts. The stored source is
-- `code`; existing SQL dashboards are backfilled to a tiny wrapper that returns
-- the same table widget they showed before.

ALTER TABLE dashboards ADD COLUMN IF NOT EXISTS code text;

UPDATE dashboards
SET code = 'function main() {
  return sqlToTable(' || quote_literal(sql) || ')
}'
WHERE code IS NULL;

ALTER TABLE dashboards ALTER COLUMN code SET NOT NULL;
ALTER TABLE dashboards ALTER COLUMN code SET DEFAULT '';

ALTER TABLE dashboards DROP COLUMN IF EXISTS sql;
