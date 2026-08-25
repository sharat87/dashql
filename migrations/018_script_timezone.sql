-- The zone a script's cron schedule is evaluated in (an IANA name such as
-- Asia/Kolkata). Before this, schedules ran in the server process's local
-- zone — invisible to the user and different per deployment. Existing rows
-- get UTC; the form sets the browser's zone on every new script.
ALTER TABLE scripts ADD COLUMN timezone text NOT NULL DEFAULT 'UTC';
