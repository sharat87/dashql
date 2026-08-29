-- Dashboards are now authored in JavaScript, like scripts. The stored source is
-- `code`; existing SQL dashboards are backfilled to a tiny wrapper that returns
-- the same table widget they showed before.

ALTER TABLE dashboards ADD COLUMN IF NOT EXISTS code text;

-- to_json(sql)::text yields a JSON string literal with every quote, backslash
-- and newline escaped, so the produced code is valid JS for ANY SQL body —
-- including SQL whose own string literals contain single quotes (which
-- quote_literal would have doubled and broken).
UPDATE dashboards
SET code = 'function main() {
  return sqlToTable(' || to_json(sql)::text || ')
}'
WHERE code IS NULL;

ALTER TABLE dashboards ALTER COLUMN code SET NOT NULL;
ALTER TABLE dashboards ALTER COLUMN code SET DEFAULT '';

ALTER TABLE dashboards DROP COLUMN IF EXISTS sql;
