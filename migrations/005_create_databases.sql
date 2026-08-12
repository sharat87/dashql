-- Configured Postgres databases that queries run against. A dashboard
-- (select) executes on its database's connection; a write API (insert/update)
-- executes on its database's connection too. This is distinct from the app's
-- own config database (DB_URL) — it is the set of *other* databases the admin
-- manages and wants to query through DashQL.
CREATE TABLE IF NOT EXISTS databases (
    id bigserial PRIMARY KEY,
    name text NOT NULL UNIQUE CHECK (name ~ '^[a-z0-9][a-z0-9_-]*$'),
    title text NOT NULL,
    host text NOT NULL DEFAULT 'localhost',
    port integer NOT NULL DEFAULT 5432 CHECK (port > 0 AND port < 65536),
    database text NOT NULL,
    "user" text NOT NULL,
    password text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW()
);

CREATE TRIGGER databases_updated_at
BEFORE UPDATE ON databases
FOR EACH ROW EXECUTE FUNCTION update_updated_at();

-- Every query runs against a configured database. Nullable so existing rows
-- (if any) keep loading without a backfill; the API rejects new rows without
-- one, and running a dashboard with no database fails loudly.
ALTER TABLE queries ADD COLUMN database_id bigint REFERENCES databases(id);

CREATE INDEX idx_queries_database_id ON queries(database_id);
