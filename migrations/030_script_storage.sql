-- Per-script key/value storage: a piece of JSON state a script carries
-- across runs. A script reaches it through $storage (installed by jsrun and
-- backed by this table via a provider), not through the tagged databases a
-- script names in code — so it never has to pollute one of the owner's real
-- databases with app-internal bookkeeping.
--
-- Keys are scoped to a script (PRIMARY KEY (script_id, name)); each value is
-- an arbitrary JSON document. JSON null is the single "absent" state: a value
-- of NULL is JSON null, and a key that was never set also reads back as null
-- on the JS side (jsrun collapses "missing" and "null" into null), so
-- $storage.set({k: null}) is how a script removes a key. There is no way to
-- store a real NULL that is distinct from "never set" — by design.

CREATE TABLE script_storage (
    script_id  bigint NOT NULL REFERENCES scripts(id) ON DELETE CASCADE,
    name       text   NOT NULL,
    value      jsonb  NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT NOW(),
    PRIMARY KEY (script_id, name)
);

CREATE TRIGGER script_storage_updated_at
BEFORE UPDATE ON script_storage
FOR EACH ROW EXECUTE FUNCTION update_updated_at();
