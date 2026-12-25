-- Creates the two databases and the five roles (docs/DATABASE_SCHEMA.md section 2).
--
-- The one-shot service postgres-init runs this file with psql as the bootstrap superuser at
-- every start, so every statement can be repeated. It creates no table: Core's tables come
-- from `bdrouter migrate`, and Bifrost creates its own.

\set ON_ERROR_STOP on
\set QUIET on

\getenv owner_password BDROUTER_OWNER_PASSWORD
\getenv app_password BDROUTER_APP_PASSWORD
\getenv staff_password BDROUTER_STAFF_PASSWORD
\getenv ro_password BDROUTER_RO_PASSWORD
\getenv bifrost_password BIFROST_DB_PASSWORD

-- A server that runs since before a change of pg_hba.conf still has the old rules.
SELECT pg_reload_conf() \gset

-- Roles. A password changed in .env takes effect at the next start.
--   bdrouter_owner  owns the tables: migrations, and the development seed
--   bdrouter_app    the processes that serve customers, and the background jobs
--   bdrouter_staff  the Admin API and the operator commands for staff
--   bdrouter_ro     reads, without the columns that hold a secret

SELECT format('CREATE ROLE %I', name)
FROM unnest(ARRAY['bdrouter_owner', 'bdrouter_app', 'bdrouter_staff', 'bdrouter_ro', 'bifrost']) AS name
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = name)
\gexec

ALTER ROLE bdrouter_owner LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD :'owner_password';
ALTER ROLE bdrouter_app   LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD :'app_password';
ALTER ROLE bdrouter_staff LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD :'staff_password';
ALTER ROLE bdrouter_ro    LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD :'ro_password';
ALTER ROLE bifrost        LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD :'bifrost_password';

-- Databases. No role can connect to a database of the other side.

SELECT format('CREATE DATABASE %I OWNER %I', name, owner)
FROM (VALUES ('bdrouter', 'bdrouter_owner'), ('bifrost', 'bifrost')) AS wanted (name, owner)
WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = name)
\gexec

-- PostgreSQL gives PUBLIC the right to connect to every database and to create temporary
-- tables in it. Revoking both also keeps the roles that are not the owner from running any DDL.
REVOKE ALL ON DATABASE bdrouter, bifrost, postgres, template1 FROM PUBLIC;
GRANT CONNECT ON DATABASE bdrouter TO bdrouter_app, bdrouter_staff, bdrouter_ro; -- bdrouter_owner owns it

-- Default privileges for what bdrouter_owner creates later.

\connect bdrouter

-- Nothing for bdrouter_app and bdrouter_staff. A migration grants each of them what it needs on
-- each table, so a table whose grants were forgotten fails visibly, and neither role gets a table
-- of the other. Before migration 0017 bdrouter_app had SELECT and INSERT on every new table: the
-- REVOKE takes that back on a server that this script had set up then.
ALTER DEFAULT PRIVILEGES FOR ROLE bdrouter_owner IN SCHEMA public
  REVOKE ALL ON TABLES FROM bdrouter_app, bdrouter_staff;
ALTER DEFAULT PRIVILEGES FOR ROLE bdrouter_owner IN SCHEMA public
  REVOKE ALL ON SEQUENCES FROM bdrouter_app, bdrouter_staff;

-- A migration that adds a secret-bearing column (hash or ciphertext) must narrow this to the
-- other columns of the table.
ALTER DEFAULT PRIVILEGES FOR ROLE bdrouter_owner IN SCHEMA public
  GRANT SELECT ON TABLES TO bdrouter_ro;

-- Functions are executable by everyone unless this is revoked. It matters for the
-- SECURITY DEFINER maintenance functions. A migration grants EXECUTE where it is needed.
ALTER DEFAULT PRIVILEGES FOR ROLE bdrouter_owner
  REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;
