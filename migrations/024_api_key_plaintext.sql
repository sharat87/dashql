-- API keys become readable: the owner asked to see an endpoint's key on its
-- page at any time, not once at creation. That is only possible if the key
-- itself is stored, so `api_key_hash` (sha256 hex) gives way to `api_key`
-- (the key as issued).
--
-- The trade this makes, stated plainly: anyone who can read this table now
-- holds working keys to every endpoint — a backup, a dump, a stray SELECT.
-- Before this migration those were one-way hashes and a leak was inert.
-- Sessions (021) and email tokens (020) remain hashed; this is the one
-- secret in the schema that is stored as itself.
--
-- Existing keys cannot be carried over — a hash does not invert — so every
-- API that already has one loses it and must be regenerated from its page.
-- Its endpoint answers 401 until then. That is the loud version of a
-- situation that is true either way: those keys were never recoverable.
ALTER TABLE apis DROP COLUMN api_key_hash;
ALTER TABLE apis ADD COLUMN api_key text;
