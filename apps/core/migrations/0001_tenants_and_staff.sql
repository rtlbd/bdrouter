-- Extensions, organizations, API keys, and the staff and approval tables that price
-- and exchange-rate versions refer to. Design: docs/DATABASE_SCHEMA.md, sections 4.1 to 4.3.
--
-- The roles bdrouter_app and bdrouter_ro must exist; the bootstrap step of the server
-- creates them. Every migration states the complete privileges of its tables: it first
-- removes whatever default privileges may have given.

-- Trusted extensions: the owner of the database may create them.
CREATE EXTENSION IF NOT EXISTS citext WITH SCHEMA public;
CREATE EXTENSION IF NOT EXISTS btree_gist WITH SCHEMA public;

CREATE TABLE organizations (
    id            uuid        PRIMARY KEY,
    name          text        NOT NULL,
    slug          text        NOT NULL UNIQUE CHECK (slug = lower(slug)),
    type          text        NOT NULL DEFAULT 'personal' CHECK (type IN ('personal')),
    status        text        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'suspended', 'closed')),
    country       char(2),
    billing_email citext,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE staff_users (
    id                    uuid        PRIMARY KEY,
    email                 citext      NOT NULL UNIQUE,
    password_hash         text        NOT NULL,
    role                  text        NOT NULL CHECK (role IN ('owner', 'finance', 'support', 'catalog', 'readonly')),
    status                text        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    totp_secret_encrypted bytea,
    totp_confirmed_at     timestamptz,
    last_login_at         timestamptz,
    created_at            timestamptz NOT NULL DEFAULT now(),
    updated_at            timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE approval_requests (
    id              uuid        PRIMARY KEY,
    kind            text        NOT NULL CHECK (kind IN ('manual_topup', 'wallet_adjustment', 'goodwill_credit',
                                                         'refund', 'price_change', 'fx_change', 'org_limit_change')),
    subject_type    text        NOT NULL,
    subject_id      uuid,
    payload         jsonb       NOT NULL,
    amount_micros   bigint,
    currency        char(3),
    reason          text        NOT NULL,
    status          text        NOT NULL DEFAULT 'pending'
                                CHECK (status IN ('pending', 'approved', 'rejected', 'cancelled', 'expired')),
    requested_by    uuid        NOT NULL REFERENCES staff_users (id),
    decided_by      uuid        REFERENCES staff_users (id),
    decided_at      timestamptz,
    single_operator boolean     NOT NULL DEFAULT false,
    created_at      timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT approval_requests_amount_currency_check
        CHECK ((amount_micros IS NULL) = (currency IS NULL)),
    CONSTRAINT approval_requests_maker_checker_check
        CHECK (decided_by IS NULL OR decided_by <> requested_by OR single_operator),
    CONSTRAINT approval_requests_decision_check
        CHECK (status NOT IN ('approved', 'rejected') OR (decided_by IS NOT NULL AND decided_at IS NOT NULL))
);

CREATE TABLE api_keys (
    id             uuid        PRIMARY KEY,
    org_id         uuid        NOT NULL REFERENCES organizations (id),
    created_by     uuid        NOT NULL, -- foreign key to users(id) arrives with that table in Phase 3
    name           text        NOT NULL,
    key_prefix     text        NOT NULL UNIQUE CHECK (char_length(key_prefix) = 12),
    secret_hash    bytea       NOT NULL,
    pepper_version integer     NOT NULL,
    last4          text        NOT NULL,
    status         text        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'revoked', 'expired')),
    scopes         text[]      NOT NULL CHECK (scopes <@ ARRAY['inference', 'models.read']),
    allowed_models text[],
    allowed_ips    cidr[],
    rpm_limit      integer     CHECK (rpm_limit > 0),
    tpm_limit      integer     CHECK (tpm_limit > 0),
    expires_at     timestamptz,
    last_used_at   timestamptz,
    revoked_at     timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT api_keys_revoked_check CHECK (status <> 'revoked' OR revoked_at IS NOT NULL)
);

REVOKE ALL ON organizations, staff_users, approval_requests, api_keys FROM PUBLIC, bdrouter_app, bdrouter_ro;
GRANT SELECT, INSERT, UPDATE, DELETE ON organizations, staff_users, approval_requests, api_keys TO bdrouter_app;
GRANT SELECT ON organizations, approval_requests TO bdrouter_ro;
-- The read-only role does not see password_hash, totp_secret_encrypted or secret_hash.
GRANT SELECT (id, email, role, status, totp_confirmed_at, last_login_at, created_at, updated_at)
    ON staff_users TO bdrouter_ro;
GRANT SELECT (id, org_id, created_by, name, key_prefix, pepper_version, last4, status, scopes, allowed_models,
              allowed_ips, rpm_limit, tpm_limit, expires_at, last_used_at, revoked_at, created_at)
    ON api_keys TO bdrouter_ro;
