-- A thread's turn runs detached from the request that started it, so the
-- database — not the request — has to say whether one is in flight:
-- running_since is set while a turn runs (the transcript is checkpointed
-- after every round) and cleared when it ends. A thread still marked running
-- when the server boots was interrupted by a restart; repairThreads closes
-- it out.
ALTER TABLE agent_threads ADD COLUMN running_since timestamptz;
