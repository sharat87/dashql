-- Schedules are UTC, always. 018 added a per-script zone; that was a knob
-- nobody should have to think about — the agent converts "7pm my time" to
-- UTC, and the UI shows the next fire times in the browser's local time.
ALTER TABLE scripts DROP COLUMN timezone;
