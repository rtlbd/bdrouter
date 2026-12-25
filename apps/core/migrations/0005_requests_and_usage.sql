-- One row per admitted request and one per settled request, both partitioned by the month
-- inside the UUIDv7 request id. Design: docs/DATABASE_SCHEMA.md, sections 4.7 and 5.
-- The indexes for request lists, usage lists and the worker arrive with their queries.

CREATE TABLE inference_requests (
    id                 uuid        PRIMARY KEY, -- the request_id
    org_id             uuid        NOT NULL REFERENCES organizations (id),
    api_key_id         uuid        NOT NULL REFERENCES api_keys (id),
    model_id           uuid        NOT NULL REFERENCES models (id),
    provider_model_id  uuid        NOT NULL REFERENCES provider_models (id),
    gateway_profile_id uuid        NOT NULL REFERENCES gateway_profiles (id),
    endpoint           text        NOT NULL CHECK (endpoint IN ('chat_completions', 'embeddings')),
    stream             boolean     NOT NULL,
    billing_mode       text        NOT NULL DEFAULT 'managed' CHECK (billing_mode IN ('managed', 'byok')),
    status             text        NOT NULL CHECK (status IN ('reserved', 'in_flight', 'settling', 'settled', 'released')),
    outcome            text        CHECK (outcome IN ('success', 'upstream_error', 'gateway_error', 'platform_error',
                                                      'client_cancelled', 'timeout', 'content_filtered', 'abandoned')),
    termination_cause  text, -- the value list is fixed in Phase 2, which writes it first
    attempt_id         uuid        NOT NULL,
    gateway_instance   text,
    served_provider    text,
    served_model       text,
    upstream_status    integer,
    upstream_retries   integer,
    fault_domain       text        CHECK (fault_domain IN ('caller', 'policy', 'provider', 'gateway')),
    http_status        integer,
    error_type         text,
    error_code         text,
    output_cap         integer,
    settle_after       timestamptz,
    settle_attempts    integer     NOT NULL DEFAULT 0,
    started_at         timestamptz NOT NULL DEFAULT now(),
    first_byte_at      timestamptz,
    completed_at       timestamptz,
    duration_ms        integer,
    ttfb_ms            integer,
    created_at         timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT inference_requests_closed_check CHECK (status NOT IN ('settled', 'released') OR outcome IS NOT NULL),
    CONSTRAINT inference_requests_settling_check CHECK (status <> 'settling' OR settle_after IS NOT NULL)
) PARTITION BY RANGE (id);

CREATE TABLE usage_records (
    request_id                uuid           PRIMARY KEY, -- inference_requests.id; logical reference
    org_id                    uuid           NOT NULL,
    api_key_id                uuid           NOT NULL,
    model_id                  uuid           NOT NULL,
    provider_model_id         uuid           NOT NULL,
    billing_mode              text           NOT NULL CHECK (billing_mode IN ('managed', 'byok')),
    input_tokens              integer        NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
    output_tokens             integer        NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
    cached_read_tokens        integer        NOT NULL DEFAULT 0 CHECK (cached_read_tokens >= 0),
    cached_write_tokens       integer        NOT NULL DEFAULT 0 CHECK (cached_write_tokens >= 0),
    reasoning_tokens          integer        NOT NULL DEFAULT 0 CHECK (reasoning_tokens >= 0),
    total_tokens              integer        NOT NULL DEFAULT 0 CHECK (total_tokens >= 0),
    usage_source              text           NOT NULL CHECK (usage_source IN (
                                                 'provider_reported', 'gateway_reported', 'gateway_estimated',
                                                 'core_estimate', 'none')),
    estimated                 boolean        NOT NULL DEFAULT false,
    estimation_detail         jsonb,
    provider_cost_usd         numeric(20,10) NOT NULL CHECK (provider_cost_usd >= 0),
    absorbed_cost_usd         numeric(20,10) CHECK (absorbed_cost_usd >= 0),
    list_price_usd            numeric(20,10) NOT NULL,
    charge_micros             bigint         NOT NULL CHECK (charge_micros >= 0),
    hold_micros               bigint         NOT NULL CHECK (hold_micros >= 0),
    overage_micros            bigint         NOT NULL DEFAULT 0 CHECK (overage_micros >= 0),
    currency                  char(3)        NOT NULL,
    fx_rate_id                uuid           NOT NULL REFERENCES fx_rates (id),
    provider_price_version_id uuid           NOT NULL REFERENCES provider_price_versions (id),
    model_price_version_id    uuid           NOT NULL REFERENCES model_price_versions (id),
    -- Deferred: the settlement transaction inserts this row before the ledger transaction.
    ledger_transaction_id     uuid           REFERENCES ledger_transactions (id) DEFERRABLE INITIALLY DEFERRED,
    created_at                timestamptz    NOT NULL DEFAULT now(),
    CONSTRAINT usage_records_ledger_check CHECK ((charge_micros > 0) = (ledger_transaction_id IS NOT NULL)),
    CONSTRAINT usage_records_estimated_check
        CHECK (usage_source NOT IN ('gateway_estimated', 'core_estimate') OR estimated),
    CONSTRAINT usage_records_no_source_check CHECK (usage_source <> 'none' OR charge_micros = 0),
    CONSTRAINT usage_records_zero_charge_check CHECK (charge_micros > 0 OR provider_cost_usd = 0)
) PARTITION BY RANGE (request_id);

-- Partitions for development, December 2026 to December 2027 (UTC). Creating them ahead
-- of time by a job arrives in Phase 2. Until then a row of any other month lands in the
-- DEFAULT partition, where the primary key still protects it.
--
-- A UUIDv7 starts with 48 bits of Unix time in milliseconds, so the smallest id of a
-- month is the time of its first millisecond followed by zeros.
--
-- Queries go through the parent tables, so no role gets a privilege on a partition.
DO $$
DECLARE
    month     timestamp;
    parent    text;
    partition text;
BEGIN
    FOREACH parent IN ARRAY ARRAY['inference_requests', 'usage_records'] LOOP
        FOR month IN SELECT generate_series(timestamp '2026-12-01', timestamp '2027-12-01', interval '1 month') LOOP
            partition := parent || to_char(month, '_YYYY_MM');
            EXECUTE format('CREATE TABLE %I PARTITION OF %I FOR VALUES FROM (%L) TO (%L)', partition, parent,
                rpad(lpad(to_hex((extract(epoch FROM month) * 1000)::bigint), 12, '0'), 32, '0')::uuid,
                rpad(lpad(to_hex((extract(epoch FROM month + interval '1 month') * 1000)::bigint), 12, '0'), 32, '0')::uuid);
            EXECUTE format('REVOKE ALL ON %I FROM PUBLIC, bdrouter_app, bdrouter_ro', partition);
        END LOOP;
        partition := parent || '_default';
        EXECUTE format('CREATE TABLE %I PARTITION OF %I DEFAULT', partition, parent);
        EXECUTE format('REVOKE ALL ON %I FROM PUBLIC, bdrouter_app, bdrouter_ro', partition);
    END LOOP;
END $$;

REVOKE ALL ON inference_requests, usage_records FROM PUBLIC, bdrouter_app, bdrouter_ro;
GRANT SELECT, INSERT, UPDATE, DELETE ON inference_requests TO bdrouter_app;
GRANT SELECT, INSERT ON usage_records TO bdrouter_app;
GRANT SELECT ON inference_requests, usage_records TO bdrouter_ro;
