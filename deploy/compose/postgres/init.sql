-- Creates the two databases and the four roles (docs/DATABASE_SCHEMA.md section 2).
--
-- The one-shot service postgres-init runs this file with psql as the bootstrap superuser at
-- every start, so every statement can be repeated. It creates no table: Core's tables come
-- from `bdrouter migrate`, and Bifrost creates its own.

\set ON_ERROR_STOP on
\set QUIET on

\getenv owner_password BDROUTER_OWNER_PASSWORD
\getenv app_password BDROUTER_APP_PASSWORD
\getenv ro_password BDROUTER_RO_PASSWORD
\getenv bifrost_password BIFROST_DB_PASSWORD

-- Roles. A password changed in .env takes effect at the next start.

SELECT format('CREATE ROLE %I', name)
FROM unnest(ARRAY['bdrouter_owner', 'bdrouter_app', 'bdrouter_ro', 'bifrost']) AS name
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = name)
\gexec

ALTER ROLE bdrouter_owner LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD :'owner_password';
ALTER ROLE bdrouter_app   LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD :'app_password';
ALTER ROLE bdrouter_ro    LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD :'ro_password';
ALTER ROLE bifrost        LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD :'bifrost_password';

-- Databases. No role can connect to a database of the other side.

SELECT format('CREATE DATABASE %I OWNER %I', name, owner)
FROM (VALUES ('bdrouter', 'bdrouter_owner'), ('bifrost', 'bifrost')) AS wanted (name, owner)
WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = name)
\gexec

-- PostgreSQL gives PUBLIC the right to connect to every database and to create temporary
-- tables in it. Revoking both also keeps bdrouter_app from running any DDL.
REVOKE ALL ON DATABASE bdrouter, bifrost, postgres, template1 FROM PUBLIC;
GRANT CONNECT ON DATABASE bdrouter TO bdrouter_app, bdrouter_ro; -- bdrouter_owner owns it

-- Default privileges for what bdrouter_owner creates later.

\connect bdrouter

-- bdrouter_app gets what the append-only tables allow. A migration grants UPDATE and DELETE on
-- each ordinary table, so a forgotten grant fails visibly instead of exposing the ledger.
ALTER DEFAULT PRIVILEGES FOR ROLE bdrouter_owner IN SCHEMA public
  GRANT SELECT, INSERT ON TABLES TO bdrouter_app;
ALTER DEFAULT PRIVILEGES FOR ROLE bdrouter_owner IN SCHEMA public
  GRANT USAGE, SELECT ON SEQUENCES TO bdrouter_app;

-- A migration that adds a secret-bearing column (hash or ciphertext) must narrow this to the
-- other columns of the table.
ALTER DEFAULT PRIVILEGES FOR ROLE bdrouter_owner IN SCHEMA public
  GRANT SELECT ON TABLES TO bdrouter_ro;

-- Functions are executable by everyone unless this is revoked. It matters for the
-- SECURITY DEFINER maintenance functions. A migration grants EXECUTE where it is needed.
ALTER DEFAULT PRIVILEGES FOR ROLE bdrouter_owner
  REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;
