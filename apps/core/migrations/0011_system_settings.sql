-- Runtime configuration (docs/DATABASE_SCHEMA.md, section 4.9): the keys that the money path
-- reads today. A key arrives together with the code that reads it.
--
--   reservation_safety_bps  safety margin on top of every hold, in basis points
--   platform_output_cap     upper bound of every output cap, in tokens
--   max_request_duration    longest call to the gateway, in seconds. The shutdown grace of
--                           Core and the stop timeouts of its containers are built for 300,
--                           so a larger value needs more than a changed row.
--
-- The values are working defaults, those that were constants of the code before.

-- A value that Core cannot use is refused here, not when a customer sends a request.
CREATE TABLE system_settings (
    key        text        PRIMARY KEY,
    value      jsonb       NOT NULL,
    updated_by uuid        REFERENCES staff_users (id), -- null for a value from a migration
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT system_settings_value_check CHECK (
        CASE WHEN jsonb_typeof(value) <> 'number' THEN false
             WHEN value::numeric <> trunc(value::numeric) THEN false
             ELSE CASE key
                      WHEN 'reservation_safety_bps' THEN value::numeric BETWEEN 0 AND 10000
                      WHEN 'platform_output_cap'    THEN value::numeric BETWEEN 16 AND 2147483647
                      WHEN 'max_request_duration'   THEN value::numeric BETWEEN 1 AND 300
                      ELSE false
                  END
        END)
);

INSERT INTO system_settings (key, value) VALUES
    ('reservation_safety_bps', '500'),
    ('platform_output_cap', '32768'),
    ('max_request_duration', '300');

REVOKE ALL ON system_settings FROM PUBLIC, bdrouter_app, bdrouter_ro;
-- Nothing in Core changes a setting yet.
GRANT SELECT ON system_settings TO bdrouter_app, bdrouter_ro;
