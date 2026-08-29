-- Dashboards are now authored in JavaScript, like scripts. The stored source is
-- `code`; existing SQL dashboards are backfilled to a wrapper that returns the
-- same table widget they showed before.

ALTER TABLE dashboards ADD COLUMN IF NOT EXISTS code text;

-- Backfill each row's code from its SQL, wrapped as sqlToTable(`...`) — a JS
-- template literal, which preserves the SQL's newlines verbatim (unlike a
-- quoted string, which would escape them). Three characters must be escaped so
-- the template literal stays literal rather than being interpreted by JS:
--   - backslash  \  -> \\   (doubled; escaped first so the backslashes added
--                           below for ` and ${ are not themselves doubled)
--   - backtick   `  -> \`   (would otherwise end the template literal)
--   - the ${ sequence -> \${ (would otherwise start JS interpolation)
-- Single quotes need no escaping in a template literal, so SQL string literals
-- pass through untouched. standard_conforming_strings is on (Postgres default
-- since 9.1), so '\' is a one-character backslash string and '`' a one-character
-- backtick string.
UPDATE dashboards
SET code = 'function main() {
  return sqlToTable(`' ||
  replace(replace(replace(
      sql,
      '\', '\\'),
      '`', '\`'),
      '${', '\${')
  || '`)
}'
WHERE code IS NULL;

ALTER TABLE dashboards ALTER COLUMN code SET NOT NULL;
ALTER TABLE dashboards ALTER COLUMN code SET DEFAULT '';

ALTER TABLE dashboards DROP COLUMN IF EXISTS sql;
