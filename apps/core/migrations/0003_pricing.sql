-- Immutable price and exchange-rate versions. Design: docs/DATABASE_SCHEMA.md, section 4.5.

CREATE TABLE provider_price_versions (
    id                        uuid           PRIMARY KEY,
    provider_model_id         uuid           NOT NULL REFERENCES provider_models (id),
    input_usd_per_mtok        numeric(20,10) NOT NULL CHECK (input_usd_per_mtok >= 0),
    output_usd_per_mtok       numeric(20,10) NOT NULL CHECK (output_usd_per_mtok >= 0),
    cached_read_usd_per_mtok  numeric(20,10) CHECK (cached_read_usd_per_mtok >= 0),
    cached_write_usd_per_mtok numeric(20,10) CHECK (cached_write_usd_per_mtok >= 0),
    per_request_usd           numeric(20,10) CHECK (per_request_usd >= 0),
    effective_from            timestamptz    NOT NULL,
    effective_to              timestamptz,
    source                    text           NOT NULL,
    approval_request_id       uuid           NOT NULL REFERENCES approval_requests (id),
    created_by                uuid           NOT NULL REFERENCES staff_users (id),
    created_at                timestamptz    NOT NULL DEFAULT now(),
    CONSTRAINT provider_price_versions_range_check CHECK (effective_to > effective_from),
    CONSTRAINT provider_price_versions_no_overlap
        EXCLUDE USING gist (provider_model_id WITH =, tstzrange(effective_from, effective_to) WITH &&)
);

CREATE TABLE model_price_versions (
    id                        uuid           PRIMARY KEY,
    model_id                  uuid           NOT NULL REFERENCES models (id),
    pricing_mode              text           NOT NULL CHECK (pricing_mode IN ('fixed', 'cost_plus')),
    markup_bps                integer        CHECK (markup_bps >= 0),
    input_usd_per_mtok        numeric(20,10) CHECK (input_usd_per_mtok >= 0),
    output_usd_per_mtok       numeric(20,10) CHECK (output_usd_per_mtok >= 0),
    cached_read_usd_per_mtok  numeric(20,10) CHECK (cached_read_usd_per_mtok >= 0),
    cached_write_usd_per_mtok numeric(20,10) CHECK (cached_write_usd_per_mtok >= 0),
    per_request_usd           numeric(20,10) CHECK (per_request_usd >= 0),
    effective_from            timestamptz    NOT NULL,
    effective_to              timestamptz,
    approval_request_id       uuid           NOT NULL REFERENCES approval_requests (id),
    created_by                uuid           NOT NULL REFERENCES staff_users (id),
    created_at                timestamptz    NOT NULL DEFAULT now(),
    CONSTRAINT model_price_versions_range_check CHECK (effective_to > effective_from),
    CONSTRAINT model_price_versions_mode_check CHECK (
        CASE pricing_mode
            WHEN 'fixed' THEN markup_bps IS NULL AND num_nulls(input_usd_per_mtok, output_usd_per_mtok) = 0
            ELSE markup_bps IS NOT NULL
                 AND num_nonnulls(input_usd_per_mtok, output_usd_per_mtok, cached_read_usd_per_mtok,
                                  cached_write_usd_per_mtok, per_request_usd) = 0
        END),
    CONSTRAINT model_price_versions_no_overlap
        EXCLUDE USING gist (model_id WITH =, tstzrange(effective_from, effective_to) WITH &&)
);

CREATE TABLE fx_rates (
    id                  uuid           PRIMARY KEY,
    base_currency       char(3)        NOT NULL,
    quote_currency      char(3)        NOT NULL,
    mid_rate            numeric(20,10) NOT NULL CHECK (mid_rate > 0),
    spread_bps          integer        NOT NULL CHECK (spread_bps >= 0),
    rate                numeric(20,10) NOT NULL,
    effective_from      timestamptz    NOT NULL,
    effective_to        timestamptz,
    source              text           NOT NULL,
    approval_request_id uuid           NOT NULL REFERENCES approval_requests (id),
    created_by          uuid           NOT NULL REFERENCES staff_users (id),
    created_at          timestamptz    NOT NULL DEFAULT now(),
    CONSTRAINT fx_rates_currencies_check CHECK (base_currency <> quote_currency),
    -- The same rounding rule as docs/BILLING_DESIGN.md section 3.5; numeric arithmetic is exact.
    CONSTRAINT fx_rates_rate_check CHECK (rate = round(mid_rate * (1 + spread_bps * 0.0001), 10)),
    CONSTRAINT fx_rates_range_check CHECK (effective_to > effective_from),
    CONSTRAINT fx_rates_no_overlap
        EXCLUDE USING gist (base_currency WITH =, quote_currency WITH =,
                            tstzrange(effective_from, effective_to) WITH &&)
);

CREATE INDEX ON provider_price_versions (provider_model_id, effective_from DESC);
CREATE INDEX ON model_price_versions (model_id, effective_from DESC);
CREATE INDEX ON fx_rates (base_currency, quote_currency, effective_from DESC);

-- The foreign key proves that the request exists; this proves that it was approved and is
-- of the right kind (first trigger argument).
CREATE FUNCTION require_approved_request() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (
        SELECT FROM public.approval_requests
         WHERE id = NEW.approval_request_id AND kind = TG_ARGV[0] AND status = 'approved'
    ) THEN
        RAISE EXCEPTION '% requires an approved request of kind %', TG_TABLE_NAME, TG_ARGV[0]
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END $$;

-- A version may only be closed: effective_to changes from null to a value, once.
CREATE FUNCTION keep_version_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE'
       AND OLD.effective_to IS NULL AND NEW.effective_to IS NOT NULL
       AND to_jsonb(NEW) - 'effective_to' = to_jsonb(OLD) - 'effective_to' THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION '% rows are immutable; a version can only be closed', TG_TABLE_NAME
        USING ERRCODE = 'restrict_violation';
END $$;

CREATE TRIGGER require_approval BEFORE INSERT ON provider_price_versions
    FOR EACH ROW EXECUTE FUNCTION require_approved_request('price_change');
CREATE TRIGGER require_approval BEFORE INSERT ON model_price_versions
    FOR EACH ROW EXECUTE FUNCTION require_approved_request('price_change');
CREATE TRIGGER require_approval BEFORE INSERT ON fx_rates
    FOR EACH ROW EXECUTE FUNCTION require_approved_request('fx_change');

CREATE TRIGGER immutable BEFORE UPDATE OR DELETE ON provider_price_versions
    FOR EACH ROW EXECUTE FUNCTION keep_version_immutable();
CREATE TRIGGER immutable BEFORE UPDATE OR DELETE ON model_price_versions
    FOR EACH ROW EXECUTE FUNCTION keep_version_immutable();
CREATE TRIGGER immutable BEFORE UPDATE OR DELETE ON fx_rates
    FOR EACH ROW EXECUTE FUNCTION keep_version_immutable();

REVOKE ALL ON provider_price_versions, model_price_versions, fx_rates FROM PUBLIC, bdrouter_app, bdrouter_ro;
GRANT SELECT, INSERT, UPDATE (effective_to) ON provider_price_versions, model_price_versions, fx_rates
    TO bdrouter_app;
GRANT SELECT ON provider_price_versions, model_price_versions, fx_rates TO bdrouter_ro;
