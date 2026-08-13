-- queries.name is redundant for select (dashboard) queries: routing uses the
-- numeric id with a title-derived slug in the URL, and the display title is the
-- single name. It is still required for write (API) queries, where it is the
-- public endpoint segment (/api/q/{name}). Make it nullable so dashboards don't
-- need a slug; the UNIQUE and CHECK constraints already accept NULL (CHECK
-- passes on NULL, and UNIQUE treats NULLs as distinct), so write-name
-- uniqueness is preserved and every dashboard stores NULL.
ALTER TABLE queries ALTER COLUMN name DROP NOT NULL;

-- Clear any stale slugs that were auto-generated for dashboards before the
-- column became optional, so no dead slug lingers in the data.
UPDATE queries SET name = NULL WHERE kind = 'select';
