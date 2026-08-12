CREATE TABLE IF NOT EXISTS queries (
    id bigserial PRIMARY KEY,
    name text NOT NULL UNIQUE CHECK (name ~ '^[a-z0-9][a-z0-9_-]*$'),
    title text NOT NULL,
    description text NOT NULL DEFAULT '',
    -- kind is 'select' (a browsable dashboard) or 'write' (an API endpoint).
    kind text NOT NULL CHECK (kind IN ('select', 'write')),
    sql text NOT NULL,
    -- Param spec for bind parameters in the template, e.g.
    -- [{"name":"level","type":"text","required":false,"default":"error"}].
    -- Each declared param binds its SQL placeholder.
    params jsonb NOT NULL DEFAULT '[]'::jsonb,
    -- Write queries are exposed behind this API key (sha256 hex). Select
    -- queries never have one. The plaintext key is shown only at creation or
    -- regeneration time — never retrievable from the DB.
    api_key_hash text,
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_queries_kind ON queries(kind);

CREATE TRIGGER queries_updated_at
BEFORE UPDATE ON queries
FOR EACH ROW EXECUTE FUNCTION update_updated_at();
