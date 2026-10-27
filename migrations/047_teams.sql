-- Teams own what users owned: databases, dashboards, APIs, scripts and
-- connections now carry team_id instead of user_id, and a user reaches them
-- through a membership. Every existing user gets a personal team — a team of
-- one, with them as its editor — so nothing changes for anyone yet.
--
-- `personal_user_id` marks a personal team and ties it to its user: deleting
-- the user deletes the team (ON DELETE CASCADE), and with it everything the
-- team owns. A team that is not someone's personal team has it NULL.
-- `plan` moves here from users (044): the agent budget is the team's.
CREATE TABLE teams (
    id bigserial PRIMARY KEY,
    name text NOT NULL,
    plan text NOT NULL DEFAULT 'free' CHECK (plan IN ('free', 'paid')),
    personal_user_id bigint UNIQUE REFERENCES users(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW()
);

CREATE TRIGGER teams_updated_at
BEFORE UPDATE ON teams
FOR EACH ROW EXECUTE FUNCTION update_updated_at();

-- Who is in a team, and as what: an editor can do everything, a viewer can
-- see and run.
CREATE TABLE team_members (
    team_id bigint NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role text NOT NULL CHECK (role IN ('editor', 'viewer')),
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW(),
    PRIMARY KEY (team_id, user_id)
);
CREATE INDEX idx_team_members_user_id ON team_members(user_id);

CREATE TRIGGER team_members_updated_at
BEFORE UPDATE ON team_members
FOR EACH ROW EXECUTE FUNCTION update_updated_at();

INSERT INTO teams (name, plan, personal_user_id)
SELECT email, plan, id FROM users;

INSERT INTO team_members (team_id, user_id, role)
SELECT id, personal_user_id, 'editor' FROM teams;

-- The entities: team_id replaces user_id, from the owner's personal team.
-- Dropping user_id drops its indexes and the per-user title uniqueness of
-- databases (017) and connections (040), which come back per team.
ALTER TABLE databases   ADD COLUMN team_id bigint REFERENCES teams(id) ON DELETE CASCADE;
ALTER TABLE dashboards  ADD COLUMN team_id bigint REFERENCES teams(id) ON DELETE CASCADE;
ALTER TABLE apis        ADD COLUMN team_id bigint REFERENCES teams(id) ON DELETE CASCADE;
ALTER TABLE scripts     ADD COLUMN team_id bigint REFERENCES teams(id) ON DELETE CASCADE;
ALTER TABLE connections ADD COLUMN team_id bigint REFERENCES teams(id) ON DELETE CASCADE;

UPDATE databases   x SET team_id = t.id FROM teams t WHERE t.personal_user_id = x.user_id;
UPDATE dashboards  x SET team_id = t.id FROM teams t WHERE t.personal_user_id = x.user_id;
UPDATE apis        x SET team_id = t.id FROM teams t WHERE t.personal_user_id = x.user_id;
UPDATE scripts     x SET team_id = t.id FROM teams t WHERE t.personal_user_id = x.user_id;
UPDATE connections x SET team_id = t.id FROM teams t WHERE t.personal_user_id = x.user_id;

ALTER TABLE databases   ALTER COLUMN team_id SET NOT NULL;
ALTER TABLE dashboards  ALTER COLUMN team_id SET NOT NULL;
ALTER TABLE apis        ALTER COLUMN team_id SET NOT NULL;
ALTER TABLE scripts     ALTER COLUMN team_id SET NOT NULL;
ALTER TABLE connections ALTER COLUMN team_id SET NOT NULL;

ALTER TABLE databases   DROP COLUMN user_id;
ALTER TABLE dashboards  DROP COLUMN user_id;
ALTER TABLE apis        DROP COLUMN user_id;
ALTER TABLE scripts     DROP COLUMN user_id;
ALTER TABLE connections DROP COLUMN user_id;

-- The unique constraints index team_id first, so databases and connections
-- need no index of their own (as 038 found for databases).
ALTER TABLE databases   ADD CONSTRAINT databases_team_id_title_key UNIQUE (team_id, title);
ALTER TABLE connections ADD CONSTRAINT connections_team_id_title_key UNIQUE (team_id, title);
CREATE INDEX idx_dashboards_team_id ON dashboards(team_id);
CREATE INDEX idx_apis_team_id       ON apis(team_id);
CREATE INDEX idx_scripts_team_id    ON scripts(team_id);

-- Agent threads belong to the team: every member sees them. user_id stays as
-- who started the thread, and goes NULL rather than taking the thread with
-- it when that user is deleted.
ALTER TABLE agent_threads ADD COLUMN team_id bigint REFERENCES teams(id) ON DELETE CASCADE;
UPDATE agent_threads x SET team_id = t.id FROM teams t WHERE t.personal_user_id = x.user_id;
ALTER TABLE agent_threads ALTER COLUMN team_id SET NOT NULL;
ALTER TABLE agent_threads ALTER COLUMN user_id DROP NOT NULL;
ALTER TABLE agent_threads DROP CONSTRAINT agent_threads_user_id_fkey;
ALTER TABLE agent_threads ADD CONSTRAINT agent_threads_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE SET NULL;
DROP INDEX idx_agent_threads_user_id;
DROP INDEX idx_agent_threads_focus;
CREATE INDEX idx_agent_threads_team_id ON agent_threads(team_id, updated_at DESC);
CREATE INDEX idx_agent_threads_focus ON agent_threads(team_id, focus_kind, focus_id);

-- Who sent each user message, so a shared thread can say who said what.
-- NULL on the agent's and the tools' messages, and once the sender is gone.
ALTER TABLE llm_messages ADD COLUMN user_id bigint REFERENCES users(id) ON DELETE SET NULL;
UPDATE llm_messages m SET user_id = th.user_id
FROM agent_threads th WHERE th.id = m.thread_id AND m.role = 'user';

-- The agent's spend is charged to the team and records who spent it. A
-- deleted user's rows stay with the team (user_id NULL): leaving does not
-- refund the team's budget.
ALTER TABLE agent_usage ADD COLUMN team_id bigint REFERENCES teams(id) ON DELETE CASCADE;
UPDATE agent_usage x SET team_id = t.id FROM teams t WHERE t.personal_user_id = x.user_id;
ALTER TABLE agent_usage ALTER COLUMN team_id SET NOT NULL;
ALTER TABLE agent_usage ALTER COLUMN user_id DROP NOT NULL;
ALTER TABLE agent_usage DROP CONSTRAINT agent_usage_user_id_fkey;
ALTER TABLE agent_usage ADD CONSTRAINT agent_usage_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE SET NULL;
CREATE INDEX idx_agent_usage_team_id ON agent_usage(team_id);

-- An OAuth consent in flight writes its connection into the team it was
-- started for, whatever team the callback's request is in.
ALTER TABLE connection_oauth_states ADD COLUMN team_id bigint REFERENCES teams(id) ON DELETE CASCADE;
UPDATE connection_oauth_states x SET team_id = t.id FROM teams t WHERE t.personal_user_id = x.user_id;
ALTER TABLE connection_oauth_states ALTER COLUMN team_id SET NOT NULL;

ALTER TABLE users DROP COLUMN plan;
