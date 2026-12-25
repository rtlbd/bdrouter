-- Idempotency of the management and admin APIs, and the settings that Phase 3 reads.
-- Design: docs/DATABASE_SCHEMA.md, section 4.9; docs/API_SPECIFICATION.md, section 2.7.

CREATE TABLE idempotency_keys (
    scope           text        NOT NULL, -- principal:org:method:route
    key             text        NOT NULL CHECK (char_length(key) BETWEEN 1 AND 255),
    request_hash    bytea       NOT NULL,
    state           text        NOT NULL CHECK (state IN ('in_progress', 'completed')),
    resource_type   text,
    resource_id     uuid,
    response_status integer     CHECK (response_status BETWEEN 200 AND 599),
    response_body   jsonb,      -- only of endpoints whose response holds no secret
    locked_until    timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    expires_at      timestamptz NOT NULL,
    PRIMARY KEY (scope, key),
    CONSTRAINT idempotency_keys_completion_check CHECK (
        CASE state
            WHEN 'completed' THEN response_status IS NOT NULL
            ELSE locked_until IS NOT NULL
                 AND num_nonnulls(resource_type, resource_id, response_status, response_body) = 0
        END)
);

CREATE INDEX ON idempotency_keys (expires_at);

REVOKE ALL ON idempotency_keys FROM PUBLIC, bdrouter_app, bdrouter_ro;
GRANT SELECT, INSERT, DELETE,
      UPDATE (state, resource_type, resource_id, response_status, response_body, locked_until)
    ON idempotency_keys TO bdrouter_app;
GRANT SELECT ON idempotency_keys TO bdrouter_ro;

--   email_verification_required       whether a customer must verify the address before login
--   single_operator_daily_cap_micros  what one staff user may approve alone per day (UTC) and
--                                     currency, in micro-units. 0 allows no request with an
--                                     amount; requests without an amount are not capped.
--   approval_lifetime_hours           age at which an undecided approval request expires
--
-- The values are working defaults that await the owner (OD-12, OD-17).
ALTER TABLE system_settings DROP CONSTRAINT system_settings_value_check;
ALTER TABLE system_settings ADD CONSTRAINT system_settings_value_check CHECK (
    CASE WHEN key = 'email_verification_required' THEN jsonb_typeof(value) = 'boolean'
         WHEN jsonb_typeof(value) <> 'number' THEN false
         WHEN value::numeric <> trunc(value::numeric) THEN false
         ELSE CASE key
                  WHEN 'reservation_safety_bps'           THEN value::numeric BETWEEN 0 AND 10000
                  WHEN 'platform_output_cap'              THEN value::numeric BETWEEN 16 AND 2147483647
                  WHEN 'max_request_duration'             THEN value::numeric BETWEEN 1 AND 300
                  WHEN 'single_operator_daily_cap_micros' THEN value::numeric BETWEEN 0 AND 9007199254740991
                  WHEN 'approval_lifetime_hours'          THEN value::numeric BETWEEN 1 AND 720
                  ELSE false
              END
    END);

INSERT INTO system_settings (key, value) VALUES
    ('email_verification_required', 'true'),
    ('single_operator_daily_cap_micros', '0'),
    ('approval_lifetime_hours', '168');
