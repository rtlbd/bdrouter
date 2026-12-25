-- Customer accounts: users, their second factor, one-time e-mail tokens and sessions, and
-- what belongs to a personal organization besides its wallet.
-- Design: docs/DATABASE_SCHEMA.md, sections 4.1 and 4.3; docs/SECURITY.md, section 4.1.
--
-- Passwords, codes and tokens are stored as hashes, a TOTP secret as ciphertext. The key of
-- the ciphertext and the keys of the hashes are not in the database.

CREATE TABLE users (
    id                uuid        PRIMARY KEY,
    email             citext      NOT NULL UNIQUE,
    email_verified_at timestamptz,
    password_hash     text        NOT NULL,
    display_name      text,
    status            text        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'suspended', 'deleted')),
    last_login_at     timestamptz,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE user_mfa_factors (
    id               uuid        PRIMARY KEY,
    user_id          uuid        NOT NULL REFERENCES users (id),
    type             text        NOT NULL CHECK (type IN ('totp')),
    secret_encrypted bytea       NOT NULL,
    confirmed_at     timestamptz,
    last_used_step   bigint,     -- a code is accepted only for a later time step
    failed_codes     integer     NOT NULL DEFAULT 0 CHECK (failed_codes >= 0), -- in a row, codes and recovery codes
    created_at       timestamptz NOT NULL DEFAULT now(),
    UNIQUE (user_id, type)
);

CREATE TABLE user_recovery_codes (
    id         uuid        PRIMARY KEY,
    user_id    uuid        NOT NULL REFERENCES users (id),
    code_hash  bytea       NOT NULL,
    used_at    timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE email_tokens (
    id         uuid        PRIMARY KEY,
    user_id    uuid        NOT NULL REFERENCES users (id),
    purpose    text        NOT NULL CHECK (purpose IN ('verify_email', 'reset_password')),
    token_hash bytea       NOT NULL UNIQUE,
    expires_at timestamptz NOT NULL,
    used_at    timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE sessions (
    id              uuid        PRIMARY KEY,
    user_id         uuid        NOT NULL REFERENCES users (id),
    token_hash      bytea       NOT NULL UNIQUE,
    ip              inet,
    user_agent      text,
    mfa_verified_at timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    last_seen_at    timestamptz NOT NULL DEFAULT now(),
    expires_at      timestamptz NOT NULL, -- the absolute limit; the idle limit follows from last_seen_at
    revoked_at      timestamptz
);

CREATE TABLE organization_members (
    org_id     uuid        NOT NULL REFERENCES organizations (id),
    user_id    uuid        NOT NULL REFERENCES users (id),
    role       text        NOT NULL CHECK (role IN ('owner')),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, user_id)
);

-- An organization without a row has the defaults of the columns.
CREATE TABLE org_notification_settings (
    org_id                   uuid    PRIMARY KEY REFERENCES organizations (id),
    low_balance_enabled      boolean NOT NULL DEFAULT true,
    low_balance_last_sent_at timestamptz,
    billing_emails           text[]  NOT NULL DEFAULT '{}'
);

-- An organization without a row, or with a null limit, has the limit of the platform.
CREATE TABLE org_limits (
    org_id                  uuid        PRIMARY KEY REFERENCES organizations (id),
    rpm_limit               integer     CHECK (rpm_limit > 0),
    tpm_limit               integer     CHECK (tpm_limit > 0),
    max_concurrent_requests integer     CHECK (max_concurrent_requests > 0),
    updated_by              uuid        REFERENCES staff_users (id),
    updated_at              timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX ON user_recovery_codes (user_id) WHERE used_at IS NULL;
CREATE INDEX ON email_tokens (user_id, purpose) WHERE used_at IS NULL;
CREATE INDEX ON email_tokens (expires_at);
CREATE INDEX ON sessions (user_id) WHERE revoked_at IS NULL;
CREATE INDEX sessions_ended_at_idx ON sessions (least(revoked_at, expires_at));
CREATE INDEX ON organization_members (user_id);

-- API keys existed before users: only the development seed made any. Their creator gets a
-- row, so that the foreign key holds for every key. No password matches "!".
INSERT INTO users (id, email, password_hash, display_name, status)
SELECT DISTINCT created_by, 'unknown-' || created_by || '@example.invalid', '!', 'Creator before Phase 3', 'suspended'
  FROM api_keys;
ALTER TABLE api_keys ADD CONSTRAINT api_keys_created_by_fkey FOREIGN KEY (created_by) REFERENCES users (id);

CREATE INDEX ON api_keys (org_id, id DESC);
CREATE INDEX ON api_keys (expires_at) WHERE status = 'active' AND expires_at IS NOT NULL;

REVOKE ALL ON users, user_mfa_factors, user_recovery_codes, email_tokens, sessions, organization_members,
              org_notification_settings, org_limits
    FROM PUBLIC, bdrouter_app, bdrouter_ro;

-- An account is closed by its status, and its address does not change in this release.
GRANT SELECT, INSERT, UPDATE (email_verified_at, password_hash, display_name, status, last_login_at, updated_at)
    ON users TO bdrouter_app;
GRANT SELECT, INSERT, UPDATE (secret_encrypted, confirmed_at, last_used_step, failed_codes), DELETE ON user_mfa_factors TO bdrouter_app;
GRANT SELECT, INSERT, UPDATE (used_at), DELETE ON user_recovery_codes, email_tokens TO bdrouter_app;
-- A session gets a new token when its second factor is verified; it never changes its user.
GRANT SELECT, INSERT, UPDATE (token_hash, mfa_verified_at, last_seen_at, revoked_at), DELETE ON sessions TO bdrouter_app;
GRANT SELECT, INSERT ON organization_members TO bdrouter_app;
-- low_balance_last_sent_at becomes writable with the job that sends the notice.
GRANT SELECT, INSERT, UPDATE (low_balance_enabled, billing_emails) ON org_notification_settings TO bdrouter_app;
GRANT SELECT, INSERT, UPDATE (rpm_limit, tpm_limit, max_concurrent_requests, updated_by, updated_at)
    ON org_limits TO bdrouter_app;

-- A key keeps its organization, its creator and its prefix, and is revoked, not deleted.
REVOKE UPDATE, DELETE ON api_keys FROM bdrouter_app;
GRANT UPDATE (name, secret_hash, pepper_version, status, scopes, allowed_models, allowed_ips, rpm_limit, tpm_limit,
              expires_at, last_used_at, revoked_at)
    ON api_keys TO bdrouter_app;

GRANT SELECT ON organization_members, org_notification_settings, org_limits TO bdrouter_ro;
-- The read-only role sees no password hash, no TOTP secret and no hash of a code or token.
GRANT SELECT (id, email, email_verified_at, display_name, status, last_login_at, created_at, updated_at)
    ON users TO bdrouter_ro;
GRANT SELECT (id, user_id, type, confirmed_at, last_used_step, failed_codes, created_at) ON user_mfa_factors TO bdrouter_ro;
GRANT SELECT (id, user_id, used_at, created_at) ON user_recovery_codes TO bdrouter_ro;
GRANT SELECT (id, user_id, purpose, expires_at, used_at, created_at) ON email_tokens TO bdrouter_ro;
GRANT SELECT (id, user_id, ip, user_agent, mfa_verified_at, created_at, last_seen_at, expires_at, revoked_at)
    ON sessions TO bdrouter_ro;
