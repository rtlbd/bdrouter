-- Closes further gaps that docs/DATABASE_SCHEMA.md section 10.3 lists.

-- 1. An entry of a customer's wallet carries the balance after it, and no other entry does
-- (section 4.6). Reconciliation compares this value with the wallet (invariant I2). The
-- account is another table, so a CHECK cannot see it. A missing account is left to the
-- foreign key.
CREATE FUNCTION check_wallet_balance_after() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    of_wallet boolean;
BEGIN
    SELECT kind = 'customer_wallet' INTO of_wallet FROM public.ledger_accounts WHERE id = NEW.account_id;
    IF of_wallet <> (NEW.wallet_balance_after_micros IS NOT NULL) THEN
        RAISE EXCEPTION 'ledger entry %: wallet_balance_after_micros belongs on entries of a customer wallet, and only there', NEW.id
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER wallet_balance_after BEFORE INSERT ON ledger_entries
    FOR EACH ROW EXECUTE FUNCTION check_wallet_balance_after();

-- 2. Currencies have one spelling everywhere, and a list price is not negative.
ALTER TABLE usage_records
    ADD CONSTRAINT usage_records_currency_check CHECK (currency ~ '^[A-Z]{3}$'),
    ADD CONSTRAINT usage_records_list_price_check CHECK (list_price_usd >= 0);
ALTER TABLE fx_rates ADD CONSTRAINT fx_rates_currency_check
    CHECK (base_currency ~ '^[A-Z]{3}$' AND quote_currency ~ '^[A-Z]{3}$');
ALTER TABLE approval_requests ADD CONSTRAINT approval_requests_currency_check CHECK (currency ~ '^[A-Z]{3}$');

-- 3. Reconciliation: the entries of an account from a checkpoint on, and the usage record of
-- a ledger transaction (invariant I7).
CREATE INDEX ledger_entries_account_id_id_idx ON ledger_entries (account_id, id);
CREATE INDEX usage_records_ledger_transaction_id_idx ON usage_records (ledger_transaction_id)
    WHERE ledger_transaction_id IS NOT NULL;
