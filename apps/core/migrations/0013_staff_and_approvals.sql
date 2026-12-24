-- Staff sessions and recovery codes, and the guards of maker-checker.
-- Design: docs/DATABASE_SCHEMA.md, sections 4.2 and 14.2 (points 18, 20 and 21);
-- docs/SECURITY.md, sections 4.2 and 5.5.

-- A one-time code is accepted only for a later time step than the last one.
-- failed_codes counts wrong codes in a row, recovery codes included: whoever is asked for one
-- knew the password. It is here and not in Valkey, because it ends in a locked second factor.
ALTER TABLE staff_users
    ADD COLUMN last_used_step bigint,
    ADD COLUMN failed_codes   integer NOT NULL DEFAULT 0 CHECK (failed_codes >= 0);

-- Who made the account, and who last enabled or disabled it or gave it its role. Null: the
-- command line, or nobody yet. An account that somebody made or changed in the Admin API takes
-- no part in a decision for some days, so that nobody approves with a second account of their
-- own; and for some days after somebody was disabled there nobody decides alone.
ALTER TABLE staff_users
    ADD COLUMN created_by        uuid REFERENCES staff_users (id),
    ADD COLUMN access_changed_by uuid REFERENCES staff_users (id),
    ADD COLUMN access_changed_at timestamptz,
    ADD CONSTRAINT staff_users_access_changed_check
        CHECK ((access_changed_by IS NULL OR access_changed_at IS NOT NULL) AND (created_by IS NULL OR access_changed_at IS NOT NULL));

-- The development seed made a staff user whose password hash is "!", so nobody can log in with it.
-- From here on active accounts are counted: for the last owner, and to see whether one person
-- operates the platform alone.
UPDATE staff_users SET status = 'disabled', updated_at = now() WHERE password_hash = '!' AND status = 'active';

CREATE TABLE staff_recovery_codes (
    id            uuid        PRIMARY KEY,
    staff_user_id uuid        NOT NULL REFERENCES staff_users (id),
    code_hash     bytea       NOT NULL,
    used_at       timestamptz,
    created_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE staff_sessions (
    id              uuid        PRIMARY KEY,
    staff_user_id   uuid        NOT NULL REFERENCES staff_users (id),
    token_hash      bytea       NOT NULL UNIQUE,
    ip              inet,
    user_agent      text,
    mfa_verified_at timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    last_seen_at    timestamptz NOT NULL DEFAULT now(),
    expires_at      timestamptz NOT NULL, -- the absolute limit; the idle limit follows from last_seen_at
    revoked_at      timestamptz
);

CREATE INDEX ON staff_recovery_codes (staff_user_id) WHERE used_at IS NULL;
CREATE INDEX ON staff_sessions (staff_user_id) WHERE revoked_at IS NULL;
CREATE INDEX staff_sessions_ended_at_idx ON staff_sessions (least(revoked_at, expires_at));

CREATE INDEX ON approval_requests (created_at) WHERE status = 'pending';
CREATE INDEX ON approval_requests (subject_type, subject_id);
CREATE INDEX ON approval_requests (decided_at) WHERE single_operator;

-- What was decided stays as it was decided, for every role. The trigger runs after the
-- checks of the table, so that a change that is wrong in itself reports what is wrong.
CREATE FUNCTION keep_decided_request() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.status <> 'pending' THEN
        RAISE EXCEPTION 'approval request % is %: % is not allowed', OLD.id, OLD.status, TG_OP
            USING ERRCODE = 'restrict_violation';
    END IF;
    -- A decision decides what was requested.
    IF TG_OP = 'UPDATE' AND (NEW.id, NEW.kind, NEW.subject_type, NEW.payload, NEW.reason, NEW.requested_by, NEW.created_at)
                            <> (OLD.id, OLD.kind, OLD.subject_type, OLD.payload, OLD.reason, OLD.requested_by, OLD.created_at)
       OR TG_OP = 'UPDATE' AND (NEW.subject_id, NEW.amount_micros, NEW.currency)
                               IS DISTINCT FROM (OLD.subject_id, OLD.amount_micros, OLD.currency) THEN
        RAISE EXCEPTION 'approval request %: only the decision can change', OLD.id USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NULL;
END $$;

CREATE TRIGGER keep_decided AFTER UPDATE OR DELETE ON approval_requests
    FOR EACH ROW EXECUTE FUNCTION keep_decided_request();

-- One approval, one posting. The type is part of the key because a refund and its payout
-- may share an approval.
CREATE UNIQUE INDEX ledger_transactions_approval_request_id_type_key
    ON ledger_transactions (approval_request_id, type) WHERE approval_request_id IS NOT NULL;

REVOKE ALL ON staff_recovery_codes, staff_sessions FROM PUBLIC, bdrouter_app, bdrouter_ro;
GRANT SELECT, INSERT, UPDATE (used_at), DELETE ON staff_recovery_codes TO bdrouter_app;
GRANT SELECT, INSERT, UPDATE (token_hash, mfa_verified_at, last_seen_at, revoked_at), DELETE
    ON staff_sessions TO bdrouter_app;

-- Staff users are disabled, not deleted, and keep their address: other rows refer to them.
REVOKE UPDATE, DELETE ON staff_users, approval_requests FROM bdrouter_app;
GRANT UPDATE (password_hash, role, status, totp_secret_encrypted, totp_confirmed_at, last_used_step, failed_codes, last_login_at,
              access_changed_by, access_changed_at, updated_at)
    ON staff_users TO bdrouter_app;
GRANT UPDATE (status, decided_by, decided_at, single_operator) ON approval_requests TO bdrouter_app;

GRANT SELECT (last_used_step, failed_codes, created_by, access_changed_by, access_changed_at) ON staff_users TO bdrouter_ro;
GRANT SELECT (id, staff_user_id, used_at, created_at) ON staff_recovery_codes TO bdrouter_ro;
GRANT SELECT (id, staff_user_id, ip, user_agent, mfa_verified_at, created_at, last_seen_at, expires_at, revoked_at)
    ON staff_sessions TO bdrouter_ro;
