-- An API's name is the last segment of its public URL (POST /api/q/{name}),
-- so it should read like a URL path: hyphens, not underscores. The original
-- CHECK (migration 008) allowed both, which only meant two spellings of the
-- same endpoint name were equally correct.
--
-- Existing names are rewritten, which MOVES those endpoints: a caller still
-- posting to the underscored URL gets a 404. That is deliberate and it is why
-- this is a migration and not a validation-only change — the alternative is a
-- rule the stored rows quietly violate. If two names collide once converted
-- (`a_b` and `a-b` both exist), the UNIQUE index fails this migration and the
-- server refuses to start; rename one by hand and re-run.
UPDATE apis SET name = replace(name, '_', '-') WHERE name LIKE '%\_%';

ALTER TABLE apis DROP CONSTRAINT IF EXISTS apis_name_check;
ALTER TABLE apis ADD CONSTRAINT apis_name_check
    CHECK (name ~ '^[a-z0-9][a-z0-9-]*$');
