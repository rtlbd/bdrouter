-- What closes a hold when the process that placed it cannot: the state that deferred
-- settlement, the recovery after a crash, the sweeper and late capture need, and the rules
-- that hold for all of them. Design: docs/BILLING_DESIGN.md, sections 6 and 7.

-- 1. What the serving process leaves behind for the worker.
--
-- An estimate may be charged only after a success without usable usage. The worker cannot
-- find that out later: the gateway's evidence looks the same after a crash of Core. So the
-- permission has to be written by the process that saw the success, and where it is missing
-- (a crash, or a row from before this migration) only provider-reported usage is charged.
ALTER TABLE inference_requests
    -- What the worker may do. Null means the same as provider_usage_only.
    --   estimate_allowed     evidence first, then an estimate, never above the hold
    --   provider_usage_only  provider-reported usage found in evidence, or no charge
    --   manual_review        no capture by itself; the hold ends by its expiry
    ADD COLUMN settle_rule     text CHECK (settle_rule IN ('estimate_allowed', 'provider_usage_only', 'manual_review')),
    -- The outcome that the serving process saw. It becomes the outcome when the request closes.
    ADD COLUMN pending_outcome text CHECK (pending_outcome IN ('success', 'upstream_error', 'gateway_error', 'platform_error',
                                                               'client_cancelled', 'timeout', 'content_filtered')),
    -- Upper bound of the output tokens that Core received: a count, never content.
    ADD COLUMN output_estimate integer CHECK (output_estimate >= 0),
    -- Until when the worker waits for evidence before it settles without it, by the database clock.
    ADD COLUMN evidence_until  timestamptz,

    -- A customer who disconnects ends no upstream call, because every call is drained. That is
    -- why no value stands for it.
    ADD CONSTRAINT inference_requests_termination_cause_check CHECK (termination_cause IN (
        'core_backstop_timeout',   -- the maximum request duration was over
        'core_idle_timeout',       -- a stream was silent for longer than the gateway allows
        'core_shutdown',           -- Core had to stop before the call ended
        'gateway_connection_lost'  -- the answer of the gateway was lost or cannot be read
    )),
    -- A request that its process has not given up carries no rule, so a crash leaves none.
    ADD CONSTRAINT inference_requests_rule_check
        CHECK (settle_rule IS NULL OR status NOT IN ('reserved', 'in_flight')),
    ADD CONSTRAINT inference_requests_estimate_check CHECK (
        settle_rule IS DISTINCT FROM 'estimate_allowed'
        OR (termination_cause IS NULL AND output_estimate IS NOT NULL AND evidence_until IS NOT NULL
            AND coalesce(pending_outcome IN ('success', 'client_cancelled', 'content_filtered'), false)));

-- 2. Holds follow the transitions of ADR-17. The compare-and-set in Core is the gate; this
-- is the second line behind it, for every role.
ALTER TABLE wallet_reservations
    ADD CONSTRAINT wallet_reservations_captured_only_check CHECK (status = 'captured' OR captured_micros IS NULL),
    -- Only the sweeper expires a hold, and it does nothing else.
    ADD CONSTRAINT wallet_reservations_closer_status_check CHECK (
        CASE status
            WHEN 'captured' THEN closed_by IN ('inline', 'worker')
            WHEN 'released' THEN closed_by IN ('inline', 'worker', 'staff')
            WHEN 'expired'  THEN closed_by = 'sweeper'
            ELSE true
        END);

CREATE FUNCTION check_reservation_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.id, NEW.wallet_id, NEW.request_id, NEW.original_amount_micros, NEW.price_snapshot, NEW.created_at)
       IS DISTINCT FROM
       (OLD.id, OLD.wallet_id, OLD.request_id, OLD.original_amount_micros, OLD.price_snapshot, OLD.created_at) THEN
        RAISE EXCEPTION 'reservation %: only its state may change', OLD.id USING ERRCODE = 'restrict_violation';
    END IF;
    IF NEW.status = OLD.status THEN
        IF OLD.status <> 'held' AND NEW IS DISTINCT FROM OLD THEN
            RAISE EXCEPTION 'reservation % is closed', OLD.id USING ERRCODE = 'restrict_violation';
        END IF;
        IF NEW.amount_micros > OLD.amount_micros THEN
            RAISE EXCEPTION 'reservation %: a hold may only shrink', OLD.id USING ERRCODE = 'restrict_violation';
        END IF;
        RETURN NULL;
    END IF;
    IF (OLD.status, NEW.status) NOT IN (('held', 'captured'), ('held', 'released'), ('held', 'expired'),
                                        ('expired', 'captured')) THEN
        RAISE EXCEPTION 'reservation %: % to % is not allowed', OLD.id, OLD.status, NEW.status
            USING ERRCODE = 'restrict_violation';
    END IF;
    -- The wallet gets back the amount of the row. Changing it in the same step hides one of the two.
    IF NEW.amount_micros <> OLD.amount_micros THEN
        RAISE EXCEPTION 'reservation %: closing a hold must not change its amount', OLD.id
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF OLD.status = 'expired' AND NEW.closed_by <> 'worker' THEN
        RAISE EXCEPTION 'reservation %: only the worker captures an expired hold', OLD.id
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NULL;
END $$;

-- After the update, so that the checks of the table report what they cover.
CREATE TRIGGER transition AFTER UPDATE ON wallet_reservations
    FOR EACH ROW EXECUTE FUNCTION check_reservation_change();

-- 3. The queries of the worker, the sweeper and reconciliation.
CREATE INDEX wallet_reservations_lease_until_idx ON wallet_reservations (lease_until) WHERE status = 'held';
CREATE INDEX wallet_reservations_expires_at_idx ON wallet_reservations (expires_at) WHERE status = 'held';
CREATE INDEX wallet_reservations_wallet_id_idx ON wallet_reservations (wallet_id) WHERE status = 'held';
-- Parked requests, and released ones whose hold expired and whose evidence may still arrive.
-- Closing a request clears settle_after when nothing is left to look for.
CREATE INDEX inference_requests_settle_after_idx ON inference_requests (settle_after)
    WHERE status IN ('settling', 'released') AND settle_after IS NOT NULL;
CREATE INDEX inference_requests_open_idx ON inference_requests (id) WHERE status IN ('reserved', 'in_flight');

-- 4. The application role keeps the columns that Core changes (as 0007 does for wallets). A
-- request or a hold can no longer move to another organization, wallet or price. No function
-- of Core shrinks a hold; one that does comes with a migration that grants amount_micros.
REVOKE UPDATE ON wallet_reservations FROM bdrouter_app;
GRANT UPDATE (status, captured_micros, closed_by, closed_at, lease_owner, lease_until)
    ON wallet_reservations TO bdrouter_app;
REVOKE UPDATE, DELETE ON inference_requests FROM bdrouter_app;
GRANT UPDATE (status, outcome, termination_cause, settle_rule, pending_outcome, output_estimate, evidence_until,
              settle_after, settle_attempts, served_provider, served_model, upstream_status, upstream_retries,
              fault_domain, http_status, error_type, error_code, first_byte_at, ttfb_ms, completed_at, duration_ms)
    ON inference_requests TO bdrouter_app;
