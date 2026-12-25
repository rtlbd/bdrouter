# BDRouter — Database Schema

| | |
|---|---|
| **Status** | Draft for owner review |
| **Phase** | 0 (architecture planning). The parts that Phases 1 to 4 need are built (section 10.3); nothing is deployed |
| **Date** | 2026-12-20; notes of Phases 1, 2 and 3 added 2026-12-24, of the database role for staff and of Phase 4 2026-12-25 |
| **Related** | [PRD](./PRD.md) · [Architecture](./ARCHITECTURE.md) · [API specification](./API_SPECIFICATION.md) · [Billing design](./BILLING_DESIGN.md) · [Security](./SECURITY.md) · [Development roadmap](./DEVELOPMENT_ROADMAP.md) |

## Purpose and scope

This document is the home of the PostgreSQL design of BDRouter: the two databases and six roles, every table
of the database `bdrouter` with its columns, keys, constraints and recommended indexes, the partitioning
strategy, the data invariants and how each one is enforced, the handful of SQL statements on which the safety
of customer money depends, the append-only and audit rules, data retention, and the migration policy. It is a
design document, and every SQL fragment shown is an illustration of a design, not code to be run. Phases 1 to
3 wrote migrations `0001` to `0016`, for a subset of the tables. The step after them wrote `0017`, which separates
the rights of customers and staff. Phase 4 wrote `0018` and `0019`, which bring the rules of the catalog, a role for the
background jobs, and prices and settings that staff change (section 10.3). Where a migration settled a point,
the section concerned says so and names the file. A table that section 10.3 does not list is planned and does not
exist. No database exists outside development and tests.

Topics that belong to other documents are summarised in two or three sentences and linked. The component
design, the request lifecycle and the list of architecture decisions are in
[ARCHITECTURE.md](./ARCHITECTURE.md). Pricing formulas, the charging policy, ledger postings and
reconciliation are in [BILLING_DESIGN.md](./BILLING_DESIGN.md). Endpoint contracts are in
[API_SPECIFICATION.md](./API_SPECIFICATION.md). Threats, secrets and the privacy schedule are in
[SECURITY.md](./SECURITY.md). The list of owner decisions is in [PRD.md](./PRD.md), and phase ordering is in
[DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md).

### How to read this document

Terms used throughout:

| Term | Meaning |
|---|---|
| Core | BDRouter Core, the Go backend. One binary, `bdrouter`, with the subcommands `edge` (public inference ingress), `api` (customer management API), `admin` (staff API), `worker` (background jobs), `migrate` (schema migrations), `staff` (operator command line) and `serve` (everything in one process, for development). |
| Bifrost | Bifrost OSS, the open-source AI gateway that Core calls over private HTTP to reach AI providers. In this document it is also called "the gateway". |
| Hold, reservation | An amount of a customer's wallet set aside before a request is sent to a provider, so that the request can always be paid for. A hold is not a ledger entry. |
| Capture | Turning a hold into a real charge once the usage of the request is known. |
| Micros | Integer millionths of a currency unit. 1 BDT = 1,000,000 micros. |
| Evidence | The record Bifrost keeps of a request in its own log store, which Core reads through Bifrost's HTTP API when it could not learn the usage directly. |
| First release | The same as "v1" in the sibling documents: the scope of Phases 1 to 6, hardened in Phase 9 ([DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md)). Phase 7 (payment gateway) and Phase 8 (BYOK) are increments that depend on owner decisions OD-04 and OD-08. |

Identifiers used throughout:

| Id | Meaning | Home |
|---|---|---|
| ADR-xx | An architecture decision, for example ADR-17 (the reservation row is the single settlement gate). | [ARCHITECTURE.md](./ARCHITECTURE.md) |
| BF-xx | A fact about Bifrost established by reading its source code. Each carries a verification label (below). | [ARCHITECTURE.md](./ARCHITECTURE.md) |
| CT-xx | A contract test that must pass against the pinned Bifrost image before implementation relies on a Bifrost behaviour. | [ARCHITECTURE.md](./ARCHITECTURE.md) |
| OD-xx | A decision that only the owner can take. This document never resolves one by assumption. | [PRD.md](./PRD.md) |
| I1 … I9 | Data invariants of the `bdrouter` database. | Section 6 of this document |
| R1 … R6 | Reconciliation levels: scheduled jobs that compare two records of the same fact. R3b is the part of R3 that looks for gateway log rows with no matching Core request. | [BILLING_DESIGN.md](./BILLING_DESIGN.md) |

Verification labels on statements about Bifrost. "Verified" always means *read in source*, never *executed*:
nothing was built or run during Phase 0. The pinned release is Bifrost v2.9.2; the `main` branch is a different,
unreleased tree. A statement that was later confirmed or contradicted by running the pinned image keeps its
label and gains a note that names the observation. The pinned image is `maximhq/bifrost:v2.9.2`, digest
`sha256:1d0a243bf1d1c3e52c4673e0b8a0fca937774c3172e46023d1b5865cde76352e`. A note that names a contract test (CT-xx)
records its result against that digest on 2026-12-24. A test with one deviation counts as a fail; its disposition
says what the deviation means for the design, and is a proposal to the owner unless the roadmap had fixed it in
advance.

| Label | Meaning |
|---|---|
| Verified (tag) | Read in the source of release tag v2.9.2. |
| Verified (main; identifier present at tag) | Read on `main`; the relevant identifier was found at the release tag. |
| Verified (main) | Read on `main` only; not compared with the release tag. |
| Docs-only | Stated in Bifrost's documentation; not confirmed in source. |
| Unverified | Not confirmed. |
| Enterprise-only | Exists only in the closed Bifrost Enterprise product; not available to BDRouter. |
| Not supported | Confirmed absent in Bifrost OSS. |

What is fixed and what is proposed. The table names, column names, enumerated values and the constraints
tagged **fixed** are used identically by [ARCHITECTURE.md](./ARCHITECTURE.md),
[BILLING_DESIGN.md](./BILLING_DESIGN.md), [API_SPECIFICATION.md](./API_SPECIFICATION.md) and
[SECURITY.md](./SECURITY.md), so changing one needs a coordinated edit of those documents. What those
documents have in common with this one is called the *shared design* below. Column types, nullability,
defaults, the constraints tagged **proposed**, and every index are proposals of this document alone; they are
finalised when the corresponding migration is written and reviewed. In this document **fixed** means fixed
by this design, pending owner review; it never means approved. **Proposed** means a proposal of this document
alone. Nothing in either class is approved until the owner has reviewed it and said so.

## Contents

1. [Principles and conventions](#1-principles-and-conventions)
2. [Databases and roles](#2-databases-and-roles)
3. [Entity overview](#3-entity-overview)
4. [Tables by domain](#4-tables-by-domain)
   - [4.1 Identity (customers)](#41-identity-customers)
   - [4.2 Staff](#42-staff)
   - [4.3 API keys](#43-api-keys)
   - [4.4 Catalog](#44-catalog)
   - [4.5 Pricing](#45-pricing)
   - [4.6 Wallet and ledger](#46-wallet-and-ledger)
   - [4.7 Requests and usage](#47-requests-and-usage)
   - [4.8 Payments](#48-payments)
   - [4.9 Operations](#49-operations)
5. [Partitioning strategy](#5-partitioning-strategy)
6. [Invariants I1 to I9 and their enforcement](#6-invariants-i1-to-i9-and-their-enforcement)
7. [Concurrency-critical statements](#7-concurrency-critical-statements)
8. [Immutability and audit](#8-immutability-and-audit)
9. [Data retention and archival](#9-data-retention-and-archival)
10. [Migration policy](#10-migration-policy)
11. [Tables planned for later phases](#11-tables-planned-for-later-phases)
12. [The bifrost database](#12-the-bifrost-database)
13. [Sizing notes](#13-sizing-notes)
14. [Open questions and owner decisions](#14-open-questions-and-owner-decisions)

---

## 1. Principles and conventions

### 1.1 Design principles

The schema follows from a small number of architecture decisions. Each is stated in full in
[ARCHITECTURE.md](./ARCHITECTURE.md); the list below names only what they mean for the database.

| Decision | Consequence for the schema |
|---|---|
| ADR-05 (Core is the only financial source of truth) | Wallets, holds, prices, exchange rates, the ledger and usage records all live in database `bdrouter`. Nothing financial is read from Bifrost's database. |
| ADR-09 (holds are not ledger entries) | A hold is a row in `wallet_reservations` plus a counter on the wallet (`wallets.reserved_micros`). The ledger records only money that has actually moved: captures, top-ups, refunds, credits and adjustments. |
| ADR-10 (money is integer micro-units) | Wallet and ledger amounts are `bigint` micros. Prices and provider costs are exact decimals. No binary floating-point type (`real`, `double precision`) appears anywhere in the schema. |
| ADR-11 (wallet currency is BDT, recommended; owner decision OD-01) | The schema is currency-agnostic: every amount carries its currency, in the same row or in a parent row. Model prices are stored in USD and converted with a versioned exchange-rate row. |
| ADR-17 (the reservation row is the single settlement gate) | Every close of a hold is one compare-and-set `UPDATE` on `wallet_reservations`. Only the transaction that wins that row may touch the wallet and the ledger (section 7). |
| ADR-18 (Valkey is never trusted for money, identity or amounts) | Everything that must survive a cache loss is in PostgreSQL. No table depends on Valkey for its correctness. |
| ADR-19 (one PostgreSQL server, two databases, separate roles) | Database `bdrouter` is owned and migrated by Core; database `bifrost` is owned and migrated by Bifrost. There are no grants between them (section 2). The database clock is the authority for every expiry and effective-date decision. |
| ADR-25 (no prompt or response content is persisted) | No table has a column for prompts, completions, embeddings input or tool arguments. Only metadata and token counts are stored. |
| ADR-28 (organizations own everything billable) | Wallets, API keys, requests and usage carry `org_id`. The first release ships personal organizations only; the membership table already exists so that team organizations can be added without migrating data. |
| ADR-31 (staff identity is separate from customer identity) | Staff have their own tables (`staff_users`, `staff_sessions`); a staff user is never a row in `users`. |

### 1.2 Conventions

| Topic | Convention |
|---|---|
| Server | PostgreSQL 16 or newer. The floor comes from Bifrost, whose PostgreSQL log store refuses to start on an older server (BF-54; Verified (main)), and from features this schema uses (`UNIQUE NULLS NOT DISTINCT` needs PostgreSQL 15). |
| Database and schema | Database `bdrouter`, schema `public`, encoding UTF-8, server time zone UTC. One table is outside `public`: the record of applied migrations, `migration.history` (section 10). |
| Primary keys | `id uuid`, a UUIDv7 generated by Core. A UUIDv7 starts with a 48-bit millisecond timestamp, so ids sort by creation time, B-tree inserts stay local, and month boundaries can be expressed as id ranges (section 5). Tables with a natural or composite key say so explicitly. |
| Time | `timestamptz`, stored in UTC. Every financially relevant timestamp (`expires_at`, `lease_until`, `posted_at`, `effective_from`, `effective_to`, `closed_at`) is assigned from the database clock, `now()`, inside the transaction that writes it. Application clocks are used only inside the UUIDv7 and for metrics. |
| `created_at`, `updated_at` | `created_at` defaults to `now()`. `updated_at` is set to `now()` by the statement that changes the row. |
| Money | `*_micros bigint` with a `currency char(3)` column (ISO 4217 code) in the same row, or in a parent row when stated. |
| Prices | `numeric(20,10)`, named `*_usd_per_mtok`: US dollars per 1,000,000 tokens. Provider cost is `numeric(20,10)` in USD. Exchange rates are `numeric(20,10)`. Basis points are `integer`, named `*_bps` (10,000 bps = 100 %). |
| Enumerations | `text` plus a `CHECK` constraint, never a PostgreSQL `ENUM` type. Adding or removing a value is then an ordinary forward migration that replaces the constraint. |
| Extensions | `citext` (case-insensitive e-mail columns) and `btree_gist` (exclusion constraints that combine equality with range overlap). Both are trusted extensions, so the owning role can create them without superuser rights. |
| `jsonb` | Allowed only for the columns listed in 1.3. A `jsonb` column never holds secrets, tokens, prompts or raw payment credentials, and is never the only place a value needed by a constraint or a hot query lives. |
| Hashes and ciphertext | `bytea`. Password hashes are the exception: argon2id produces a self-describing text string. |
| Network addresses | `inet` for one address, `cidr[]` for allow-lists. IP addresses are personal data (section 9). |
| Foreign keys | Declared with the default `NO ACTION`. No `ON DELETE CASCADE` anywhere: business rows are closed by a status change, not deleted. Foreign keys that would point *into* a partitioned table are deliberately not declared (section 5.5). |
| Nullability | The shared design marks only some columns as nullable. Where it is silent, this document derives nullability from the lifecycle of the row and states it in the column table. |
| Naming | Tables are plural `snake_case`. Constraint and index names follow PostgreSQL's defaults (`<table>_pkey`, `<table>_<columns>_key`, `<table>_<columns>_idx`, `<table>_<column>_check`, `<table>_<column>_fkey`). |

### 1.3 Rules for jsonb columns

| Column | Holds | Must never hold |
|---|---|---|
| `approval_requests.payload` | The exact change being approved (identifiers, old and new values, amounts; for kind `wallet_adjustment` the ledger type of the posting; for a credit, an explicit refundable mark when one is intended). | Secrets, credentials. |
| `gateway_observations.detail` | A number of lost records (`dropped_logs`) and the names of settings that differ (`differences`). The database checks both forms (section 4.9). | A value of a setting, text of the gateway. |
| `provider_models.capabilities` | What the model can do, by the ten names listed in section 4.4. Migration `0018` refuses any other name. | Anything else. |
| `wallet_reservations.price_snapshot` | Price version ids, the exchange-rate id, the inputs of the estimate, the output cap. | Request content. |
| `usage_records.estimation_detail` | How an estimated usage figure was produced: `method` (`gateway_tokenizer` or `core_upper_bound`), `fields` (the names of the counts that are estimated) and `uncapped_charge_micros` (the price before the limit of the hold). | Request or response text. |
| `payment_intents.metadata` | Non-sensitive context of a top-up (for a manual claim: a reference to the supporting evidence). | Card numbers, wallet PINs, gateway tokens. |
| `payment_events.payload` | A minimised copy of a payment notification. | Card or mobile-wallet credentials. |
| `audit_logs.before`, `audit_logs.after` | The changed fields of the target row, as a JSON object. Core refuses to write an entry with a field whose name looks like a secret (section 8.4). | Password hashes, key hashes, token hashes, encrypted secrets, ciphertext. |
| `security_events.detail` | Context of a security event (counts, key prefix, reason). | Submitted passwords, full API keys, session tokens. |
| `idempotency_keys.response_body` | A stored response, only for endpoints on an explicit non-secret allow-list. | Any response that contains a secret (API key creation and rotation, TOTP enrolment, recovery-code generation, later bring-your-own-key creation). |
| `outbox_events.payload` | Identifiers only; today `{"request_id": "<uuid>"}` for both topics. | Amounts, content, secrets. |
| `reconciliation_runs.summary`, `reconciliation_items.expected`, `reconciliation_items.observed` | Counts, token figures, amounts, costs, times, states and identifiers. | Request content, secrets. |
| `system_settings.value` | One configuration value: a boolean for two of the ten keys, a whole number for the others (section 4.9). | Secrets of any kind. |

---

## 2. Databases and roles

### 2.1 Two databases on one server

| Database | Owner role | Migrated by | Holds |
|---|---|---|---|
| `bdrouter` | `bdrouter_owner` | Core, with `bdrouter migrate` | Everything described in sections 3 to 11. |
| `bifrost` | `bifrost` | Bifrost itself, at start-up | Bifrost's configuration store and log store (section 12). |

Two databases are needed, not two schemas. Bifrost runs its own migrations, creates tables with generic,
un-prefixed names, and offers no option to choose a schema (BF-54; Verified (main)). At the release tag
those names include `sessions` and `logs` (table names read in the v2.9.2 source; Verified (tag)); the first
would collide with Core's own `sessions` table. Keeping
Bifrost in its own database also makes the rule of ADR-03 (integration over HTTP only) enforceable by
privileges: Core's roles cannot connect to `bifrost` at all.

Core never reads or writes Bifrost's tables. When Core needs Bifrost's record of a request it asks Bifrost's
HTTP logs API. The reverse also holds: the `bifrost` role cannot connect to `bdrouter`.

```mermaid
flowchart LR
  migrate["bdrouter migrate, development seed"] -->|"role bdrouter_owner"| dbA[("database bdrouter")]
  core["bdrouter edge, api"] -->|"role bdrouter_app"| dbA
  worker["bdrouter worker"] -->|"role bdrouter_worker"| dbA
  staff["bdrouter admin, operator commands"] -->|"role bdrouter_staff"| dbA
  report["reporting and support read access"] -->|"role bdrouter_ro"| dbA
  bifrost["Bifrost"] -->|"role bifrost"| dbB[("database bifrost")]
  worker -.->|"HTTP only, no SQL"| bifrost
```

<a id="22-the-four-roles"></a>
<a id="22-the-five-roles"></a>

### 2.2 The six roles

| Role | Used by | May | May not |
|---|---|---|---|
| `bdrouter_owner` | `bdrouter migrate` and, in development, the seed | Own every object in `bdrouter`; run DDL; create the two extensions; own the trigger and maintenance functions. | Be used by a long-running process. Its credential is not present on the hosts or containers that run `edge`, `api`, `admin` or `worker`. |
| `bdrouter_app` | `bdrouter edge` and `api`; `bdrouter staff rotate-totp-keys` for the secrets of customers | Read and write the tables of customers, API keys, requests and wallets, with `UPDATE` of single columns only (section 8.1); post a `usage_capture` to the ledger; add outbox events, usage records, audit rows and one kind of finding, without reading them; read what staff decide: limits, the catalog, prices, exchange rates, settings; take a provider model out of service with the function `withdraw_output_cap()` (section 2.4). | Read or write the tables of staff, approval requests included; read the audit log, usage records, findings, runs, checkpoints, outbox events, probes or observations of the gateway; change limits, the catalog, prices, exchange rates, settings, or the status of a user or an organization; post another type to the ledger or credit a wallet; write an audit row or a security event of staff; say that a route is fit; read `security_events`. |
| `bdrouter_worker` | `bdrouter worker`; the background jobs of `bdrouter serve` | What `bdrouter_app` may, as a member of it, and what only the jobs need: deliver and delete outbox events; read findings, the audit log and usage records; write reconciliation runs, checkpoints and exported heads; read id, kind and status of approval requests; delete old sessions and e-mail tokens; claim a probe and store what probes, checks and the gateway showed; call the other functions of 2.4 that exist. | Start a route or verify a provider model; change a price or a setting; credit a wallet or post anything but a `usage_capture`; write an audit row or a security event itself; become `bdrouter_app` with `SET ROLE`. |
| `bdrouter_staff` | `bdrouter admin` and the operator commands `bdrouter staff` | Read and write the staff tables, `approval_requests` and `org_limits`; change the status of a user or an organization; end the sessions of a user; read wallets, the ledger, requests, usage and the audit log; write the columns of the catalog that staff edit, request a probe, add and end versions of prices and rates, change the value of a setting (migrations `0018` and `0019`); write audit rows and security events of staff and the system. | Read a password hash, a TOTP secret, or the hash of a token, a code or an API key of a customer; change a balance or a hold; post to the ledger; say that a probe passed; change a slug, a name at the gateway or the target of a route; delete anything in the catalog; make a setting; call a function of 2.4 that works for the jobs. |
| `bdrouter_ro` | Reporting and read-only support access | `SELECT` on the tables and columns needed for reporting. | Write anything. Recommended in addition: no access to secret-bearing columns (2.3). |
| `bifrost` | Bifrost | Own database `bifrost` and everything in it. | Connect to `bdrouter`. |

None of `bdrouter_app`, `bdrouter_worker` and `bdrouter_staff` may run DDL, `TRUNCATE` anything, disable a trigger (they
own no table), read or write `audit_chain`, change or delete a row of an append-only table, delete a wallet, a
reservation, a request, a user, a staff user, an API key or an approval request, or move a wallet, a reservation or a
request to another organization, wallet or currency. None can take the role of another. `bdrouter_worker` is a member of
`bdrouter_app` with `INHERIT TRUE, SET FALSE`: it has those rights without a second list of them, and `bdrouter_app` has
nothing of the worker.

No role is a superuser, and none can create roles or databases. The PostgreSQL bootstrap superuser is used
only by the `postgres-init` step of the development environment, which creates the two databases and the six
roles, gives the one membership and sets the default privileges (`deploy/compose/postgres/init.sql`). The step runs at
every start of that environment, and every statement in it can be repeated. The equivalent step for a real deployment
is defined together with the hosting target, which has not been decided (owner decision OD-11).

The script also does two things for each of the six roles. It resets every setting that a login has stored for its own
later sessions (`ALTER ROLE ... RESET ALL`, also per database). And it limits the connections, so that one login cannot
use up the server: 5 for `bdrouter_owner`, 40 for `bdrouter_app`, 20 for `bdrouter_worker`, 20 for `bdrouter_staff`, 5
for `bdrouter_ro` and 105 for `bifrost`. The development server allows 200 (section 13.4). All are working defaults,
awaiting the owner.

### 2.3 Privilege rules

- `CONNECT` on each database is revoked from `PUBLIC` and granted only to that database's own roles. This is
  what "no cross grants" means in practice. The development bootstrap revokes every privilege of `PUBLIC` on
  both databases, which also removes the right to create temporary tables, and on `postgres` and `template1`.
- Objects are created by `bdrouter_owner`. The default privileges give a new table nothing for `bdrouter_app`,
  `bdrouter_worker` and `bdrouter_staff`, and `SELECT` for `bdrouter_ro`. `EXECUTE` on new functions is revoked from
  `PUBLIC`. A forgotten grant therefore fails visibly and opens nothing. Before migration `0017` the defaults gave
  `bdrouter_app` `SELECT` and `INSERT`; the bootstrap script takes that back.
- Every migration states the complete privileges of the tables and functions it creates, for `bdrouter_app`,
  `bdrouter_worker`, `bdrouter_staff` and `bdrouter_ro`: it first revokes everything and then grants what is needed
  (section 8.1). The result therefore does not depend on the default privileges.
- Section 4 names the rights of `bdrouter_app` and `bdrouter_staff` for each table that exists. Where it names none for
  `bdrouter_staff`, that role has none. `bdrouter_worker` has what `bdrouter_app` has; section 4 names it only where
  it has more. `TestPrivileges` in `apps/core/migrations/privileges_integration_test.go` has the complete list for the
  four roles: tables, columns, functions, policies and the readable columns with a hash or a secret.
- Because `bdrouter_app`, `bdrouter_worker` and `bdrouter_staff` own nothing, they cannot disable a trigger, alter a
  constraint or re-grant themselves a privilege. A compromise of a Core process therefore cannot change or delete a
  posted ledger entry or an audit row through the application's own credential. Since migration `0006` it can neither
  add an entry to a posted transaction nor change the accounts that posted entries refer to. What it can still do is
  listed in section 10.3.
- `bdrouter_ro` has column-level `SELECT` that leaves out `password_hash`, `secret_hash`, `token_hash`,
  `code_hash`, `secret_encrypted` and `totp_secret_encrypted`, on every table that has such a column:
  `api_keys` and `staff_users` (migration `0001`), `users`, `user_mfa_factors`, `user_recovery_codes`,
  `email_tokens` and `sessions` (`0012`), and `staff_recovery_codes` and `staff_sessions` (`0013`). Reporting
  needs none of these columns.
- Each process gets the address of its own role: `DATABASE_URL` for `edge` and `api`, `WORKER_DATABASE_URL` for `worker`,
  `STAFF_DATABASE_URL` for `admin` and the operator commands, `MIGRATE_DATABASE_URL` for `migrate` and the seed. A
  process refuses the address of another role and asks the server for the role of every new connection
  ([ARCHITECTURE.md](./ARCHITECTURE.md) section 6.1).
- **Customers and staff are separate in the database too, since migration `0017`.** SQL injection in the customer API,
  or its stolen database credential, can no longer make a staff user, set a staff password, approve a request, raise a
  limit or change a price. The tests are `TestTheRoleOfCustomersIsNoWayToTheRightsOfStaff` and
  `TestTheRoleOfStaffDoesNotActForCustomers` in the file named above.
- **The background jobs have a role of their own, since migration `0018`.** The worker needs rights that a process which
  customers can reach should not have. Whoever breaks into `edge` or `api` can no longer write a checkpoint or a run,
  read or close a finding, read the audit log or call the clean-up functions, and can open only the finding
  `usage_above_cap` about a request. That finding does not take the place of the same one of the worker (section 4.9).
  Nor can he say that a route is fit. The tests are `TestTheRoleOfCustomersCannotHideWhatTheJobsFind` and
  `TestAFindingOfTheEdgeStopsNoFindingOfTheWorker` in `catalog_integration_test.go`.
- **Remaining gap: `bdrouter_app` can still write `wallets.balance_micros` without a ledger entry**, because `edge`
  settles requests. Reconciliation R1 reports it (`wallet_balance_mismatch`), after the fact and at the next run.
  `edge` and `api` share the role, and `edge` writes `usage_records`, so whoever takes one over can also store a cost
  that is too low, which the spend alarm then believes ([SECURITY.md](./SECURITY.md) section 9.1).

Illustrative privilege statements (not a migration):

```sql
-- ILLUSTRATIVE ONLY. Run by the bootstrap step and by bdrouter_owner; shown to explain the role model.
REVOKE CONNECT ON DATABASE bdrouter FROM PUBLIC;
REVOKE CONNECT ON DATABASE bifrost  FROM PUBLIC;
GRANT  CONNECT ON DATABASE bdrouter TO bdrouter_owner, bdrouter_app, bdrouter_worker, bdrouter_staff, bdrouter_ro;
GRANT  CONNECT ON DATABASE bifrost  TO bifrost;
GRANT  bdrouter_app TO bdrouter_worker WITH ADMIN FALSE, INHERIT TRUE, SET FALSE;

-- organizations: a customer edits the profile, staff decide the status
GRANT SELECT, INSERT (id, name, slug), UPDATE (name, country, billing_email, updated_at) ON organizations TO bdrouter_app;
GRANT SELECT, UPDATE (status, updated_at) ON organizations TO bdrouter_staff;

-- wallets: no DELETE, and UPDATE only of the columns that Core changes
GRANT SELECT, INSERT, UPDATE (balance_micros, reserved_micros, non_refundable_micros, updated_at)
   ON wallets TO bdrouter_app;

-- wallet_reservations: no DELETE; who, what and how much a hold is about stays as it was written
GRANT SELECT, INSERT, UPDATE (status, captured_micros, closed_by, closed_at, lease_owner, lease_until)
   ON wallet_reservations TO bdrouter_app;

-- append-only tables: no UPDATE, no DELETE, no TRUNCATE; a posting names no staff user and no approval
GRANT SELECT, INSERT ON ledger_accounts, ledger_entries TO bdrouter_app;
GRANT SELECT, INSERT (id, type, idempotency_key, org_id, reference_type, reference_id) ON ledger_transactions TO bdrouter_app;

-- the audit log: the writer cannot name the columns that the trigger sets, and bdrouter_app does not read it
GRANT INSERT (id, actor_type, actor_id, org_id, action, target_type, target_id, ip, user_agent, before, after)
   ON audit_logs TO bdrouter_app, bdrouter_staff;
GRANT SELECT ON audit_logs TO bdrouter_worker, bdrouter_staff;
```

### 2.4 Work that needs more than the runtime role

Some tasks of the worker and the edge need a privilege that their role deliberately lacks. For each there is a
function owned by `bdrouter_owner`, declared `SECURITY DEFINER` with the fixed `search_path` `pg_catalog, pg_temp`, that
does one thing. Since migration `0018` only `bdrouter_worker` has `EXECUTE` on them, with one exception:
`withdraw_output_cap()` belongs to `bdrouter_app` as well. All are built except the one for partitions. The shared design
requires both that the runtime role has no DDL and that a worker pre-creates partitions; a function satisfies both.

| Task | Why the runtime role cannot do it | Mechanism |
|---|---|---|
| Pre-creating monthly partitions (section 5.3) | `CREATE TABLE … PARTITION OF` is DDL. | A function owned by `bdrouter_owner`, declared `SECURITY DEFINER` with a fixed `search_path`, that can do exactly one thing: create the next monthly partitions of the two partitioned tables, with computed names and bounds and no caller-supplied SQL. `bdrouter_worker` receives `EXECUTE` on it. |
| Deleting expired `security_events` rows (section 9) | `DELETE` on that table is not granted. | **Built** (migration `0014`): `delete_expired_security_events()`, `SECURITY DEFINER`, owned by `bdrouter_owner`, with the fixed `search_path` `pg_catalog, pg_temp`. It takes no argument, deletes at most 10,000 rows older than 90 days in one call, and returns how many it deleted. The 90 days are a working default, awaiting the owner (OD-14). They are fixed in the function, so that the role that runs it cannot shorten them. |
| Ending approval requests that are past their lifetime (section 4.2) | The jobs may not change `approval_requests`. | **Built** (migration `0017`): `expire_approval_requests()` sets at most 1,000 pending requests to `expired` in one transaction, writes the audit row of each and returns their number. It takes no argument and reads the lifetime from `system_settings`. It cannot approve a request. |
| Deleting old sessions of staff (section 9) | The jobs have no right on `staff_sessions`. | **Built** (migration `0017`): `delete_expired_staff_sessions()` deletes at most 1,000 sessions that are past the period of section 9. No argument; the period is fixed in the function, a working default, awaiting the owner (OD-14). |
| Deleting expired idempotency keys (section 9) | The jobs do not see the rows of staff. | **Built** (migration `0017`): `delete_expired_idempotency_keys()` deletes at most 1,000 expired rows of customers and staff. No argument. |
| Taking a provider model out of service when its output cap does not hold | `bdrouter_app` may only read the catalog. | **Built** (migration `0018`): `withdraw_output_cap(provider model, finding)`, for `bdrouter_app` and the worker. The finding is `cap_not_enforced` (the gateway reports that it dropped the cap) or `output_above_cap` (the provider reports more output than was allowed); any other is an error. It sets `cap_verified` to false, disables every route of the provider model, makes their check results `failed` and ends their open probes with `route_changed`. It always moves `updated_at` of the provider model, so that a person who read it before has to read it again. It returns true when the cap was verified or a route was active until then, and in that case writes the audit row `provider_model.cap_withdrawn` with the actor type `system`, the routes that stopped and the database role that found it. It waits at most 3 seconds for each lock (working default). It has no way back: a person verifies the cap again, a probe passes, a person activates the route. It takes the place of `disable_model_route()` of `0017`, which a passed probe could undo. |
| Storing the result of a probe (section 4.4) | No runtime role may write the `last_probe_*` columns of `model_routes`, nor the result of a probe. | **Built** (migration `0018`): `finish_route_probe(probe, attempt, begun, failure)` ends a running probe, only for the attempt that claimed it, and copies the result to the route. `begun` is the time of the database at which the probe was claimed. A result that the route got since then is newer and stays there; the row of the probe keeps its own result. The function returns false when the probe had ended before, or when the newer result stays. `worker_lost` and `gateway_unreachable` say nothing about a route and leave it as it is. The two findings about the cap call `withdraw_output_cap()`, whether or not the probe was still open and whatever its age. |
| Storing the result of a drift check | The same. | **Built** (migration `0018`): `record_route_check(route, begun, failure)`. `begun` is the time of the database at which the check began. A result that was stored since then is newer and stays, and the function returns false; it also does so for a route that is no longer active and for the two words that say nothing. A route that failed stays active. The two findings about the cap stop it by `withdraw_output_cap()`, whatever their age. |

Alternatives considered. Giving the worker the owner credential is rejected: it would put the credential
that can disable every protection onto a long-running host. Running retention and partitions by hand, as an operator
under the owner role, is workable for retention but not for partitions, where a forgotten run stops
inference. Partitioning `security_events` by time and dropping old partitions is a sound alternative for
that table if its volume turns out to be high.

The function for partitions does not exist after Phase 4, and neither does a job that would call it. The
partitions that migration `0005` created end with December 2027 (section 5.3).

Four trigger functions have the rights of the owner too: `chain_audit_row()`, the trigger of the audit log
(section 8.3), and `check_route_activation()`, `check_model_activation()` and `stop_unfit_routes()` of the catalog
(section 4.4). Nobody can call a trigger function directly. `bdrouter_staff` may call two functions that only read,
`route_unmet()` and `model_unmet()`, with its own rights.

---

## 3. Entity overview

The diagrams show relationships only. Columns, keys and constraints are in section 4. A relationship drawn to
`inference_requests` or `usage_records` is a logical reference, not a declared foreign key (section 5.5).

### 3.1 Identity

```mermaid
erDiagram
  users ||--o{ sessions : "signs in with"
  users ||--o{ user_mfa_factors : "may enrol"
  users ||--o{ user_recovery_codes : "holds"
  users ||--o{ email_tokens : "receives"
  users ||--o{ organization_members : "belongs through"
  organizations ||--|{ organization_members : "has"
  organizations ||--o| org_notification_settings : "configures"
  organizations ||--o| org_limits : "is limited by"
  organizations ||--o{ api_keys : "owns"
  users ||--o{ api_keys : "created"
```

### 3.2 Staff

```mermaid
erDiagram
  staff_users ||--o{ staff_sessions : "signs in with"
  staff_users ||--o{ staff_recovery_codes : "holds"
  staff_users ||--o{ approval_requests : "requests"
  staff_users |o--o{ approval_requests : "decides"
  staff_users |o--o{ staff_users : "created, changed access of"
  staff_users |o--o{ org_limits : "changed"
```

### 3.3 Catalog and pricing

```mermaid
erDiagram
  providers ||--o{ provider_models : "offers"
  provider_models ||--o{ model_routes : "serves"
  models ||--o{ model_routes : "is routed by"
  gateway_profiles ||--o{ model_routes : "carries"
  model_routes ||--o{ route_probes : "is probed by"
  provider_models ||--o{ provider_price_versions : "costs"
  models ||--o{ model_price_versions : "is priced by"
  fx_rates {
    uuid id PK
    char base_currency
    char quote_currency
    numeric rate
    timestamptz effective_from
    timestamptz effective_to
  }
```

### 3.4 Wallet and ledger

```mermaid
erDiagram
  organizations ||--o{ wallets : "owns"
  wallets ||--o{ wallet_reservations : "is encumbered by"
  wallets |o--|| ledger_accounts : "has a customer_wallet account"
  ledger_accounts ||--o{ ledger_entries : "receives"
  ledger_transactions ||--|{ ledger_entries : "consists of"
  ledger_accounts ||--o{ ledger_balance_checkpoints : "is checkpointed by"
  ledger_transactions |o--o| ledger_transactions : "reverses"
```

### 3.5 Requests and usage

```mermaid
erDiagram
  organizations ||--o{ inference_requests : "sends"
  api_keys ||--o{ inference_requests : "authenticates"
  models ||--o{ inference_requests : "is requested in"
  inference_requests ||--|| wallet_reservations : "holds funds through"
  inference_requests ||--o| usage_records : "settles into"
  usage_records |o--o| ledger_transactions : "is captured by"
  organizations ||--o{ usage_rollups_hourly : "is summarised in"
  organizations ||--o{ usage_rollups_daily : "is summarised in"
  organizations ||--o{ request_rejections_hourly : "is counted in"
```

### 3.6 Payments

```mermaid
erDiagram
  organizations ||--o{ payment_intents : "tops up through"
  wallets ||--o{ payment_intents : "is credited by"
  payment_intents |o--o{ payment_events : "is reported by"
  payment_intents ||--o{ refunds : "is refunded by"
  payment_intents |o--o| ledger_transactions : "posts a topup"
  refunds |o--o{ ledger_transactions : "posts refund and payout"
  approval_requests |o--o{ payment_intents : "approves"
  staff_users |o--o{ payment_intents : "reviews"
  approval_requests |o--o{ refunds : "approves"
```

### 3.7 Operations

```mermaid
erDiagram
  reconciliation_runs |o--o{ reconciliation_items : "finds"
  reconciliation_items |o--o| ledger_transactions : "is resolved by"
  staff_users |o--o{ reconciliation_items : "resolves"
  staff_users |o--o{ system_settings : "last updated"
  audit_logs ||--o| audit_head_exports : "was the head of"
```

The remaining operations tables stand alone: `audit_logs`, `security_events`, `idempotency_keys` and
`outbox_events` refer to other rows only by identifier and type, never by a declared foreign key, so that they
can record facts about any table and outlive the rows they describe. `gateway_observations` names a gateway instance and
a profile by their text. `audit_chain` holds one row, the end of the
audit chain (section 8.3), and refers to nothing.

---

## 4. Tables by domain

Every table below belongs to database `bdrouter`, schema `public`. In the column tables, **Null** says
whether the column accepts `NULL`, and **Default** is empty when the writer must supply a value. Constraints
are tagged **fixed** or **proposed** as explained under "How to read this document". All indexes are
recommendations derived from the access paths of the request lifecycle and the APIs; none should be created
without a query that needs it.

### 4.1 Identity (customers)

Customer accounts, their sessions and the organizations that own everything billable. The authentication
design (argon2id parameters, session rotation, CSRF, throttling) is described in
[SECURITY.md](./SECURITY.md); the endpoints are in [API_SPECIFICATION.md](./API_SPECIFICATION.md).

`organizations` exists since migration `0001`. Migration `0012` created the other eight tables of this section,
with every constraint and index shown. Migration `0017` set the rights of `bdrouter_staff` and took the status of
users and organizations and the limits away from `bdrouter_app`.

#### `users`

One row per customer login.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | UUIDv7 from Core. |
| `email` | `citext` | no | | Login identifier; compared case-insensitively. Personal data. |
| `email_verified_at` | `timestamptz` | yes | | Set when a `verify_email` token is used. Whether verification is enforced is the system setting `email_verification_required`. |
| `password_hash` | `text` | no | | argon2id encoded string (parameters and salt are inside the string). |
| `display_name` | `text` | yes | | |
| `status` | `text` | no | `'active'` | `active`, `suspended`, `deleted`. |
| `last_login_at` | `timestamptz` | yes | | |
| `created_at` | `timestamptz` | no | `now()` | |
| `updated_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`.
- Unique: `email` — fixed.
- Check: `status IN ('active','suspended','deleted')` — fixed.
- Indexes: the unique index on `email` serves login and registration; nothing else is needed.
- Privileges of `bdrouter_app`: `INSERT` of `id`, `email`, `password_hash` and `display_name`, and `UPDATE` of
  `email_verified_at`, `password_hash`, `display_name`, `last_login_at` and `updated_at`. The address does not change in
  this release, and no row is deleted.
- Privileges of `bdrouter_staff`: `SELECT` of every column except `password_hash` and `updated_at`, and `UPDATE` of
  `status` and `updated_at`.
- `suspended` is set and removed by staff in the Admin API. Suspending revokes the sessions of the user; the API
  keys belong to the organization and go on working.
- Note: a `deleted` user keeps the row. The account-deletion procedure replaces `email` and `display_name`
  with a non-identifying placeholder (pseudonymisation, section 9); whether the original e-mail address may
  then be registered again is part of the privacy policy (OD-14). The status `deleted` is set only by the
  staff-run account-deletion procedure of [SECURITY.md](./SECURITY.md) (section 12.6), which is available
  from Phase 5, before any private beta. The first release has no self-service endpoint for account deletion
  or for changing `email`; both are Later.

#### `user_mfa_factors`

Optional second factor of a customer. Only time-based one-time passwords (TOTP) exist in the first release.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `user_id` | `uuid` | no | | |
| `type` | `text` | no | | `totp`. |
| `secret_encrypted` | `bytea` | no | | The TOTP secret, encrypted by Core with a key held outside the database. |
| `confirmed_at` | `timestamptz` | yes | | Null until the user proves possession with a first valid code. |
| `last_used_step` | `bigint` | yes | | Time step of the last accepted code. A code is accepted only for a later step, so no code works twice. |
| `failed_codes` | `integer` | no | `0` | Wrong codes in a row, recovery codes included. |
| `created_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Foreign key: `user_id` → `users(id)`.
- Checks: `type IN ('totp')` — fixed; `failed_codes >= 0` (migration `0012`).
- Unique: `(user_id, type)` (one TOTP factor per user); it also serves the lookup by user.
- Privileges of `bdrouter_app`: `INSERT`, `DELETE`, and `UPDATE` of `secret_encrypted`, `confirmed_at`,
  `last_used_step` and `failed_codes`. A factor never changes its user. `bdrouter_staff` reads only `user_id` and
  `confirmed_at`.

#### `user_recovery_codes`

One-time recovery codes for customers who enrolled a second factor.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `user_id` | `uuid` | no | | |
| `code_hash` | `bytea` | no | | Hash of the code; the code itself is shown once and never stored. |
| `used_at` | `timestamptz` | yes | | Set once; a used code is never accepted again. |
| `created_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Foreign key: `user_id` → `users(id)`.
- Index: `(user_id) WHERE used_at IS NULL`.
- Privileges of `bdrouter_app`: `INSERT`, `DELETE`, and `UPDATE` of `used_at`. The codes are deleted when the user
  makes new ones or removes the factor.

#### `email_tokens`

Single-use tokens sent by e-mail.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `user_id` | `uuid` | no | | |
| `purpose` | `text` | no | | `verify_email`, `reset_password`. |
| `token_hash` | `bytea` | no | | Hash of the token; the token itself exists only in the e-mail. |
| `expires_at` | `timestamptz` | no | | Compared with the database clock. |
| `used_at` | `timestamptz` | yes | | Set by the same statement that accepts the token (`… WHERE used_at IS NULL AND expires_at > now()`). |
| `created_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Foreign key: `user_id` → `users(id)`.
- Unique: `token_hash` — fixed.
- Check: `purpose IN ('verify_email','reset_password')` — fixed.
- Indexes: `(user_id, purpose) WHERE used_at IS NULL` (invalidate older tokens when a new one is issued);
  `(expires_at)` (clean-up, 7 days after expiry, section 9).
- Privileges of `bdrouter_app`: `INSERT`, and `UPDATE` of `used_at`. Since migration `0018` only `bdrouter_worker` may
  delete a row.

#### `sessions`

Customer browser sessions. The cookie carries an opaque token; only its hash is stored.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | Public session identifier used by `GET /auth/sessions` and `DELETE /auth/sessions/{id}`. |
| `user_id` | `uuid` | no | | |
| `token_hash` | `bytea` | no | | |
| `ip` | `inet` | yes | | Personal data. |
| `user_agent` | `text` | yes | | Truncated to a bounded length. |
| `mfa_verified_at` | `timestamptz` | yes | | Set when the second factor was presented in this session. |
| `created_at` | `timestamptz` | no | `now()` | |
| `last_seen_at` | `timestamptz` | no | `now()` | Updated at most once per interval, not on every request. |
| `expires_at` | `timestamptz` | no | | The absolute limit. The idle limit follows from `last_seen_at`. |
| `revoked_at` | `timestamptz` | yes | | |

- Primary key: `id`. Foreign key: `user_id` → `users(id)`.
- Unique: `token_hash` — fixed. This index is the lookup on every management API call.
- Indexes: `(user_id) WHERE revoked_at IS NULL` (list and revoke a user's sessions); `(least(revoked_at, expires_at))`
  (clean-up, which counts from the end of a session, whichever way it ended).
- Privileges of `bdrouter_app`: `INSERT`, and `UPDATE` of `token_hash`, `mfa_verified_at`, `last_seen_at` and
  `revoked_at`. Since migration `0018` only `bdrouter_worker` may delete a row. A session gets a new token when its
  second factor is verified; it never changes its user.
- Privileges of `bdrouter_staff`: `SELECT` of `user_id` and `revoked_at`, and `UPDATE` of `revoked_at`, to end the
  sessions of a user who is suspended.

#### `organizations`

The owner of wallets, API keys, requests and usage (ADR-28).

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `name` | `text` | no | | |
| `slug` | `text` | no | | Lower-case, URL-safe. |
| `type` | `text` | no | `'personal'` | `personal`. The value `team` is planned for later and is not accepted in the first release. |
| `status` | `text` | no | `'active'` | `active`, `suspended`, `closed`. |
| `country` | `char(2)` | yes | | ISO 3166-1 alpha-2 code (proposed type). |
| `billing_email` | `citext` | yes | | Personal data. |
| `created_at` | `timestamptz` | no | `now()` | |
| `updated_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`.
- Unique: `slug` — fixed.
- Checks: `type IN ('personal')` and `status IN ('active','suspended','closed')` — fixed;
  `slug = lower(slug)` — proposed.
- Privileges of `bdrouter_app`: `INSERT` of `id`, `name` and `slug`, and `UPDATE` of `name`, `country`, `billing_email`
  and `updated_at`. `bdrouter_staff` reads the table and updates `status` and `updated_at`: a customer cannot end a
  suspension.
- Note: the user, the personal organization, its owner membership, its wallet and the wallet's ledger account are
  created in one transaction at sign-up, together with the token of the verification e-mail and the audit row.
  The wallet is empty and in BDT. The slug is `p-` and 16 random characters, so it says nothing about the user.

#### `organization_members`

Links users to organizations.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `org_id` | `uuid` | no | | |
| `user_id` | `uuid` | no | | |
| `role` | `text` | no | | `owner`. The values `admin`, `developer`, `billing` and `viewer` are planned for later. |
| `created_at` | `timestamptz` | no | `now()` | |

- Primary key: `(org_id, user_id)` — fixed.
- Foreign keys: `org_id` → `organizations(id)`; `user_id` → `users(id)`.
- Check: `role IN ('owner')` — fixed.
- Index: `(user_id)` (the organizations of a user, for `GET /orgs` and for every authorisation check).
- Privileges of `bdrouter_app`: `SELECT` and `INSERT`. No function changes or removes a membership. `bdrouter_staff`
  only reads.

#### `org_notification_settings`

Notification preferences of an organization, and the marker that stops a low-balance notice from being sent
repeatedly.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `org_id` | `uuid` | no | | |
| `low_balance_enabled` | `boolean` | no | `true` | |
| `low_balance_last_sent_at` | `timestamptz` | yes | | Updated by a conditional `UPDATE`, so two workers cannot both send. |
| `billing_emails` | `text[]` | no | `'{}'` | Additional recipients. Personal data. Core accepts at most 10. |

- Primary key: `org_id` — fixed. Foreign key: `org_id` → `organizations(id)`.
- An organization without a row has the defaults of the columns.
- Privileges of `bdrouter_app`: `INSERT`, and `UPDATE` of `low_balance_enabled` and `billing_emails`. The job that
  sends the notice is not built. `low_balance_last_sent_at` becomes writable with it.

#### `org_limits`

Per-organization overrides of the platform's rate and concurrency limits. The counters themselves live in
Valkey; this table holds only the configured ceilings.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `org_id` | `uuid` | no | | |
| `rpm_limit` | `integer` | yes | | Requests per minute. Null means the platform default applies. |
| `tpm_limit` | `integer` | yes | | Tokens per minute, measured on estimated tokens. |
| `max_concurrent_requests` | `integer` | yes | | |
| `updated_by` | `uuid` | yes | | Staff user who made the last change. |
| `updated_at` | `timestamptz` | no | `now()` | |

- Primary key: `org_id` — fixed. Foreign keys: `org_id` → `organizations(id)`; `updated_by` →
  `staff_users(id)`.
- Checks: each limit is null or greater than zero (migration `0012`).
- An organization without a row, or with a null limit, has the limits of the platform. Those are configuration of
  Core, not rows: 300 requests a minute, 1,000,000 tokens a minute and 20 requests at once (working defaults,
  awaiting the owner).
- Privileges: `bdrouter_app` only reads. `bdrouter_staff` may insert, and update every column except `org_id`.
- Note: a change is requested through `approval_requests` with kind `org_limit_change`; the link is the
  approval's `subject_type` and `subject_id`, not a column here.

### 4.2 Staff

Staff identity is separate from customer identity (ADR-31): separate tables, a separate listener, mandatory
TOTP and a fixed set of roles. There is no roles or permissions table: the five roles are an enumeration on
`staff_users.role`, and what each may do is fixed in code in the first release. The matrix is reproduced
here because it determines which staff role may cause which rows to be written; the reasoning behind it is
in [SECURITY.md](./SECURITY.md).

| Capability | owner | finance | support | catalog | readonly |
|---|---|---|---|---|---|
| Staff users and roles | write | — | — | — | — |
| System settings, drain mode | write | — | — | — | read |
| Catalog, routes, probes | write | read | read | write | read |
| Prices and exchange rates (request / approve) | both | both | read | request only | read |
| Organizations: view / suspend / limits | all | view | all | view | view |
| Wallets and ledger (view) | yes | yes | yes | — | yes |
| Manual top-up verification, adjustments, refunds (request / approve) | both | both | request only | — | — |
| Requests and usage search | yes | yes | yes | yes | yes |
| Reconciliation runs and items | write | write | read | read | read |
| Audit log | read | read | — | — | read |

The approver of a request must differ from its requester, except in single-operator mode (see
`approval_requests` below).

Of this matrix, Phase 3 built the rows for staff users, organizations, users, the view of a wallet, the search of
requests and the audit log, and the approval of limit changes. Phase 4 built the settings, the catalog with routes and
probes, and prices and exchange rates. Finance may also approve the raise of a setting that needs two people (below). The
rest arrives with the function concerned.

`staff_users` and `approval_requests` exist since migration `0001`. Migration `0013` created `staff_sessions` and
`staff_recovery_codes` and added the columns, the trigger and the indexes that are marked below. Since migration `0017`
the rights on the four tables belong to `bdrouter_staff`. `bdrouter_app` has none. `bdrouter_worker` reads three
columns of `approval_requests`.

#### `staff_users`

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `email` | `citext` | no | | |
| `password_hash` | `text` | no | | argon2id encoded string. |
| `role` | `text` | no | | `owner`, `finance`, `support`, `catalog`, `readonly`. |
| `status` | `text` | no | `'active'` | `active`, `disabled`. |
| `totp_secret_encrypted` | `bytea` | yes | | Null only between creation and enrolment. |
| `totp_confirmed_at` | `timestamptz` | yes | | A staff session cannot reach any business endpoint until this is set. |
| `last_used_step` | `bigint` | yes | | Time step of the last accepted code, as in `user_mfa_factors`. Migration `0013`, like the next four. |
| `failed_codes` | `integer` | no | `0` | Wrong codes in a row, recovery codes included. At 50 the second factor is locked until `bdrouter staff reset-password`. The count is here and not in Valkey, because it ends in a lock. |
| `created_by` | `uuid` | yes | | Staff user who made the account in the Admin API. Null for an account from the command line. |
| `access_changed_by` | `uuid` | yes | | Staff user who last enabled or disabled the account or changed its role in the Admin API. |
| `access_changed_at` | `timestamptz` | yes | | When. The settling period of `approval_requests` counts from here. |
| `last_login_at` | `timestamptz` | yes | | |
| `created_at` | `timestamptz` | no | `now()` | |
| `updated_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Unique: `email` — fixed. Foreign keys: `created_by`, `access_changed_by` → `staff_users(id)`.
- Checks: `role IN ('owner','finance','support','catalog','readonly')` and `status IN ('active','disabled')` —
  fixed; `failed_codes >= 0`; `access_changed_at` is set when `created_by` or `access_changed_by` is set (migration
  `0013`).
- Privileges of `bdrouter_staff`: `INSERT`, and `UPDATE` of every column except `id`, `email`, `created_by` and
  `created_at`. A staff user is disabled, not deleted, and keeps the address, because other rows refer to it.
- Migration `0013` disabled every active staff user whose password hash is `!`. The development seed had made one.
  Nobody can log in with it, and active accounts are now counted, for the last owner and for the single operator.
- Note: the first staff user is created by the operator command `bdrouter staff create`, never through an API.
  There is no customer impersonation, so no table links a staff session to a customer session.

#### `staff_recovery_codes`

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `staff_user_id` | `uuid` | no | | |
| `code_hash` | `bytea` | no | | |
| `used_at` | `timestamptz` | yes | | |
| `created_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Foreign key: `staff_user_id` → `staff_users(id)`.
- Index: `(staff_user_id) WHERE used_at IS NULL`.
- Privileges of `bdrouter_staff`: `INSERT`, `DELETE`, and `UPDATE` of `used_at`. The codes are deleted when new ones
  are made or the factor is reset.

#### `staff_sessions`

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `staff_user_id` | `uuid` | no | | |
| `token_hash` | `bytea` | no | | |
| `ip` | `inet` | yes | | |
| `user_agent` | `text` | yes | | |
| `mfa_verified_at` | `timestamptz` | yes | | Mandatory before any business endpoint is served. |
| `created_at` | `timestamptz` | no | `now()` | |
| `last_seen_at` | `timestamptz` | no | `now()` | |
| `expires_at` | `timestamptz` | no | | The absolute limit. Staff sessions are short. |
| `revoked_at` | `timestamptz` | yes | | |

- Primary key: `id`. Foreign key: `staff_user_id` → `staff_users(id)`. Unique: `token_hash` — fixed.
- Indexes: `(staff_user_id) WHERE revoked_at IS NULL`; `(least(revoked_at, expires_at))` (clean-up).
- Privileges of `bdrouter_staff`: `INSERT`, and `UPDATE` of `token_hash`, `mfa_verified_at`, `last_seen_at` and
  `revoked_at`. The worker deletes old rows with a function (section 2.4).

#### `approval_requests`

The maker-checker record: one staff member requests a financially sensitive change, a different staff member
approves or rejects it, and only an approved row allows the change to be applied.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | Also the idempotency anchor of the change it authorises. |
| `kind` | `text` | no | | `manual_topup`, `wallet_adjustment`, `goodwill_credit`, `refund`, `price_change`, `fx_change`, `org_limit_change`, `setting_change` (migration `0019`). `wallet_adjustment` also carries staff-initiated `writeoff`, `reversal` and `chargeback` postings, with the ledger type named in `payload`. `manual_topup` is used only for a top-up entered by staff; the review of a customer-filed claim creates no row here (section 4.8). |
| `subject_type` | `text` | no | | The kind of row the change concerns, for example `wallet`, `payment_intent`, `refund` (vocabulary proposed). In use, in code: `organization`, `provider_model`, `model`, `fx_rate` and `system_setting`. |
| `subject_id` | `uuid` | yes | | The row concerned. Null only when the change has no single subject row: for `fx_rate` and `system_setting`, whose payload names the pair or the key. |
| `payload` | `jsonb` | no | | The exact change. What is approved is what is applied: the change is executed from this payload, not from a second submission. For a credit-direction adjustment or goodwill credit it may explicitly mark the credit refundable; otherwise the credit increases `non_refundable_micros`. |
| `amount_micros` | `bigint` | yes | | Present for monetary kinds; used for the single-operator daily cap. |
| `currency` | `char(3)` | yes | | Currency of `amount_micros`; present exactly when the amount is. |
| `reason` | `text` | no | | Mandatory free-text justification. |
| `status` | `text` | no | `'pending'` | `pending`, `approved`, `rejected`, `cancelled`, `expired`. |
| `requested_by` | `uuid` | no | | Staff user (the maker). |
| `decided_by` | `uuid` | yes | | Staff user (the checker). |
| `decided_at` | `timestamptz` | yes | | When the request left `pending`, also by a cancellation or by expiry; `decided_by` is then null. |
| `single_operator` | `boolean` | no | `false` | True when the same person requested and approved under the single-operator exception. |
| `created_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Foreign keys: `requested_by`, `decided_by` → `staff_users(id)`.
- Checks — fixed: `kind` and `status` value lists;
  `decided_by IS NULL OR decided_by <> requested_by OR single_operator`.
- Checks — proposed: `status NOT IN ('approved','rejected') OR (decided_by IS NOT NULL AND decided_at IS NOT NULL)`;
  `(amount_micros IS NULL) = (currency IS NULL)`; `currency ~ '^[A-Z]{3}$'` (migration `0009`).
- Indexes (migration `0013`): `(created_at) WHERE status = 'pending'` (the approval queue);
  `(subject_type, subject_id)`; `(decided_at) WHERE single_operator` (the daily review list).
- Trigger `keep_decided` (function `keep_decided_request()`, migration `0013`): after an `UPDATE` or `DELETE` of a
  row, for every role including the owner. A request that is no longer `pending` cannot change or be deleted. While
  it is pending, only `status`, `decided_by`, `decided_at` and `single_operator` can change. The error code is
  `restrict_violation`. It does not stop a `TRUNCATE` by the owner.
- Privileges of `bdrouter_staff`: `INSERT` of what is asked for, without the four columns of the decision, and `UPDATE`
  of these four. A request is thus always made undecided. No `DELETE`.
- Privileges of `bdrouter_worker`: `SELECT` of `id`, `kind` and `status`, for reconciliation (I9). `bdrouter_app` lost it
  with migration `0018`.
- Rules that a `CHECK` cannot express and Core enforces in the deciding transaction: `single_operator = true`
  is allowed only while exactly one active staff user exists and only under the per-day amount cap in the
  system setting `single_operator_daily_cap_micros`; the decision is a compare-and-set
  (`… WHERE id = :id AND status = 'pending'`), so an approval cannot be decided twice. The transaction first locks
  every active staff user, so that nobody is enabled or disabled meanwhile. The cap counts a day of UTC in one
  currency; its value is `0`, which allows no request with an amount.
- The settling period, also in code (7 days, working default, awaiting the owner). An account that somebody made,
  enabled or gave another role in the Admin API takes no part in an approval between two people for that time,
  neither as requester nor as approver. For the same time after somebody was disabled there, nobody approves alone.
  Accounts made on the command line are settled at once.
- `single_operator = true` is never allowed for a `price_change` or `fx_change` beyond the setting
  `price_guard_rail_bps`, nor for the other cases that [BILLING_DESIGN.md](./BILLING_DESIGN.md) section 3.6 lists, nor
  for any `setting_change`. Such a change needs a second, different staff user. Core enforces it in the deciding
  transaction; the database does not.
- The kinds that Core offers after Phase 4: `org_limit_change`, `price_change`, `fx_change` and `setting_change`. The
  payload of a limit names all three limits, and null stands for the default of the platform. The payload of a price or a
  rate has the new values, the planned beginning, and the versions that it replaces and withdraws. The payload of a
  setting has the key, the value and the value before. An approval is refused, and the request stays pending, when what
  it was based on has changed since, for example the version in force, the value of the setting or the limits, or when
  the organization is closed.
- Expiry: a request can be decided for `approval_lifetime_hours` (section 4.9) after `created_at`. The decision
  checks this itself; a job of the worker then calls `expire_approval_requests()` (section 2.4), which sets the status
  `expired` and writes the audit row. A request that somebody decides at that moment is skipped.

### 4.3 API keys

#### `api_keys`

Customer API keys for the inference API. The full key is shown once at creation and is never stored. Its
format is `bdr_live_<key_prefix>_<secret><checksum>`: a 12-character public prefix used for lookup, a 256-bit
random secret, and a 6-character checksum that lets malformed keys be rejected before any lookup. The encoding
of each part is in [API_SPECIFICATION.md](./API_SPECIFICATION.md) section 3.1. A key never
starts with `sk-bf-`, the prefix Bifrost reserves for its own virtual keys (BF-30; Verified (tag)).

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `org_id` | `uuid` | no | | |
| `created_by` | `uuid` | no | | The user who created the key. |
| `name` | `text` | no | | Customer-chosen label. |
| `key_prefix` | `text` | no | | 12 characters; public lookup identifier. |
| `secret_hash` | `bytea` | no | | HMAC-SHA-256, under a server-side pepper, of the 43-character text of the secret (without prefix and checksum). |
| `pepper_version` | `integer` | no | | Which pepper was used; allows pepper rotation with a dual-verification window. The value is `API_KEY_PEPPER_VERSION`, `1` by default. After a rotation the next use of a key rewrites its hash under the new pepper. |
| `last4` | `text` | no | | Last four characters of the key, for display only. They belong to the checksum, not to the secret. |
| `status` | `text` | no | `'active'` | `active`, `revoked`, `expired`. |
| `scopes` | `text[]` | no | | Vocabulary: `inference`, `models.read`. |
| `allowed_models` | `text[]` | yes | | Model slugs the key may call. Null means every model the organization may use. |
| `allowed_ips` | `cidr[]` | yes | | Null means no IP restriction. |
| `rpm_limit` | `integer` | yes | | Per-key requests per minute; null means the organization limit applies. |
| `tpm_limit` | `integer` | yes | | Per-key tokens per minute. |
| `expires_at` | `timestamptz` | yes | | |
| `last_used_at` | `timestamptz` | yes | | Updated asynchronously after the request was closed, never on the request path: the consumer of the outbox sets it to the start time of the request, and only forward (section 4.9). A request that never got a hold leaves no trace here. |
| `revoked_at` | `timestamptz` | yes | | |
| `created_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Foreign keys: `org_id` → `organizations(id)`; `created_by` → `users(id)`. Migration `0012`
  added the second one. For keys that existed before, it first made one suspended user for each creator, with the
  address `unknown-<id>@example.invalid` and a password hash that no password matches.
- Unique: `key_prefix` — fixed. This index is the authentication lookup of every inference request that
  misses the cache.
- Checks — fixed: `status IN ('active','revoked','expired')`.
- Checks — proposed: `char_length(key_prefix) = 12`; `scopes <@ ARRAY['inference','models.read']`;
  `status <> 'revoked' OR revoked_at IS NOT NULL`; limits null or greater than zero.
- Indexes (migration `0012`): `(org_id, id DESC)` (key list in the console);
  `(expires_at) WHERE status = 'active' AND expires_at IS NOT NULL` (the job that marks keys expired).
- Privileges of `bdrouter_app` (migration `0012`): `INSERT`, and `UPDATE` of `name`, `secret_hash`,
  `pepper_version`, `status`, `scopes`, `allowed_models`, `allowed_ips`, `rpm_limit`, `tpm_limit`, `expires_at`
  and `revoked_at`. `last_used_at` belongs to `bdrouter_worker` since migration `0018`. A key keeps its organization, its
  creator and its prefix, and is revoked, not deleted. `bdrouter_staff` reads only `id` and `org_id`.
- Notes: a key stops working at its expiry even if the job that sets `status = 'expired'` has not yet run,
  because authentication compares `expires_at` itself. An organization can have at most 100 active keys (working
  default, awaiting the owner); Core counts them under a lock on the row of the organization, no constraint does.
  Per-key spend limits are not in the first release (section 11).

### 4.4 Catalog

The catalog describes what BDRouter sells (models), what it buys (provider models) and how the first is
served by the second (routes). It is Core's own data. The gateway's configuration (providers, platform keys)
is a file under version control, not a table (ADR-29); Core's catalog never writes to the gateway.

Since migration `0018` staff edit the catalog through the Admin API, and the rules about what may serve a customer are in
the database. They hold for every role, the owner included, for a wrong query and for two changes at the same time.
Nothing in the catalog is ever deleted: a row stops by its status.

Privileges. `bdrouter_app` only reads the five tables below; the edge can take a provider model out of service with
`withdraw_output_cap()` (section 2.4) and change nothing else. `bdrouter_staff` reads all of them, inserts and updates
the columns named at each table, and has no `DELETE`. A column that its list leaves out has a value that the database
chooses, or one that nobody changes. Five of them have no effect yet, and no running process may write them:
`byok_supported`, `on_disconnect`, `cancel_billing`, `priority` and `weight`. `bdrouter_staff` cannot write a gateway
profile at all.

**The activation rule.** Two functions state it once, as a list of words in a fixed order; an empty list means that the
rule is met. The Admin API shows the words to staff.

| Function | Words |
|---|---|
| `route_unmet(route, starting)` | `provider_disabled`, `provider_model_disabled`, `profile_disabled` (not active, or not of the purpose `managed`), `modality_differs`, `usage_not_verified`, `cap_not_verified`. With `starting` true also `price_not_confirmed`, and one of `route_not_probed`, `probe_failed`, `probe_outdated`. The last one means that the probe is older than 1 hour (working default, awaiting the owner) |
| `model_unmet(model)` | `no_active_route`, or the words of the active route without `starting`, and `probe_failed` when its last check did not pass |

`price_not_confirmed` protects customers and the margin: a price counts only for what was known when it was requested. It
applies to a model that has a price, and looks at the last list price that two people approved, or at the first one when
there is none; at a planned one only when none has begun. The word appears when that price was requested before the route
was made, or before the provider price became known at which the route would sell below cost, now or by a planned
version. The way out is to request the list price again, also unchanged, and to have two people approve it.

**Triggers.** They check only what starts; stopping is never refused.

| Trigger | Table | What it does |
|---|---|---|
| `activation` | `model_routes` | A new route is `disabled`. Its model, provider model and profile never change. The step to `active` locks the provider, the provider model and the profile, and needs an empty `route_unmet(route, true)`, read from the stored row, so a probe result that comes with the activation does not count |
| `activation` | `models` | A new model is `draft` (or `disabled`). Its modality never changes. The step to `active` needs an empty `model_unmet(model)`. `deprecated` still serves, so a model gets there only from `active` |
| `verification` | `provider_models` | Sets `cap_verified` to false and `usage_reliability` to `unverified`, also when the same statement sets them, when the modality changes or the model may do more: a higher `max_output_tokens`, a new capability or effort word, or an `image_input_tokens` that is new or lower. `prompt_caching` does not count |
| `stop_routes` | `providers`, `provider_models`, `gateway_profiles` | Disables every active route that no longer meets `route_unmet(route, false)`, in the same transaction |

A refused step is a `check_violation` with the constraint name `model_routes_activation`, `model_routes_target_fixed`,
`models_activation` or `models_modality_fixed`. The rule assumes READ COMMITTED, the default. A provider model that
becomes `deprecated` keeps its active routes, but no route can start on it. Whoever activates a route locks the
provider first, then provider model, model and route; another order can end in a deadlock. A model whose route stops
keeps its status: chat then finds no active route and answers 503. The tests are in
`apps/core/migrations/catalog_integration_test.go`; those of the Admin API in
`apps/core/internal/backoffice/catalog_integration_test.go`.

#### `providers`

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `slug` | `text` | no | | Public identifier. Never changes. |
| `display_name` | `text` | no | | |
| `gateway_provider_name` | `text` | no | | The name under which the gateway knows this provider. Core sends `<gateway_provider_name>/<upstream_model_id>` as the model of an upstream call, and the gateway splits at the first slash. Never changes: another name is another provider, about which nothing is verified and nothing is priced. |
| `kind` | `text` | no | | `builtin`, `custom`. |
| `status` | `text` | no | | `active`, `disabled`. |
| `byok_supported` | `boolean` | no | `false` | Whether customers may later bring their own key for this provider. |
| `created_at` | `timestamptz` | no | `now()` | |
| `updated_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Unique: `slug` — fixed; `gateway_provider_name` (migration `0018`), because the records of the
  gateway name the provider, so a cost must belong to one provider.
- Checks — fixed: `kind IN ('builtin','custom')`; `status IN ('active','disabled')`;
  `NOT byok_supported OR kind = 'builtin'`.
- Checks (migration `0018`): `slug` and `gateway_provider_name` have 1 to 64 characters out of `a-z`, `0-9`, `_` and
  `-`, and begin with a letter or a digit.
- Privileges of `bdrouter_staff`: `INSERT` of `id`, `slug`, `display_name`, `gateway_provider_name`, `kind` and
  `status`, and `UPDATE` of `display_name`, `status` and `updated_at`.

#### `provider_models`

One upstream model of one provider, with the properties billing depends on.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `provider_id` | `uuid` | no | | |
| `upstream_model_id` | `text` | no | | The provider's own model identifier. Never changes. |
| `modality` | `text` | no | | `chat`, `embedding`. |
| `context_window` | `integer` | yes | | Tokens. |
| `max_output_tokens` | `integer` | yes | | Upper bound of the output cap. Null for embedding models. |
| `default_output_cap` | `integer` | yes | | The cap Core applies when the customer sets none. Initial recommendation: 4096. Null for embedding models. |
| `capabilities` | `jsonb` | no | `'{}'` | What the model can do; the names are below the table. An absent name means no. |
| `usage_reliability` | `text` | no | `'unverified'` | `verified`, `unverified`. To be set to `verified` only after the real-provider smoke test (CT-17) shows that usage is reported on streamed and non-streamed calls. A person sets it, with a reason that goes into the audit log; the database cannot know what was tested. |
| `cap_verified` | `boolean` | no | `false` | To be set only after CT-17 and CT-20 show that the output cap is honoured. A person sets it, like the flag above. The triggers and `withdraw_output_cap()` take it back. |
| `on_disconnect` | `text` | no | `'drain'` | `drain`, `cancel`. What Core does with a stream after its first chunk when the customer disconnects (ADR-16; owner decision OD-02). |
| `cancel_billing` | `text` | no | `'unknown'` | `full`, `partial`, `none`, `unknown`. How the provider bills a cancelled call. `unknown` forces `drain`. |
| `status` | `text` | no | | `active`, `disabled`, `deprecated`. |
| `created_at` | `timestamptz` | no | `now()` | |
| `updated_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Foreign key: `provider_id` → `providers(id)`.
- Unique: `(provider_id, upstream_model_id)` — fixed.
- Checks — fixed: the value lists of `modality`, `usage_reliability`, `on_disconnect`, `cancel_billing` and
  `status`.
- Checks — proposed: `on_disconnect = 'drain' OR cancel_billing IN ('partial','none')` (ADR-16 as a
  constraint: `cancel` cannot be selected while the provider's cancel billing is unknown or full);
  `modality <> 'chat' OR (max_output_tokens IS NOT NULL AND default_output_cap IS NOT NULL)`;
  `default_output_cap <= max_output_tokens`.
- Checks (migration `0018`): `upstream_model_id` has 1 to 200 printable ASCII characters without a space;
  `capabilities` is a JSON object with no other names than the ten below. The database checks the names, Core checks
  the values.
- Names of `capabilities`: `streaming`, `sampling` (temperature and top_p), `tools`, `forced_tool_choice`, `json_object`,
  `json_schema`, `vision` and `prompt_caching` are true or false. `image_input_tokens` is a number: the largest count of
  input tokens that the provider makes of one image. The hold rests on it. `reasoning_efforts` is a list of words.
  `prompt_caching` is shown and has no effect on a request. A capability alone does not open a parameter: Core also
  needs a contract test that shows that the gateway passes it on (`apps/core/internal/catalog/shapes.go`).
- Privileges of `bdrouter_staff`: `INSERT` of `id`, `provider_id`, `upstream_model_id`, `modality`, `context_window`,
  `max_output_tokens`, `default_output_cap`, `capabilities` and `status`, so a new provider model is always unverified;
  `UPDATE` of `modality`, `context_window`, `max_output_tokens`, `default_output_cap`, `capabilities`,
  `usage_reliability`, `cap_verified`, `status` and `updated_at`.
- `updated_at` also serves as the version that a person has read. The Admin API sets a flag to `verified` only when the
  request names the present value of `updated_at`.

#### `models`

The public catalog entry a customer addresses in the `model` field.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `slug` | `text` | no | | Public id, for example `openai/gpt-4o`. A slug has one or two parts; the model of the development seed (`mock-chat-1`) has one. Never changes. |
| `display_name` | `text` | no | | |
| `description` | `text` | yes | | |
| `family` | `text` | yes | | Model family; selects the per-family parameters of the input-token estimate. |
| `modality` | `text` | no | | `chat`, `embedding`. |
| `status` | `text` | no | `'draft'` | `draft`, `active`, `deprecated`, `disabled`. |
| `visibility` | `text` | no | `'private'` | `public`, `private`. Only public models appear in the public catalog. |
| `created_at` | `timestamptz` | no | `now()` | |
| `updated_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Unique: `slug` — fixed.
- Checks — fixed: the value lists of `modality`, `status` and `visibility`.
- Check (migration `0018`): `slug` has at most 128 characters and one or two parts joined by one `/`; a part consists of
  `a-z` and `0-9`, with single `.`, `_` or `-` inside.
- Privileges of `bdrouter_staff`: `INSERT` of `id`, `slug`, `display_name`, `description`, `family`, `modality` and
  `visibility`, so a new model is always a draft; `UPDATE` of `display_name`, `description`, `family`, `status`,
  `visibility` and `updated_at`.
- Index: `(status, visibility)` (the public catalog list, which is also cached).
- Cross-table rule — fixed: a model can become `active` only if its route is active and its last check passed, and the
  route's provider model has `usage_reliability = 'verified'` and `cap_verified = true`. The trigger `activation`
  enforces it (migration `0018`). When something behind the route is withdrawn later, the route stops and the model
  keeps its status. Core reads the whole chain again for each request (`apps/core/internal/catalog/servable.go`).

#### `gateway_profiles`

A gateway profile names one way of calling the gateway: which gateway instance and which credential. The
first release has exactly one, `managed-default`, seeded by migration. The credential is a Bifrost virtual
key, which BDRouter uses as a routing and credential profile and not as a customer identity (ADR-06).

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `name` | `text` | no | | For example `managed-default`. |
| `purpose` | `text` | no | | `managed`, `byok`. |
| `gateway_instance` | `text` | no | | Logical name of the gateway instance the profile belongs to. |
| `credential_ref` | `text` | no | | The *name* of the secret that holds the profile credential. Never the value. |
| `status` | `text` | no | | `active`, `disabled`. |
| `created_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Unique: `name` — fixed.
- Checks — fixed: `purpose IN ('managed','byok')`; `status IN ('active','disabled')`.
- `bdrouter_staff` only reads the table. The Admin API has no endpoint that changes a profile.
- The result of the last canary is not here but in `gateway_observations` (section 4.9).

#### `model_routes`

Connects a model to the provider model that serves it, through a gateway profile.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `model_id` | `uuid` | no | | |
| `provider_model_id` | `uuid` | no | | |
| `gateway_profile_id` | `uuid` | no | | |
| `priority` | `integer` | no | `0` | Reserved for Core-authored fallback chains (later). |
| `weight` | `integer` | no | `1` | Reserved for weighted routing (later). |
| `status` | `text` | no | `'disabled'` | `active`, `disabled`. |
| `last_probe_at` | `timestamptz` | yes | | When the last result was stored, of a probe or of a drift check. |
| `last_probe_status` | `text` | yes | | `passed`, `failed`. |
| `last_probe_error` | `text` | yes | | Why it failed: one word of Core, for example `timeout`, `usage_missing` or `route_refused`. Never a credential, never text of the gateway or the provider. |
| `created_at` | `timestamptz` | no | `now()` | |
| `updated_at` | `timestamptz` | no | `now()` | |

No runtime role may write the three `last_probe_*` columns. The functions of section 2.4 do, for the worker, which runs
every probe and drift check. A probe that staff request is a row of `route_probes` (below); `core-admin` holds no gateway
credential and never runs one. The list of the words is in `apps/core/internal/gatewaywatch/check.go`.

- Primary key: `id`. Foreign keys: `model_id` → `models(id)`; `provider_model_id` → `provider_models(id)`;
  `gateway_profile_id` → `gateway_profiles(id)`.
- Unique — fixed: a partial unique index on `(model_id) WHERE status = 'active'`. It makes "at most one
  active route per model" a database fact, so that an active model has exactly one route in the first
  release, and it is the index used to resolve a model to its route on every request.
- Check — fixed: `status IN ('active','disabled')`.
- Check — proposed: `status <> 'active' OR last_probe_at IS NOT NULL` (a route cannot become active without
  having been probed, ADR-29). That the probe passed, and not more than 1 hour ago, is checked by the trigger
  `activation`.
- Check (migration `0018`): the time and the status of the last probe are both there or both null; an error exists
  exactly for `failed`; it is one word in lower-case snake case of at most 64 characters.
- Privileges of `bdrouter_staff`: `INSERT` of `id`, `model_id`, `provider_model_id` and `gateway_profile_id`, and
  `UPDATE` of `status` and `updated_at`.
- Indexes: `(provider_model_id)`; `(gateway_profile_id)`.

#### `route_probes`

Probes that staff requested and the worker runs, the oldest first (migration `0018`). A probe is one small call through
the gateway. It is no proof of CT-17 and sets no verified flag.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `route_id` | `uuid` | no | | |
| `requested_by` | `uuid` | no | | Staff user. |
| `status` | `text` | no | `'queued'` | `queued`, `running`, `passed`, `failed`. |
| `error` | `text` | yes | | One word of Core, exactly for `failed`. |
| `attempt_id` | `uuid` | yes | | The id of the upstream call, set by the claim. It is also the name of the row in the gateway's log. |
| `locked_until` | `timestamptz` | yes | | End of the lease of the worker, 2 minutes after the claim (working default). A probe whose lease has ended becomes `failed` with `worker_lost`. |
| `created_at` | `timestamptz` | no | `now()` | |
| `finished_at` | `timestamptz` | yes | | Set exactly when the status is `passed` or `failed`. |

- Primary key: `id`. Foreign keys: `route_id` → `model_routes(id)`; `requested_by` → `staff_users(id)`.
- Checks: the list of `status`; the form of `error`; a `running` row has `attempt_id` and `locked_until`.
- Unique: `(route_id) WHERE status IN ('queued','running')`, so at most one probe of a route is open.
- Indexes: `(created_at)`; `(route_id, created_at)` (the last probe of a route).
- Privileges: `bdrouter_staff` reads, and inserts `id`, `route_id` and `requested_by`. `bdrouter_worker` reads, and
  updates `status`, `attempt_id` and `locked_until` to claim a probe. The checks refuse an end that it writes itself,
  because it may not write `finished_at`: a probe ends with `finish_route_probe()` only. `bdrouter_app` has no right.
- Core accepts at most 60 requests for a probe in an hour, for all staff together (working default). To count them one at
  a time it locks the row `provider_spend_alarm_usd_micros` of `system_settings` and no advisory lock, which every role
  could take and hold.
- Nothing deletes a row yet.

### 4.5 Pricing

Prices and exchange rates are **immutable version rows**. A change never edits a row: it inserts a new
version and closes the previous one by setting its `effective_to`. A request pins the versions that were
current when its hold was taken (`wallet_reservations.price_snapshot`) and is settled with exactly those
versions, however long it runs. The formulas that use these columns are in
[BILLING_DESIGN.md](./BILLING_DESIGN.md).

The first release has exactly five price dimensions: input, output (which includes reasoning tokens),
cached read, cached write, and a flat per-request amount. Anything a provider bills on another dimension
(long-context tiers, audio or image tokens, server-side tools, service tiers) is either excluded by the
request allow-list or the model is not listed.

Rules common to the three version tables:

- **No overlapping versions — fixed.** An exclusion constraint guarantees that at most one version of a key
  is effective at any instant:
  `EXCLUDE USING gist (<key> WITH =, tstzrange(effective_from, effective_to) WITH &&)`. A null
  `effective_to` makes the range unbounded, so an open version conflicts with any later one until it is
  closed. Ranges are half-open (`[from, to)`), so a version that ends at an instant and its successor that
  starts at the same instant do not overlap.
- **Current version.** The current version is the row whose range contains the database's `now()`. Core
  caches versions by id; the cache can never change a price, only delay the moment a new version is seen.
- **Fail closed.** If no valid price or exchange-rate version exists, or the exchange rate is older than the
  system setting `fx_max_age`, requests are refused with 503 `pricing_unavailable` before a hold is taken. Core checks
  both (`apps/core/internal/pricing/book.go`). The age counts from `effective_from`. A request that is already running
  is settled with its pinned rate, whatever its age.
- **Immutability.** A trigger rejects `DELETE` and rejects every `UPDATE` except one of `effective_to` (migration `0003`,
  a new version of its function in `0019`). The end of a version that has not ended can be set, moved or taken away, but
  never into the past. What has ended or was withdrawn never changes again.
- **A planned version is withdrawn by ending it where it begins** (migration `0019`). With `effective_to =
  effective_from` its range is empty: it never applies and overlaps nothing. The version before it then goes on,
  because its end is moved or taken away. In the same way a price can be changed while a planned one waits. Withdrawals
  lock the row `price_guard_rail_bps` of `system_settings`, one after the other, so that each of them sees what the one
  before it left.
- **Privileges.** `bdrouter_app` only reads the three tables. Since migration `0019`, `bdrouter_staff` reads them,
  inserts versions and may update `effective_to`. Nobody may delete one.
- **One approval, one version.** `approval_request_id` is unique in each of the three tables (migration `0019`,
  `<table>_approval_request_id_key`). The index also finds the version that an approval made.
- **Approval.** `approval_request_id` links a version to the approved `approval_requests` row (kind
  `price_change` or `fx_change`) that authorised it. Every version has one, so the column is `NOT NULL`: no
  price and no exchange rate can take effect without an approval record. A trigger refuses a version whose
  request is not approved or is of another kind (migration `0003`). The processes of customers can write neither an
  approval nor a version. `bdrouter_staff` can approve a request itself and insert versions, so the trigger
  stops mistakes, not a compromised staff process. A change beyond the setting `price_guard_rail_bps` can never be
  approved under the single-operator exception; it needs a second, different staff user. Core enforces this, the database
  does not. One person alone may withdraw a planned version (working default). The development seed of the walking
  skeleton ([DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md)) complies: it seeds a staff user and approved requests
  for its ILLUSTRATIVE versions (kind `price_change` for the price versions, kind `fx_change` for the exchange-rate
  version; `single_operator = true`, because the seed has one staff user), so the `NOT NULL` and foreign-key
  constraints on `approval_request_id` and `created_by` exist from the first migration.
- Proposed checks on all three: `effective_to IS NULL OR effective_to >= effective_from` (until migration `0019` the end
  had to be later than the beginning); every price, rate and markup is non-negative.
- **No `NaN`.** PostgreSQL sorts the `numeric` value `NaN` above every number, so a check such as `x >= 0`
  accepts it. Migration `0006` adds a check to each of the three tables, and to the three USD columns of
  `usage_records`, that refuses it (`<table>_not_nan_check`). `numeric(20,10)` cannot hold infinity.

#### `provider_price_versions`

What BDRouter pays the provider (cost of goods sold), per provider model.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `provider_model_id` | `uuid` | no | | |
| `input_usd_per_mtok` | `numeric(20,10)` | no | | USD per 1,000,000 uncached input tokens. |
| `output_usd_per_mtok` | `numeric(20,10)` | no | | USD per 1,000,000 output tokens, reasoning included. Zero for embedding models (proposed). |
| `cached_read_usd_per_mtok` | `numeric(20,10)` | yes | | Null when the model has no prompt caching. |
| `cached_write_usd_per_mtok` | `numeric(20,10)` | yes | | |
| `per_request_usd` | `numeric(20,10)` | yes | | Flat amount per request; null means none. |
| `effective_from` | `timestamptz` | no | | |
| `effective_to` | `timestamptz` | yes | | Null while the version is open. |
| `source` | `text` | no | | Where the figures come from (for example a provider price list reference or an invoice). |
| `approval_request_id` | `uuid` | no | | The approval of kind `price_change` that authorised this version; every version has one. |
| `created_by` | `uuid` | no | | Staff user. |
| `created_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Foreign keys: `provider_model_id` → `provider_models(id)`; `approval_request_id` →
  `approval_requests(id)`; `created_by` → `staff_users(id)`.
- Exclusion — fixed: key `provider_model_id`.
- Index: `(provider_model_id, effective_from DESC)` (find the current version).

#### `model_price_versions`

The public list price of a model, in USD.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `model_id` | `uuid` | no | | |
| `pricing_mode` | `text` | no | | `fixed` (the price columns below are the list price) or `cost_plus` (the list price is the provider cost increased by `markup_bps`). |
| `markup_bps` | `integer` | yes | | Used only by `cost_plus`. |
| `input_usd_per_mtok` | `numeric(20,10)` | yes | | Required by `fixed`. |
| `output_usd_per_mtok` | `numeric(20,10)` | yes | | Required by `fixed`. |
| `cached_read_usd_per_mtok` | `numeric(20,10)` | yes | | |
| `cached_write_usd_per_mtok` | `numeric(20,10)` | yes | | |
| `per_request_usd` | `numeric(20,10)` | yes | | |
| `effective_from` | `timestamptz` | no | | |
| `effective_to` | `timestamptz` | yes | | |
| `approval_request_id` | `uuid` | no | | The approval of kind `price_change` that authorised this version; every version has one. |
| `created_by` | `uuid` | no | | Staff user. |
| `created_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Foreign keys: `model_id` → `models(id)`; `approval_request_id` →
  `approval_requests(id)`; `created_by` → `staff_users(id)`.
- Exclusion — fixed: key `model_id`.
- Check — fixed: `pricing_mode IN ('fixed','cost_plus')`.
- Check — proposed: a `fixed` version has `input_usd_per_mtok` and `output_usd_per_mtok` and no
  `markup_bps`; a `cost_plus` version has `markup_bps`, and its five price columns are null.
- Index: `(model_id, effective_from DESC)`.

#### `fx_rates`

The exchange rate used to convert USD prices into the wallet currency.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `base_currency` | `char(3)` | no | | `USD` in the first release. |
| `quote_currency` | `char(3)` | no | | The wallet currency: `BDT` if OD-01 is confirmed as recommended. |
| `mid_rate` | `numeric(20,10)` | no | | Market mid rate, quote units per one base unit. Kept so that margin can be computed without the spread. |
| `spread_bps` | `integer` | no | | The spread BDRouter adds. |
| `rate` | `numeric(20,10)` | no | | `mid_rate × (1 + spread_bps / 10000)`, rounded half up to ten decimal places once, when the version is created, and stored: the rate customers are charged at. Holds and charges use the stored value; it is never recomputed. |
| `effective_from` | `timestamptz` | no | | |
| `effective_to` | `timestamptz` | yes | | |
| `source` | `text` | no | | Where the mid rate was taken from. |
| `approval_request_id` | `uuid` | no | | The approval of kind `fx_change` that authorised this version; every version has one. |
| `created_by` | `uuid` | no | | Staff user. |
| `created_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Foreign keys: `approval_request_id` → `approval_requests(id)`; `created_by` →
  `staff_users(id)`.
- Exclusion — fixed: key `(base_currency, quote_currency)`.
- Checks — proposed: `mid_rate > 0`; `spread_bps >= 0`; `base_currency <> quote_currency`; and
  `rate = round(mid_rate * (1 + spread_bps * 0.0001), 10)`, so the three columns cannot disagree. The
  multiplication is exact in `numeric`, and PostgreSQL's `round(numeric, integer)` rounds ties away from
  zero, which is half up for the positive values the first two checks guarantee. This is the same rule as
  [BILLING_DESIGN.md](./BILLING_DESIGN.md) section 3.5. Both currencies are three capital letters (migration
  `0009`).
- Index: `(base_currency, quote_currency, effective_from DESC)`.
- Note: who sets the rate and the spread is part of owner decision OD-01. The age compared with `fx_max_age`
  is measured from `effective_from` of the current version (section 4.9). Core accepts the pair USD to BDT only.

### 4.6 Wallet and ledger

This domain holds customer money. Three ideas organise it:

1. `wallets` carries the **materialised** state used on the request path: the posted balance, the total of
   open holds, and the non-refundable part of the balance.
2. `wallet_reservations` is the list of holds. Its `status` column is the gate through which every
   settlement must pass (ADR-17).
3. The **ledger** (`ledger_accounts`, `ledger_transactions`, `ledger_entries`) is an immutable double-entry
   record of money that has moved. It is an operational sub-ledger, not the company's statutory books;
   mapping it to the company's accounts is an accountant's decision.

#### `wallets`

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `org_id` | `uuid` | no | | |
| `currency` | `char(3)` | no | | |
| `balance_micros` | `bigint` | no | `0` | The posted ledger balance. Equal to the net of all entries on the wallet's `customer_wallet` ledger account (invariant I2). |
| `reserved_micros` | `bigint` | no | `0` | The sum of all holds in status `held` (invariant I3). |
| `non_refundable_micros` | `bigint` | no | `0` | The part of the balance that can never be refunded: goodwill credits and credit-direction adjustments, unless their approval payload marked them refundable. It is consumed first (invariant I8). |
| `status` | `text` | no | `'active'` | `active`, `frozen`, `closed`. Only an active wallet admits new holds; a request against any other status is refused with 403 `wallet_inactive` (section 7.1). |
| `low_balance_threshold_micros` | `bigint` | yes | | Null means no low-balance notice. |
| `created_at` | `timestamptz` | no | `now()` | |
| `updated_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Foreign key: `org_id` → `organizations(id)`.
- Unique: `(org_id, currency)` — fixed.
- Checks — fixed: `reserved_micros >= 0`; `non_refundable_micros >= 0`;
  `status IN ('active','frozen','closed')`.
- Check — proposed: `currency ~ '^[A-Z]{3}$'`, so that a currency has one spelling only (migration `0006`).
- Privileges: `bdrouter_app` may insert a wallet, but it may update only `balance_micros`, `reserved_micros`,
  `non_refundable_micros` and `updated_at`, and it may not delete one (migration `0007`). A change of `org_id` would
  move the money of one organization to another without a trace in the ledger. A later function that changes
  another column, such as freezing a wallet (`status`) or setting `low_balance_threshold_micros`, needs a
  migration that grants that column. `bdrouter_staff` only reads. Nothing in the database ties a new `balance_micros`
  to a ledger entry; section 2.3 describes what that means.
- Deliberately absent: a check `balance_micros >= 0`. The balance may go negative, but only through a
  settlement overage (the actual charge exceeded the hold), a late capture, or a chargeback. An organization
  whose wallet is active and whose available balance is zero or negative is refused new requests with 402
  `insufficient_balance`; a frozen or closed wallet is answered 403 `wallet_inactive` whatever its balance.
- Derived, not stored: **available** = `balance_micros − reserved_micros`;
  **refundable** = `balance_micros − reserved_micros − non_refundable_micros`.
- Storage — fixed: a lowered `fillfactor` so that updates can be heap-only (HOT). Proposed starting value:
  70, tuned in the load test. For the same reason no index is placed on `balance_micros`,
  `reserved_micros`, `non_refundable_micros` or `updated_at`.
- Proposed: a second unique constraint on `(id, currency)` so that other tables can carry a composite
  foreign key that proves their currency equals the wallet's. Migration `0004` has it, and uses it for
  `ledger_accounts`.
- Note: this is the hottest row in the system. Every billable request updates it twice (once to reserve, once
  to settle). See section 13.

#### `wallet_reservations`

One hold per admitted request. The hold is placed before dispatch; a request whose dispatch never happens
still has one and ends `reserved → released`. A hold is an encumbrance, not a ledger entry (ADR-09).

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `wallet_id` | `uuid` | no | | |
| `request_id` | `uuid` | no | | The id of the `inference_requests` row. Logical reference (section 5.5). |
| `original_amount_micros` | `bigint` | no | | The hold as first taken. Never changes. |
| `amount_micros` | `bigint` | no | | The current hold. It may only shrink, and not in the step that closes the hold. Shrinking belongs to the cancel path, which is not built (section 7.2); until then it equals `original_amount_micros`. |
| `status` | `text` | no | `'held'` | `held`, `captured`, `released`, `expired`. |
| `captured_micros` | `bigint` | yes | | The amount charged; set when the status becomes `captured`. It can exceed `amount_micros` (overage). |
| `closed_by` | `text` | yes | | Which actor closed the hold. `inline`: the serving process at the end of the request. `worker`: deferred settlement and lapsed-lease recovery, including a late capture. `sweeper`: expiry only, of a hold past `expires_at` that nothing could be charged for: a last lookup found no usable usage of the provider or failed, the request waits for a person, or it was never dispatched. `staff`: the exceptional manual resolution of a reconciliation item; no function writes it yet. |
| `price_snapshot` | `jsonb` | no | | The price version ids, the `fx_rate_id`, the inputs of the estimate and the output cap pinned at reservation. |
| `lease_owner` | `text` | yes | | Identifier of the Core process that is serving the request. Only that process can renew the lease. |
| `lease_until` | `timestamptz` | yes | | Set at reservation to `now()` + the maximum request duration + 1 minute. A stream renews it every minute. A hold with a live lease is left alone by the sweeper and by the recovery of crashed requests; a parked request (`settling`) is the worker's whatever the lease says. |
| `expires_at` | `timestamptz` | no | | Database `now()` + maximum request duration (the setting `max_request_duration`) + gateway retry budget (5 minutes) + evidence grace (10 minutes). The two last ones are constants of the code. |
| `created_at` | `timestamptz` | no | `now()` | |
| `closed_at` | `timestamptz` | yes | | |

- Primary key: `id`. Foreign key: `wallet_id` → `wallets(id)`.
- Unique: `request_id` — fixed. This table is **not partitioned** precisely so that this constraint is
  global (section 5.4).
- Checks — fixed: the value lists of `status` and `closed_by`.
- Checks — proposed: `amount_micros >= 0 AND amount_micros <= original_amount_micros`;
  `(status = 'held') = (closed_at IS NULL)`; `(status = 'held') = (closed_by IS NULL)`;
  `status <> 'captured' OR captured_micros IS NOT NULL`. Migration `0008` adds two:
  `status = 'captured' OR captured_micros IS NULL`, and the closer that belongs to each status: `captured` by
  `inline` or `worker`; `released` by `inline`, `worker` or `staff`; `expired` by `sweeper` only.
- Trigger `transition` — proposed, as defence in depth behind the compare-and-set of section 7.2; created by
  migration `0008`. It runs after each `UPDATE`, for every role including the owner, and refuses:
  - a change of `id`, `wallet_id`, `request_id`, `original_amount_micros`, `price_snapshot` or `created_at`;
  - any change of a row that is not `held`, other than `expired` → `captured`;
  - a growing `amount_micros`, and any change of it in the statement that closes the hold, because the wallet gets
    back the amount of the row;
  - a status change other than the four transitions below, and `expired` → `captured` by anyone but the worker.
- Privileges: `bdrouter_app` may insert a hold, and may update only `status`, `captured_micros`, `closed_by`,
  `closed_at`, `lease_owner` and `lease_until` (migration `0008`); it never had the right to delete one (`0004`).
  `amount_micros` is left out because no function of Core shrinks a hold. One that does needs a migration that grants
  the column. `bdrouter_staff` reads `wallet_id`, `status` and `amount_micros`, and since migration `0019` also
  `request_id` and `lease_until`, to see in drain mode which requests are still running.
- Indexes, created by migration `0008`: `(lease_until) WHERE status = 'held'` (the worker finds holds whose lease
  has lapsed); `(expires_at) WHERE status = 'held'` (the sweeper); `(wallet_id) WHERE status = 'held'` (verification
  of I3 per wallet). Planned, not created: `(closed_at) WHERE status <> 'held'` (archival).

Allowed status transitions (ADR-17). `captured` and `released` are terminal.

```mermaid
stateDiagram-v2
  [*] --> held
  held --> captured: usage known, charge posted
  held --> released: nothing billable
  held --> expired: sweeper finds no usage to charge
  expired --> captured: late capture when evidence arrives
  captured --> [*]
  released --> [*]
```

Illustrative `price_snapshot` (the numbers are ILLUSTRATIVE, not real prices or a real exchange rate; decimal
values are strings so that no precision is lost):

```json
{
  "provider_price_version_id": "<uuid>",
  "model_price_version_id": "<uuid>",
  "fx_rate_id": "<uuid>",
  "fx_rate": "125.0000000000",
  "est_input_tokens": 1200,
  "estimate_inputs": { "ascii_bytes": 3576, "non_ascii_codepoints": 0, "text_parts": 1 },
  "output_cap": 4096,
  "in_rate_usd_per_mtok": "2.50",
  "out_rate_usd_per_mtok": "10.00",
  "per_request_usd": "0",
  "reservation_safety_bps": 500
}
```

With these ILLUSTRATIVE inputs the hold stored in `original_amount_micros` is 5,769,750 micros; the
calculation is worked through in [BILLING_DESIGN.md](./BILLING_DESIGN.md). `estimate_inputs` holds the counts from
which Core computed `est_input_tokens`: numbers only, never text. They exist so that the estimate can be
calibrated later against the tokens that providers report (section 5.1 of the same document).

#### `ledger_accounts`

The chart of accounts. One `customer_wallet` account exists per wallet; the other kinds are system accounts.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `kind` | `text` | no | | One of the kinds in the chart below. |
| `wallet_id` | `uuid` | yes | | Set for `customer_wallet` accounts only. |
| `ref` | `text` | yes | | Distinguishes accounts of the same kind: for `gateway_clearing`, the payment provider code, including `manual`. |
| `currency` | `char(3)` | no | | |
| `normal_side` | `text` | no | | `debit`, `credit`. |
| `created_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Foreign key: `wallet_id` → `wallets(id)`.
- Unique — fixed: `UNIQUE NULLS NOT DISTINCT (kind, wallet_id, ref, currency)`. Without
  `NULLS NOT DISTINCT`, PostgreSQL would treat the null `wallet_id` and `ref` of system accounts as distinct
  and allow two `revenue_usage` accounts in the same currency.
- Checks — fixed: the `kind` list; `normal_side IN ('debit','credit')`.
- Checks — proposed: `(kind = 'customer_wallet') = (wallet_id IS NOT NULL)`;
  `kind <> 'gateway_clearing' OR ref IS NOT NULL`. Migration `0006` adds three: only a `gateway_clearing` account may
  have a `ref`, in lower case; `normal_side` is the one the chart below gives for the `kind`; and the currency is
  three capital letters. Because a `customer_wallet` account has no `ref`, the unique constraint above then allows
  exactly one per wallet and currency, and the composite foreign key `(wallet_id, currency)` → `wallets(id, currency)`
  fixes the currency.
- Append-only, like the entries that refer to it: `bdrouter_app` may only insert and read, `bdrouter_staff` only read,
  and a trigger refuses `UPDATE`, `DELETE` and `TRUNCATE` for every role (migration `0006`). A change of `wallet_id` or
  `kind` would move or reclassify posted history without touching an entry.
- Proposed: a unique constraint on `(id, currency)` so that `ledger_entries` can prove with a composite
  foreign key that an entry's currency equals its account's.
- Creation: system accounts are seeded by migration for each wallet currency. A `customer_wallet` account is
  created in the same transaction as its wallet, never lazily. A `gateway_clearing` account is created when a
  payment provider is configured; the one with `ref = 'manual'` is seeded. Migration `0004` seeds the system
  accounts for BDT as the development default; the wallet currency itself is still open (OD-01).
- Only customer wallets have a materialised balance (`wallets.balance_micros`). The balance of a system
  account is computed from its entries and checkpoints, so no system account is a contended row.

Chart of accounts (the `kind` values):

| kind | Normal side | Meaning |
|---|---|---|
| `customer_wallet` (one per wallet) | credit | Prepaid balance owed to the customer. |
| `gateway_clearing` (one per payment provider, including `manual`) | debit | Money verified as paid, not yet matched to a bank settlement. |
| `bank_settlement` | debit | Money confirmed in the bank. |
| `payment_fee_expense` | debit | Payment gateway fees. |
| `tax_payable` | credit | VAT or other tax collected. Used only if owner decision OD-05 says tax is collected. |
| `revenue_usage` | credit | Captured usage paid from managed credit. |
| `revenue_byok_fee` | credit | Platform fees on bring-your-own-key usage (later). |
| `promo_expense` | debit | Goodwill and promotional credit granted. |
| `refund_payable` | credit | Refunds approved but not yet paid out. |
| `chargeback_loss` | debit | Chargebacks not recovered. |
| `bad_debt_expense` | debit | Negative balances written off. |
| `adjustment` | debit | Manual corrections. |
| `rounding` | debit | Rounding differences. Expected to stay at zero. |

Which accounts each kind of transaction debits and credits is defined in
[BILLING_DESIGN.md](./BILLING_DESIGN.md).

#### `ledger_transactions`

The header of one balanced set of entries. Append-only.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `type` | `text` | no | | `usage_capture`, `topup`, `payout`, `refund`, `refund_payout`, `chargeback`, `adjustment`, `goodwill_credit`, `writeoff`, `reversal`. |
| `idempotency_key` | `text` | no | | Globally unique. The second line of defence against posting the same business event twice. |
| `org_id` | `uuid` | yes | | The organization concerned; null for transactions between system accounts only. |
| `reference_type` | `text` | no | | The kind of business row that caused the transaction. |
| `reference_id` | `uuid` | yes | | That row's id. |
| `reverses_transaction_id` | `uuid` | yes | | Set on a `reversal`. |
| `description` | `text` | yes | | |
| `created_by` | `uuid` | yes | | Staff user for staff-initiated postings; null for system postings. |
| `approval_request_id` | `uuid` | yes | | The approval that authorised a staff-initiated posting (invariant I9); null for customer-claim top-ups and system postings. |
| `posted_at` | `timestamptz` | no | `now()` | |
| `created_xid` | `xid8` | no | | The id of the database transaction that wrote the header, set by a trigger whatever the statement says (migration `0006`). `0` on headers written before that migration. It serves only the rule that entries are written together with their header (see `ledger_entries`). |

- Primary key: `id`. Foreign keys: `org_id` → `organizations(id)`; `reverses_transaction_id` →
  `ledger_transactions(id)`; `created_by` → `staff_users(id)`; `approval_request_id` →
  `approval_requests(id)`.
- Unique: `idempotency_key` — fixed. This table is **not partitioned** so that the constraint is global.
- Check — fixed: the `type` list.
- Checks — proposed: `(type = 'reversal') = (reverses_transaction_id IS NOT NULL)`;
  `type NOT IN ('adjustment','goodwill_credit','refund','writeoff') OR approval_request_id IS NOT NULL`.
  A write-off is approved under kind `wallet_adjustment` with the ledger type named in the payload, as are
  staff-initiated `reversal` and `chargeback` postings. Staff-initiated `reversal` and `chargeback` postings
  and staff-entered `topup` postings also need an approval, but a check on `type` alone cannot express that;
  they are enforced in the posting transaction and verified by R1. A `topup` that follows a customer-filed
  claim carries no approval and is covered by I6.
- Constraint trigger — proposed: at commit, a posting that names an approval request needs an approved one of the
  right kind (migration `0006`). The kind is `manual_topup` for `topup`; `goodwill_credit` for `goodwill_credit`;
  `refund` for `refund` and `refund_payout`; `wallet_adjustment` for `adjustment`, `writeoff`, `reversal` and
  `chargeback`. `usage_capture` and `payout` may name no approval. The trigger does not compare the payload of the
  request with the posting; section 10.3 lists what remains open.
- Proposed: a partial unique index on `(reverses_transaction_id) WHERE reverses_transaction_id IS NOT NULL`,
  so that a transaction can be reversed at most once.
- Indexes: `(org_id, id DESC)` (the wallet transaction list of the console,
  `GET /orgs/{org_id}/wallet/transactions`, paginated by cursor on `id`); `(reference_type, reference_id)`.
- Unique (migration `0013`): `(approval_request_id, type) WHERE approval_request_id IS NOT NULL`. One approval
  authorises one posting of each type. The type is part of the key because a refund and its payout may share an
  approval. The same index serves the search by approval.
- Privileges (migration `0017`): `bdrouter_app` reads, and inserts `id`, `type`, `idempotency_key`, `org_id`,
  `reference_type` and `reference_id` only, so a posting of a customer process names no approval, no staff user and no
  other time. The trigger `poster` refuses it, and since migration `0018` also `bdrouter_worker`, every type except
  `usage_capture`. `bdrouter_staff` only reads. No running
  process can therefore post a type other than `usage_capture` today; the owner role can, and the development seed
  uses it for its goodwill credit. A migration that brings another posting, such as a payment or an adjustment,
  extends this.
- Append-only: section 8.

Idempotency keys and references by transaction type:

| `type` | `idempotency_key` | `reference_type` / `reference_id` | Status |
|---|---|---|---|
| `usage_capture` | `usage:<request_id>` | inference request | fixed |
| `topup` | `topup:<intent_id>` | payment intent | fixed |
| `adjustment`, `goodwill_credit`, `writeoff` | derived from the approval request id | approval request | the anchor is fixed, the spelling of the key is proposed |
| `refund` | `refund:<refund_id>` | refund | proposed |
| `refund_payout` | `refund_payout:<refund_id>` | refund | proposed |
| `reversal` | `reversal:<reversed_transaction_id>` | ledger transaction | proposed |
| `payout`, `chargeback` | derived from the payment provider's own reference | payment intent or settlement report | defined with the payment gateway (later) |

#### `ledger_entries`

The debit and credit lines. Append-only.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `transaction_id` | `uuid` | no | | |
| `account_id` | `uuid` | no | | |
| `direction` | `text` | no | | `debit`, `credit`. |
| `amount_micros` | `bigint` | no | | Always positive; the direction carries the sign. |
| `currency` | `char(3)` | no | | |
| `wallet_balance_after_micros` | `bigint` | yes | | Set on `customer_wallet` entries only: the wallet's `balance_micros` immediately after this entry, written while the wallet row is locked. |
| `created_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Foreign keys: `transaction_id` → `ledger_transactions(id)`; `account_id` →
  `ledger_accounts(id)`.
- Checks — fixed: `direction IN ('debit','credit')`; `amount_micros > 0`.
- Constraint trigger — fixed: a deferred constraint trigger verifies at commit that, for each transaction
  and currency, the sum of debits equals the sum of credits (invariant I1).
- Proposed extensions of that trigger: every transaction has at least two entries; an entry's currency
  equals its account's currency (or, declaratively, a composite foreign key `(account_id, currency)` →
  `ledger_accounts(id, currency)`); `wallet_balance_after_micros` is present exactly when the account is a
  `customer_wallet` account. Migration `0004` has the first two: the trigger also runs for the header row and
  refuses a header without entries (a single entry can never balance), and the composite foreign key proves
  the currency. Migration `0009` has the third, as a separate trigger before the insert
  (`wallet_balance_after`). It checks that the value is there, not that it is right; R1 compares the values with each
  other and with the wallet (I2). Since migration `0017` the same trigger refuses a credit of a `customer_wallet` account
  by `bdrouter_app`, and since `0018` by `bdrouter_worker`: a capture takes money out of a wallet and puts none into it.
- Indexes: `(transaction_id)` (migration `0004`); `(account_id, id)` (account statement, incremental balance
  verification from a checkpoint; migration `0009`).
- Append-only — fixed: `UPDATE` and `DELETE` are granted to no role of a running process and are blocked by trigger.
  `bdrouter_app` inserts and reads, `bdrouter_staff` only reads.
  A correction is a new `reversal` or `adjustment` transaction, never an edit.
- Rule: the entries of a transaction are inserted in the same database transaction as its header. Nothing is
  ever added to an existing ledger transaction. A trigger refuses an entry whose header was written by another
  database transaction, which it recognises by `created_xid` (migration `0006`). Savepoints make no difference.

#### `ledger_balance_checkpoints`

Periodic snapshots of an account balance, so that balances can be verified without summing the whole history.
Created by migration `0010`. The reconciliation job R1 writes them, for `customer_wallet` accounts only: a full run
for every account that moved, an incremental run once an account has collected 1,000 entries since its last
checkpoint.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `account_id` | `uuid` | no | | |
| `as_of_entry_id` | `uuid` | no | | The checkpoint covers every entry of the account with an id up to and including this one. |
| `balance_micros` | `bigint` | no | | Net balance of the account at that point, expressed on the account's normal side (proposed convention). |
| `currency` | `char(3)` | no | | Currency of the account. Added by migration `0010`. |
| `created_at` | `timestamptz` | no | `now()` | |

- Primary key: `(account_id, as_of_entry_id)` — proposed. Foreign keys: `(account_id, currency)` →
  `ledger_accounts(id, currency)`, which also proves the currency; `as_of_entry_id` → `ledger_entries(id)`.
- Privileges: `bdrouter_worker` may read, and insert every column except `created_at`. `bdrouter_app` has no right since
  migration `0018`. Core therefore cannot correct a wrong checkpoint. A full run
  of R1 does not rely on checkpoints, and compares the newest one of each account with its entries. An incremental run
  relies on them, so whoever can write a false one can mislead it until the next full run (section 2.3).
- Note on ordering: entry ids are UUIDv7 values generated before the posting transaction commits, so an
  entry with a slightly smaller id can commit slightly later. A checkpoint is therefore cut only at an id
  whose embedded time is older than the longest possible posting transaction; after that point no entry with
  a smaller id can still appear. Core uses 10 minutes. The time comes from the clock of the host, so a host whose
  clock is more than 10 minutes behind could still post an entry before a checkpoint. Incremental runs would then
  report a false mismatch until the next full run, which happens once a day.

### 4.7 Requests and usage

`inference_requests` and `usage_records` are the two high-volume tables and the only two that are
partitioned (section 5). The lifecycle that writes them is described step by step in
[ARCHITECTURE.md](./ARCHITECTURE.md).

#### `inference_requests`

One row per inference request that reached the reservation step. Requests rejected earlier (HTTP 400, 401,
402, 403, 404, 413, 429, and 503 for drain mode, unavailable pricing or a model without an active route) are
**not** stored here; they are counted in `request_rejections_hourly`. Platform-initiated gateway calls
(route probes, canaries, drift checks) have no row here and no usage record either (section 12.2). The
first release makes exactly one upstream call per customer request (ADR-12), so the columns that describe
that call live in this table.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | The `request_id`: a UUIDv7 assigned by Core at ingress and returned to the customer in the `x-request-id` response header. Partition key. |
| `org_id` | `uuid` | no | | |
| `api_key_id` | `uuid` | no | | |
| `model_id` | `uuid` | no | | The catalog model the customer asked for. |
| `provider_model_id` | `uuid` | no | | The upstream model the route resolved to. |
| `gateway_profile_id` | `uuid` | no | | |
| `endpoint` | `text` | no | | Which inference endpoint was called: `chat_completions`, `embeddings`. |
| `stream` | `boolean` | no | | |
| `billing_mode` | `text` | no | `'managed'` | `managed`, `byok`. Always `managed` in the first release. |
| `status` | `text` | no | | `reserved`, `in_flight`, `settling`, `settled`, `released`. |
| `outcome` | `text` | yes | | Null while open; then one of `success`, `upstream_error`, `gateway_error`, `platform_error`, `client_cancelled`, `timeout`, `content_filtered`, `abandoned`. |
| `termination_cause` | `text` | yes | | Why Core itself closed the upstream connection. Written *before* the connection is closed, so that a later evidence lookup can tell a deliberate close from a failure. Migration `0008` fixes the list: `core_backstop_timeout` (the maximum request duration was over), `core_idle_timeout` (a stream was silent for longer than the gateway allows), `core_shutdown` (Core had to stop before the call ended), `gateway_connection_lost`. The last one is not a deliberate close: the gateway's answer was lost or cannot be read. A customer who disconnects has no value here, because every call is drained. An inline close clears the column; the worker and the sweeper keep it, because it explains the charge. |
| `settle_rule` | `text` | yes | | What deferred settlement may do with the request (migration `0008`): `estimate_allowed`, `provider_usage_only`, `manual_review`. Null means the same as `provider_usage_only`. See below. |
| `pending_outcome` | `text` | yes | | The outcome that the serving process saw when it parked the request (migration `0008`). The values of `outcome` without `abandoned`. It becomes the outcome when the worker closes the request. |
| `output_estimate` | `integer` | yes | | Upper bound of the output tokens that Core received, at most the output cap (migration `0008`). A count, never content. |
| `evidence_until` | `timestamptz` | yes | | Until when the worker waits for evidence before it settles without it (migration `0008`). Database `now()` + 10 minutes when a request is parked. The expiry of a hold sets it to `now()` + 24 hours, the end of the search for late evidence. Both lengths are constants of the code. |
| `attempt_id` | `uuid` | no | | UUIDv7 generated by Core for the single upstream call and sent to the gateway as its request id. Customer-supplied ids never reach the gateway. |
| `gateway_instance` | `text` | yes | | Which gateway instance served the call; evidence is fetched from that instance. |
| `served_provider` | `text` | yes | | The provider the gateway reports as having served the call. |
| `served_model` | `text` | yes | | The model the gateway reports as having served the call. Like `served_provider`, this is text from outside: Core stores at most 200 bytes, without NUL characters and invalid UTF-8. |
| `upstream_status` | `integer` | yes | | HTTP status received from the gateway. |
| `upstream_retries` | `integer` | yes | | Retries the gateway made against the provider, when known. The gateway reports retry detail only in its logs (BF-47; Verified (main)), so this is filled from evidence. Null when the evidence reports none. |
| `fault_domain` | `text` | yes | | For failed requests, who was at fault: `caller`, `policy`, `provider`, `gateway`. Null on success. |
| `http_status` | `integer` | yes | | HTTP status returned to the customer. |
| `error_type` | `text` | yes | | The `type` of the error returned to the customer. |
| `error_code` | `text` | yes | | The `code` of the error returned to the customer. |
| `output_cap` | `integer` | yes | | The effective output cap sent upstream. Null for embeddings. At least 16, because the gateway raises a smaller cap to 16 without reporting it (observed on the pinned image, CT-20). This is a working default: whether Core raises or refuses a smaller cap is for the owner (Q18 of [BILLING_DESIGN.md](./BILLING_DESIGN.md) section 18.2). |
| `settle_after` | `timestamptz` | yes | | The earliest time the worker should look again. Set for status `settling`, and for a `released` request whose hold expired while evidence may still arrive. A claim moves it forward. Every other close clears it. For `manual_review` it names the time at which the hold ends, and the worker does not claim the row. |
| `settle_attempts` | `integer` | no | `0` | Number of claims by the worker or the sweeper so far. |
| `started_at` | `timestamptz` | no | `now()` | |
| `first_byte_at` | `timestamptz` | yes | | When the first output reached Core. Nothing writes it yet: Core stores `ttfb_ms`, which it measures itself. |
| `completed_at` | `timestamptz` | yes | | |
| `duration_ms` | `integer` | yes | | |
| `ttfb_ms` | `integer` | yes | | Time from admission to the first output. Null without streaming and when there was no output. |
| `created_at` | `timestamptz` | no | `now()` | |

- Primary key: `id` — fixed. Partitioned `BY RANGE (id)`, monthly (section 5).
- No other unique constraint is possible on this table (section 5.2). In particular `attempt_id` is unique by
  construction (a fresh UUIDv7 per call) and is verified by reconciliation, not by a constraint.
- Foreign keys — proposed: `org_id` → `organizations(id)`, `api_key_id` → `api_keys(id)`, `model_id` →
  `models(id)`, `provider_model_id` → `provider_models(id)`, `gateway_profile_id` →
  `gateway_profiles(id)`. These add five index look-ups and five shared row locks to the reservation
  transaction; the load test decides whether they stay declared (section 13).
- Checks — fixed: the value lists of `billing_mode`, `status` and `outcome`.
- Checks — proposed: `endpoint IN ('chat_completions','embeddings')`;
  `status NOT IN ('settled','released') OR outcome IS NOT NULL`;
  `status <> 'settling' OR settle_after IS NOT NULL`;
  `fault_domain IS NULL OR fault_domain IN ('caller','policy','provider','gateway')`.
- Checks of migration `0008`: the value lists of `termination_cause`, `settle_rule` and `pending_outcome`;
  `output_estimate >= 0`; and two that carry the charging rule:
  - `settle_rule IS NULL OR status NOT IN ('reserved','in_flight')`. A request that its process has not given up has
    no rule, so a crash leaves none.
  - `estimate_allowed` needs an empty `termination_cause`, an `output_estimate`, an `evidence_until` and a
    `pending_outcome` of `success`, `client_cancelled` or `content_filtered`.
- Privileges: `bdrouter_app` may insert a request, and may update only what Core writes after the insert: `status`,
  `outcome`, `termination_cause`, `settle_rule`, `pending_outcome`, `output_estimate`, `evidence_until`,
  `settle_after`, `served_provider`, `served_model`, `upstream_status`, `upstream_retries`,
  `fault_domain`, `http_status`, `error_type`, `error_code`, `first_byte_at`, `ttfb_ms`, `completed_at` and
  `duration_ms`. Identity, route, `attempt_id`, `output_cap` and the times of the insert stay as written. It may not
  delete a request (migration `0008`). `settle_attempts` belongs to `bdrouter_worker` since migration `0018`.
  `bdrouter_staff` only reads.
- Indexes, created by migration `0008` on the parent, so every partition gets them:
  `(settle_after) WHERE status IN ('settling','released') AND settle_after IS NOT NULL` (the worker);
  `(id) WHERE status IN ('reserved','in_flight')` (open requests).
- Indexes, created by migration `0016` on the parent for the request search of staff: `(org_id, id DESC)` (also for
  the request list of the console, `GET /orgs/{org_id}/requests`, which is not built); `(api_key_id, id DESC)`;
  `(attempt_id)` (the id that the gateway names in its log).

What deferred settlement may do. An estimate may be charged only after a success without usable usage, and only the
process that saw the success knows that. It therefore writes the permission in the statement that sets the status
`settling`. The worker cannot find it out later: the gateway's evidence looks the same after a crash of Core. One
estimate needs no rule, because the serving process settles it itself, at most at the hold: a stream that the gateway
ended for silence, with a count that the gateway marked as estimated.

| `settle_rule` | Written when | The worker may |
|---|---|---|
| `estimate_allowed` | The model answered, and its usage is missing, zero, marked as estimated, or impossible | charge usage that the provider reported, found in evidence, in full; else an estimate, never above the hold |
| `provider_usage_only`, or null | Core did not see how the call ended (`termination_cause` says why), or Core crashed, or the row is older than migration `0008` | charge only usage that the provider reported, found in evidence; else release without a charge |
| `manual_review` | The reported output is above the cap that Core sent | capture nothing. A critical item is opened, and the hold ends by its expiry |

These rules are the charging policy of [BILLING_DESIGN.md](./BILLING_DESIGN.md) sections 7 and 8. `manual_review` and
the treatment of impossible counts are working defaults (Q19 and Q22 there) that await the owner, like the policy
itself (OD-03).

Status transitions:

```mermaid
stateDiagram-v2
  [*] --> reserved
  reserved --> in_flight: dispatched to the gateway
  reserved --> released: dispatch did not happen
  in_flight --> settled: usage known, hold captured
  in_flight --> released: nothing billable or hold expired
  in_flight --> settling: usage not yet known, or manual review
  settling --> settled: evidence or permitted estimate
  settling --> released: nothing billable or hold expired
  released --> settled: late capture only
  settled --> [*]
  released --> [*]
```

How the request status relates to the hold status. The hold is the gate; the request status follows it in
the same transaction.

| Request status | Hold status | Meaning |
|---|---|---|
| `reserved`, `in_flight`, `settling` | `held` | The request is open and its hold encumbers the wallet. |
| `settled` | `captured` | Exactly one `usage_records` row exists (invariant I4). |
| `released` | `released` | Nothing was charged. There is no `usage_records` row, or one with a zero charge (for example to record absorbed provider cost). A release by the worker of a request that was dispatched also raises a reconciliation item (`released_after_platform_fault`, `warning`). |
| `released` with outcome `abandoned` | `expired` | The sweeper closed the hold because no usage was found that may be charged (`closed_by = sweeper`), and raised a reconciliation item (`hold_expired`, `warning`). An expired hold always puts its request in `released` with outcome `abandoned`. |
| `settled` (after `released`) | `captured` (after `expired`) | Late capture by the worker (`closed_by = worker`): evidence arrived after expiry, within the 24 hours of `evidence_until`. This is the only transition out of `released`; a request whose hold is `released` stays released. The charge is posted, the wallet's `reserved_micros` is not touched again, the outcome is replaced, and a reconciliation item is raised (`late_capture`, `info`). |

The database does not compare the two rows, because no constraint can see both. R2 does, with the item codes
`request_never_closed` and `hold_request_mismatch` (section 6).

#### `usage_records`

The per-request system of record for usage and for what was charged. There is one row per settled request,
and optionally a zero-charge row for a released one. A row is written in the transaction that closes the
hold and is never changed afterwards.

The token columns hold only counts from 0 to 2,147,483,647, the range of `integer`. When the gateway reports a
count outside it for an answered request, Core treats the usage as unknown: it raises an alert and parks the request
with the rule `estimate_allowed`. The worker then uses the evidence if that is usable, else an estimate of at most
the hold, marked as an estimate. This is a working default that awaits the owner
([BILLING_DESIGN.md](./BILLING_DESIGN.md) section 7.1, Q22).

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `request_id` | `uuid` | no | | The id of the `inference_requests` row. Primary key and partition key. |
| `org_id` | `uuid` | no | | |
| `api_key_id` | `uuid` | no | | |
| `model_id` | `uuid` | no | | |
| `provider_model_id` | `uuid` | no | | |
| `billing_mode` | `text` | no | | `managed`, `byok`. |
| `input_tokens` | `integer` | no | `0` | Input tokens. The gross figure ([BILLING_DESIGN.md](./BILLING_DESIGN.md) section 4.1), which includes cached read and cached write tokens, as the gateway reports it (BF-41; Verified (main; identifier present at tag)). The uncached part is derived, not stored. |
| `output_tokens` | `integer` | no | `0` | Output tokens, reasoning tokens included. |
| `cached_read_tokens` | `integer` | no | `0` | Part of `input_tokens`. |
| `cached_write_tokens` | `integer` | no | `0` | Part of `input_tokens`. |
| `reasoning_tokens` | `integer` | no | `0` | Part of `output_tokens`; informational, already billed as output. |
| `total_tokens` | `integer` | no | `0` | |
| `usage_source` | `text` | no | | `provider_reported`, `gateway_reported`, `gateway_estimated`, `core_estimate`, `none` (ADR-15, the usage source hierarchy). |
| `estimated` | `boolean` | no | `false` | True when any part of the usage is an estimate. |
| `estimation_detail` | `jsonb` | yes | | How the estimate was made (section 1.3). Null when `estimated` is false. |
| `provider_cost_usd` | `numeric(20,10)` | no | | Provider cost of the usage the customer was charged for, computed by Core from the pinned `provider_price_versions` row. `0` on a zero-charge record. Stored rounded half up to ten decimal places; a reporting value, never an input to the charge. |
| `absorbed_cost_usd` | `numeric(20,10)` | yes | | Provider cost that BDRouter bears with no customer charge, when a figure is known (for example a stream truncated by the provider); null when no figure is known. Disjoint from `provider_cost_usd`: the total provider cost (COGS) of a request is `provider_cost_usd + coalesce(absorbed_cost_usd, 0)`. Margin, R4, R6 and the per-provider spend-rate alarm use that sum. Stored rounded half up to ten decimal places. |
| `list_price_usd` | `numeric(20,10)` | no | | The customer price in USD before conversion. Stored rounded half up to ten decimal places; a reporting value, never an input to the charge. |
| `charge_micros` | `bigint` | no | | What was charged to the wallet, in wallet currency. Zero is allowed. |
| `hold_micros` | `bigint` | no | | The hold (`amount_micros` of the reservation) at the moment it was closed. |
| `overage_micros` | `bigint` | no | `0` | The part of the charge above the hold; zero in the normal case. |
| `currency` | `char(3)` | no | | Wallet currency of `charge_micros`, `hold_micros` and `overage_micros`. |
| `fx_rate_id` | `uuid` | no | | The exchange-rate version pinned at reservation. |
| `provider_price_version_id` | `uuid` | no | | The provider price version pinned at reservation. |
| `model_price_version_id` | `uuid` | no | | The list price version pinned at reservation. |
| `ledger_transaction_id` | `uuid` | yes | | The `usage_capture` transaction. Null exactly when `charge_micros = 0`. |
| `created_at` | `timestamptz` | no | `now()` | The time of settlement, which can be later than the request. |

- Primary key: `request_id` — fixed. Partitioned `BY RANGE (request_id)`, monthly, with the same bounds as
  `inference_requests`, so a usage record always lands in the partition of its request's month, however late
  it is settled. The primary key is the third guard against charging a request twice, after the reservation
  gate and the ledger idempotency key.
- Foreign keys — proposed: `fx_rate_id` → `fx_rates(id)`; `provider_price_version_id` →
  `provider_price_versions(id)`; `model_price_version_id` → `model_price_versions(id)`;
  `ledger_transaction_id` → `ledger_transactions(id)`, declared `DEFERRABLE INITIALLY DEFERRED` because the
  settlement transaction inserts the usage record (step 3 of section 7.3) before the ledger transaction it
  references (step 4). `request_id` is a logical reference (section 5.5).
- Checks — fixed: the value lists of `billing_mode` and `usage_source`.
- Checks — proposed: `(charge_micros > 0) = (ledger_transaction_id IS NOT NULL)` (the constraint form of
  "a zero charge has no ledger transaction"); `charge_micros >= 0`; `hold_micros >= 0`;
  `overage_micros >= 0`; all token counts non-negative;
  `usage_source NOT IN ('gateway_estimated','core_estimate') OR estimated`;
  `usage_source <> 'none' OR charge_micros = 0`; `provider_cost_usd >= 0`;
  `absorbed_cost_usd IS NULL OR absorbed_cost_usd >= 0`; `charge_micros > 0 OR provider_cost_usd = 0` (a
  zero-charge record carries its cost only in `absorbed_cost_usd`). Migration `0006` also refuses `NaN` in the three
  USD columns. Migration `0009` adds `list_price_usd >= 0` and `currency ~ '^[A-Z]{3}$'`.
- Indexes: `(ledger_transaction_id) WHERE ledger_transaction_id IS NOT NULL` (verification of invariant I7; migration
  `0009`); a BRIN index on `(created_at)` (the spend alarm reads the last hour every minute; migration `0018`).
  Planned, not created: `(org_id, request_id DESC)` (usage detail in the console and in the admin search).
- Recommended in addition to the fixed append-only list: `UPDATE` and `DELETE` on this table are granted to no role of a
  running process. Since migration `0018` `bdrouter_app` only inserts, and `bdrouter_worker` also reads. `bdrouter_staff`
  only reads. No lifecycle step changes a usage record after it is written.
- Use: the per-provider spend-rate alarm (built in Phase 4) and the margin reconciliation (R6), both computed from
  `provider_cost_usd + coalesce(absorbed_cost_usd, 0)`, and the comparison with gateway evidence (R3). R3 and R6 read
  this table by id range, which is a time range (section 5.6). The alarm reads it by `created_at`, the time of
  settlement, which is what the BRIN index is for. It also counts the cost of requests that are not settled and of
  platform-initiated gateway calls, which have no row here (section 12.2; [BILLING_DESIGN.md](./BILLING_DESIGN.md)
  section 15.4).

#### `usage_rollups_hourly` and `usage_rollups_daily`

Planned, not created. Aggregates for the usage screens and for reporting. The two tables have the same columns;
only the bucket width differs. They are **derived data**: the worker recomputes a whole bucket from
`inference_requests` joined with `usage_records` whenever an outbox event marks that bucket dirty. The write is an
idempotent upsert of the recomputed totals, never an increment, so a redelivered event cannot double-count, and
both tables can be rebuilt from scratch at any time. A customer's balance is always read from `wallets`, never from
a rollup.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `bucket_start` | `timestamptz` | no | | Start of the hour or of the day. |
| `org_id` | `uuid` | no | | |
| `api_key_id` | `uuid` | no | | |
| `model_id` | `uuid` | no | | |
| `provider_id` | `uuid` | no | | |
| `billing_mode` | `text` | no | | |
| `endpoint` | `text` | no | | |
| `requests` | `bigint` | no | `0` | Requests that reached reservation. |
| `errors` | `bigint` | no | `0` | Requests whose outcome is an error. |
| `cancelled` | `bigint` | no | `0` | Requests whose outcome is `client_cancelled`. |
| `input_tokens` | `bigint` | no | `0` | Gross: includes cached read and cached write tokens, as in `usage_records`. |
| `output_tokens` | `bigint` | no | `0` | Includes reasoning tokens. |
| `cached_read_tokens` | `bigint` | no | `0` | |
| `cached_write_tokens` | `bigint` | no | `0` | |
| `reasoning_tokens` | `bigint` | no | `0` | |
| `charge_micros` | `bigint` | no | `0` | |
| `currency` | `char(3)` | no | | Currency of `charge_micros`. |
| `provider_cost_usd` | `numeric(20,10)` | no | `0` | Sum of `usage_records.provider_cost_usd` (cost of charged usage). |
| `absorbed_cost_usd` | `numeric(20,10)` | no | `0` | Sum of `coalesce(usage_records.absorbed_cost_usd, 0)`. The two columns are disjoint; total provider cost of the bucket is their sum, which is what margin reports use. |
| `latency_ms_sum` | `bigint` | no | `0` | Divide by `requests` for the mean. |
| `ttfb_ms_sum` | `bigint` | no | `0` | |

- Primary key — proposed: `(org_id, bucket_start, api_key_id, model_id, provider_id, billing_mode,
  endpoint)`. The seven key columns are the fixed dimensions; putting `org_id` first makes the key serve the
  console query `GET /orgs/{org_id}/usage` directly.
- Index: `(bucket_start)` (platform-wide reports and the recompute job).
- No foreign keys: these are derived rows that are deleted and rebuilt.
- Open points (section 14.2): `currency` is a measure in the shared design, not a key column, which is
  sufficient while an organization has one wallet currency; which timestamp assigns a request to a bucket;
  and the time zone of the daily bucket.

#### `request_rejections_hourly`

Planned, not created. Counts of requests rejected before reservation, so that the console can answer "why are my
calls failing". Core accumulates the counts in process memory and flushes them periodically; the table is
**approximate by design** (a crash loses the unflushed counts) and is never used for billing.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `bucket_start` | `timestamptz` | no | | Start of the hour. |
| `org_id` | `uuid` | no | | Only rejections that can be attributed to an organization are counted here. |
| `api_key_id` | `uuid` | yes | | Null when the rejection is not attributable to one key. |
| `error_code` | `text` | no | | The error `code` returned, for example `insufficient_balance` or `rate_limit_exceeded`. |
| `count` | `bigint` | no | | |

- Unique — proposed: `UNIQUE NULLS NOT DISTINCT (bucket_start, org_id, api_key_id, error_code)`. A flush is
  an upsert that adds to `count`. There is no primary key because `api_key_id` is nullable.
- Index: `(org_id, bucket_start)`.
- Note: a rejection that cannot be attributed to an organization (an unknown or malformed key) has no row
  here; bursts of those are recorded in `security_events`.

### 4.8 Payments

No payment gateway has been chosen or assumed (ADR-22; owner decision OD-04). The launch payment path is the
**manual top-up claim**: the customer pays by bank transfer or mobile financial service outside BDRouter,
submits a claim, and a staff member with the finance capability verifies it against the statement before the
wallet is credited. The same tables carry gateway payments later. The state machines and the posting rules
are in [BILLING_DESIGN.md](./BILLING_DESIGN.md).

#### `payment_intents`

One attempt to add money to a wallet.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `org_id` | `uuid` | no | | |
| `wallet_id` | `uuid` | no | | |
| `provider` | `text` | no | | A gateway code, or `manual`. |
| `method` | `text` | no | | For example `bank_transfer` or `mfs_manual`, or a gateway's own method. |
| `charged_micros` | `bigint` | no | | What the payer pays. |
| `credit_micros` | `bigint` | no | | What the wallet receives. |
| `tax_micros` | `bigint` | no | `0` | Tax included in the payment. Zero unless owner decision OD-05 says tax is collected at top-up. |
| `gateway_fee_micros` | `bigint` | yes | | The fee the gateway keeps on the merchant side; known only from the gateway's settlement report. |
| `currency` | `char(3)` | no | | Must equal the wallet's currency. |
| `status` | `text` | no | | `initiated`, `pending`, `needs_review`, `succeeded`, `failed`, `cancelled`, `expired`, `rejected`. |
| `verified_amount_micros` | `bigint` | yes | | The amount confirmed by server-side verification (a gateway query, or the staff check of the statement). |
| `verified_at` | `timestamptz` | yes | | |
| `refunded_micros` | `bigint` | no | `0` | Total refunded so far. |
| `charged_back_micros` | `bigint` | no | `0` | Total charged back so far. |
| `provider_reference` | `text` | yes | | The gateway's transaction id. For `manual`: the bank or mobile-wallet transaction id, which must be present before approval. |
| `payer_reference` | `text` | yes | | What identifies the payer on the paying side. Personal data; minimised. |
| `merchant_reference` | `text` | no | | BDRouter's own reference for this intent, generated by Core. |
| `ledger_transaction_id` | `uuid` | yes | | The `topup` transaction, once credited. |
| `requested_by_user` | `uuid` | yes | | The customer user who started the top-up; null for a staff-entered top-up. |
| `approval_request_id` | `uuid` | yes | | The approval of kind `manual_topup` behind a staff-entered top-up; always null for a customer-filed claim. |
| `rejected_reason` | `text` | yes | | |
| `reviewed_by_staff_id` | `uuid` | yes | | The staff user with the finance capability who decided a customer-filed manual claim. Null for gateway payments and for staff-entered top-ups, whose decision is on the approval request. |
| `reviewed_at` | `timestamptz` | yes | | When staff reviewed a manual claim (approval or rejection). |
| `metadata` | `jsonb` | no | `'{}'` | Non-sensitive context. |
| `created_at` | `timestamptz` | no | `now()` | |
| `updated_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Foreign keys: `org_id` → `organizations(id)`; `wallet_id` → `wallets(id)`;
  `ledger_transaction_id` → `ledger_transactions(id)`; `requested_by_user` → `users(id)`;
  `approval_request_id` → `approval_requests(id)`; `reviewed_by_staff_id` → `staff_users(id)`.
- Unique — fixed: `merchant_reference`.
- Partial unique index — fixed:
  `(provider, method, provider_reference) WHERE status NOT IN ('rejected','cancelled','expired')`. It
  guarantees that one bank or mobile-wallet transaction can credit a wallet only once, whoever approves it,
  while a rejected, cancelled or expired intent does not block its reference, so a corrected claim can be
  filed. Rows whose `provider_reference` is still null do not collide with each other.
- Checks — fixed: the `status` list; `charged_micros = credit_micros + tax_micros`;
  `refunded_micros + charged_back_micros <= credit_micros`.
- Checks — proposed: amounts positive or non-negative as appropriate;
  `provider <> 'manual' OR status <> 'succeeded' OR provider_reference IS NOT NULL`;
  `status <> 'succeeded' OR (verified_at IS NOT NULL AND verified_amount_micros IS NOT NULL AND
  verified_amount_micros = charged_micros AND ledger_transaction_id IS NOT NULL)`;
  `status <> 'rejected' OR rejected_reason IS NOT NULL`;
  `provider <> 'manual' OR requested_by_user IS NULL OR status NOT IN ('succeeded','rejected') OR
  (reviewed_by_staff_id IS NOT NULL AND reviewed_at IS NOT NULL)` (a decided customer claim names its
  reviewer); `requested_by_user IS NULL OR approval_request_id IS NULL` (a customer claim never carries an
  approval request); a composite foreign key `(wallet_id, currency)` → `wallets(id, currency)`.
- Note on the verified amount: the check above ties what is credited to what was verified, so a staff member
  cannot record a small verified amount on a large claim and still credit the claim. A claim whose verified
  amount differs from the claimed amount is rejected; the customer files a corrected claim, which the
  partial unique index permits. `needs_review` is used by gateway payments only.
- Note on the review of a customer claim: the maker is the customer and the checker is one staff user with
  the finance capability. The review creates no `approval_requests` row; it is recorded on the intent
  (`reviewed_by_staff_id`, `reviewed_at`, `verified_amount_micros`, `verified_at`, `rejected_reason`) and in
  the audit log, and it appears in the daily review list. A top-up entered by staff without a customer claim
  needs an approval of kind `manual_topup` instead.
- Proposed rule: `provider_reference` is normalised (trimmed, case-folded) before it is stored, so the same
  transaction id cannot be entered twice in two spellings.
- Indexes: `(org_id, id DESC)` (top-up list in the console);
  `(created_at) WHERE status IN ('pending','needs_review')` (the staff review queue);
  `(reviewed_at) WHERE reviewed_by_staff_id IS NOT NULL` (the daily review list of claim reviews);
  `(updated_at) WHERE status IN ('initiated','pending')` (the polling job that closes intents whose
  notification never arrives; gateway phase).
- Note: there are no "refunded" or "charged back" statuses. Refund and chargeback state is derived from the
  two amount columns, so a partly refunded payment needs no special state.

#### `payment_events`

The inbox for notifications from a payment gateway. Each notification is stored, de-duplicated, before it is
processed. The table is written only once a gateway adapter exists; manual top-ups do not use it.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `provider` | `text` | no | | |
| `provider_event_id` | `text` | yes | | The gateway's own event id, when it supplies one. |
| `dedupe_key` | `text` | no | | The gateway's event id, or a hash of the canonical payload when the gateway supplies none. |
| `payment_intent_id` | `uuid` | yes | | Null when the event cannot be matched to an intent. |
| `signature_valid` | `boolean` | no | | Result of verifying the notification's signature. An invalid event is stored but never acted on. |
| `payload` | `jsonb` | no | | Minimised: no card or mobile-wallet credentials. |
| `received_at` | `timestamptz` | no | `now()` | |
| `processed_at` | `timestamptz` | yes | | |
| `processing_result` | `text` | yes | | |

- Primary key: `id`. Foreign key: `payment_intent_id` → `payment_intents(id)`.
- Unique — fixed: `(provider, dedupe_key)`. A replayed notification hits this constraint and is ignored.
- Indexes: `(payment_intent_id)`; `(received_at) WHERE processed_at IS NULL` (the processing queue).
- Note: an event never credits a wallet by itself. The intent's status is derived only from server-side
  verification.

#### `refunds`

A refund is always against one payment intent.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `payment_intent_id` | `uuid` | no | | The currency of the refund is the intent's currency. |
| `amount_micros` | `bigint` | no | | |
| `status` | `text` | no | `'requested'` | `requested`, `approved`, `processing`, `succeeded`, `failed`, `rejected`. |
| `provider_reference` | `text` | yes | | The reference of the payout on the paying side. |
| `reason` | `text` | no | | |
| `approval_request_id` | `uuid` | yes | | The approval of kind `refund`; set when the refund is submitted for approval. |
| `ledger_transaction_id` | `uuid` | yes | | The `refund` transaction, posted on approval. |
| `payout_ledger_transaction_id` | `uuid` | yes | | The `refund_payout` transaction, posted when the money has left. |
| `created_at` | `timestamptz` | no | `now()` | |
| `updated_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. Foreign keys: `payment_intent_id` → `payment_intents(id)`; `approval_request_id` →
  `approval_requests(id)`; `ledger_transaction_id`, `payout_ledger_transaction_id` →
  `ledger_transactions(id)`.
- Check — fixed: the `status` list.
- Checks — proposed: `amount_micros > 0`;
  `status IN ('requested','rejected') OR ledger_transaction_id IS NOT NULL`;
  `status <> 'succeeded' OR payout_ledger_transaction_id IS NOT NULL`.
- Indexes: `(payment_intent_id)`; `(created_at) WHERE status IN ('requested','approved','processing')`.
- Note: the refund policy itself is owner decision OD-06. The admission rule that prevents a refund from
  exceeding the refundable balance is shown in section 7.4.

### 4.9 Operations

All tables of this section exist: `outbox_events`, `reconciliation_runs` and `reconciliation_items` since migration
`0010`, `system_settings` since `0011`, `audit_logs`, `audit_chain`, `audit_head_exports` and `security_events` since
`0014`, `idempotency_keys` since `0015`, and `gateway_observations` since `0018`.

#### `audit_logs`

The record of who changed what. Every write through the admin API produces a row, and so do the customer
actions that matter for security or money (for example creating or revoking an API key, or changing a
second factor), in the same transaction as the change. When staff read the data of customers, that is a row too.
Append-only and hash-chained (section 8). The inference path writes no audit rows.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `seq` | `bigint` | no | | Position in the hash chain; strictly increasing without gaps. Set by the trigger. |
| `actor_type` | `text` | no | | `user`, `staff`, `system`. |
| `actor_id` | `uuid` | yes | | Null exactly for `system`: a job, or the operator commands. |
| `org_id` | `uuid` | yes | | The organization concerned, when there is one. |
| `action` | `text` | no | | For example `api_key.created`, `approval_request.approved`, `organization.status_changed`, `wallet.viewed`. The vocabulary is in code (`apps/core/internal/audit`), except `provider_model.cap_withdrawn`, which `withdraw_output_cap()` writes (section 2.4). |
| `target_type` | `text` | no | | |
| `target_id` | `text` | yes | | Usually a UUID in text form; text because some targets (a system setting) have a text key (proposed type). |
| `ip` | `inet` | yes | | Personal data. |
| `user_agent` | `text` | yes | | |
| `before` | `jsonb` | yes | | Changed fields before the change, without secrets (section 8.4). |
| `after` | `jsonb` | yes | | Changed fields after the change, or the context of a view, without secrets. |
| `prev_hash` | `bytea` | no | | `row_hash` of the row with `seq − 1`; 32 zero bytes for the first row. Set by the trigger. |
| `row_hash` | `bytea` | no | | SHA-256 over `prev_hash` and a canonical serialisation of this row. Set by the trigger. |
| `created_at` | `timestamptz` | no | | Time of the insert (`clock_timestamp()`), set by the trigger. |

- Primary key: `id`. Unique: `seq` (the chain needs it).
- Check — fixed: `actor_type IN ('user','staff','system')`. Migration `0014` adds: `action` and `target_type` are not
  empty; `before` and `after` are JSON objects; `(actor_type = 'system') = (actor_id IS NULL)`.
- No foreign keys: an audit row must be writable about any row and must outlive it.
- Indexes: `(org_id, id DESC) WHERE org_id IS NOT NULL`; `(actor_type, actor_id, id DESC)`;
  `(target_type, target_id)`.
- Not partitioned in the first release (section 5.4). Append-only: `bdrouter_app` and `bdrouter_staff` have `INSERT` of
  every column except the four that the trigger sets. `bdrouter_staff` and `bdrouter_worker` have `SELECT`;
  `bdrouter_app` lost it with migration `0018`. The trigger `append_only` refuses `UPDATE`, `DELETE` and `TRUNCATE`
  for every role.
- The trigger `actor` (function `check_actor()`, migration `0017`) ties `actor_type` to the role: `bdrouter_app` writes
  `user` only, `bdrouter_staff` writes `staff` and `system`, and any other role needs the rights of the table owner. So
  `bdrouter_worker` writes no row itself; the functions of section 2.4 write those of the jobs. One
  exception: `bdrouter_app` may write the row `secrets.totp_keys_rotated` about the secrets of customers, without an
  organization, a target id or a `before`, because `rotate-totp-keys` seals them with that role. The trigger compares the
  type and not the person: `actor_id` is what the process says. The test is `TestTheActorFitsTheRole`.
- An `id` that exists is an error (`unique_violation`), also with `ON CONFLICT DO NOTHING` (section 8.3).

#### `audit_chain`

One row: the end of the audit chain. Every insert into `audit_logs` locks it until its transaction ends (section 8.3).

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `one` | `boolean` | no | `true` | Always true, so there is at most one row. |
| `seq` | `bigint` | no | | `seq` of the newest audit row; `0` before the first. |
| `row_hash` | `bytea` | no | | Its `row_hash`; 32 zero bytes before the first. |

- Primary key: `one`. Check: `one`.
- No role except the owner has a privilege on this table. Only the trigger function `chain_audit_row()` uses it.

#### `audit_head_exports`

The heads of the chain that were written outside the database. The proof is the copy outside, because whoever can
rewrite the log can rewrite this list. The list serves one purpose: a head in it that the copy lacks shows that the
copy was lost or cut.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `seq` | `bigint` | no | | |
| `row_hash` | `bytea` | no | | |
| `exported_at` | `timestamptz` | no | `now()` | |

- Primary key: `seq`. Foreign key: `seq` → `audit_logs(seq)`. Check: `row_hash` has 32 bytes.
- Append-only: `bdrouter_worker` has `SELECT`, and `INSERT` of `seq` and `row_hash`; `bdrouter_app` has no right since
  migration `0018`. The trigger `append_only` refuses
  the rest, as on `audit_logs`.

#### `security_events`

Security-relevant events that are not changes to data: failed logins, failed second-factor checks, bursts of
failed API key authentication, revoked sessions, staff logins, denied permissions. It is the retained
forensic trail for activity that never reaches `audit_logs` or `inference_requests`.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `kind` | `text` | no | | Known values: `login_failed`, `mfa_failed`, `key_auth_failed_burst`, `session_revoked`, `staff_login`, `permission_denied`. The list is expected to grow. |
| `actor_type` | `text` | no | | The kind of principal involved: `user`, `staff`, `system`, as in `audit_logs`. |
| `actor_id` | `uuid` | yes | | Null when the principal is unknown (a failed login for an unknown e-mail address). |
| `org_id` | `uuid` | yes | | |
| `ip` | `inet` | yes | | Personal data. |
| `detail` | `jsonb` | no | `'{}'` | Context; never a submitted password, a full key or a token. |
| `created_at` | `timestamptz` | no | `now()` | |

- Primary key: `id`. No foreign keys.
- Checks (migration `0014`): `kind` is restricted to the known list and the list is extended by migration; the list of
  `actor_type`; `detail` is a JSON object.
- Indexes: `(kind, id DESC)`; `(ip, id DESC)`; `(org_id, id DESC) WHERE org_id IS NOT NULL`;
  `(actor_id, id DESC) WHERE actor_id IS NOT NULL`; `(created_at)` (clean-up).
- Append-only for the runtime roles: `bdrouter_app` and `bdrouter_staff` have `INSERT` of every column except
  `created_at` and nothing else. No process of BDRouter reads the table; `bdrouter_ro` can. The trigger `actor`
  applies here as on `audit_logs`, without the exception (migration `0017`). Expired rows are removed by the
  maintenance function of section 2.4.
- Note: one row is written per *burst* of failed key authentication, not per failed request, so that an
  attacker cannot fill the table.

#### `idempotency_keys`

Makes `POST` requests on the management and admin APIs safe to retry. The contract (header name, status
codes) is defined in [API_SPECIFICATION.md](./API_SPECIFICATION.md).

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `scope` | `text` | no | | `principal:org:method:route`. The principal is `user:<id>`, `staff:<id>` or `anonymous`; the organization is `-` when there is none; the route has the identifiers of the path filled in. The key is unique only within its scope, so two tenants that happen to send the same key never meet. |
| `key` | `text` | no | | The value of the `Idempotency-Key` header. |
| `request_hash` | `bytea` | no | | Keyed hash (HMAC-SHA-256) of the request body; the same key with a different body is refused. |
| `state` | `text` | no | | `in_progress`, `completed`. |
| `resource_type` | `text` | yes | | What the first execution created. |
| `resource_id` | `uuid` | yes | | |
| `response_status` | `integer` | yes | | |
| `response_body` | `jsonb` | yes | | Stored **only** for endpoints on an explicit allow-list of responses that contain no secret. |
| `locked_until` | `timestamptz` | yes | | While in the future, a second caller with the same key is told to retry later. One minute after the claim. |
| `created_at` | `timestamptz` | no | `now()` | |
| `expires_at` | `timestamptz` | no | | 24 hours after the claim (working default, OD-14). |

- Primary key: `(scope, key)` — fixed.
- Check — fixed: `state IN ('in_progress','completed')`. Migration `0015` adds: `key` has 1 to 255 characters;
  `response_status` is 200 to 599; a `completed` row has a `response_status`; an `in_progress` row has `locked_until`
  and none of the four result columns.
- Index: `(expires_at)` (clean-up).
- Privileges: `bdrouter_app` and `bdrouter_staff` may insert, read and delete, and update `state`, the four result
  columns and `locked_until`. Row-level security (migration `0017`) shows each of them its own rows only: a scope that
  begins with `staff:` belongs to `bdrouter_staff`, every other to `bdrouter_app` and its member `bdrouter_worker`.
  The worker deletes the expired rows of both with a function (section 2.4). The test is `TestEachAPIHasItsOwnKeys` in
  `apps/core/internal/idempotency`.
- Rule — fixed: endpoints whose response contains a secret (API key creation and rotation, TOTP enrolment,
  recovery-code generation, creation of a staff user, later bring-your-own-key creation) never store the response. A
  replay of such a request returns 409 `idempotency_replay` with the resource id and without the secret.
- Note: the first release does not de-duplicate retries of *inference* calls; an inference idempotency
  table is planned for later (section 11).

#### `outbox_events`

The transactional outbox. A row is inserted **inside** the business transaction that causes it (for example
the settlement transaction), so an event exists if and only if the change was committed. The worker
delivers events after commit, at least once; consumers are idempotent.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `topic` | `text` | no | | What happened: `request_settled` or `request_released`. A new topic comes with a migration that extends the list. |
| `payload` | `jsonb` | no | | Identifiers only. |
| `created_at` | `timestamptz` | no | `now()` | |
| `available_at` | `timestamptz` | no | `now()` | Earliest delivery time; moved forward on a failed attempt. |
| `attempts` | `integer` | no | `0` | |
| `processed_at` | `timestamptz` | yes | | |

- Primary key: `id`.
- Checks (migration `0010`): the list of `topic`; `payload` is a JSON object; `attempts >= 0`.
- Index: `(available_at, id) WHERE processed_at IS NULL` (the worker claims a batch with
  `FOR UPDATE SKIP LOCKED`).
- Privileges: `bdrouter_app` may only insert. Since migration `0018`, reading, deleting and the update of `available_at`,
  `attempts` and `processed_at` belong to `bdrouter_worker`. An insert of `edge` therefore cannot use `RETURNING`.
- Writers: every transaction that closes a hold, whoever the closer is, inserts one event as its last statement.
- Consumer: a job of the worker takes up to 100 events at a time. For both topics it checks the closed request with
  the rules of R1 and R2 that concern one request, and moves `api_keys.last_used_at` forward. A claim also moves
  `available_at` by a back-off from 1 to 64 minutes, so an event whose processing failed comes back. An event that is
  older than 15 minutes raises an alert.
- Processed events are deleted 7 days after `processed_at`, by the daily full run of R1.
- Planned consumers, not built: rollup recomputation and low-balance notices.

#### `reconciliation_runs`

One execution of a reconciliation job over a time window.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `kind` | `text` | no | | `ledger_integrity` (R1), `request_settlement` (R2), `gateway_evidence` (R3 and R3b), `margin` (R6), `provider_invoice` (R4), `payments` (R5). |
| `window_start` | `timestamptz` | no | | |
| `window_end` | `timestamptz` | no | | |
| `status` | `text` | no | `'running'` | `running`, `succeeded`, `failed`. |
| `summary` | `jsonb` | yes | | Counts and totals. Null for a failed run. The keys written today are listed below. For `gateway_evidence` runs (planned) it also holds the count and cost per provider of platform-initiated calls (the platform expense); the summary keys are proposed. |
| `started_at` | `timestamptz` | no | `now()` | |
| `finished_at` | `timestamptz` | yes | | |

- Primary key: `id`.
- Checks — fixed: the value lists of `kind` and `status`. Proposed: `window_end > window_start`. Migration `0010` adds
  that `finished_at` is null exactly while the status is `running`, and that `summary` is a JSON object.
- Index: `(kind, window_start DESC)`.
- Privileges: `bdrouter_worker` may read, insert `id`, `kind`, `window_start` and `window_end`, and update `status`,
  `summary` and `finished_at`. `bdrouter_app` has no right since migration `0018`.
- Built in Phase 2: the kinds `ledger_integrity` and `request_settlement`. The other four are in the list, and nothing
  writes them yet.
- A full run reads everything and has `window_start` 1970-01-01. It is due when none has succeeded for 24 hours. Any
  other run is incremental: its window starts where the last successful run of its kind ended.
- Keys of `summary`: `found` (violations by item code), `opened` (new items), `truncated` (checks that reached their
  limit of 1,000 findings), `checkpoints` (new checkpoints, for `ledger_integrity`). For `request_settlement` also
  `dropped_records` (the gateway's counter of lost evidence), `evidence_incomplete` (the counter has changed since
  the last run) and `evidence_unknown` (the gateway did not answer).

#### `reconciliation_items`

One discrepancy, or one fact worth a human look.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `id` | `uuid` | no | | |
| `run_id` | `uuid` | yes | | The run that found the item. Proposed nullable: the settlement path also raises items outside any run (an expired hold, a late capture, a release of a dispatched request by the worker, an output above the cap), and so does the consumer of the outbox. |
| `code` | `text` | no | | What was found, in lower-case snake case (migration `0010`). The codes in use are listed below. |
| `subject_type` | `text` | no | | `inference_request`, `wallet`, `ledger_transaction`, `ledger_account`, `gateway`. The phases that build payments and the comparison with the gateway's logs extend the list. |
| `subject_id` | `text` | no | | Text, because the subject can be a gateway log row that has no Core identifier (proposed type). |
| `expected` | `jsonb` | yes | | What Core's records say. |
| `observed` | `jsonb` | yes | | What the other source says (a snapshot of the evidence). |
| `delta_micros` | `bigint` | yes | | The monetary difference, when there is one. |
| `currency` | `char(3)` | yes | | Currency of `delta_micros`; present exactly when the difference is (migration `0010`). |
| `severity` | `text` | no | | `info`, `warning`, `critical`. |
| `status` | `text` | no | `'open'` | `open`, `resolved`, `ignored`. |
| `resolution_ledger_transaction_id` | `uuid` | yes | | The correcting ledger transaction, when the resolution moved money. |
| `resolved_by` | `uuid` | yes | | Staff user. |
| `created_at` | `timestamptz` | no | `now()` | |
| `resolved_at` | `timestamptz` | yes | | |
| `opened_by` | `text` | no | `current_user` | The database role that opened the item (migration `0018`). Nobody may write it. |

- Primary key: `id`. Foreign keys: `run_id` → `reconciliation_runs(id)`;
  `resolution_ledger_transaction_id` → `ledger_transactions(id)`; `resolved_by` → `staff_users(id)`.
- Checks — fixed: the value lists of `severity` and `status`. Migration `0010` adds: the form of `code`, the list of
  `subject_type`, the form of `currency`; `(delta_micros IS NULL) = (currency IS NULL)`;
  `(status = 'open') = (resolved_at IS NULL)`; and an open item has no `resolved_by` and no
  `resolution_ledger_transaction_id`.
- Unique: `(code, subject_type, subject_id, opened_by) WHERE status = 'open'` (migration `0010`; `opened_by` since
  `0018`). A finding that several runs see stays one open item; Core inserts with `ON CONFLICT DO NOTHING`. The same
  finding of another role is an item of its own, so nobody silences reconciliation by opening its findings first.
- Check (migration `0018`): an item that `bdrouter_app` opened has the code `usage_above_cap`, the subject type
  `inference_request` and no `run_id`. That is the one finding that the edge sees itself.
- Indexes: `(run_id)`; `(severity, created_at) WHERE status = 'open'` (the work queue);
  `(subject_type, subject_id)`.
- Privileges: `bdrouter_app` and `bdrouter_worker` may insert every column except `status`,
  `resolution_ledger_transaction_id`, `resolved_by`, `created_at`, `resolved_at` and `opened_by`, so an item is always
  made open (migration `0017`). Only `bdrouter_worker` reads the table (migration `0018`). Resolving an item is a
  function of the Admin API, which is not built. It comes with a migration that grants `bdrouter_staff` the columns it
  changes.
- Rule: a correction is always a new ledger transaction referenced here, never an edit of existing rows.
- Codes in use:

  | Written by | Severity | Codes |
  |---|---|---|
  | Settlement (worker, sweeper, serving process) | as named | `late_capture` (`info`); `hold_expired` and `released_after_platform_fault` (`warning`); `usage_above_cap` (`critical`) |
  | R1 | `critical` | `ledger_unbalanced`, `wallet_balance_mismatch`, `wallet_reserved_mismatch`, `non_refundable_negative`, `checkpoint_mismatch`, `usage_without_capture`, `capture_without_usage`, `capture_amount_mismatch`, `posting_without_approval` |
  | R2 | `critical` | `request_without_usage`, `unexpected_usage`, `hold_overdue`, `request_never_closed`, `hold_request_mismatch` |

#### `system_settings`

Runtime configuration that staff may change without a deployment. Since migration `0019` the Admin API changes a value
(`PUT /system-settings/{key}`), with an audit row in the same transaction.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `key` | `text` | no | | |
| `value` | `jsonb` | no | | |
| `updated_by` | `uuid` | yes | | Staff user; null for values seeded by migration. |
| `updated_at` | `timestamptz` | no | `now()` | |

- Primary key: `key` — fixed. Foreign key: `updated_by` → `staff_users(id)`.
- Check `system_settings_value_check` (migration `0011`, replaced by `0015` and `0019`): only the ten keys below, and
  only a boolean or a whole number in the range of its key. A value that Core cannot use is refused when it is
  written, not when a customer sends a request.
- Privileges: `bdrouter_app` only reads. `bdrouter_staff` reads, and may update `value`, `updated_by` and
  `updated_at`. Only a migration adds or removes a key.
- Core keeps `reservation_safety_bps`, `platform_output_cap`, `max_request_duration` and `fx_max_age` for at most 30
  seconds. When it knows no value that recent and cannot read all four, it refuses inference with 503. The statement that
  admits a request reads `inference_drain` itself (section 7.1); a copy that is at most 1 second old only refuses
  earlier. The others are read each time they are needed.
- `updated_at` of `inference_drain` tells since when drain mode is on. It is taken after the locks of the change and
  not at the start of its transaction.

Keys that exist. A key arrives with a migration, together with the code that reads it. The values are working
defaults that await the owner.

| Key | Value | Allowed | Meaning |
|---|---|---|---|
| `reservation_safety_bps` | 500 | 0 to 10,000 | Safety margin added to every hold, in basis points. |
| `platform_output_cap` | 32,768 | 16 to 2,147,483,647 | Platform-wide upper bound of the output cap, in tokens. |
| `max_request_duration` | 300 | 1 to 300; Core accepts 270 to 300 | Longest call to the gateway, in seconds; an input of `wallet_reservations.expires_at` and of the lease. The shutdown grace of Core and the stop timeouts of its containers are built for 300, so a larger value needs more than a changed row. |
| `email_verification_required` | true | true, false | Whether a customer must verify the e-mail address before the first login (OD-12). |
| `single_operator_daily_cap_micros` | 0 | 0 to 9,007,199,254,740,991 | What one staff user may approve alone per day (UTC) and currency, in micros. `0` allows no request with an amount. A request without an amount is not capped (OD-17). |
| `approval_lifetime_hours` | 168 | 1 to 720 | Age at which an undecided approval request expires, in hours. |
| `inference_drain` | false | true, false | When on, the inference ingress refuses new requests with 503 and a `retry-after`, so that the gateway can be restarted (ADR-29). It never ends by itself. |
| `fx_max_age` | 168 | 1 to 720 | Largest age of the exchange rate in force, in hours. Above it new requests fail closed (section 4.5). |
| `price_guard_rail_bps` | 500 | 0 to 5,000 | Largest change of a price or an exchange rate that one staff user may approve alone, in basis points (section 4.2). |
| `provider_spend_alarm_usd_micros` | 20,000,000 | 1 to 9,007,199,254,740,991 | Cost of one provider in one hour above which an alert is raised, in millionths of a US dollar (20 USD). It stops nothing. |

Migration `0011` created the first three, `0015` the next three, `0019` the last four. The lower end of 270 seconds for
`max_request_duration` is a rule of Core and not of the table: the gateway gives up within that time.

Raising `price_guard_rail_bps` or `single_operator_daily_cap_micros` needs two people, an approval of the kind
`setting_change`, because one person who could raise them alone would not be bound by them. Lowering them, and every
other change, takes effect at once. This is a working default, awaiting the owner. Each change of these two, of
`fx_max_age`, of the level of the spend alarm and of drain mode raises an alert.

Residual risk. The rule is one of Core. The database lets `bdrouter_staff` write every value within its range, so whoever
takes over a staff process can raise both settings without an approval ([SECURITY.md](./SECURITY.md) section 5.5).

#### `gateway_observations`

What the worker last saw of the gateway (migration `0018`). `core-admin` has no route to the gateway and reads this table
for `GET /gateway/health`. There is one row for each thing that is watched, and it is overwritten.

| Column | Type | Null | Default | Notes |
|---|---|---|---|---|
| `gateway_instance` | `text` | no | | As in `gateway_profiles`. |
| `part` | `text` | no | | `liveness`, `canary`, `configuration`, `evidence`. |
| `subject` | `text` | no | `''` | The name of the profile for a canary, otherwise empty. |
| `status` | `text` | no | | `ok`, `failed`, `unknown`. `unknown` when the gateway was not asked or did not answer the question. |
| `reason` | `text` | yes | | One word of Core. |
| `detail` | `jsonb` | no | `'{}'` | `dropped_logs`, a number, for `evidence`; `differences`, the names of settings that differ, for `configuration`. |
| `checked_at` | `timestamptz` | no | | When the check began, by the clock of the database. An older result does not replace a newer one. |

- Primary key: `(gateway_instance, part, subject)`. No foreign keys.
- Checks: the lists of `part` and `status`; the form of `reason`; `detail` is an object with no other names, and each
  name in `differences` is short lower-case text. So neither a value of a setting nor text of the gateway can be
  stored.
- Privileges: `bdrouter_worker` reads, inserts, and updates the last four columns. `bdrouter_staff` reads.
  `bdrouter_app` has no right.
- The result of the check of each route is not here but on `model_routes` (section 4.4).

---

## 5. Partitioning strategy

### 5.1 Which tables, and by what key

| Table | Partitioned | Key | Granularity |
|---|---|---|---|
| `inference_requests` | yes | `RANGE (id)` — the UUIDv7 `request_id` | one partition per calendar month (UTC) |
| `usage_records` | yes | `RANGE (request_id)` — the same value | the same monthly bounds |
| every other table | no | | |

The bounds are UUID values computed from the first millisecond of each month. A UUIDv7 begins with the
48-bit Unix time in milliseconds, so the smallest possible id of a month is that timestamp followed by
zeros. Illustrative declaration (not a migration):

```sql
-- ILLUSTRATIVE ONLY.
CREATE TABLE inference_requests (
    id uuid NOT NULL,
    -- ... columns of section 4.7 ...
    PRIMARY KEY (id)
) PARTITION BY RANGE (id);

-- 2027-01-01T00:00:00Z = 1798761600000 ms = 0x01a2ce8bd400
-- 2027-02-01T00:00:00Z = 1801440000000 ms = 0x01a36e30f800
CREATE TABLE inference_requests_2027_01 PARTITION OF inference_requests
    FOR VALUES FROM ('01a2ce8b-d400-0000-0000-000000000000')
                 TO ('01a36e30-f800-0000-0000-000000000000');

CREATE TABLE inference_requests_default PARTITION OF inference_requests DEFAULT;
```

### 5.2 Why the partition key must be in every unique constraint

PostgreSQL enforces uniqueness on a partitioned table with one index per partition. It can therefore
guarantee uniqueness across the whole table only if rows with equal key values are certain to land in the
same partition, which is true only when the constraint includes every partition key column. A unique or
primary key constraint that omits the partition key is rejected.

This is why the two tables are partitioned by their primary key and not by `created_at`:

- If `usage_records` were partitioned by `created_at`, its key would have to be `(request_id, created_at)`.
  A request made in the last second of a month and settled in the next month would get a `created_at` in a
  different partition, and a second usage record for the same request would be accepted. The constraint
  that is supposed to stop a double charge would not stop it.
- Partitioned by `request_id`, the primary key `(request_id)` *is* the partition key. Each request id maps
  to exactly one partition, whenever it is settled, so the primary key is unique across the whole table.

The same reasoning limits what else can be unique: on these two tables no other column can carry a global
unique constraint. `inference_requests.attempt_id` is therefore indexed but not constrained.

### 5.3 Creating partitions ahead of time

- A worker job creates the partitions of both tables in advance. Recommended: keep at least the next two
  months in place at all times and run the job daily, so that a failed run has weeks, not hours, to be
  noticed.
- The job calls the narrowly scoped function of section 2.4; the runtime role itself has no DDL rights.
- Partitions of both tables for the same month are created together, with identical bounds.
- An alert fires if the newest existing partition ends less than one month ahead.
- Neither the job nor the alert exists yet; Phases 2 to 4 did not build them. Migration `0005` creates the partitions
  of December 2026 to December 2027 (UTC) and the `DEFAULT` partitions of both tables; a row of any other month lands
  in `DEFAULT` (section 5.7).
- No role has a privilege on a partition itself. Every query goes through the parent table.

### 5.4 Tables deliberately not partitioned

`wallet_reservations`, `ledger_transactions`, `ledger_entries` and `audit_logs` are **not** partitioned in the
first release, although the first three grow with every request.

| Table | The global constraint that partitioning would break |
|---|---|
| `wallet_reservations` | `UNIQUE (request_id)` — one hold per request; the settlement gate of ADR-17 is a row of this table. |
| `ledger_transactions` | `UNIQUE (idempotency_key)` — one posting per business event. |
| `ledger_entries` | None of its own, but it is kept beside its header table so that foreign keys and the balance trigger stay simple. |
| `audit_logs` | `UNIQUE (seq)` — one unbroken hash chain. |

For these tables global uniqueness matters more than size, and rows are kept narrow. The decision is
revisited once real volume data exists. The options to evaluate then are: moving closed reservations to a
history table, partitioning by a hash of the unique key, and reducing ledger volume with micro-batched
captures. None is part of the first release. The rollup tables and the remaining operational tables are
small enough not to need partitioning.

### 5.5 Foreign keys and partitioned tables

- **Into a partitioned table: not declared.** `wallet_reservations.request_id` and
  `usage_records.request_id` refer to `inference_requests.id` logically. A declared foreign key would tie the
  retention of the three tables together (a partition could not be detached while rows elsewhere still
  reference it), and the request row is inserted in the same transaction as its hold in any case. The
  relationship is verified by reconciliation R2 instead.
- **Out of a partitioned table: proposed as declared**, to the small reference tables (organizations, API
  keys, models, provider models, gateway profiles, price versions, exchange rates, ledger transactions).
  Whether the five on `inference_requests` stay declared is decided by the load test (section 13).

### 5.6 Querying partitioned tables by time

Because the partition key is the id, a time window must be expressed as an **id range** for PostgreSQL to
skip the partitions outside it. A filter on `created_at` alone scans every partition. One query does so on purpose,
the spend alarm on `usage_records.created_at`, with an index of its own (section 4.7). For every other query Core
converts the bounds of a time window into the smallest UUIDv7 of each bound and filters on `id` (or `request_id`).
Cursor pagination on `id DESC` is naturally newest-first for the same reason.

The timestamp inside an id comes from the clock of the Core process that generated it, not from the
database. This affects only *which partition* a row lands in, never a financial decision: uniqueness is
global whatever the clock says, and every expiry and price lookup uses the database clock.

### 5.7 The DEFAULT partition

Each partitioned table has a `DEFAULT` partition that accepts any row no monthly partition covers (a missed
pre-creation, or a badly wrong host clock), so that a reservation or a settlement never fails for lack of a
partition.

- The default partition must stay empty. An alert fires as soon as it holds a row (planned, like the job of 5.3).
- A row there is still protected by the primary key, so correctness is not affected; only pruning and
  retention are.
- PostgreSQL refuses to create a new partition whose range covers rows that currently sit in the default
  partition, and it scans the default partition under a lock to check. The runbook step is therefore: move
  the stray rows out, create the missing partition, move them back, in one transaction.

### 5.8 Dropping and archiving partitions

Old months are removed by detaching the partition and then archiving or dropping it, which is a metadata
operation instead of a mass `DELETE`. When that happens is a retention decision (section 9). `usage_records`
is the financial record of usage and is expected to be kept longer than `inference_requests`.

---

## 6. Invariants I1 to I9 and their enforcement

An invariant is a statement about the data that must hold after every committed transaction. Each is
enforced at the strongest level that can express it:

- **Constraint** — PostgreSQL rejects the violating statement or transaction.
- **Transaction design** — the statements that change both sides of the invariant run in one transaction
  under a defined lock, so the invariant can only break through a programming error.
- **Reconciliation** — a scheduled job detects a violation after the fact and raises a
  `reconciliation_items` row. Reconciliation levels R1 to R6 are defined in
  [BILLING_DESIGN.md](./BILLING_DESIGN.md); R1 and R2 are built (Phase 2, `apps/core/internal/reconciliation`), R3
  (with R3b) and R6 arrive in Phase 6, R4 in Phase 9 (the hardening phase of the first release), and R5 with Phase 7
  (payment gateway).

| Id | Invariant | Constraint level | Transaction design | Reconciliation |
|---|---|---|---|---|
| I1 | Per ledger transaction and currency, the sum of debits equals the sum of credits. | Deferred constraint trigger on `ledger_entries`; `amount_micros > 0`; append-only grants and triggers; a trigger that refuses an entry for a header of another database transaction (`0006`). | Header and entries are inserted in one transaction. | R1, continuous and daily (`ledger_unbalanced`). |
| I2 | `wallets.balance_micros` equals the net of all `ledger_entries` on that wallet's `customer_wallet` account. | None can express it directly. A trigger makes sure that every entry of a wallet account, and no other, carries a balance (`0009`). | The wallet row is updated, and the entry with `wallet_balance_after_micros` is written, in the same transaction under the wallet row lock. | R1 (`wallet_balance_mismatch`): the sum of the entries equals `balance_micros`, and the balances that the entries carry form one unbroken chain up to it. Incrementally from the last `ledger_balance_checkpoints` row, and in full in the daily job, which also checks the checkpoints (`checkpoint_mismatch`). |
| I3 | `wallets.reserved_micros` equals the sum of `wallet_reservations.amount_micros` over holds in status `held`. | `reserved_micros >= 0` acts as a tripwire. The trigger `transition` refuses a changed amount in the step that closes a hold (`0008`). | `reserved_micros` changes only in the transaction that inserts a hold, shrinks it, or wins its compare-and-set close, and only by the amount of that hold (section 7). | R1 (`wallet_reserved_mismatch`). |
| I4 | Every `inference_requests` row in status `settled` has exactly one `usage_records` row; a `released` row has none or one with a zero charge. | Primary key of `usage_records` (at most one). | The usage record is inserted in the transaction that sets the status. | R2 (`request_without_usage`, `unexpected_usage`). |
| I5 | No reservation stays `held` past `expires_at` plus the sweeper interval without a live lease. | None; it is a liveness property. | Lease renewal by the serving process; worker and sweeper close what is left. | R2 (`hold_overdue`). It allows the sweeper one more minute on top of its interval, for its lookups at the gateway. |
| I6 | Every `payment_intents` row with `verified_at IS NOT NULL` and status `succeeded` has exactly one `topup` ledger transaction, and every `topup` transaction references exactly one such intent. | Unique `idempotency_key` (`topup:<intent_id>`); the partial unique index on `(provider, method, provider_reference)` over intents that are not `rejected`, `cancelled` or `expired`; proposed check that a succeeded intent carries its ledger transaction. | The intent row is locked, credited and marked in one transaction. | R5, which arrives with Phase 7 (see the note below). |
| I7 | Every `usage_records` row with `charge_micros > 0` has exactly one `usage_capture` ledger transaction of the same amount, and the reverse. | Proposed check `(charge_micros > 0) = (ledger_transaction_id IS NOT NULL)`; unique `idempotency_key` (`usage:<request_id>`); foreign key. | Both rows are written in the settlement transaction. | R1 (`usage_without_capture`, `capture_without_usage`, and `capture_amount_mismatch` for the amounts). |
| I8 | `0 <= non_refundable_micros`; refunds never exceed the refundable balance. | `non_refundable_micros >= 0`; `refunded_micros + charged_back_micros <= credit_micros` on the intent. | The conditional `UPDATE` of section 7.4 admits a refund only against the refundable balance. | R1, as a plain check that the value is not negative (`non_refundable_negative`; [BILLING_DESIGN.md](./BILLING_DESIGN.md), section 14.1). Refunds do not exist yet, so nothing else can be compared; the per-payment cap can additionally be compared in R5 once it exists. |
| I9 | Every ledger transaction of type `adjustment`, `goodwill_credit`, `refund`, `writeoff`, `reversal` or `chargeback`, and every staff-entered `topup`, references an approved `approval_requests` row. Customer-claim top-ups are covered by I6. | Proposed check that `adjustment`, `goodwill_credit`, `refund` and `writeoff` carry `approval_request_id` (for the other types a check on `type` alone cannot tell a staff-initiated posting from a system posting, section 4.6); foreign key; the maker-checker check on `approval_requests`; one posting of a type for each approval, and a decided request does not change (`0013`); the processes of customers and the jobs post a `usage_capture` only (`0017`, `0018`). | The posting transaction re-reads the approval row and requires `status = 'approved'`. A constraint trigger verifies the status and the kind again at commit whenever a posting names an approval (proposed; `0006`). It cannot see a posting that should name one and does not. | R1 (`posting_without_approval`). It reports a posting of these types without an approved request of the right kind; a `topup` only when it names an approval or `created_by` names a staff user. |

Notes:

- **I6 before R5 exists.** Manual top-ups launch before the payments reconciliation R5 is built. Until then
  I6 rests on its constraints, on the transaction design and on the daily review list (single-operator
  approvals and reviews of customer claims). Recommended: run the plain SQL check of I6 as part of R1 from
  the first day manual top-ups are enabled.
- **I9 and the approval vocabulary.** Staff-initiated write-offs, reversals and chargebacks use kind
  `wallet_adjustment` with the ledger type named in the payload; staff-entered top-ups use `manual_topup`;
  the kind list is unchanged.
- **Two rows that must agree.** A hold and its request are closed in one transaction, and no invariant above names
  them together. R2 has two checks for it: `request_never_closed` (an open request without an open hold) and
  `hold_request_mismatch` (a closed request whose hold ended another way, or was captured with another amount than
  the usage record).
- **What a run reads.** All checks of a run read one snapshot, so traffic causes no false finding. An incremental run
  looks at new ids and at the current state; the outbox names the requests that began long before they were settled
  (section 4.9).
- **Property test.** That I3 and I7 hold under every interleaving of the inline settlement, the deferred
  settlement worker, the sweeper and late evidence is an exit criterion of the money-core phase
  ([DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md)). The tests are in
  `apps/core/internal/settlement/interleaving_integration_test.go`: all orders of the actors for three cases, random
  orders for thirteen, and real concurrency with two workers. After the steps they check I1 to I4 and I7, and that
  hold and request agree. `apps/core/internal/reconciliation/integration_test.go` breaks each rule on purpose and
  expects exactly the items that the violation causes, each once.

---

## 7. Concurrency-critical statements

The SQL in this section is **illustrative**. It is neither a migration nor application code; names
prefixed with a colon are parameters. It is here because the safety of customer money rests on the exact
shape of these few statements, and that shape must be reviewed before anything is implemented.

Common rules:

- The statements assume PostgreSQL's default isolation level, READ COMMITTED. Under it, an `UPDATE` that has
  to wait for a row lock re-evaluates its `WHERE` clause against the newly committed row before it proceeds.
  That re-evaluation is what makes a conditional `UPDATE` an atomic "check and change".
- There is no read-then-write anywhere on the money path: no statement decides from a value that an earlier
  statement read without a lock.
- Lock order is always **reservation → wallet → ledger → request row**. The `inference_requests` row is
  touched last, and no transaction holds a request-row lock while it waits for a reservation. The reserve
  transaction of 7.1 inserts its request row first, but a row that is not yet committed is visible to no
  other transaction and cannot be part of a lock cycle. Payment flows lock the payment intent first, then the
  wallet. No path takes these locks in the opposite order, so the paths cannot deadlock each other.
- No network call is made inside a database transaction. Evidence is fetched and the charge is computed
  before the settle transaction begins.
- Every timestamp comes from the database's `now()`.
- A settlement touches the wallet row exactly once.

### 7.1 Reserve: the admission gate

One short transaction inserts the request and its hold and then tries to encumber the wallet. The final
`UPDATE` is the **only** admission gate in the system.

```sql
-- ILLUSTRATIVE ONLY.
BEGIN;

INSERT INTO inference_requests
       (id, org_id, api_key_id, model_id, provider_model_id, gateway_profile_id, gateway_instance,
        endpoint, stream, billing_mode, status, attempt_id, output_cap)
SELECT :request_id, :org_id, :api_key_id, :model_id, :provider_model_id, :gateway_profile_id, :gateway_instance,
       :endpoint, :stream, 'managed', 'reserved', :attempt_id, :output_cap
 WHERE (SELECT value FROM system_settings WHERE key = 'inference_drain') = 'false';

-- 0 rows -> ROLLBACK, 503 service_unavailable: drain mode is on, or the setting is missing.

INSERT INTO wallet_reservations
       (id, wallet_id, request_id, original_amount_micros, amount_micros, status,
        price_snapshot, lease_owner, lease_until, expires_at)
VALUES (:reservation_id, :wallet_id, :request_id, :hold, :hold, 'held',
        :price_snapshot, :instance_id, now() + :lease_ttl,
        now() + :max_request_duration + :gateway_retry_budget + :evidence_grace);

UPDATE wallets
   SET reserved_micros = reserved_micros + :hold,
       updated_at      = now()
 WHERE id = :wallet_id
   AND status = 'active'
   AND balance_micros - reserved_micros >= :hold;

-- 1 row  -> COMMIT, then dispatch to the gateway.
-- 0 rows -> ROLLBACK. Nothing is stored. Core then reads wallets.status: active -> 402 insufficient_balance;
--           frozen or closed -> 403 wallet_inactive.
COMMIT;
```

Why it is safe. Two concurrent requests against the same wallet both reach the `UPDATE`; one takes the row
lock, the other waits. When the first commits, the second re-evaluates
`balance_micros - reserved_micros >= :hold` against the updated row and either succeeds or matches zero
rows. The sum of holds can therefore never exceed the balance, whatever the concurrency, and no cache or
application-side check is involved. The status read after a zero-row result only selects the error; it
never admits a request.

### 7.2 Closing a hold: the compare-and-set

Every close of a hold, by whichever actor, is one statement that changes the status only if the current
status is one of the allowed predecessors. The transaction that gets a row back has **won** the hold and is
the only one allowed to touch the wallet and the ledger for this request. A transaction that gets zero rows
does nothing: someone else has already closed the hold, or the transition is not allowed.

```sql
-- ILLUSTRATIVE ONLY.
WITH prev AS (
    SELECT id, status
      FROM wallet_reservations
     WHERE request_id = :request_id
       AND status = ANY (:allowed_from)      -- '{held}', or '{held,expired}' for the worker's late capture
       FOR UPDATE
)
UPDATE wallet_reservations r
   SET status          = :to,                -- 'captured' | 'released' | 'expired'
       captured_micros = CASE WHEN :to = 'captured'
                              THEN CASE WHEN :cap_at_hold THEN least(:charge, r.amount_micros)
                                        ELSE :charge END
                         END,
       closed_by       = :actor,             -- 'inline' | 'worker' | 'sweeper' | 'staff'
       closed_at       = now()
  FROM prev
 WHERE r.id = prev.id
RETURNING r.wallet_id, r.amount_micros, r.captured_micros, r.price_snapshot,
          prev.status AS status_before;
```

`status_before` is returned because the wallet change depends on it. `:cap_at_hold` is true when the usage
is an estimate, which may never be charged above the hold (ADR-15). Inline settlement always passes
`{held}`. Only the worker passes `{held,expired}`, and only with the target status `captured`: that is the
late capture (`closed_by = worker`). The sweeper passes `{held}` with the target status `expired`.

As built (`apps/core/internal/wallet/closing.go`), there is one statement for each target status, and each names a
single predecessor. The worker tries `held` first and then `expired`; nothing leads from `expired` back to `held`, so
no state slips through between the two. The statement of the sweeper has two more conditions,
`expires_at <= now()` and no live lease, so a renewal of the lease that commits first wins. The trigger of section
4.6 refuses, for every role, a transition or a closer that the table below does not list.

Allowed transitions and their effect on the wallet. Any pair not listed is refused.

| From | To | Typical actor (`closed_by`) | `reserved_micros` | `balance_micros` | Also written |
|---|---|---|---|---|---|
| `held` | `captured` | `inline`, `worker` | − `amount_micros` | − charge | usage record; `usage_capture` ledger transaction when the charge is positive |
| `held` | `released` | `inline`, `worker`, `staff` | − `amount_micros` | unchanged | optionally a zero-charge usage record; a reconciliation item when the worker releases a request that was dispatched |
| `held` | `expired` | `sweeper` | − `amount_micros` | unchanged | a reconciliation item |
| `expired` | `captured` | `worker` (late evidence) | **unchanged** | − charge | usage record; ledger transaction; a reconciliation item |

The last row is the reason `status_before` matters: an expired hold has already given its amount back to
`reserved_micros`, so a late capture must post the charge without subtracting the hold a second time.

Evidence rules that decide which transition an actor may attempt (the full list is in
[ARCHITECTURE.md](./ARCHITECTURE.md)): a request that is still being served, which a live lease shows, is left
alone; gateway evidence that is still being written is treated as "not yet", never as "no usage"; the sweeper
expires a hold only after `expires_at`, and only when a last lookup gave no provider usage that may be charged. A
lookup that fails does not stop the expiry, because a customer's money must not stay blocked while the gateway is
away. The worker then looks for evidence for 24 more hours, unless nothing was dispatched or the rule is
`manual_review`.

Shrinking a hold (design; not built). The cancel path is not built: Core drains every call, which is a working
default (OD-02). `bdrouter_app` therefore has no right to update `amount_micros` (section 4.6). On the cancel path
Core lowers a hold to the worst-case charge of what was already relayed. The same pattern applies: lock the `held`
row, set the smaller `amount_micros`, and give the difference back to the wallet in the same transaction. The same
transaction then sets the request to `settling` with `settle_after`; in line with the common lock order the
`inference_requests` row is updated after the reservation and the wallet.

```sql
-- ILLUSTRATIVE ONLY.
WITH prev AS (
    SELECT id, wallet_id, amount_micros
      FROM wallet_reservations
     WHERE request_id = :request_id AND status = 'held' AND amount_micros > :new_amount
       FOR UPDATE
), upd AS (
    UPDATE wallet_reservations r
       SET amount_micros = :new_amount
      FROM prev
     WHERE r.id = prev.id
 RETURNING prev.wallet_id, prev.amount_micros - :new_amount AS freed
)
UPDATE wallets w
   SET reserved_micros = w.reserved_micros - upd.freed,
       updated_at      = now()
  FROM upd
 WHERE w.id = upd.wallet_id;
```

### 7.3 Settle: the transaction outline

The capture of a hold is one transaction of six steps, always in this order. Only the wallet statement is
shown as SQL, because its exact shape matters; [BILLING_DESIGN.md](./BILLING_DESIGN.md) section 6.4
describes the same transaction from the billing side. The wallet row is the first existing row locked after
the reservation; steps 3 and 4 insert rows that no other transaction can see.

1. **Win the hold.** The statement of 7.2 with the target status `captured`. Zero rows: roll back, because
   the request is already closed, and nothing else runs. The returned row supplies the charge
   (`captured_micros`), the hold (`amount_micros`) and the amount to give back to `reserved_micros`
   (`:reserved_delta` in step 2): the hold when `status_before` is `held`, zero when it is `expired`.
2. **Update the wallet, once, and read back the new balance.** The unused part of the hold is released by
   the same statement, and the balance it returns is kept for step 4:

   ```sql
   -- ILLUSTRATIVE ONLY.
   UPDATE wallets
      SET balance_micros        = balance_micros - :charge,
          reserved_micros       = reserved_micros - :reserved_delta,
          non_refundable_micros = greatest(0, non_refundable_micros - :charge),
          updated_at            = now()
    WHERE id = :wallet_id
   RETURNING balance_micros;
   ```

3. **Insert the usage record** (`usage_records`): the token counts, the usage source, the costs, the charge,
   the hold, `overage_micros = greatest(0, charge − hold)`, the three pinned version ids and the id of the
   ledger transaction of step 4, generated by Core beforehand (null when the charge is zero). Its primary
   key is the third guard against a double charge.
4. **Insert the ledger transaction and its two entries**, only when the charge is above zero: the header
   has type `usage_capture`, idempotency key `usage:<request_id>` and a reference to the inference request;
   the entries are a debit on the wallet's `customer_wallet` account and a credit on `revenue_usage`, both
   for the charge. The debit entry stores the balance returned by step 2 as `wallet_balance_after_micros`.
   The key is the second guard.
5. **Update the request**: status `settled`, the outcome, the completion time, the served route and the
   timings. The request row is the last existing row the transaction locks.
6. **Insert the outbox event** (`request_settled`, or `request_released` for the two closes below), with the id of the
   request only, in the same transaction.

Then commit. The deferred trigger verifies at that moment that debits equal credits (I1).

Points to note:

- The charge and the provider cost are computed by Core before the transaction, from the usage and from
  the versions pinned in `price_snapshot`. The snapshot is immutable, so reading it without a lock is safe.
- Three independent guards stop a second capture of the same request: the compare-and-set of step 1, the
  unique ledger key `usage:<request_id>` of step 4, and the primary key of `usage_records` in step 3. The
  first is the gate; the other two would turn a programming error into a failed transaction instead of a
  double charge.
- When the charge exceeds the hold, the actual amount is still captured, `overage_micros` records the
  difference, and the balance may go negative.
- A **release** is the same outline with `:to = 'released'`, without step 4, with
  `reserved_micros = reserved_micros - amount_micros` as the only wallet change, and with step 3 only when a
  zero-charge usage record is wanted. When the worker releases a request that was dispatched, it also writes a
  `reconciliation_items` row (`released_after_platform_fault`), because the provider cost, if any, is absorbed.
- An **expiry** is a release performed by the sweeper with `:to = 'expired'` and `closed_by = sweeper`, plus
  a `reconciliation_items` row; the request becomes `released` with outcome `abandoned`. The sweeper does
  nothing else as a closer: lapsed-lease recovery, deferred settlement and late capture are recorded with
  `closed_by = worker`, also when the last lookup of the sweeper's job finds usage and captures the hold.
- Before the worker changes the request row it locks it and checks again: the status is one it may close, the lease
  of an open request has not been renewed, the rule is not `manual_review`, and the rule as it is now allows an
  estimate if the charge is one. Otherwise the transaction is rolled back.

Parking a request (`settling`) is one `UPDATE` of the request row from `in_flight`, which also writes the rule, the
pending outcome, the estimate and the time for evidence (section 4.7). The hold is not touched. For `manual_review`
the same transaction opens the critical item.

Claiming deferred work. The background jobs pick requests without blocking on rows another worker already holds:

```sql
-- ILLUSTRATIVE ONLY. The queue of parked requests.
SELECT r.id
  FROM inference_requests r
  JOIN wallet_reservations h ON h.request_id = r.id
 WHERE r.status = 'settling'
   AND r.settle_rule IS DISTINCT FROM 'manual_review'
   AND h.status = 'held'
   AND r.settle_after <= now()
 ORDER BY r.settle_after
 LIMIT :batch
   FOR UPDATE OF r SKIP LOCKED;
```

There are four queues, all of this form (`apps/core/internal/billing/deferred.go`):

| Queue | Rows | Job |
|---|---|---|
| parked | `settling`, hold `held`, rule not `manual_review`, `settle_after` has come | worker |
| orphaned | `reserved` or `in_flight`, hold `held`, no live lease, `settle_after` null or over | worker |
| expired | `released`, hold `expired`, `settle_after` has come | worker: late capture |
| overdue | any open request, hold `held`, past `expires_at`, no live lease | sweeper |

The claim is its own short transaction: it advances `settle_after` (a time-based claim, so that no other worker
picks the row up while this one works on it; 5 seconds at first, doubling up to 5 minutes), increments
`settle_attempts` and commits. Evidence is fetched with no transaction open. The settle transaction then follows
the common lock order and touches the request row last. A late inline settlement that races the worker therefore
cannot deadlock with it: whichever wins the hold proceeds, and the other gets zero rows from the compare-and-set of
7.2.

### 7.4 Refund admission

A refund debits the wallet, so it must not race requests that are in flight. It is admitted by the same
kind of conditional `UPDATE` as a hold, against the **refundable** balance, after the payment intent has
confirmed that it still has room.

```sql
-- ILLUSTRATIVE ONLY. Runs in the transaction that posts an approved refund.
BEGIN;

-- (1) The payment intent: lock it and consume its remaining refundable amount.
UPDATE payment_intents
   SET refunded_micros = refunded_micros + :amount,
       updated_at      = now()
 WHERE id = :payment_intent_id
   AND status = 'succeeded'
   AND refunded_micros + charged_back_micros + :amount <= credit_micros;
-- 0 rows -> ROLLBACK: the refund would exceed what this payment credited.

-- (2) The wallet: admit against the refundable balance.
UPDATE wallets
   SET balance_micros = balance_micros - :amount,
       updated_at     = now()
 WHERE id = :wallet_id
   AND status = 'active'
   AND balance_micros - reserved_micros - non_refundable_micros >= :amount
RETURNING balance_micros;
-- 0 rows -> ROLLBACK: open holds or non-refundable credit leave too little to refund.

-- (3) The ledger: type 'refund', Dr customer_wallet, Cr refund_payable, with the approval reference.
-- (4) refunds.status -> 'approved', refunds.ledger_transaction_id set; outbox event.

COMMIT;
```

The amount is thus limited twice: by `credit_micros − refunded_micros − charged_back_micros` of the payment
it refunds, and by `balance_micros − reserved_micros − non_refundable_micros` of the wallet. A frozen wallet
admits no refunds ([BILLING_DESIGN.md](./BILLING_DESIGN.md) section 10.5), which is what the
`status = 'active'` predicate enforces. Every other question of refund policy is owner decision OD-06.

---

## 8. Immutability and audit

### 8.1 What may change, by table class

The third column says what the running processes may do. Section 4 says which of the roles `bdrouter_app`,
`bdrouter_worker` and `bdrouter_staff` has which part of it (migrations `0017` to `0019`).

| Class | Tables | Running processes may | Enforced by |
|---|---|---|---|
| Append-only | `ledger_transactions`, `ledger_entries`, `audit_logs`, `security_events`; proposed: `ledger_accounts`, `audit_head_exports` | `INSERT`, `SELECT` | Privileges (fixed for the first four); triggers (fixed for `ledger_entries`, proposed for `ledger_accounts`, `ledger_transactions`, `audit_logs` and `audit_head_exports`, see 8.2). `security_events` has no trigger. |
| Versioned | `provider_price_versions`, `model_price_versions`, `fx_rates` | `SELECT`; for `bdrouter_staff` also `INSERT`, and `UPDATE` of `effective_to` while the version has not ended | Privileges (`0017`, `0019`); trigger; exclusion constraint. |
| Guarded state | `wallet_reservations` | `INSERT`, `SELECT`; `UPDATE` of the columns of a status transition and of the lease only; no `DELETE` | The compare-and-set (fixed); privileges and trigger (`0008`). |
| Guarded columns | `wallets` (proposed) | `INSERT`, `SELECT`; `UPDATE` of the balance, reserved and non-refundable amounts and of `updated_at` only; no `DELETE` | Privileges (`0007`); constraints of section 4.6. |
| Guarded columns | `inference_requests` (proposed) | `INSERT`, `SELECT`; `UPDATE` of what Core writes after the insert (section 4.7); no `DELETE` | Privileges and checks (`0008`). |
| Guarded columns | `outbox_events`, `reconciliation_runs` (proposed) | `INSERT`, `SELECT`; `UPDATE` of the delivery state or of the end of a run (section 4.9); `DELETE` on `outbox_events` only | Privileges (`0010`, `0018`). |
| Guarded columns | `organizations`, `users`, `org_notification_settings`, `org_limits`, `api_keys`, `staff_users` (proposed) | `INSERT`, `SELECT`; `UPDATE` of the columns named in sections 4.1 to 4.3; no `DELETE` | Privileges (`0012`, `0013`, `0017`). |
| Guarded columns | `user_mfa_factors`, `user_recovery_codes`, `email_tokens`, `sessions`, `staff_recovery_codes`, `staff_sessions`, `idempotency_keys` (proposed) | `INSERT`, `SELECT`, `DELETE`; `UPDATE` of the columns named in sections 4.1, 4.2 and 4.9. No `DELETE` on `staff_sessions` | Privileges (`0012`, `0013`, `0015`, `0017`); row-level security on `idempotency_keys` (`0017`). |
| Guarded columns | `providers`, `provider_models`, `models`, `model_routes`, `route_probes`, `gateway_observations` (proposed) | `INSERT`, `SELECT`; `UPDATE` of the columns named in sections 4.4 and 4.9; no `DELETE` | Privileges and triggers (`0018`). |
| Decided once | `approval_requests` (proposed) | `INSERT`, `SELECT`; `UPDATE` of the decision while the request is pending; no `DELETE` | Privileges (`0013`, `0017`) and trigger (`0013`). |
| Insert only | `organization_members`, until members can change (proposed) | `INSERT`, `SELECT` | Privileges (`0012`). |
| Internal | `audit_chain` (proposed) | Nothing | Privileges (`0014`); only the trigger of `audit_logs` changes it. |
| Write-once | `usage_records`; proposed: `ledger_balance_checkpoints`, and `reconciliation_items` until the Admin API resolves items | `INSERT`, `SELECT` | Privileges. |
| Fixed rows | `system_settings` (proposed) | `SELECT`; `UPDATE` of the value; no `INSERT`, no `DELETE` | Privileges (`0011`, `0019`) and the check of the values. |
| Read-only | `gateway_profiles` (proposed) | `SELECT` | Privileges (`0017`, `0018`). |

No table that exists gives a running process every right. A migration that creates a table picks one of these classes.

Corrections to money never edit history. A wrong posting is corrected by a new `reversal` or `adjustment`
ledger transaction that references what it corrects and, when staff-initiated, an approved
`approval_requests` row.

### 8.2 Triggers

All trigger functions are owned by `bdrouter_owner`. Because the runtime roles own no table, they cannot
disable or replace them. A file number in the last column names the migration that created the trigger.

| Trigger | Table | Purpose | Status |
|---|---|---|---|
| Block change | `ledger_entries` | Raise an error on `UPDATE`, `DELETE` or `TRUNCATE`, for every role including the owner. | fixed; `0004` |
| Block change | `ledger_accounts`, `ledger_transactions`, `audit_logs`, `audit_head_exports` | The same. | proposed; `0004` for `ledger_transactions`, `0006` for `ledger_accounts`, `0014` for the other two |
| Balance | `ledger_entries`, `ledger_transactions` | Deferred constraint trigger: per transaction and currency, debits equal credits (I1); a header has entries. | fixed; `0004` |
| Own transaction | `ledger_transactions`, `ledger_entries` | The header records the database transaction that wrote it; an entry from any other one is refused (section 4.6). | proposed mechanism for a fixed rule; `0006` |
| Posting approval | `ledger_transactions` | Deferred constraint trigger: a posting that names an approval needs an approved one of the right kind (I9). | proposed; `0006` |
| Version immutability | the three version tables | Only `effective_to` changes, only while the version has not ended, and never into the past (section 4.5). | proposed; `0003`, a new version of its function in `0019` |
| Version approval | the three version tables | An inserted version refers to an approved request of the right kind (section 4.5). | proposed; `0003` |
| Transition guard | `wallet_reservations` | Only the allowed transitions; a closed row does not change; `amount_micros` only shrinks, and never in the closing step (section 4.6). For every role including the owner. | proposed; `0008` |
| Balance on wallet entries | `ledger_entries` | `wallet_balance_after_micros` is set on entries of a `customer_wallet` account, and on no other. `bdrouter_app` and `bdrouter_worker` may not credit such an account. | proposed; `0009`, the second rule `0017`, for the worker `0018` |
| Decided request | `approval_requests` | A decided request does not change and is not deleted; while it is pending only the decision can change (section 4.2). For every role including the owner. | proposed; `0013` |
| Hash chain | `audit_logs` | Assign `seq`, `prev_hash`, `created_at` and `row_hash` on insert (8.3). | proposed mechanism for a fixed property; `0014`, a new version of its function in `0017` |
| Actor | `audit_logs`, `security_events` | The actor type fits the database role (section 4.9). It fires before the hash chain, so a refused row does not lock the chain. | proposed; `0017` |
| Poster | `ledger_transactions` | `bdrouter_app` and `bdrouter_worker` post a `usage_capture` and nothing else (section 4.6). | proposed; `0017`, for the worker `0018` |
| Activation | `model_routes`, `models` | Nothing starts that is not fit, and the target of a route and the modality of a model stay (section 4.4). For every role including the owner. | proposed mechanism for a fixed rule; `0018` |
| Verification | `provider_models` | A model that may do more is unverified again (section 4.4). | proposed; `0018` |
| Stop routes | `providers`, `provider_models`, `gateway_profiles` | What a route rests on is withdrawn, and the route stops (section 4.4). | proposed; `0018` |

`security_events` is protected by privileges only, because its expired rows are deleted by a maintenance
function (section 2.4); a blanket trigger would block that function too.

### 8.3 The audit hash chain

`audit_logs` is hash-chained so that removing or editing a row is detectable.

- Each row stores `prev_hash`, the `row_hash` of its predecessor, and its own
  `row_hash = SHA-256(prev_hash ‖ canonical serialisation of the row)`. PostgreSQL's built-in `sha256` function is
  sufficient; no additional extension is needed.
- The canonical serialisation covers every column except the two hashes, in this order: `seq`, `id`, `actor_type`,
  `actor_id`, `org_id`, `action`, `target_type`, `target_id`, `ip`, `user_agent`, `before`, `after`, `created_at`. Each
  value is written as its length in bytes, a colon and its text; null is `-`. The time is in microseconds since 1970.
  An address and a JSON value are the text that PostgreSQL gives. The SQL function `audit_row_hash()` defines it.
- Mechanism (migration `0014`): the trigger `chain`, a `BEFORE INSERT` trigger, locks the one row of `audit_chain`,
  fills in `seq`, `prev_hash`, `created_at` and `row_hash`, and writes the new end of the chain back. The lock is held
  until the transaction ends, so audit writes are serialised and the chain has no gap after a rollback. That is
  acceptable because audit rows come from management and staff actions, not from inference requests.
- Since migration `0017` the trigger refuses an `id` that exists, while it holds the lock. Before, an insert with
  `ON CONFLICT DO NOTHING` moved the end of the chain and then left the row out, which broke the chain for good. The test
  is `TestARowThatIsLeftOutBreaksNoAuditChain`.
- The lock is a row and not an advisory lock. Every role may take an advisory lock, the read-only one included, and
  could stop all audited work with it. The trigger function is `SECURITY DEFINER`, because no other role may touch
  `audit_chain`.
- Core writes the audit row as the last statement of its transaction and waits at most 3 seconds for the lock. After
  that the request ends with 503 and the change is rolled back.
- Nothing in the database limits how long a transaction holds the lock. Somebody with the credential of `bdrouter_app`,
  `bdrouter_worker` or `bdrouter_staff` can hold it, and with it stop every audited change, until an administrator
  ends the session.
- **The chain head is exported outside the database periodically — fixed.** The head is the pair
  (`seq`, `row_hash`) of the newest row. Where it is exported to is not decided, because no hosting target
  exists (owner decision OD-11); the requirement is a location the database administrator cannot rewrite.
- Two jobs of the worker are built. One exports the head every 5 minutes: first to the store outside, then into the
  list `audit_head_exports`. The other recomputes the chain every 15 minutes from the last verified row, and from the
  first row at the start of the worker and every 24 hours, and compares it with the exported heads. It computes the
  hashes in Core and does not call the function in the database. A mismatch raises an alert, and a chain that was
  altered is not exported. The intervals are working defaults. The alerts are counted in
  `bdrouter_audit_alerts_total` and written to the log; nothing sends them to a person yet.
- Until the hosting decision (OD-11) fixes the real export location, the only store is a file for development
  (`AUDIT_HEAD_FILE`). It gives no protection against somebody who can write to both the database and the file.

What the chain does and does not prove. Privileges stop the application from changing audit rows. The chain
makes a change by someone *with* higher database privileges detectable, but only by comparison with a head
stored elsewhere: a person who can rewrite the table can also recompute every hash after the edited row.
The ledger is append-only but not hash-chained in the shared design; extending the periodic head export to
`ledger_entries` is a possible later hardening.

### 8.4 Redaction

The code that writes an audit row names the fields it records; it never copies a whole row. As a second line, Core
refuses an entry in which a field name of `before` or `after`, at any depth, contains `password`, `secret`, `token`,
`_hash`, `otpauth` or `_code`. Two exact names are allowed, because they count tokens of a model: `max_output_tokens` and
`image_input_tokens`. The entry fails, and with it the change, so the mistake shows in a test and not in the
log. Only names are checked, not values. Later bring-your-own-key ciphertext and wrapped keys fall under the same
rule. Audit rows and outbox payloads carry identifiers, not secrets. The columns that the read-only role does not see
are in section 2.3.

---

## 9. Data retention and archival

The retention schedule is a privacy and legal matter. Its home is the data inventory in
[SECURITY.md](./SECURITY.md), and every period in it is a **proposed default** that the owner confirms or
changes (owner decision OD-14); the periods for financial records also need an accountant's and a lawyer's
input (OD-05). Nothing here is a statement about what any law requires. This section adds the storage side:
which mechanism removes data from each table, and what the schema must allow. If a period below ever
differs from the confirmed schedule, the confirmed schedule prevails.

| Table or group | Proposed default (OD-14) | Mechanism | Schema note |
|---|---|---|---|
| `users` | Life of the account | Pseudonymisation at account deletion, which is the staff-run procedure of [SECURITY.md](./SECURITY.md) section 12.6 (available from Phase 5; no self-service deletion in the first release); the row stays because financial rows refer to the organization | Whether the e-mail address is freed for re-use is part of OD-14. |
| `user_mfa_factors`, `user_recovery_codes`, `staff_recovery_codes` | Until removed or the account is deleted | Row deletion, when the user removes the factor or makes new codes; built | |
| `sessions`, `staff_sessions` | 30 days after expiry or revocation, whichever came first | Scheduled deletion by the worker; built | Contains IP addresses and user agents. |
| `email_tokens` | 7 days after expiry, used or not | Scheduled deletion by the worker; built | Index on `expires_at`. |
| `idempotency_keys` | 24 hours (`expires_at`) | Scheduled deletion by the worker; built | Index on `expires_at`. |
| `outbox_events` | 7 days after `processed_at` (proposed here) | Scheduled deletion; built, with the daily full run of R1 | Unprocessed events are never deleted. |
| `security_events` | 90 days | The maintenance function of section 2.4, called by the worker; built | Contains IP addresses. |
| `audit_logs`, `audit_head_exports` | To be set with legal input; not shorter than the ledger | Not deleted row by row; the hash chain makes rows immutable. Nothing deletes from these tables | `audit_logs` contains IP addresses and user agents. |
| `ledger_accounts`, `ledger_transactions`, `ledger_entries`, `wallets`, `wallet_reservations`, `approval_requests` | To be set with legal and accounting input | Not deleted during the retention period | Append-only or closed by status. |
| `payment_intents`, `refunds` | Same as the ledger | Not deleted during the retention period | `payer_reference` is personal data. |
| `payment_events` | Payload minimised on receipt; payload cleared 12 months after processing | Scheduled update by a maintenance job | The row and its `dedupe_key` stay, so replays remain detectable. |
| `inference_requests` | 13 months | Detach and drop the monthly partition | Holds no content and no client address. |
| `usage_records` | Same as the ledger, because each charged row backs a ledger transaction | Detach and drop the monthly partition after the retention period | Kept longer than `inference_requests`; this is one reason no foreign key ties the two (section 5.5). |
| `usage_rollups_hourly`, `request_rejections_hourly` | 3 months (the second proposed here) | Scheduled deletion | Rebuildable while the source partitions exist. |
| `usage_rollups_daily` | Same as usage records | Scheduled deletion | |
| `provider_price_versions`, `model_price_versions`, `fx_rates` | Same as the ledger | Never deleted | Usage records reference them. |
| Catalog tables, `api_keys`, `organizations`, `organization_members`, `org_*`, `staff_users`, `system_settings` | Life of the system | Closed by status, not deleted | |
| `reconciliation_runs`, `reconciliation_items` | Same as the ledger (proposed here) | Not deleted during the retention period | Items may reference correcting ledger transactions. |
| `ledger_balance_checkpoints` | Operational | Older checkpoints may be pruned once a newer one has been verified; nothing prunes them yet | No role of a running process has `DELETE`. |
| `route_probes` | No period proposed yet | Nothing deletes them yet | Names the staff user who asked. At most 60 rows an hour. |
| `gateway_observations` | One row for each thing that is watched | Overwritten | |

Further points:

- **The clean-up job.** The worker runs the scheduled deletions marked "built" every 15 minutes, in batches, except the
  one of `outbox_events`. The same job sets the status `expired` on API keys and approval requests that are due. For
  approval requests, sessions of staff, idempotency keys and security events it calls the functions of section 2.4. The
  interval and every period are working defaults that await the owner (OD-14).
- **Personal data in this database** is limited to e-mail addresses, display names, IP addresses, user
  agents, billing e-mail lists and payer references. No table holds prompts, completions or any other
  request content (ADR-25).
- **Backups** contain everything the database contains, including data deleted since the backup was taken,
  until the backup itself expires. Backup storage and its retention depend on the hosting decision (OD-11).
- **Gateway evidence** lives in the `bifrost` database and is removed by Bifrost's own retention setting
  (section 12). Its retention must be longer than the grace period of deferred settlement and the look-back
  window of the evidence reconciliation, or evidence disappears before Core has used it.
- **Archival** means moving data out of the live database into cheaper storage before deleting it. Whether
  detached partitions are archived or simply dropped at the end of their period is part of OD-14.

---

## 10. Migration policy

| Rule | Detail |
|---|---|
| Who | Only `bdrouter migrate`, connecting as `bdrouter_owner`. No other process changes the schema. In the development environment it is a one-shot container that runs after the databases and roles exist and before any Core process starts. |
| Where | SQL files under `apps/core/migrations/`, reviewed like code, named `0001_short_name.sql` and numbered without gaps. They are embedded in the `bdrouter` binary and applied by a small runner of BDRouter's own (`apps/core/internal/platform/migrate`); no migration tool is used. |
| Direction | **Forward-only.** There are no down migrations. A mistake is corrected by a new migration. |
| Ordering | Strictly ordered and applied once; the runner records what it has applied and takes a lock (a session advisory lock) so that two runs cannot overlap. Each file runs in one transaction together with its record. |
| History | The record is `migration.history`: `version`, `name`, `checksum` (SHA-256 of the file) and `applied_at`. The runner creates it in a schema of its own, on which no other role has any privilege, so that no default privilege of section 2.3 reaches it. The runner refuses to continue when an applied file has changed, or when the database has a migration that the binary does not know. |
| Scope | Database `bdrouter` only. Core never migrates, alters or reads the `bifrost` database. |
| Bootstrap | Creating the two databases and the six roles is not a migration. It is done by the bootstrap step with the server's administrative account (section 2.2). On a server that exists it has to run again before a migration that needs a new role. Migration `0017` stops with a message that says so when `bdrouter_staff` is missing, and `0018` when `bdrouter_worker` is missing or is no member of `bdrouter_app`. Both leave nothing behind. |
| Privileges | A migration that creates a table or a function states the rights of `bdrouter_app`, `bdrouter_worker`, `bdrouter_staff` and `bdrouter_ro`, and extends the list in `TestPrivileges` (section 2.3). |
| Seed data | Rows the system cannot run without are created by migration: the system ledger accounts for each wallet currency, the `manual` clearing account, the `managed-default` gateway profile and the default system settings (ten keys, section 4.9). Catalog rows, prices and exchange rates are business data entered through the admin API, not seeds. The development seed of the walking skeleton is separate from migrations; it also creates a disabled staff user, a customer who owns the seeded organization, and the approved requests (kinds `price_change` and `fx_change`) for its ILLUSTRATIVE price and exchange-rate versions (section 4.5). Nobody can log in as either of the two. It is a separate program (`apps/core/cmd/devseed`), not part of the `bdrouter` binary, and connects as `bdrouter_owner`, because no role of a running process may write both the fixtures of customers and those of staff. Its ILLUSTRATIVE starting balance of 500 BDT is a `goodwill_credit` posting with an approved request of that kind, because a `topup` would need a payment intent (I6); the balance is therefore non-refundable. `devseed -dev -credit-org <id>` (`make credit ORG=<id>`) posts the same credit to an organization that signed up. The verification flags and the probe time of its model are fixtures that describe the mock upstream, not the result of a check. |
| Secrets | A migration never contains a secret, a credential or a real key. |

### 10.1 Expand and contract

A schema change that running code depends on is split so that the old and the new version of Core can run
against the same schema during a deployment:

1. **Expand.** Add what is new without breaking what exists: a new nullable column, a new table, a new
   index, a new permitted value.
2. **Migrate.** Deploy code that writes both shapes; backfill existing rows in batches.
3. **Switch.** Deploy code that reads the new shape.
4. **Contract.** In a later release, remove what is no longer used and tighten constraints.

### 10.2 Rules for changes on a live database

- A new `CHECK` or foreign key on an existing table is added `NOT VALID` and validated in a second step, so
  that the table is not locked while existing rows are checked.
- **Exemption: migrations `0001` to `0016` do not follow the rules of this section.** They add checks and foreign
  keys in one step, and `0012`, `0013` and `0016` build indexes on tables that already exist, without `CONCURRENTLY`
  and without a `lock_timeout`. The reason: no live database exists, so there is no traffic that a lock could stop
  and no large table to read. Migration `0017` adds no check, foreign key or index, but it changes privileges and
  triggers without a `lock_timeout` too. `0018` and `0019` add checks, unique constraints and indexes to existing
  tables in one step, for the same reason. The exemption ends there. From the first live database on the rules bind
  for every new migration, `CONCURRENTLY` for indexes included.
- Changing an enumeration means replacing its `CHECK` constraint in the same way. Adding a value is an
  expand step; removing one is a contract step after no row uses it.
- From the first live database on, an index on an existing table is built with `CREATE INDEX CONCURRENTLY`. On a
  partitioned table this is done partition by partition and the results are attached to the parent index.
  PostgreSQL does not build an index concurrently inside a transaction, so the present runner, which runs every file
  in one, needs a second mode before the first such index. That mode does not exist yet.
- A column is made `NOT NULL` only after a backfill and a validated check.
- A migration never rewrites or deletes rows of an append-only table. If a ledger or audit table needs a
  structural change, the migration states explicitly how history is preserved, and it is reviewed by a
  second person.
- Triggers and the maintenance functions of section 2.4 are created and changed only by migration, so their
  definitions are in version control.
- Long data backfills are worker jobs, not migrations; a migration should finish quickly.

### 10.3 Order of arrival

The tables do not all arrive at once. The phases are defined in
[DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md); in outline, the foundation phase creates the migration
runner and a minimal schema sufficient for one request to be reserved and settled (including the staff and
approval tables that price and exchange-rate versions reference, section 4.5), the money-core phase
completes the wallet, ledger, reservation and request tables with their invariants, and identity, catalog
and pricing, payments, and reconciliation follow in their own phases. The tables of section 11 are in none
of the first-release migrations.

The foundation migrations of Phase 1 create nineteen tables:

| File | Tables | Rows |
|---|---|---|
| `0001_tenants_and_staff.sql` | `organizations`, `staff_users`, `approval_requests`, `api_keys` | — |
| `0002_catalog.sql` | `providers`, `provider_models`, `models`, `gateway_profiles`, `model_routes` | The gateway profile `managed-default` |
| `0003_pricing.sql` | `provider_price_versions`, `model_price_versions`, `fx_rates` | — |
| `0004_wallet_and_ledger.sql` | `wallets`, `wallet_reservations`, `ledger_accounts`, `ledger_transactions`, `ledger_entries` | The system ledger accounts, in BDT |
| `0005_requests_and_usage.sql` | `inference_requests`, `usage_records`, with their partitions (section 5.3) | — |
| `0006_ledger_and_price_guards.sql` | None. Closes gaps of `0003` to `0005`: entries only with their header, `ledger_accounts` append-only, the approval of a posting checked at commit, no `NaN` | — |
| `0007_wallet_columns.sql` | None. Narrows what `bdrouter_app` may change in `wallets` | — |

The migrations of Phase 2 (money core) create five more tables and leave `0001` to `0007` as they were:

| File | Tables | What it does | Rows |
|---|---|---|---|
| `0008_settlement.sql` | None | `inference_requests`: four columns (`settle_rule`, `pending_outcome`, `output_estimate`, `evidence_until`), the value list of `termination_cause`, the checks of the estimate permission. `wallet_reservations`: two checks and the trigger `transition`. The indexes of the worker, the sweeper and R1. Column-level `UPDATE` for `bdrouter_app` on both tables, and no `DELETE` on `inference_requests` | — |
| `0009_ledger_checks.sql` | None | The trigger `wallet_balance_after` on `ledger_entries`; the currency check on `usage_records`, `fx_rates` and `approval_requests`; `list_price_usd >= 0`; two indexes for reconciliation | — |
| `0010_outbox_and_reconciliation.sql` | `outbox_events`, `reconciliation_runs`, `reconciliation_items`, `ledger_balance_checkpoints` | Their checks, indexes and privileges (sections 4.6 and 4.9) | — |
| `0011_system_settings.sql` | `system_settings` | The check of keys and values, and the privileges (section 4.9) | `reservation_safety_bps`, `platform_output_cap`, `max_request_duration` |

The migrations of Phase 3 (accounts, API keys, staff and audit) create fifteen more tables and leave `0001` to `0011`
as they were. That makes 39 tables, without the partitions and `migration.history`:

| File | Tables | What it does | Rows |
|---|---|---|---|
| `0012_customer_identity.sql` | `users`, `user_mfa_factors`, `user_recovery_codes`, `email_tokens`, `sessions`, `organization_members`, `org_notification_settings`, `org_limits` | Their checks, indexes and privileges (section 4.1). `api_keys`: the foreign key of `created_by`, two indexes, column-level `UPDATE` for `bdrouter_app` and no `DELETE` (section 4.3) | One suspended user for each creator of an existing API key |
| `0013_staff_and_approvals.sql` | `staff_recovery_codes`, `staff_sessions` | `staff_users`: five columns and a check. `approval_requests`: the trigger `keep_decided` and three indexes. `ledger_transactions`: one posting of a type for each approval. Column-level `UPDATE` for `bdrouter_app` on the first two, and no `DELETE` (section 4.2) | None; disables the staff user of the development seed |
| `0014_audit_and_security_events.sql` | `audit_logs`, `audit_chain`, `audit_head_exports`, `security_events` | The hash chain with its two functions and triggers (section 8.3), and the function `delete_expired_security_events()` (section 2.4) | The start of the chain in `audit_chain` |
| `0015_idempotency_and_settings.sql` | `idempotency_keys` | A new check of `system_settings` (section 4.9) | `email_verification_required`, `single_operator_daily_cap_micros`, `approval_lifetime_hours` |
| `0016_request_search.sql` | None | Three indexes on `inference_requests` (section 4.7) | — |

The step after Phase 3 adds one migration. It creates no table, changes no row and leaves the files `0001` to `0016` as
they were:

| File | Tables | What it does | Rows |
|---|---|---|---|
| `0017_staff_role.sql` | None | The rights of `bdrouter_staff`, and narrower ones for `bdrouter_app` (sections 2.2 and 4). Four functions for the worker and the edge (section 2.4). The triggers `actor` and `poster`. Row-level security on `idempotency_keys`. New versions of `chain_audit_row()` of `0014` and `check_wallet_balance_after()` of `0009` (section 8.2) | — |

The migrations of Phase 4 (catalog, prices, settings, the gateway watch) create two more tables, which makes 41, and
leave `0001` to `0017` as they were:

| File | Tables | What it does | Rows |
|---|---|---|---|
| `0018_catalog.sql` | `route_probes`, `gateway_observations` | The activation rule with its triggers, the formats of names and capabilities, and the functions of the cap, of probes and of checks (sections 2.4 and 4.4). The rights of staff on the catalog. The rights of `bdrouter_worker`, most of them taken from `bdrouter_app` (section 2.2). `reconciliation_items.opened_by`. A BRIN index on `usage_records`. Drops `disable_model_route()` | Disables every route that has a probe result and clears the result, because nothing probed a route before |
| `0019_prices_and_settings.sql` | None | The end of a version can move while it has not ended; one approval makes one version; the kind `setting_change`; the rights of staff on versions and settings (sections 4.5 and 4.9) | `inference_drain`, `fx_max_age`, `price_guard_rail_bps`, `provider_spend_alarm_usd_micros` |

What a database that exists needs for them:

- The bootstrap script has to run first, for the role `bdrouter_worker`. An existing `.env` needs
  `BDROUTER_WORKER_PASSWORD` and `WORKER_DATABASE_URL`; Compose stops with a message without them.
- **After `0018` every active route is stopped until it is probed.** Staff verify, probe and activate it. In the
  development environment `make seed` starts the seeded route again; it writes a passed result itself, without a call.
- A row that breaks one of the new formats stops the migration, for example a capability with an old name, or two
  versions with one approval. Only data made by hand can have the second.

The tests of `0018` and `0019` are in `catalog_integration_test.go`, `schema_integration_test.go` and
`privileges_integration_test.go`, all in `apps/core/migrations/`: every condition of the activation rule, withdrawal and
activation at the same time, the functions, the formats, what each role must not do, the end of versions, and a database
filled at `0017` and then migrated.

The tests of Phase 3 are in `apps/core/migrations/identity_integration_test.go`: the constraints of the new tables,
decided approvals, one posting for each approval and type, the audit chain under concurrent transactions and
recomputed outside the database, the retention function, use of the indexes, and keys that were made before `0012`.

The tests of `0017` are in `privileges_integration_test.go` in the same folder. `TestPrivileges` compares the rights of
`bdrouter_app`, `bdrouter_worker`, `bdrouter_staff` and `bdrouter_ro` with the complete list, also when the default
privileges grant everything. The others try what each role must not do, the functions of section 2.4 against objects
of the caller with the same names, and the migration on a database with rows and without the new role.

Rows of Phase 1 stay valid. A request that Phase 1 parked has no `settle_rule`, so the worker charges only usage that
the provider reported. The tests are `apps/core/migrations/schema_integration_test.go` (schema and ledger,
constraints) and `settlement_integration_test.go` in the same folder (transitions, the estimate permission, the new
tables, the settings, use of the indexes, and a database filled at `0007` and then migrated).

The checks, unique constraints and foreign keys that section 4 proposes for the tables of `0001` to `0019` were
created. Planned and not created yet:

- every table of section 4 that no migration above names: the rollups and `request_rejections_hourly`, and the
  payment tables;
- the maintenance function for partitions (section 2.4), and with it partitions after December 2027;
- the indexes that section 4 names as planned: one on `usage_records` for the usage detail and one on
  `wallet_reservations` for archival. They arrive with the queries that need them.

What the database still does not enforce. Core does not do any of this, so each point is a second line of defence
that is missing, not a wrong posting. The response to each is a proposal of this document (section 14.2).
Migrations `0008` and `0009` closed two points of the Phase 1 list: the references of requests and holds, and the form
of currencies and list prices. Migrations `0012` and `0013` closed three more: the columns of `api_keys`, a change of
an approval after its decision, and several postings of one type for one approval. Migration `0017` closed two: a request
that is inserted as `approved`, and the way from the customer API to the staff tables. Migration `0018` closed one, the
hiding of a changed balance from reconciliation, and the bootstrap script another, settings and connections of a login
without a limit (section 2.2). What remains:

- The trigger that checks the approval of a posting compares neither the ledger type nor the amount nor the
  organization of the posting with the payload of the request. No running process can post such a type today (section
  4.6); this matters again with the first staff posting.
- That two people decided, and who is active, is a rule of Core, not of the database. A compromised staff process can
  approve any request in the name of any staff user, insert a version of a price for it, and raise a setting without any
  approval.
- `bdrouter_app` can change a balance without a ledger entry. Reconciliation reports it afterwards (section 2.3).
- A role may change its own password and its own settings. The bootstrap script resets the settings at its next run, not
  before.
- The database cannot know whether a cap or the usage of a provider model was really tested. A person says so, alone,
  with a reason that is audited.
- A staff-initiated `reversal`, `chargeback` or `topup` without any approval is accepted, because the type alone
  does not tell it from a posting of the system (section 4.6). R1 reports it afterwards, a `topup` only when it names a
  staff user (section 6, I9).
- Nothing in the database compares the status of a request with the status of its hold, or the captured amount with
  the usage record. Core changes them in one transaction, and R2 compares them (section 6).
- `created_xid` belongs to one database cluster. After a logical restore into a new cluster, where the counter
  starts again, an old header could carry the id of a future transaction. This follows from how the ids work and
  has not been tried. The restore procedure of Phase 9 must cover it.

---

## 11. Tables planned for later phases

None of the tables in this section is part of the first-release migrations. They are listed so that the
first release does not close the door on them. Where a shape is fixed it is given; where it is not,
only the role of the table and the constraints it will have to respect are stated.

### 11.1 Bring your own key (BYOK)

Whether BYOK is offered at all, and its fee model, is owner decision OD-08. If it is, customer provider keys
are envelope-encrypted in Core's database and injected per request through a *separate* gateway instance
that holds no platform keys (ADR-23). The shape below is fixed; whether it is ever built is OD-08.

`byok_credentials`

| Column | Notes |
|---|---|
| `id` | |
| `org_id` | |
| `provider_id` | Only providers with `byok_supported = true`. |
| `label` | |
| `ciphertext` | The customer's provider key, encrypted with a data key. |
| `wrapped_dek` | That data key, wrapped by a key-encryption key held outside the database. |
| `kek_version` | Which key-encryption key wrapped it. |
| `key_fingerprint` | An HMAC of the key, to detect duplicates without decrypting. |
| `last4` | For display. |
| `status` | `active`, `invalid`, `revoked`. |
| `validated_at`, `last_used_at` | |
| `created_by`, `created_at` | |

- Unique: `(org_id, provider_id, label)`.
- The encryption binds each ciphertext to its row: the additional authenticated data is
  `org_id ‖ provider_id ‖ credential id ‖ kek_version`, so a ciphertext copied to another row cannot be
  decrypted there.
- A value that starts with `sk-bf-` is refused at registration and again at dispatch, because the gateway
  would treat it as one of its own virtual keys instead of a provider key (BF-68; Verified (tag)).

`org_provider_settings`

| Column | Notes |
|---|---|
| `org_id`, `provider_id` | Proposed primary key. |
| `key_mode` | `managed`, `byok`. There is no mixed mode. |
| `byok_credential_id` | The credential used when `key_mode = 'byok'`; null otherwise. |

The first release already carries the hooks: `providers.byok_supported`, `gateway_profiles.purpose`,
`inference_requests.billing_mode`, `usage_records.billing_mode`, and the `revenue_byok_fee` account kind.

### 11.2 Other planned tables

| Table | Role | Shape | Constraints the design must respect |
|---|---|---|---|
| `organization_invitations` | Inviting a person into a team organization. Arrives with team organizations. | Not fixed. | An invitee has no `users` row yet, so the table is keyed by e-mail address and organization, not by user. The token is stored as a hash. |
| `inference_attempts` | One row per upstream call, once Core authors cross-provider fallback chains and one request can cause several calls. | Not fixed. | The attempt columns of `inference_requests` (`attempt_id`, `served_provider`, `served_model`, `upstream_status`, `upstream_retries`, `gateway_instance`) move here. If partitioned, the partition key must be its own primary key, as in section 5.2. |
| `price_tiers` | Prices that depend on volume or context length. | Not fixed. | Every tier that affected a charge must be pinned on the usage record, like the price versions today. |
| `org_price_overrides` | Per-organization discounts. | Not fixed. | The override applied must be pinned in `price_snapshot` and on the usage record, or a discounted charge cannot be reproduced. An exclusion constraint over a nullable `model_id` needs care: a null never conflicts, so "all models" overrides could overlap unless the constraint uses a substitute value. |
| `platform_fee_rules` | The BYOK platform fee. | Not fixed; depends on OD-08. | Versioned and approved like prices. |
| `api_key_spend_periods` | Per-key spend limits. | Design sketch only: one row per key and period with the spent and the reserved amount, updated inside the reserve and settle transactions. | The limit check must be part of the reservation gate of section 7.1, not a separate read. |
| `credit_grants` | Promotional or sign-up credit with an expiry. | Not fixed; depends on OD-06. The first release has no automatic sign-up or promotional credit. | Today's single `non_refundable_micros` counter cannot expire part of a balance; grants with their own remaining amount and expiry would be needed. |
| `inference_idempotency` | De-duplicating customer retries of inference calls. | Not fixed. | Must be unpartitioned so that its key is globally unique, and must be written in the reservation transaction; a cache alone is not sufficient (ADR-18). |

---

## 12. The bifrost database

Database `bifrost` belongs to Bifrost. It is described here only so that the boundary is clear; BDRouter
defines none of its tables.

### 12.1 Ownership

- It is owned by the role `bifrost`, which can connect to nothing else.
- Bifrost creates and migrates its own schema when it starts (BF-54; Verified (main)). BDRouter's migrations
  never touch it.
- Bifrost is configured to keep both of its stores there: the configuration store and the log store
  (BF-54, store configuration shape; Verified (tag)).
- **Core never reads or writes it with SQL** (ADR-03, ADR-19). The gateway's internal schema is not a
  contract: it is free to change in any release, and Bifrost releases frequently (BF-05; Docs-only). Core
  uses only Bifrost's HTTP API, through the one adapter package that is allowed to know about Bifrost
  (ADR-04).

### 12.2 What it holds

| Content | What BDRouter relies on | Verification |
|---|---|---|
| Gateway configuration: providers, platform provider keys, virtual-key profiles, client settings, admin authentication | Nothing at run time. The configuration is declared in a file under version control and, with `source_of_truth` set to `config.json`, every section present in the file is authoritative at each start: edits made any other way are reverted and removed entries are pruned. Observed on the pinned image (CT-21, a fail with a proposed disposition): this holds for sections that the file names, also when they are named as empty. It does not hold for a virtual-key value rotated through the management API, for the datasheet addresses in `framework.pricing`, and for skills and prompt folders. | BF-64; Verified (tag). |
| The same configuration, as loaded | Bifrost loads configuration, virtual keys and counters into process memory at start and refreshes them only after a write handled by the same process. This is one reason the first release runs a single Bifrost replica (ADR-20). | BF-20; Verified (main). Bifrost's own statement that several nodes on one PostgreSQL store are unsupported is Docs-only. |
| Secrets: provider keys and virtual-key values | Virtual-key values are stored reversibly. Encryption at rest is opt-in through the `BIFROST_ENCRYPTION_KEY` setting; without it secrets are stored in plaintext, and the key cannot be rotated without wiping the database. BDRouter sets the key before the first start. Observed on the pinned image (Phase 1, 2026-12-24): with the setting missing, Bifrost starts, reports healthy and stores secrets in plaintext without logging a warning, so the deployment itself must refuse an empty value. With the setting present, no secret of the template and no stored secret was found in plaintext in the database (CT-28, pass); a start with a different encryption key on the same database fails. | BF-30; Verified (tag). BF-54; Verified (main). |
| Request logs (the *evidence*) | One row per upstream call, keyed by the request id the caller supplied, which is Core's `attempt_id`. Core generates a fresh id for every call and never uses one twice. Read in source: a second row with the same id is silently dropped. Observed on the pinned image (CT-10, a fail with a disposition fixed in advance): that holds for a later duplicate, but when a request ends after the row of another request with the same id was written, its tokens overwrite the finished row. A row is readable about 5 seconds after the answer at the latest (CT-07, pass; 60 of 60 rows within 10 seconds), and an unknown or unfinished request gives 404. Rows carry token counts, a cost figure and a status. Rows produced by platform-initiated calls (route probes, canaries, drift checks) carry the log metadata `x-bf-lh-purpose` (value `probe`, `canary` or `drift-check`) and have no `inference_requests` row and no `usage_records` row; reconciliation R3b excludes them. | BF-44; Verified (tag). BF-45; the HTTP routes are Verified (tag). The `x-bf-lh-*` log metadata: BF-55; Verified (main; identifier present at tag); its presence in the log row was observed (CT-22). |
| The quality of those logs | Log writes are asynchronous, batched and can be dropped under load; rows can be re-priced in place, deleted in bulk, and expire by retention. A row is written only after the request completes, and a row still in a processing state is not evidence. Logs are therefore evidence for reconciliation, never a ledger. | BF-45; Verified (tag) for the routes, Verified (main) for the write, re-pricing, deletion and retention behaviour. BF-67; Verified (tag) for the routes, field contents read on `main`. |
| Bifrost's own cost figure | A binary floating-point USD amount computed from Bifrost's price sheet. Core never bills from it; it is a cross-check in reconciliation R3. | BF-40; Verified (main; identifier present at tag). |
| Governance counters (budgets, rate limits) | Nothing. They are kept in memory and written to the database periodically, with no hold and no estimate of an incoming request. BDRouter does not use them for customers (ADR-05). | BF-32; Verified (main; identifier present at tag). |
| Dashboard settings | Nothing, with one exception: the announcements feed has no switch in the configuration file at the pinned version and can only be turned off through a setting persisted in the configuration store. | BF-70; Verified (tag). |
| Request content | Not free of it. Content logging is disabled in the deployment profile, and BDRouter persists no content itself (ADR-25). Observed on the pinned image (CT-22, a fail; the roadmap prescribes stop and review): prompts, answers and tool arguments are not stored, but the text of an error that a provider returns is, up to 2,048 bytes, and a provider may quote the request in it; so are the names of the functions a model calls. Proposed, for the owner to decide: treat this database as one that can hold fragments of content, keep its retention short, and name the exception in ADR-25 and in the privacy statement. | The `client.disable_content_logging` configuration key: Verified (tag), existence only. |

### 12.3 How Core uses the evidence without touching the database

The worker signs in to Bifrost's management API with a session login (BF-69; Verified (tag)) and reads,
over private HTTP: a single log row by `attempt_id` (for deferred settlement), and the counter of dropped log rows
(so that a window with losses is marked `evidence_incomplete` instead of being trusted). Since Phase 4 it also reads
the log rows of a time window that carry one of the three purposes of platform calls, for the spend alarm, and the
configuration that the gateway reports, for the drift check. Log rows of customer requests by time window (for
reconciliation R3) are planned with R3. The routes are Verified (tag) (BF-45, BF-67), and they behaved as read on the
pinned image (CT-07 and CT-25, both pass). Three observations bind the worker: the counter of dropped rows starts at
zero again when Bifrost restarts, so its value is compared with the one in the `summary` of the previous run of R2
(section 4.9), and a restart between two equal values cannot be seen; the time of a row is the start of its request,
so a window can still gain rows after it was read; and one query returns at most 1,000 rows. The last two concern R3.
Whatever Core learns is copied into its own tables: usage into `usage_records`, snapshots into `reconciliation_items`.
Nothing in `bdrouter` holds a reference that needs the `bifrost` database in order to be interpreted.

### 12.4 Operational consequences

- **It is a secret store.** The database contains the platform's provider keys. Access to it, and to its
  backups, is restricted accordingly. CT-28 confirmed that secrets are encrypted at rest when the key is set
  (section 12.2), so encryption of the storage layer is not needed for that reason. The database also stores an
  unsalted SHA-256 hash of each virtual-key value (observed by CT-28), which is one more reason for a long random
  value.
- **It shares a server with the money tables.** Bifrost's log writes compete for the same disk and the same
  connection limit as Core's transactions. This is acceptable for the first release and is measured in the
  load test (CT-15).
- **Its retention is Bifrost's.** The log retention period is set explicitly in the gateway configuration
  (`client.log_retention_days`; the key was read in the v2.9.2 configuration schema, Verified (tag)); the
  proposed value is in [SECURITY.md](./SECURITY.md). It must outlast the settlement grace period and the
  reconciliation look-back window.
- **Losing it loses no customer money.** Wallets, holds, the ledger and usage records are all in
  `bdrouter`. Losing `bifrost` loses evidence for requests not yet settled or reconciled, and the gateway's
  stored configuration, which is rebuilt from the configuration file. A first start on an empty database
  also needs Bifrost's pricing and model-parameter datasheets to be reachable (BF-72; Verified (main;
  identifier present at tag)), which is why BDRouter keeps pinned copies of them.
- **A second instance means a second database.** If BYOK is built (section 11.1), its separate gateway
  instance gets its own database and role, with the same rules.

---

## 13. Sizing notes

No target scale has been set (owner decision OD-15), so this section gives relationships, not capacity
numbers. Only one point has a measurement: contention on one wallet row, on a development machine
(`make measure-wallet`, test T16 of [BILLING_DESIGN.md](./BILLING_DESIGN.md) section 13.5). It describes that machine
and is no capacity figure.

### 13.1 Rows and writes per request

For one billable inference request:

| Table | Inserts | Updates |
|---|---|---|
| `inference_requests` | 1 | 2 or more (in flight; settled; one more to park and one for each claim of deferred settlement) |
| `wallet_reservations` | 1 | 1 to close, plus lease renewals on long streams |
| `wallets` | 0 | 2 (reserve, settle) |
| `usage_records` | 1 | 0 |
| `ledger_transactions` | 1 when the charge is positive | 0 |
| `ledger_entries` | 2 when the charge is positive | 0 |
| `outbox_events` | 1 | 2 (claimed; processed), and a deletion after 7 days |
| Rollups, `api_keys.last_used_at` | — | asynchronous, batched |

A request rejected before reservation writes nothing synchronously.

ILLUSTRATIVE arithmetic, not a target: at a sustained 10 requests per second there are 864,000 requests a
day and about 26 million in a 30-day month. That is about 26 million rows a month in each of
`inference_requests` and `wallet_reservations`, up to 26 million in each of `usage_records` and
`ledger_transactions`, up to 52 million in `ledger_entries`, and about 52 million wallet row updates. The
figures scale linearly with the request rate.

### 13.2 Where contention is expected

- **The wallet row.** Every request of an organization updates the same row twice. A single busy
  organization therefore serialises its own reservations and settlements on one row lock. The transactions
  are kept short for this reason: nothing slow (no network call, no gateway request) ever happens while the
  row is locked. Contention on a hot wallet is measured in the load test. The documented scale path, not
  built in the first release, is leased sub-balances or micro-batched captures.
- **System ledger accounts** are not a contention point, because no balance row exists for them
  (section 4.6).
- **Foreign keys on the reservation path.** Each declared foreign key on `inference_requests` takes a shared
  lock on its parent row. Under high concurrency on one organization this is measurable; the load test
  decides whether these five stay declared or become logical references checked by reconciliation.
- **The audit chain** serialises audit writes (section 8.3): changes by customers and staff, and views by staff. It is
  off the inference path.

### 13.3 Storage behaviour

- Rows of `wallets`, `wallet_reservations` and `inference_requests` are updated after insertion and produce
  dead row versions. `wallets` uses a lowered `fillfactor`; the vacuum settings of the other two are tuned
  with measurements. Updates that change a column used by a partial index (`status`) cannot be heap-only. Since
  migration `0008` this also holds for `lease_until` and `settle_after`, so each renewal of a lease and each claim
  writes index entries.
- Every index on the two partitioned tables is paid on every request. The recommended set in section 4.7 is
  deliberately small. Migration `0016` added three to `inference_requests` for the request search of staff, so each
  insert there writes three more index entries. What they cost under load has not been measured.
- The unpartitioned money tables (`wallet_reservations`, `ledger_transactions`, `ledger_entries`) grow
  without bound in the first release. That is a deliberate trade for global uniqueness (section 5.4) and
  the first thing to revisit when volume data exists.
- Ids are time-ordered, so inserts go to the right-hand edge of each primary-key index and recent data stays
  in memory.

### 13.4 Connections and availability

- The PostgreSQL connection limit must cover the pools of the four Core processes and the connections
  Bifrost opens for its two stores. A pool of Core has at most 8 connections, unless its address names another number
  (`pool_max_conns`). Bifrost opens two pools of at most 50 by default. Each role has a limit (section 2.2), and the
  development server allows 200 connections. All are working defaults; the numbers of a deployment follow from OD-11.
- No connection pooler has been chosen. The design does not depend on session state, except in `bdrouter migrate`,
  which holds a session advisory lock (section 10) and needs a direct connection.
- PostgreSQL is a single point of failure for the whole product in the first release: Core cannot reserve
  or settle without it. Replication, backups, point-in-time recovery and the restore drill depend on the
  hosting decision (OD-11) and are planned in [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md). If
  PostgreSQL is unavailable at settlement, the hold stays in place and the worker recovers the request
  later from gateway evidence ([ARCHITECTURE.md](./ARCHITECTURE.md)).
- Database hosts keep their clocks synchronised. The database clock decides every expiry, so skew between
  Core hosts affects only the timestamp inside generated ids.

---

## 14. Open questions and owner decisions

### 14.1 Owner decisions that shape this schema

The full list and its status are in [PRD.md](./PRD.md). This document states a recommendation where one
exists and does not resolve any of them.

| Id | Decision | Where it touches the schema | Recommendation in the design |
|---|---|---|---|
| OD-01 | Wallet currency, and who sets the exchange rate and spread | `wallets.currency`, `fx_rates`, seeded ledger accounts | BDT wallets with USD prices and a staff-managed, versioned rate. The schema works for any currency. Needs finance and legal confirmation. |
| OD-02 | Disconnect policy: drain or cancel, per model | `provider_models.on_disconnect`, `provider_models.cancel_billing` | Drain by default; cancel only as an explicit per-model choice once the provider's cancel billing is verified. Phase 2 builds draining only, as a working default. |
| OD-03 | The charging policy, row by row | Which situations write a `usage_records` row with a zero charge, an estimate flag or an absorbed cost | The table of recommended defaults in [BILLING_DESIGN.md](./BILLING_DESIGN.md), built in Phase 2 as a working default. The checks of `settle_rule` (section 4.7) depend on it. |
| OD-04 | Payment gateway or gateways, merchant onboarding, minimum top-up | Values of `payment_intents.provider` and `method`; when `payment_events` is first written; `gateway_clearing` accounts | None is assumed. Manual top-up claims first. |
| OD-05 | VAT or other tax treatment, invoices and receipts | `payment_intents.tax_micros`, the `tax_payable` account, possible invoice tables; retention of financial records | The columns exist and stay zero until decided. Needs an accountant's or a lawyer's opinion. |
| OD-06 | Refund policy, promotional or sign-up credit, credit expiry | `wallets.non_refundable_micros`, `refunds`, the refund admission rule, the later `credit_grants` table | No automatic credit in the first release; a goodwill credit or credit-direction adjustment is non-refundable unless its approval payload explicitly marks it refundable. |
| OD-08 | Whether to offer BYOK, and its fee model | The tables of section 11.1, `platform_fee_rules` | Later phase; shape fixed, nothing migrated. |
| OD-09 | What "marketplace" means beyond a public catalog | Third-party listings, reviews or revenue share would need tables that do not exist | The first release assumes a public catalog operated by BDRouter only. |
| OD-11 | Hosting target, region, deployment model | PostgreSQL topology, backups, where the audit chain head is exported | To be decided; nothing is assumed. |
| OD-12 | E-mail provider; SMS or phone sign-up | Phone sign-up would add identity columns and a token purpose | Not in the first release unless decided. Verification of the address before the first login is a setting, on as a working default (`email_verification_required`). |
| OD-14 | Data-retention periods, privacy policy, identity verification | Section 9; pseudonymisation of `users`; any identity-verification tables | Proposed defaults only. Phase 3 built the deletions with them; the 90 days of `security_events` are fixed in a function, so another period needs a migration. |
| OD-15 | Target scale | Partition granularity, index set, pool sizes, the hot-wallet scale path | Monthly partitions as a starting point; measured in the load test. |
| OD-17 | Staffing for maker-checker | `approval_requests.single_operator` and its daily cap; `staff_users.access_changed_at` for the settling period | Single-operator mode is a temporary exception with a cap and a daily review; it never covers a price or exchange-rate change beyond the configured percentage, nor the raise of that percentage or of the cap. Working defaults: cap 0, percentage 5 %, settling period 7 days, lifetime of a request 168 hours. |

### 14.2 Schema details still to be settled

These are design details, not owner decisions. Each has a proposal in this document and is settled when the
corresponding migration is written and reviewed. "Phase 1 chose" to "Phase 4 chose" mark a point that
a migration or the code now answers; like the rest of the schema it awaits the owner's review. The numbers are kept so
that references stay valid.

| # | Open point | Proposal here |
|---|---|---|
| 1 | The runtime role has no DDL rights, yet a worker must pre-create partitions. | A narrowly scoped function owned by the owner role (section 2.4). Not built after Phase 4; migration `0005` creates the partitions up to December 2027 (section 5.3). |
| 2 | Vocabularies not yet fixed: the `reference_type` values of postings that do not exist yet; the values of `approval_requests.subject_type` for kinds that do not exist yet. | Fixed in the phase that first writes each column; each becomes a `CHECK` list where the column allows it. For `inference_requests.endpoint` Phase 1 chose `chat_completions` and `embeddings` (migration `0005`). Phase 2 chose the four values of `termination_cause` (migration `0008`; Q7 of [BILLING_DESIGN.md](./BILLING_DESIGN.md) section 18.2), two outbox topics and five values of `reconciliation_items.subject_type` (migration `0010`), and the first keys of `summary` (section 4.9; no check). For a fault inside Core, such as a shutdown or a crash, Core stores no `fault_domain`; the outcome `platform_error` or the termination cause names it. Phase 3 chose the values of `security_events.actor_type` and the first list of `kind` (migration `0014`), the names of the audit actions (in code, `apps/core/internal/audit`; no check beyond "not empty") and the approval subject `organization` (in code). Phase 4 chose `passed` and `failed` for `model_routes.last_probe_status` and the table `route_probes` as the queue of probes (migration `0018`), and four more approval subjects (in code, section 4.2). Those named on the left are open. |
| 3 | Whether a `cost_plus` price version leaves its price columns null, and how such a price is shown in the public catalog. | Null, with the displayed price derived from the current provider price and the markup. Phase 1 chose null, as a check (migration `0003`). Phase 4 chose the display: the public catalog shows the resulting price, not the mark-up or the mode. |
| 4 | The key name, in `system_settings`, of the percentage beyond which a price or exchange-rate change can never be approved under the single-operator exception. | Phase 4 chose `price_guard_rail_bps` (migration `0019`, section 4.9). |
| 5 | Several fixed tables listed no `created_at` (`provider_price_versions`, `model_price_versions`, `fx_rates`, `gateway_profiles`, `staff_recovery_codes`). | Add `created_at` to each. Phase 1 chose this for the first four (migrations `0002` and `0003`), Phase 3 for `staff_recovery_codes` (migration `0013`). |
| 6 | `approval_requests.amount_micros` had no currency column beside it. | Phase 1 chose a `currency` column, present exactly when the amount is (migration `0001`). |
| 7 | `reconciliation_items.run_id` for items raised by the settlement path outside any run. | Nullable. Phase 2 chose this (migration `0010`). |
| 8 | Rollups: `currency` is not a key column; which timestamp assigns a request to a bucket; the time zone of the daily bucket. | Add `currency` to the key if an organization can ever hold two currencies; bucket by the request's creation time; decide the daily boundary together with the console's reporting needs. |
| 9 | Which key encrypts `user_mfa_factors.secret_encrypted` and `staff_users.totp_secret_encrypted`. | An application encryption key in the secrets inventory of [SECURITY.md](./SECURITY.md). Phase 3 chose two separate keys, one for customers and one for staff, both outside the database. |
| 10 | I6 has no reconciliation until R5 exists; I8 is assigned to no reconciliation level. | Run both as plain checks with R1 (section 6). Phase 2 built the one for I8, as far as I8 exists without refunds. The one for I6 comes with manual top-ups. |
| 11 | Whether the five foreign keys on `inference_requests` stay declared. | Declared first (migration `0005`); decided by the load test. |
| 12 | The spelling of ledger idempotency keys other than `usage:<request_id>` and `topup:<intent_id>`. | The table in section 4.6. Fixing these spellings closes Q8 of [BILLING_DESIGN.md](./BILLING_DESIGN.md) section 18.2. The development seed writes `goodwill_credit:<approval_request_id>`, which does not fix the spelling. |
| 13 | `refunds` has no currency column and no idempotency column of its own. | Currency from the payment intent; the refund id as the idempotency anchor (`refund:<refund_id>`, `refund_payout:<refund_id>`). |
| 14 | `inference_requests` holds no client address, which limits the investigation of a stolen key. | Not added here; raised in [SECURITY.md](./SECURITY.md) and subject to OD-14. |
| 15 | The mechanism of the audit hash chain and the place its head is exported to. | Phase 3 chose a trigger that locks the one row of `audit_chain` (migration `0014`, section 8.3). The export and its verification job exist; only the export target is open and follows OD-11. |
| 16 | `approval_requests` has a status `expired` but no expiry column. | Derive expiry from `created_at` and a configured lifetime. Phase 3 chose this, with the setting `approval_lifetime_hours` (migration `0015`). |
| 17 | Whether `usage_records` joins the fixed append-only list. | Yes: no `UPDATE` or `DELETE` for the runtime role (section 8.1). Phase 1 chose this (migration `0005`), by privileges and without a trigger. |
| 18 | A one-time code must not be accepted twice inside its validity window, but `user_mfa_factors` and `staff_users` have no column that remembers the last accepted time step (raised in [SECURITY.md](./SECURITY.md)). | Add a nullable `last_used_step bigint` to both; a code is accepted only for a step greater than the stored one. Phase 3 chose this (migrations `0012` and `0013`). |
| 19 | `gateway_profiles` has no place for the result of the last canary, which the gateway-health view of the Admin API must read from storage. | Phase 4 chose a table instead of three columns, `gateway_observations` (migration `0018`, section 4.9), because the health of the gateway has more parts than the canary. |
| 20 | One approval request could authorise several ledger postings, and nothing compares its payload with them (section 10.3). | A unique constraint on `(approval_request_id, type)` in `ledger_transactions`. The type is part of it because a refund and its payout may share one approval, which depends on Q16 of [BILLING_DESIGN.md](./BILLING_DESIGN.md) section 18.2. Phase 3 chose this (migration `0013`). The comparison with the payload stays in the posting transaction and in R1. It is not built, and is needed before the first staff posting. |
| 21 | An approval request could be changed after it was decided. | A trigger that refuses every change of a decided request, for every role. Phase 3 chose this (migration `0013`). |
| 22 | `bdrouter_app` could change the owner or the wallet of existing rows in `wallet_reservations`, `inference_requests` and `api_keys`. | Column-level `UPDATE` as migration `0007` does for `wallets`, in the phase that knows which columns its writers change. Phase 2 chose this for the first two tables (migration `0008`), Phase 3 for `api_keys` (migration `0012`). |
| 23 | Currency columns outside `wallets` and `ledger_accounts` have no format check, and `usage_records.list_price_usd` may be negative. | The check of migration `0006` on the other tables, and `list_price_usd >= 0`. Phase 2 chose both (migration `0009`). |
| 24 | How a person closes a finding that cannot be undone. A ledger row cannot be edited, so after such an item is set to `resolved` or `ignored`, the next full run of R1 opens a new one. The same holds for a wrong checkpoint, which no role of Core can correct. | Settled with the function of the Admin API that resolves items, together with the columns it may change. |
| 25 | Processes of Core share a database role (section 2.3). | A separate role for `admin` and the operator commands, and no right on the staff tables for the others: built (migration `0017`). A role for the worker: built (migration `0018`). Both await the owner's review. Open: `edge` and `api` share `bdrouter_app`, which can still write a balance without a ledger entry. |
| 26 | How long rows of `route_probes` are kept. | Nothing deletes them. To be set with the other periods of section 9 (OD-14). |

### 14.3 Points settled by this design

The points below are decided and are no longer open. Like everything tagged fixed, they are fixed by this
design, pending owner review.

- **Request status on expiry and late capture.** An expired hold gives `released` with outcome `abandoned`;
  a late capture moves the request `released → settled`, the only way out of `released`;
  `reserved → released` is allowed (section 4.7). Exercised by the interleaving tests of section 6.
- **Token counts.** `usage_records.input_tokens` is the gross prompt token count (it includes cached read
  and cached write tokens, which are also stored as sub-counts) and `output_tokens` includes reasoning
  tokens.
- **Rounding of stored values.** `fx_rates.rate` is rounded half up to ten decimal places when the version
  is created, and the `CHECK` of section 4.5 repeats that rule; the USD reporting columns of `usage_records`
  are stored rounded half up to ten decimal places and never feed a charge.
- **Approval of prices and exchange rates.** Every price and exchange-rate version needs an approved
  request (`approval_request_id` is `NOT NULL` on all three version tables, section 4.5); a change beyond
  the configured percentage can never be approved under the single-operator exception.
- **Approval kinds for other staff postings.** Staff-initiated `writeoff`, `reversal` and `chargeback`
  postings use approval kind `wallet_adjustment` with the ledger type named in the payload; they need
  no kind of their own. `payout` and `refund_payout` are bookkeeping of the gateway phase (R5) and their approval
  path is decided then. The manual refund payout made before a gateway exists is fixed at the start of
  Phase 6, before refunds are built (Q16 of [BILLING_DESIGN.md](./BILLING_DESIGN.md)).
- **Review of a customer's top-up claim.** A customer claim creates no `approval_requests` row; the review
  is recorded on the intent (`reviewed_by_staff_id`, `reviewed_at`, `verified_amount_micros`, `verified_at`,
  `rejected_reason`) and in the audit log; an approval row of kind `manual_topup` is used only for
  staff-entered top-ups.
