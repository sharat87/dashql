-- The last attempt at connecting to each database, so the Databases page can
-- say which connections no longer work. connectDatabase (databases.go), which
-- every dashboard, script, API, console and schema connection goes through,
-- records each outcome here — throttled to one write a minute while the
-- outcome is unchanged — and so does the page's Test button. error is NULL
-- when the connection worked. A table of its own rather than columns on
-- databases, so databases.updated_at keeps meaning "the config was edited"
-- instead of moving with every connection. The row goes with its database.
CREATE TABLE database_checks (
    database_id bigint PRIMARY KEY REFERENCES databases(id) ON DELETE CASCADE,
    checked_at timestamptz NOT NULL,
    error text,
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW()
);

CREATE TRIGGER database_checks_updated_at
BEFORE UPDATE ON database_checks
FOR EACH ROW EXECUTE FUNCTION update_updated_at();
