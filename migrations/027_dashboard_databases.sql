-- A dashboard names its database in its code, like a script does: the table
-- widget is sqlToTable(db`Title`, sql). The database_id column goes away and
-- dashboard_databases takes over its jobs — the databases page's count, the
-- delete guard, and rewriting the tag when a database is renamed. Kept in sync
-- from the code on every save (syncDashboardDatabases).

CREATE TABLE dashboard_databases (
    dashboard_id bigint NOT NULL REFERENCES dashboards(id) ON DELETE CASCADE,
    database_id  bigint NOT NULL REFERENCES databases(id),
    PRIMARY KEY (dashboard_id, database_id)
);

CREATE INDEX idx_dashboard_databases_database_id ON dashboard_databases(database_id);

INSERT INTO dashboard_databases (dashboard_id, database_id)
SELECT id, database_id FROM dashboards;

-- Rewrite each dashboard's first sqlToTable( call to name the database it was
-- bound to. Every row since migration 025 returns exactly one widget, so the
-- first call is the one. regexp_replace without the g flag replaces the first
-- match only; a backslash in a title is doubled so the replacement text stays
-- literal.
UPDATE dashboards d
SET code = regexp_replace(
    d.code,
    'sqlToTable\(',
    'sqlToTable(db`' || replace(db.title, '\', '\\') || '`, '
)
FROM databases db
WHERE db.id = d.database_id;

DROP INDEX IF EXISTS idx_dashboards_database_id;
ALTER TABLE dashboards DROP COLUMN database_id;
