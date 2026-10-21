-- Deleting a user failed when their code used their databases: the cascade
-- reaches databases and scripts by separate paths, and the links from code
-- to a database (and to a connection, and an API's database) were checked
-- before the cascade had removed them. Checked at commit instead, they see
-- the cascade finished. They still refuse a database or connection deleted
-- on its own while code uses it — the backstop behind the 409 the delete
-- handlers answer first.
ALTER TABLE script_databases ALTER CONSTRAINT script_databases_database_id_fkey DEFERRABLE INITIALLY DEFERRED;
ALTER TABLE dashboard_databases ALTER CONSTRAINT dashboard_databases_database_id_fkey DEFERRABLE INITIALLY DEFERRED;
ALTER TABLE apis ALTER CONSTRAINT apis_database_id_fkey DEFERRABLE INITIALLY DEFERRED;
ALTER TABLE script_connections ALTER CONSTRAINT script_connections_connection_id_fkey DEFERRABLE INITIALLY DEFERRED;
ALTER TABLE dashboard_connections ALTER CONSTRAINT dashboard_connections_connection_id_fkey DEFERRABLE INITIALLY DEFERRED;
