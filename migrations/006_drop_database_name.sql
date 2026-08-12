-- databases.name is redundant: routing uses the numeric id and nothing in the
-- app references the database slug (only queries have a public API name). Drop
-- it and its UNIQUE/CHECK constraints; the display title is the single name.
ALTER TABLE databases DROP COLUMN name;
