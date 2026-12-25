-- Events for work after a commit, and the records of reconciliation.
-- Design: docs/DATABASE_SCHEMA.md, sections 4.6 and 4.9.

-- Written inside the transaction that causes the event. Delivered at least once.
CREATE TABLE outbox_events (
    id           uuid        PRIMARY KEY,
    topic        text        NOT NULL CHECK (topic IN ('request_settled', 'request_released')),
    payload      jsonb       NOT NULL CHECK (jsonb_typeof(payload) = 'object'), -- identifiers only
    created_at   timestamptz NOT NULL DEFAULT now(),
    available_at timestamptz NOT NULL DEFAULT now(),
    attempts     integer     NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    processed_at timestamptz
);
CREATE INDEX outbox_events_available_at_id_idx ON outbox_events (available_at, id) WHERE processed_at IS NULL;

CREATE TABLE reconciliation_runs (
    id           uuid        PRIMARY KEY,
    kind         text        NOT NULL CHECK (kind IN ('ledger_integrity', 'request_settlement', 'gateway_evidence',
                                                      'margin', 'provider_invoice', 'payments')),
    window_start timestamptz NOT NULL,
    window_end   timestamptz NOT NULL,
    status       text        NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'succeeded', 'failed')),
    summary      jsonb       CHECK (jsonb_typeof(summary) = 'object'),
    started_at   timestamptz NOT NULL DEFAULT now(),
    finished_at  timestamptz,
    CONSTRAINT reconciliation_runs_window_check CHECK (window_end > window_start),
    CONSTRAINT reconciliation_runs_finished_check CHECK ((status = 'running') = (finished_at IS NULL))
);
CREATE INDEX reconciliation_runs_kind_window_start_idx ON reconciliation_runs (kind, window_start DESC);

-- One discrepancy, or one fact worth a human look. Without a run when settlement raised it.
CREATE TABLE reconciliation_items (
    id                               uuid        PRIMARY KEY,
    run_id                           uuid        REFERENCES reconciliation_runs (id),
    code                             text        NOT NULL CHECK (code ~ '^[a-z][a-z0-9_]*$'), -- what was found
    subject_type                     text        NOT NULL CHECK (subject_type IN (
                                                     'inference_request', 'wallet', 'ledger_transaction',
                                                     'ledger_account', 'gateway')),
    subject_id                       text        NOT NULL,
    expected                         jsonb,
    observed                         jsonb,
    delta_micros                     bigint,
    currency                         char(3)     CHECK (currency ~ '^[A-Z]{3}$'),
    severity                         text        NOT NULL CHECK (severity IN ('info', 'warning', 'critical')),
    status                           text        NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'resolved', 'ignored')),
    resolution_ledger_transaction_id uuid        REFERENCES ledger_transactions (id),
    resolved_by                      uuid        REFERENCES staff_users (id),
    created_at                       timestamptz NOT NULL DEFAULT now(),
    resolved_at                      timestamptz,
    CONSTRAINT reconciliation_items_delta_currency_check CHECK ((delta_micros IS NULL) = (currency IS NULL)),
    CONSTRAINT reconciliation_items_resolved_check CHECK ((status = 'open') = (resolved_at IS NULL)),
    CONSTRAINT reconciliation_items_resolution_check
        CHECK (status <> 'open' OR (resolved_by IS NULL AND resolution_ledger_transaction_id IS NULL))
);
-- A finding that several runs see stays one open item.
CREATE UNIQUE INDEX reconciliation_items_open_key ON reconciliation_items (code, subject_type, subject_id)
    WHERE status = 'open';
CREATE INDEX reconciliation_items_run_id_idx ON reconciliation_items (run_id);
CREATE INDEX reconciliation_items_severity_created_at_idx ON reconciliation_items (severity, created_at)
    WHERE status = 'open';
CREATE INDEX reconciliation_items_subject_idx ON reconciliation_items (subject_type, subject_id);

-- The net balance of an account, on its normal side, over all entries up to and including
-- as_of_entry_id. Entry ids are made before their transaction commits, so a checkpoint must
-- end at an entry that is older than the longest posting transaction.
CREATE TABLE ledger_balance_checkpoints (
    account_id     uuid        NOT NULL,
    as_of_entry_id uuid        NOT NULL REFERENCES ledger_entries (id),
    balance_micros bigint      NOT NULL,
    currency       char(3)     NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (account_id, as_of_entry_id),
    FOREIGN KEY (account_id, currency) REFERENCES ledger_accounts (id, currency)
);

REVOKE ALL ON outbox_events, reconciliation_runs, reconciliation_items, ledger_balance_checkpoints
    FROM PUBLIC, bdrouter_app, bdrouter_ro;
-- Delivered events are deleted after some days.
GRANT SELECT, INSERT, DELETE, UPDATE (available_at, attempts, processed_at) ON outbox_events TO bdrouter_app;
GRANT SELECT, INSERT, UPDATE (status, summary, finished_at) ON reconciliation_runs TO bdrouter_app;
-- Resolving an item is a function of the Admin API, which comes with the migration that grants it.
GRANT SELECT, INSERT ON reconciliation_items, ledger_balance_checkpoints TO bdrouter_app;
GRANT SELECT ON outbox_events, reconciliation_runs, reconciliation_items, ledger_balance_checkpoints TO bdrouter_ro;
