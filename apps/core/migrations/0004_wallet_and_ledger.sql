-- Customer money: wallets, holds and the double-entry ledger.
-- Design: docs/DATABASE_SCHEMA.md, sections 4.6, 6 and 8. Amounts are integer micro-units.

CREATE TABLE wallets (
    id                           uuid        PRIMARY KEY,
    org_id                       uuid        NOT NULL REFERENCES organizations (id),
    currency                     char(3)     NOT NULL,
    -- No check on balance_micros: an overage may make the balance negative.
    balance_micros               bigint      NOT NULL DEFAULT 0,
    reserved_micros              bigint      NOT NULL DEFAULT 0 CHECK (reserved_micros >= 0),
    non_refundable_micros        bigint      NOT NULL DEFAULT 0 CHECK (non_refundable_micros >= 0),
    status                       text        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'frozen', 'closed')),
    low_balance_threshold_micros bigint,
    created_at                   timestamptz NOT NULL DEFAULT now(),
    updated_at                   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (org_id, currency),
    UNIQUE (id, currency) -- target of the foreign key that keeps account and wallet currency equal
) WITH (fillfactor = 70); -- the hottest rows of the system: leave room for in-page updates

-- One hold per admitted request, in the currency of its wallet. Not partitioned, so that
-- UNIQUE (request_id) is global: this row is the single settlement gate (ADR-17).
-- The trigger that guards the status transitions arrives with their other writers in Phase 2.
CREATE TABLE wallet_reservations (
    id                     uuid        PRIMARY KEY,
    wallet_id              uuid        NOT NULL REFERENCES wallets (id),
    request_id             uuid        NOT NULL UNIQUE, -- inference_requests.id; logical reference
    original_amount_micros bigint      NOT NULL,
    amount_micros          bigint      NOT NULL,
    status                 text        NOT NULL DEFAULT 'held'
                                       CHECK (status IN ('held', 'captured', 'released', 'expired')),
    captured_micros        bigint      CHECK (captured_micros >= 0),
    closed_by              text        CHECK (closed_by IN ('inline', 'worker', 'sweeper', 'staff')),
    price_snapshot         jsonb       NOT NULL,
    lease_owner            text,
    lease_until            timestamptz,
    expires_at             timestamptz NOT NULL,
    created_at             timestamptz NOT NULL DEFAULT now(),
    closed_at              timestamptz,
    CONSTRAINT wallet_reservations_amount_check
        CHECK (amount_micros >= 0 AND amount_micros <= original_amount_micros),
    CONSTRAINT wallet_reservations_closed_at_check CHECK ((status = 'held') = (closed_at IS NULL)),
    CONSTRAINT wallet_reservations_closer_check CHECK ((status = 'held') = (closed_by IS NULL)),
    CONSTRAINT wallet_reservations_captured_check CHECK (status <> 'captured' OR captured_micros IS NOT NULL)
);

CREATE TABLE ledger_accounts (
    id          uuid        PRIMARY KEY,
    kind        text        NOT NULL CHECK (kind IN (
                                'customer_wallet', 'gateway_clearing', 'bank_settlement', 'payment_fee_expense',
                                'tax_payable', 'revenue_usage', 'revenue_byok_fee', 'promo_expense', 'refund_payable',
                                'chargeback_loss', 'bad_debt_expense', 'adjustment', 'rounding')),
    wallet_id   uuid,
    ref         text,
    currency    char(3)     NOT NULL,
    normal_side text        NOT NULL CHECK (normal_side IN ('debit', 'credit')),
    created_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE NULLS NOT DISTINCT (kind, wallet_id, ref, currency),
    UNIQUE (id, currency), -- target of the foreign key that keeps entry and account currency equal
    FOREIGN KEY (wallet_id, currency) REFERENCES wallets (id, currency),
    CONSTRAINT ledger_accounts_wallet_check CHECK ((kind = 'customer_wallet') = (wallet_id IS NOT NULL)),
    CONSTRAINT ledger_accounts_clearing_check CHECK (kind <> 'gateway_clearing' OR ref IS NOT NULL)
);

CREATE TABLE ledger_transactions (
    id                      uuid        PRIMARY KEY,
    type                    text        NOT NULL CHECK (type IN (
                                            'usage_capture', 'topup', 'payout', 'refund', 'refund_payout', 'chargeback',
                                            'adjustment', 'goodwill_credit', 'writeoff', 'reversal')),
    idempotency_key         text        NOT NULL UNIQUE,
    org_id                  uuid        REFERENCES organizations (id),
    reference_type          text        NOT NULL,
    reference_id            uuid,
    reverses_transaction_id uuid        REFERENCES ledger_transactions (id),
    description             text,
    created_by              uuid        REFERENCES staff_users (id),
    approval_request_id     uuid        REFERENCES approval_requests (id),
    posted_at               timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT ledger_transactions_reversal_check
        CHECK ((type = 'reversal') = (reverses_transaction_id IS NOT NULL)),
    CONSTRAINT ledger_transactions_approval_check
        CHECK (type NOT IN ('adjustment', 'goodwill_credit', 'refund', 'writeoff') OR approval_request_id IS NOT NULL)
);

-- A transaction can be reversed at most once.
CREATE UNIQUE INDEX ledger_transactions_reverses_transaction_id_key
    ON ledger_transactions (reverses_transaction_id) WHERE reverses_transaction_id IS NOT NULL;

CREATE TABLE ledger_entries (
    id                          uuid        PRIMARY KEY,
    transaction_id              uuid        NOT NULL REFERENCES ledger_transactions (id),
    account_id                  uuid        NOT NULL,
    direction                   text        NOT NULL CHECK (direction IN ('debit', 'credit')),
    amount_micros               bigint      NOT NULL CHECK (amount_micros > 0),
    currency                    char(3)     NOT NULL,
    wallet_balance_after_micros bigint, -- on customer_wallet entries only
    created_at                  timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (account_id, currency) REFERENCES ledger_accounts (id, currency)
);

CREATE INDEX ON ledger_entries (transaction_id); -- used by the balance check below

-- Invariant I1. Runs at commit, for the header and for each of its entries, so that a
-- header without entries is refused as well.
CREATE FUNCTION check_ledger_balance() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    checked uuid;
BEGIN
    IF TG_TABLE_NAME = 'ledger_transactions' THEN
        checked := NEW.id;
    ELSE
        checked := NEW.transaction_id;
    END IF;
    IF NOT EXISTS (SELECT FROM public.ledger_entries WHERE transaction_id = checked) THEN
        RAISE EXCEPTION 'ledger transaction % has no entries', checked USING ERRCODE = 'check_violation';
    END IF;
    IF EXISTS (
        SELECT FROM public.ledger_entries
         WHERE transaction_id = checked
         GROUP BY currency
        HAVING sum(CASE direction WHEN 'debit' THEN amount_micros ELSE -amount_micros END) <> 0
    ) THEN
        RAISE EXCEPTION 'ledger transaction % is not balanced', checked USING ERRCODE = 'check_violation';
    END IF;
    RETURN NULL;
END $$;

CREATE CONSTRAINT TRIGGER balanced AFTER INSERT ON ledger_transactions
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION check_ledger_balance();
CREATE CONSTRAINT TRIGGER balanced AFTER INSERT ON ledger_entries
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION check_ledger_balance();

-- The ledger is append-only for every role, the owner included.
CREATE FUNCTION reject_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append-only: % is not allowed', TG_TABLE_NAME, TG_OP USING ERRCODE = 'restrict_violation';
END $$;

CREATE TRIGGER append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON ledger_transactions
    FOR EACH STATEMENT EXECUTE FUNCTION reject_change();
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON ledger_entries
    FOR EACH STATEMENT EXECUTE FUNCTION reject_change();

REVOKE ALL ON wallets, wallet_reservations, ledger_accounts, ledger_transactions, ledger_entries
    FROM PUBLIC, bdrouter_app, bdrouter_ro;
GRANT SELECT, INSERT, UPDATE, DELETE ON wallets, ledger_accounts TO bdrouter_app;
GRANT SELECT, INSERT, UPDATE ON wallet_reservations TO bdrouter_app;
GRANT SELECT, INSERT ON ledger_transactions, ledger_entries TO bdrouter_app;
GRANT SELECT ON wallets, wallet_reservations, ledger_accounts, ledger_transactions, ledger_entries TO bdrouter_ro;

-- System accounts of the wallet currency. BDT is the development default; the owner has
-- not confirmed it yet (OD-01). A customer_wallet account is created with its wallet.
INSERT INTO ledger_accounts (id, kind, ref, currency, normal_side) VALUES
    ('01a2ce8b-d400-7000-8000-000000000101', 'gateway_clearing', 'manual', 'BDT', 'debit'),
    ('01a2ce8b-d400-7000-8000-000000000102', 'bank_settlement', NULL, 'BDT', 'debit'),
    ('01a2ce8b-d400-7000-8000-000000000103', 'payment_fee_expense', NULL, 'BDT', 'debit'),
    ('01a2ce8b-d400-7000-8000-000000000104', 'tax_payable', NULL, 'BDT', 'credit'),
    ('01a2ce8b-d400-7000-8000-000000000105', 'revenue_usage', NULL, 'BDT', 'credit'),
    ('01a2ce8b-d400-7000-8000-000000000106', 'revenue_byok_fee', NULL, 'BDT', 'credit'),
    ('01a2ce8b-d400-7000-8000-000000000107', 'promo_expense', NULL, 'BDT', 'debit'),
    ('01a2ce8b-d400-7000-8000-000000000108', 'refund_payable', NULL, 'BDT', 'credit'),
    ('01a2ce8b-d400-7000-8000-000000000109', 'chargeback_loss', NULL, 'BDT', 'debit'),
    ('01a2ce8b-d400-7000-8000-00000000010a', 'bad_debt_expense', NULL, 'BDT', 'debit'),
    ('01a2ce8b-d400-7000-8000-00000000010b', 'adjustment', NULL, 'BDT', 'debit'),
    ('01a2ce8b-d400-7000-8000-00000000010c', 'rounding', NULL, 'BDT', 'debit');
