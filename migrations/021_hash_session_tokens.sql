-- Sessions store only the sha256 of the cookie token, like email_tokens and
-- apis.api_key_hash, so a leaked sessions table is not a set of usable
-- logins. Existing rows are hashed in place: the cookie a browser holds is
-- the plaintext, and its hash is exactly what it will now be looked up by,
-- so nobody is signed out by this migration.
ALTER TABLE sessions RENAME COLUMN token TO token_hash;

UPDATE sessions SET token_hash = encode(sha256(convert_to(token_hash, 'UTF8')), 'hex');
