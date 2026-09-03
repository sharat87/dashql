-- Script runs may now capture what main(event) returned. The value is
-- JSON-serialized and shown alongside the log in the run UI, so a script
-- can surface a short result (a count, a summary object, a record id)
-- without printing it to the log. NULL means main returned nothing (or
-- returned undefined); there is no result to show. Stored as JSONB so the
-- eventual API/UI can hand it back as an object rather than a string.
ALTER TABLE script_runs ADD COLUMN result jsonb;
