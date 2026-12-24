-- Closes the gaps of migrations 0003 to 0005 that docs/DATABASE_SCHEMA.md section 10.3
-- lists: rules of the design that the database did not enforce yet.

-- 1. Nothing is ever added to a committed ledger transaction (section 4.6).
--
-- The header keeps the id of the database transaction that wrote it. That is the id of
-- the top-level transaction, so savepoints make no difference. Headers from before this
-- migration get 0, which is no transaction's id: they are closed.
ALTER TABLE ledger_transactions ADD COLUMN created_xid xid8 NOT NULL DEFAULT '0';
ALTER TABLE ledger_transactions ALTER COLUMN created_xid DROP DEFAULT;

CREATE FUNCTION set_created_xid() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.created_xid := pg_current_xact_id(); -- whatever the statement says
    RETURN NEW;
END $$;

CREATE FUNCTION require_own_ledger_transaction() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (
        SELECT FROM public.ledger_transactions
         WHERE id = NEW.transaction_id AND created_xid = pg_current_xact_id()
    ) THEN
        RAISE EXCEPTION 'ledger transaction % is missing or was written by another database transaction', NEW.transaction_id
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER set_created_xid BEFORE INSERT ON ledger_transactions
    FOR EACH ROW EXECUTE FUNCTION set_created_xid();
CREATE TRIGGER own_transaction BEFORE INSERT ON ledger_entries
    FOR EACH ROW EXECUTE FUNCTION require_own_ledger_transaction();

-- 2. An account gives posted entries their meaning, so it is append-only like them.
REVOKE UPDATE, DELETE ON ledger_accounts FROM bdrouter_app;
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON ledger_accounts
    FOR EACH STATEMENT EXECUTE FUNCTION reject_change();

-- 3. The chart of accounts of section 4.6. Only payment providers need several accounts of
-- one kind. Without a ref, the unique key (kind, wallet_id, ref, currency) of migration
-- 0004 allows one customer_wallet account per wallet, whose currency is fixed. That key
-- compares text, so currencies and provider codes have one spelling only.
ALTER TABLE wallets ADD CONSTRAINT wallets_currency_check CHECK (currency ~ '^[A-Z]{3}$');
ALTER TABLE ledger_accounts
    ADD CONSTRAINT ledger_accounts_currency_check CHECK (currency ~ '^[A-Z]{3}$'),
    ADD CONSTRAINT ledger_accounts_ref_check
        CHECK (ref IS NULL OR (kind = 'gateway_clearing' AND ref ~ '^[a-z0-9][a-z0-9_-]*$')),
    ADD CONSTRAINT ledger_accounts_normal_side_kind_check CHECK (
        (normal_side = 'credit') = (kind IN ('customer_wallet', 'tax_payable', 'revenue_usage', 'revenue_byok_fee',
                                             'refund_payable')));

-- 4. Invariant I9: a posting that names an approval request needs an approved one of the
-- right kind. Which types must name one is a check of migration 0004. The other types that
-- can be initiated by staff cannot be told from postings of the system here; Core and
-- reconciliation cover them. Runs at commit, when the decision is final.
CREATE FUNCTION check_ledger_approval() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    required text := CASE NEW.type
        WHEN 'topup' THEN 'manual_topup'
        WHEN 'goodwill_credit' THEN 'goodwill_credit'
        WHEN 'refund' THEN 'refund'
        WHEN 'refund_payout' THEN 'refund' -- the approval of the refund that is paid out
        WHEN 'adjustment' THEN 'wallet_adjustment'
        WHEN 'writeoff' THEN 'wallet_adjustment'
        WHEN 'reversal' THEN 'wallet_adjustment'
        WHEN 'chargeback' THEN 'wallet_adjustment'
    END; -- null for a type that no approval covers, which no request matches
BEGIN
    IF NOT EXISTS (
        SELECT FROM public.approval_requests
         WHERE id = NEW.approval_request_id AND kind = required AND status = 'approved'
    ) THEN
        RAISE EXCEPTION 'ledger transaction % of type % does not refer to an approved request of kind %',
            NEW.id, NEW.type, coalesce(required, '(none is allowed)') USING ERRCODE = 'check_violation';
    END IF;
    RETURN NULL;
END $$;

CREATE CONSTRAINT TRIGGER approved AFTER INSERT ON ledger_transactions
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.approval_request_id IS NOT NULL)
    EXECUTE FUNCTION check_ledger_approval();

-- 5. PostgreSQL sorts NaN above every number, so checks such as x >= 0 accept it. It equals
-- itself, so NOT IN finds it; a null column does not fail the check. Infinity needs no
-- check: numeric(20,10) cannot hold it.
ALTER TABLE provider_price_versions ADD CONSTRAINT provider_price_versions_not_nan_check
    CHECK ('NaN'::numeric NOT IN (input_usd_per_mtok, output_usd_per_mtok, cached_read_usd_per_mtok,
                                  cached_write_usd_per_mtok, per_request_usd));
ALTER TABLE model_price_versions ADD CONSTRAINT model_price_versions_not_nan_check
    CHECK ('NaN'::numeric NOT IN (input_usd_per_mtok, output_usd_per_mtok, cached_read_usd_per_mtok,
                                  cached_write_usd_per_mtok, per_request_usd));
ALTER TABLE fx_rates ADD CONSTRAINT fx_rates_not_nan_check
    CHECK ('NaN'::numeric NOT IN (mid_rate, rate));
ALTER TABLE usage_records ADD CONSTRAINT usage_records_not_nan_check
    CHECK ('NaN'::numeric NOT IN (provider_cost_usd, absorbed_cost_usd, list_price_usd));
