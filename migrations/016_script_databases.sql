-- Which databases a script uses. A script names a database by title in its
-- code (db`Local`), never by credentials; these rows are the resolved link, so
-- the databases page can show how many scripts use a database, a database in
-- use can't be deleted, and a rename can rewrite the scripts that name it.
-- Kept in sync from the code on every save (syncScriptDatabases).

CREATE TABLE script_databases (
    script_id   bigint NOT NULL REFERENCES scripts(id) ON DELETE CASCADE,
    database_id bigint NOT NULL REFERENCES databases(id),
    PRIMARY KEY (script_id, database_id)
);

CREATE INDEX idx_script_databases_database_id ON script_databases(database_id);
