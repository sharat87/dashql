-- Where the browser lands after a consent succeeds: the page the connect was
-- started from (a same-origin path), so connecting from the agent's chat
-- comes back to the chat. Empty means the Connections page.
ALTER TABLE connection_oauth_states ADD COLUMN return_to text NOT NULL DEFAULT '';
