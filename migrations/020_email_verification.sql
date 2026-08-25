ALTER TABLE users ADD COLUMN email_verified_at timestamptz;

-- Existing users signed up under the allowlist and are grandfathered in; only
-- accounts created after this migration are gated on verifying their email.
UPDATE users SET email_verified_at = NOW();

-- One-time tokens mailed to a user: email verification links and password
-- reset links. Only the sha256 hex of the token is stored, like api_key_hash.
-- Rows are never updated, only inserted and deleted, so there is no
-- updated_at column and no trigger.
CREATE TABLE email_tokens (
    token_hash text PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    purpose text NOT NULL CHECK (purpose IN ('verify', 'reset')),
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_email_tokens_user_id ON email_tokens(user_id);
