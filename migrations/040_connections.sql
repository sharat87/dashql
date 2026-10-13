-- A connection is a named, workspace-level credential that code reaches by
-- title with the connection`Title` tag: a pasted API key (kind 'key'), or an
-- OAuth grant from a provider (kind 'oauth': 'dropbox', 'google').
--
-- `secret` is the credential held as itself — the key, or the OAuth refresh
-- token — because the server has to present it. Unlike apis.api_key it is
-- never shown again after it is saved. For an OAuth connection
-- `access_token` / `access_expires_at` cache the short-lived token the
-- refresh token was last exchanged for, and `account` is who granted it.
CREATE TABLE connections (
    id bigserial PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('key', 'oauth')),
    provider text NOT NULL DEFAULT '',
    secret text NOT NULL,
    access_token text NOT NULL DEFAULT '',
    access_expires_at timestamptz,
    account text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW(),
    UNIQUE (user_id, title)
);

CREATE TRIGGER connections_updated_at
BEFORE UPDATE ON connections
FOR EACH ROW EXECUTE FUNCTION update_updated_at();

-- Which connections a script's or a dashboard's code names, synced from the
-- code on every save like script_databases: it drives the connections page's
-- counts, the delete guard and the rewrite of the tag on a rename.
CREATE TABLE script_connections (
    script_id bigint NOT NULL REFERENCES scripts(id) ON DELETE CASCADE,
    connection_id bigint NOT NULL REFERENCES connections(id),
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW(),
    PRIMARY KEY (script_id, connection_id)
);
CREATE INDEX idx_script_connections_connection_id ON script_connections(connection_id);

CREATE TRIGGER script_connections_updated_at
BEFORE UPDATE ON script_connections
FOR EACH ROW EXECUTE FUNCTION update_updated_at();

CREATE TABLE dashboard_connections (
    dashboard_id bigint NOT NULL REFERENCES dashboards(id) ON DELETE CASCADE,
    connection_id bigint NOT NULL REFERENCES connections(id),
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW(),
    PRIMARY KEY (dashboard_id, connection_id)
);
CREATE INDEX idx_dashboard_connections_connection_id ON dashboard_connections(connection_id);

CREATE TRIGGER dashboard_connections_updated_at
BEFORE UPDATE ON dashboard_connections
FOR EACH ROW EXECUTE FUNCTION update_updated_at();

-- An OAuth consent in flight: the `state` sent to the provider (only its
-- sha256 is kept), bound to the user who started it and what it will become
-- — a new connection titled `title`, or a re-grant for `connection_id`.
-- One-shot and short-lived.
CREATE TABLE connection_oauth_states (
    state_hash text PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider text NOT NULL,
    title text NOT NULL DEFAULT '',
    connection_id bigint REFERENCES connections(id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW()
);

CREATE TRIGGER connection_oauth_states_updated_at
BEFORE UPDATE ON connection_oauth_states
FOR EACH ROW EXECUTE FUNCTION update_updated_at();
