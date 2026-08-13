-- Dashboards and APIs are two distinct entities. Previously both lived in a
-- single `queries` table distinguished by a `kind` column ('select' =
-- dashboard, 'write' = API). That conflation is gone: dashboards get their own
-- table and APIs get their own, each with dedicated Go types and routes.

-- Dashboards: a browsable SELECT against a configured database. No `name`
-- (routing uses the numeric id), no API key.
CREATE TABLE IF NOT EXISTS dashboards (
    id bigserial PRIMARY KEY,
    title text NOT NULL,
    description text NOT NULL DEFAULT '',
    sql text NOT NULL,
    -- Param spec for bind parameters in the template, e.g.
    -- [{"name":"level","type":"text","required":false,"default":"error"}].
    -- Each declared param binds its SQL placeholder.
    params jsonb NOT NULL DEFAULT '[]'::jsonb,
    database_id bigint NOT NULL REFERENCES databases(id),
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_dashboards_database_id ON dashboards(database_id);

CREATE TRIGGER dashboards_updated_at
BEFORE UPDATE ON dashboards
FOR EACH ROW EXECUTE FUNCTION update_updated_at();

-- APIs: a write endpoint (INSERT/UPDATE/DELETE) exposed publicly at
-- /api/q/{name}, guarded by a Bearer API key. `name` is the public endpoint
-- slug; `api_key_hash` stores the sha256 hex of the key (plaintext is shown
-- only at creation/regeneration time, never retrievable from the DB).
CREATE TABLE IF NOT EXISTS apis (
    id bigserial PRIMARY KEY,
    name text NOT NULL UNIQUE CHECK (name ~ '^[a-z0-9][a-z0-9_-]*$'),
    title text NOT NULL,
    description text NOT NULL DEFAULT '',
    sql text NOT NULL,
    params jsonb NOT NULL DEFAULT '[]'::jsonb,
    database_id bigint NOT NULL REFERENCES databases(id),
    api_key_hash text,
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_apis_database_id ON apis(database_id);

CREATE TRIGGER apis_updated_at
BEFORE UPDATE ON apis
FOR EACH ROW EXECUTE FUNCTION update_updated_at();

-- Copy existing rows into their entity-specific tables.
-- Dashboards have no `name` (it was NULL for kind='select').
INSERT INTO dashboards (title, description, sql, params, database_id, created_at, updated_at)
SELECT title, description, sql, params, database_id, created_at, updated_at
FROM queries WHERE kind = 'select';

INSERT INTO apis (name, title, description, sql, params, database_id, api_key_hash, created_at, updated_at)
SELECT name, title, description, sql, params, database_id, api_key_hash, created_at, updated_at
FROM queries WHERE kind = 'write';

-- Reset both sequences past the largest copied id so new rows never collide.
SELECT setval('dashboards_id_seq', (SELECT COALESCE(MAX(id), 1) FROM dashboards));
SELECT setval('apis_id_seq', (SELECT COALESCE(MAX(id), 1) FROM apis));

DROP TABLE queries;
