-- An invitation to join a team, mailed as a link. Like email_tokens, only
-- the sha256 of the link's token is stored; the plaintext is in the
-- invitee's inbox. One pending invite per team and address: inviting the
-- same address again replaces it (and the link it was mailed with).
-- Accepting deletes the row and adds the membership; so does nothing else,
-- so a row here is always a pending invite (expired ones stay until replaced
-- or revoked, and are shown as expired).
CREATE TABLE team_invites (
    id bigserial PRIMARY KEY,
    team_id bigint NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    email text NOT NULL,
    role text NOT NULL CHECK (role IN ('editor', 'viewer')),
    token_hash text NOT NULL UNIQUE,
    invited_by bigint REFERENCES users(id) ON DELETE SET NULL,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW(),
    UNIQUE (team_id, email)
);

CREATE TRIGGER team_invites_updated_at
BEFORE UPDATE ON team_invites
FOR EACH ROW EXECUTE FUNCTION update_updated_at();
