-- Scripts reference a database by title (db`Title`), so a title must name
-- exactly one of a user's databases. Titles were free-form before; the app
-- already rejected duplicates with a 409 on create in intent (the check was
-- dead once the old `name` column went in 006). Now the DB owns the rule.
ALTER TABLE databases ADD CONSTRAINT databases_user_id_title_key UNIQUE (user_id, title);
