-- The application role could update every column of a wallet and delete the row. Changing
-- org_id moves the money of one organization to another without a trace in the ledger. The
-- role keeps the columns that Core changes; a later function that changes another one, such
-- as the status, comes with a migration that grants it.
REVOKE UPDATE, DELETE ON wallets FROM bdrouter_app;
GRANT UPDATE (balance_micros, reserved_micros, non_refundable_micros, updated_at) ON wallets TO bdrouter_app;
