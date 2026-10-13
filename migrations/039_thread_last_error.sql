-- How a thread's latest turn ended when it did not end well: the upstream
-- error, "Stopped.", the round limit. The chat showed that line from memory
-- only, so a reload lost it and a turn followed from another tab never
-- showed it at all. Empty for a turn that finished; cleared when the next
-- one starts.
ALTER TABLE agent_threads ADD COLUMN last_error text NOT NULL DEFAULT '';
