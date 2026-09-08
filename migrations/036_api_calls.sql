-- Every call to a public write endpoint (POST /api/q/{name}) leaves a
-- receipt, the way a script run or an inbound email does, so "my app posted
-- and nothing appeared" is answerable: when, the status answered, the error
-- if any, the JSON body as received (NULL when it was not JSON or too large
-- to keep) and the rows affected. Recorded from the moment the key resolved
-- to an api — a wrong key has no api to attach to and is not kept. Only the
-- last 20 per api are retained, like script runs.
CREATE TABLE api_calls (
    id bigserial PRIMARY KEY,
    api_id bigint NOT NULL REFERENCES apis(id) ON DELETE CASCADE,
    called_at timestamptz NOT NULL DEFAULT NOW(),
    status integer NOT NULL,
    error text NOT NULL DEFAULT '',
    body jsonb,
    rows_affected bigint
);
CREATE INDEX idx_api_calls_api_id ON api_calls(api_id, id DESC);
