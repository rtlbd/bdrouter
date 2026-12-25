-- Staff request prices, exchange rates and settings. That versions do not overlap and need an approved
-- request is in migrations 0003 and 0006. Design: docs/BILLING_DESIGN.md, section 3.6.

-- 1. The keys of Phase 4. The numbers are working defaults that await the owner.
ALTER TABLE system_settings DROP CONSTRAINT system_settings_value_check;
ALTER TABLE system_settings ADD CONSTRAINT system_settings_value_check CHECK (
    CASE WHEN key IN ('email_verification_required', 'inference_drain') THEN jsonb_typeof(value) = 'boolean'
         WHEN jsonb_typeof(value) <> 'number' THEN false
         WHEN value::numeric <> trunc(value::numeric) THEN false
         ELSE CASE key
                  WHEN 'reservation_safety_bps'           THEN value::numeric BETWEEN 0 AND 10000
                  WHEN 'platform_output_cap'              THEN value::numeric BETWEEN 16 AND 2147483647
                  WHEN 'max_request_duration'             THEN value::numeric BETWEEN 1 AND 300 -- seconds
                  WHEN 'single_operator_daily_cap_micros' THEN value::numeric BETWEEN 0 AND 9007199254740991
                  WHEN 'approval_lifetime_hours'          THEN value::numeric BETWEEN 1 AND 720
                  WHEN 'fx_max_age'                       THEN value::numeric BETWEEN 1 AND 720 -- hours
                  WHEN 'price_guard_rail_bps'             THEN value::numeric BETWEEN 0 AND 5000
                  WHEN 'provider_spend_alarm_usd_micros'  THEN value::numeric BETWEEN 1 AND 9007199254740991 -- per provider and hour
                  ELSE false
              END
    END);
INSERT INTO system_settings (key, value) VALUES
    ('inference_drain', 'false'),
    ('fx_max_age', '168'),
    ('price_guard_rail_bps', '500'),
    ('provider_spend_alarm_usd_micros', '20000000');

-- 2. Raising a limit of what one person may do alone needs two people.
ALTER TABLE approval_requests DROP CONSTRAINT approval_requests_kind_check;
ALTER TABLE approval_requests ADD CONSTRAINT approval_requests_kind_check CHECK (kind IN (
    'manual_topup', 'wallet_adjustment', 'goodwill_credit', 'refund', 'price_change', 'fx_change', 'org_limit_change',
    'setting_change'));

-- 3. A version that has not ended can get another end, but none in the past. Until now the end could be
-- set once, so while a planned version waited nobody could change the price before it. A planned version
-- is withdrawn by ending it where it begins: its range is then empty, it never applies and overlaps
-- nothing. The version before it then goes on: its end moves or is taken away. What has ended or was
-- withdrawn never changes.
ALTER TABLE provider_price_versions DROP CONSTRAINT provider_price_versions_range_check,
    ADD CONSTRAINT provider_price_versions_range_check CHECK (effective_to >= effective_from);
ALTER TABLE model_price_versions DROP CONSTRAINT model_price_versions_range_check,
    ADD CONSTRAINT model_price_versions_range_check CHECK (effective_to >= effective_from);
ALTER TABLE fx_rates DROP CONSTRAINT fx_rates_range_check,
    ADD CONSTRAINT fx_rates_range_check CHECK (effective_to >= effective_from);

CREATE OR REPLACE FUNCTION keep_version_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE'
       AND to_jsonb(NEW) - 'effective_to' = to_jsonb(OLD) - 'effective_to'
       AND (NEW.effective_to IS NULL OR NEW.effective_to >= now())
       AND (OLD.effective_to IS NULL OR OLD.effective_to > now() AND OLD.effective_to > OLD.effective_from) THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION '% rows are immutable; only the end of a version that has not ended can change', TG_TABLE_NAME
        USING ERRCODE = 'restrict_violation';
END $$;

-- 4. One approval makes one version in a table. The indexes also find what an approval made.
CREATE UNIQUE INDEX provider_price_versions_approval_request_id_key ON provider_price_versions (approval_request_id);
CREATE UNIQUE INDEX model_price_versions_approval_request_id_key ON model_price_versions (approval_request_id);
CREATE UNIQUE INDEX fx_rates_approval_request_id_key ON fx_rates (approval_request_id);

-- 5. Rights. bdrouter_app keeps the SELECT of migration 0017 and gets nothing.
GRANT SELECT, INSERT, UPDATE (effective_to) ON provider_price_versions, model_price_versions, fx_rates TO bdrouter_staff;
GRANT UPDATE (value, updated_by, updated_at) ON system_settings TO bdrouter_staff;
-- To see during drain mode which requests are still running.
GRANT SELECT (request_id, lease_until) ON wallet_reservations TO bdrouter_staff;
