-- Per-user ownership for databases, dashboards, and apis. Every row belongs
-- to exactly one user. The admin endpoints (everything except the public
-- /api/q/{name} write API) scope every query by the logged-in user, so one
-- account never sees another's configured databases, dashboards, or apis. The
-- public write API is authorized by its Bearer API key instead and connects as
-- the api's owner (see apis.go servePublicApi), so it is untouched by the
-- session-user filter.
--
-- Rows that predate ownership all belong to the first user (the owner), so they
-- are backfilled to the lowest-id user before the NOT NULL constraint and FK
-- are added. user_id FKs are ON DELETE CASCADE so removing a user takes their
-- databases/dashboards/apis with them; the existing database_id FKs stay
-- NO ACTION (the app rejects deleting a database with dependents).

ALTER TABLE databases  ADD COLUMN user_id bigint;
ALTER TABLE dashboards ADD COLUMN user_id bigint;
ALTER TABLE apis       ADD COLUMN user_id bigint;

UPDATE databases  SET user_id = (SELECT id FROM users ORDER BY id LIMIT 1);
UPDATE dashboards SET user_id = (SELECT id FROM users ORDER BY id LIMIT 1);
UPDATE apis       SET user_id = (SELECT id FROM users ORDER BY id LIMIT 1);

ALTER TABLE databases  ALTER COLUMN user_id SET NOT NULL;
ALTER TABLE dashboards ALTER COLUMN user_id SET NOT NULL;
ALTER TABLE apis       ALTER COLUMN user_id SET NOT NULL;

ALTER TABLE databases  ADD CONSTRAINT databases_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE dashboards ADD CONSTRAINT dashboards_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE apis       ADD CONSTRAINT apis_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

CREATE INDEX idx_databases_user_id  ON databases(user_id);
CREATE INDEX idx_dashboards_user_id ON dashboards(user_id);
CREATE INDEX idx_apis_user_id       ON apis(user_id);
