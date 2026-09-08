-- A receipt is now written for every verified delivery, not only the ones
-- that ran a script, so "the mail never got here" is answerable from the
-- database instead of the server log. `skipped` says why a message did not
-- run: '' when it did, 'script disabled' when the address resolved to a
-- paused script (script_id set, no run), or 'no script has this address'
-- when nothing owns the local-part (script_id NULL). Unowned receipts are
-- bounded — the webhook keeps only the newest 100 — since a catch-all
-- domain can be sent anything.
ALTER TABLE inbound_emails ADD COLUMN skipped text NOT NULL DEFAULT '';
