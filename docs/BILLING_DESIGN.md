# BDRouter — Billing Design

| | |
|---|---|
| **Status** | Draft for owner review |
| **Phase** | 0 (architecture planning). The parts of Phases 1 to 4 are built, except the staging milestone of Phase 2; nothing is deployed |
| **Date** | 2026-12-20; notes of Phases 1, 2 and 3 added 2026-12-24, of the database role for staff and of Phase 4 2026-12-25 |
| **Related** | [PRD](./PRD.md) · [Architecture](./ARCHITECTURE.md) · [Database schema](./DATABASE_SCHEMA.md) · [API specification](./API_SPECIFICATION.md) · [Security](./SECURITY.md) · [Development roadmap](./DEVELOPMENT_ROADMAP.md) |

## Purpose and scope

This document is the home of every money rule in BDRouter: how prices and exchange rates are stored, how a request is
priced, how a wallet balance is reserved before a request is sent to an AI provider, how the final charge is settled
exactly once, how the ledger records it, how customers add money, and how the platform proves afterwards that its
books agree with what actually happened. It is a design document. Phase 1 created the database tables that pricing,
holds, the ledger and usage need, with their constraints ([DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md) section 10.3), a
development seed, and the inline path: estimate, hold, settlement and release of non-streaming chat requests. Phase 2
added streaming, deferred settlement from evidence, the sweeper, late capture, the outbox and reconciliation levels R1
and R2. Phase 3 changed no rule of pricing, holds or settlement. It added the wallet that every new organization gets
(section 9.1), the auth cache with its early look at the balance (section 5.6), and limits on requests, tokens and
concurrency (section 5.8). Phase 4 added the changes of prices and rates by staff with their guard rail (section 3.6),
the maximum age of the exchange rate, the estimate for tools and images (section 5.1), drain mode, the rule for an
output cap that does not hold (section 6.7), the provider spend alarm (section 15.4) and a database role of its own
for the worker. Payments, refunds, staff functions that move money, levels R3 to R6 and the `cancel` policy are not
built. Paragraphs marked **Phase 1** to **Phase 4** say what the code does today. Where the owner has not decided, the
code follows a **working default**: the recommendation of this document, which awaits the owner and can be changed. No
customer money exists, no payment gateway has been chosen, no provider account exists, and every price, exchange rate
and amount shown is marked ILLUSTRATIVE.

Topics that belong to other documents are summarised in two or three sentences and linked: the component
design and the full request lifecycle are in [ARCHITECTURE.md](./ARCHITECTURE.md), table definitions are in
[DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md), endpoint contracts are in
[API_SPECIFICATION.md](./API_SPECIFICATION.md), threat analysis is in [SECURITY.md](./SECURITY.md), the list
of owner decisions is in [PRD.md](./PRD.md), and phase ordering is in
[DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md).

## Contents

1. [Goals, non-goals and principles](#1-goals-non-goals-and-principles)
2. [Money representation](#2-money-representation)
3. [Price book and FX](#3-price-book-and-fx)
4. [Cost and charge formulas](#4-cost-and-charge-formulas)
5. [Reservation](#5-reservation)
6. [Settlement](#6-settlement)
7. [Usage source hierarchy and disconnect policy](#7-usage-source-hierarchy-and-disconnect-policy)
8. [Charging policy](#8-charging-policy)
9. [Ledger](#9-ledger)
10. [Wallet semantics](#10-wallet-semantics)
11. [Payments](#11-payments)
12. [Idempotency map](#12-idempotency-map)
13. [Concurrency design](#13-concurrency-design)
14. [Reconciliation](#14-reconciliation)
15. [Provider cost and margin](#15-provider-cost-and-margin)
16. [BYOK billing](#16-byok-billing)
17. [Financial risk register](#17-financial-risk-register)
18. [Open questions and owner decisions](#18-open-questions-and-owner-decisions)

---

## 1. Goals, non-goals and principles

### 1.1 Vocabulary

| Term | Meaning in this document |
|---|---|
| Core | BDRouter Core, the Go backend. It is the public inference ingress and owns all business and money logic. |
| Bifrost | Bifrost OSS, the open-source AI gateway that Core calls over private HTTP to reach AI providers. It is never exposed to customers. Design statements about Bifrost carry an id of the form BF-xx and a verification label (section 1.5). |
| Organization (org) | The owner of everything billable: the wallet, the API keys and the usage. |
| Wallet | The prepaid balance of one organization in one currency. |
| Micro | One millionth of a currency unit. All wallet and ledger amounts are whole micros. |
| Hold, reservation | An amount set aside from a wallet before a request is dispatched. It is an encumbrance, not a ledger entry. |
| Capture | Closing a hold by charging the actual amount and posting it to the ledger. |
| Release | Closing a hold without charging anything. |
| Settlement | The single transaction that closes a hold, by capture or by release. |
| COGS, provider cost | What BDRouter pays the AI provider for a request, in USD. |
| List price | The public price of a model in USD, before conversion to the wallet currency. |
| Charge | What the customer's wallet is debited for one request, in micros of the wallet currency. |
| FX rate | The staff-managed USD to wallet-currency conversion rate. |
| Evidence | A Bifrost log row fetched through Bifrost's HTTP logs API. It is used to recover usage when the inline response did not carry it, and to cross-check Core's records. It is never a source of prices. |
| `request_id` | The customer-visible id of an inference request (UUIDv7), returned in the `x-request-id` response header. It is the idempotency anchor of settlement. |
| `attempt_id` | The id Core generates for the single upstream call of a request and sends to Bifrost. Evidence is fetched by this id. |
| ADR-xx | An architecture decision. [ARCHITECTURE.md](./ARCHITECTURE.md) is the home of the full list; each one is explained here the first time it is used. |
| I1 … I9 | The nine data invariants of the financial model (section 14.1). |
| R1 … R6 | The reconciliation levels (section 14). |
| CT-xx | A Bifrost contract test: an automated test against the pinned Bifrost image that turns something read in Bifrost's source into a tested fact. [ARCHITECTURE.md](./ARCHITECTURE.md) is their home. |
| OD-xx | A decision that only the owner can take. [PRD.md](./PRD.md) is the home of the list; section 18 lists the ones that affect billing. |
| v1 | The first release offered to customers, as scoped in [PRD.md](./PRD.md): the scope of Phases 1 to 6 of [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md), hardened in Phase 9. "v1" and "first release" mean the same thing. "Later" means designed for but not part of v1. |

### 1.2 Goals

1. **Accuracy.** Every charge is computed by Core from token counts and from price and FX versions that were
   pinned before the request was dispatched, with decimal arithmetic and exactly one rounding step.
2. **No overspend.** A request is dispatched only after an amount covering its worst-case cost has been set
   aside from the wallet, in a way that cannot be raced by concurrent requests.
3. **Exactly-once settlement.** One request produces at most one capture, regardless of retries, crashes, a
   slow database, late evidence or several background jobs looking at the same request.
4. **Nothing is lost silently.** Every dispatched request ends in a capture, a release or a tracked
   reconciliation item. A provider cost the platform bore without charging is recorded as such.
5. **Reproducibility.** Any charge can be recomputed later from the stored usage record and the immutable
   price and FX versions it references.
6. **Auditability.** Balances change only through an append-only double-entry ledger; staff-initiated money
   movements require a recorded approval.
7. **Independent verification.** Reconciliation jobs compare Core's records with themselves (invariants), with
   gateway evidence, with provider invoices and with payment settlement reports.
8. **Fail closed.** When a price, an FX rate or the database is not trustworthy, requests are refused rather
   than served at an unknown price.

### 1.3 Non-goals (v1)

| Not in v1 | Note |
|---|---|
| Post-paid billing, credit lines, invoices for usage | Wallets are prepaid only. |
| More than one wallet per organization, or wallets in several currencies | The schema allows it; v1 creates exactly one wallet per organization. |
| Automated payment gateway integration | No gateway is chosen (OD-04). The launch path is the manual top-up claim (section 11.1). |
| Automatic sign-up credit, promotional campaigns, credit expiry | Only staff-approved goodwill credit exists (OD-06). |
| Tiered prices, organization discounts, long-context price tiers | Later: `price_tiers`, `org_price_overrides`. |
| Per-key spend limits | Later (design sketch: `api_key_spend_periods`, updated inside the reserve and settle transactions). |
| De-duplication of customer retries of inference calls | Inference `Idempotency-Key` is later. A customer retry is a new request and a new charge; this is documented to customers. |
| BYOK (bring your own key) fees | Later phase, subject to OD-08 (section 16). |
| Cross-provider fallback pricing | v1 makes exactly one upstream call to one explicit provider and model per request. |
| Statutory accounting, tax computation | The ledger is an operational sub-ledger (section 9.6). Tax treatment is OD-05. |

### 1.4 Principles

| # | Principle | Decision it rests on |
|---|---|---|
| P1 | Core is the only financial source of truth. Wallets, reservations, prices, FX rates, the ledger and usage records live in Core's PostgreSQL database `bdrouter`. | ADR-05 (Core is the only financial source of truth) |
| P2 | Core prices every request itself from usage tokens with its own decimal price book. It never uses a cost figure computed by Bifrost and never uses a provider-reported `usage.cost`. | ADR-07 (Core prices every request itself) |
| P3 | Every billable request follows reserve → dispatch → settle, with a hard output cap sent upstream. | ADR-08 (reserve, dispatch, settle with a hard output cap) |
| P4 | A hold is not a ledger entry. Only captures, top-ups, refunds, credits and adjustments are posted to the ledger. | ADR-09 (holds are not ledger entries) |
| P5 | Money is integer micro-units. Prices are decimals. No binary floating point anywhere. Exactly one rounding per request. | ADR-10 (money is integer micro-units) |
| P6 | The wallet currency is BDT (recommended, OD-01). List prices are in USD. A versioned FX rate converts at request time and is pinned on the reservation. | ADR-11 (wallet currency BDT, recommended) |
| P7 | The reservation row is the single settlement gate: whoever wins a compare-and-set update of that row, and nobody else, may touch the wallet and the ledger. | ADR-17 (the reservation row is the single settlement gate) |
| P8 | Usage is taken from the most trustworthy available source, the source is stored, and an estimate may be charged only in narrowly defined cases. | ADR-15 (usage source hierarchy) |
| P9 | When a customer disconnects, Core drains the upstream call by default so that the charge is based on exact usage. | ADR-16 (disconnects: drain by default) |
| P10 | Valkey (the in-memory cache) is never trusted for money, identity or amounts. Losing or corrupting it must not lose or create money. | ADR-18 (Valkey is never trusted for money) |
| P11 | The database clock (`now()` in PostgreSQL) is the authority for every expiry, lease and effective-date decision. Application host clocks are used only for metrics. | ADR-19 (PostgreSQL: one server, two databases; database clock is the authority) |
| P12 | Payments sit behind a port. A wallet is credited only after server-side verification of amount, currency and merchant reference. | ADR-22 (payments behind a port; manual top-up first) |
| P13 | Charge for provider-reported or evidenced usage of a request the platform dispatched correctly; never charge for platform faults; charge from an estimate only where P8 allows, and always flag it. | Charging policy (section 8), owner to confirm (OD-03) |

### 1.5 Why Bifrost budgets and Bifrost cost cannot be used

Bifrost has its own governance features (virtual keys, budgets, rate limits) and computes a cost for every
request. BDRouter deliberately uses neither for customer money. The reasons are facts about Bifrost that were
established by reading its source code at release v2.9.2 ("the tag") and on its main branch. "Verified" below
always means "read in source", and each fact that billing relies on is covered by a contract test before
implementation depends on it.

The tests of Phase 1 ran on 2026-12-24 against the pinned image `maximhq/bifrost:v2.9.2`, digest
`sha256:1d0a243bf1d1c3e52c4673e0b8a0fca937774c3172e46023d1b5865cde76352e`, with a mock in place of a provider. A
fact that they confirmed or contradicted keeps its label and gains a note with the test (CT-xx). A test with one
deviation counts as a fail; its disposition says what follows for the design, and is a proposal to the owner
unless the roadmap had fixed it in advance. The results are in section 7.5 of
[DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md).

Verification labels used in this document:

| Label | Meaning |
|---|---|
| Verified (tag) | Read in the source of release v2.9.2. |
| Verified (main; identifier present at tag) | Read on the main branch; the identifiers involved were confirmed to exist at the tag. |
| Verified (main) | Read on the main branch; not compared with the tag. |
| Docs-only | Stated in Bifrost's documentation; not confirmed in source. |
| Unverified | Not confirmed. Must not be relied on. |
| Enterprise-only | Exists only in the closed Bifrost Enterprise module; not available in the OSS gateway. |
| Not supported | Does not exist in Bifrost OSS. |

| Fact | What Bifrost does | Label | Consequence for billing |
|---|---|---|---|
| BF-32 | Budgets are caps in USD stored as 64-bit floating point, with no currency field and no BDT. Enforcement is a pre-check `usage >= limit` on usage that has already been recorded; usage is added after the response in an asynchronous routine and flushed to the database every 10 s. There is no reservation or hold and no estimate of the incoming request, so concurrent requests overshoot. The idempotency of Bifrost's own accounting is in memory with a 5-minute lifetime. Rate limits behave the same way. A crash can lose about 10 s of counters. | Verified (main; identifier present at tag) | A Bifrost budget cannot be a prepaid BDT wallet: wrong currency, floating point, no hold, overshoot under concurrency, counters that can be lost. Core therefore keeps its own wallet and reservation in PostgreSQL. Bifrost budgets and rate limits are not used for customers at all. |
| BF-40 | Bifrost does **not** return its computed cost to the caller: there is no cost header and no cost in the `extra_fields` object of a response. A `usage.cost` field appears in a response only when the upstream provider reported one. Bifrost's computed cost (floating-point USD, from a price sheet it synchronises from the vendor's site) goes only to its logs table, its governance counters, its Prometheus metrics and its traces. | Verified (main; identifier present at tag) | Core could not use Bifrost's cost at request time even if it wanted to, and that cost is floating point computed from a vendor-maintained sheet that BDRouter does not control. Core computes cost and charge itself (P2). Bifrost's logged cost is used only as a cross-check in reconciliation level R3. |
| BF-48 | A provider-reported `usage.cost` greater than zero overrides Bifrost's catalog pricing unless `ignore_provider_cost=true`, and the shared OpenAI-compatible handler copies `usage.cost` from any upstream. Custom providers get no catalog pricing by inheritance (CT-07: the log rows of the custom provider carry no cost, or 0 for a stream). | Verified (main; identifier present at tag) | Any cost figure travelling in a response is under the upstream's control. Core never reads `usage.cost` for pricing, and the deployment profile sets `ignore_provider_cost: true` on custom and OpenAI-compatible upstreams so that the evidence cross-check is not distorted either. |
| BF-41 | Usage tokens **are** returned inline in the response, with a documented structure (section 4.1). | Verified (main; identifier present at tag) | This is what makes Core-side pricing possible: Core needs token counts from the gateway, not money figures. |
| BF-45 | Bifrost's log rows can be read over HTTP (`GET /api/logs/{id}`, `GET /api/logs`) and contain tokens, a cost breakdown, status, retries and the fallback index. Log writes are asynchronous, batched (5 s by default) and can be dropped; rows can be re-priced in place, bulk deleted, and expire by retention. | Verified (tag) for the routes; the remaining behaviour Verified (main) | Bifrost logs are evidence, not a ledger. They can be late, missing or rewritten, so they are never the system of record. |
| BF-61 | Outbound webhooks exist only for asynchronous-job events. There is no per-request usage webhook. | Verified (main; identifier present at tag) | Core cannot be notified of usage by Bifrost; it reads usage inline and, when needed, polls evidence. |

The Bifrost features that would be required to make Bifrost the billing engine across several nodes
(clustering and cross-node synchronisation of counters) are **Enterprise-only** and are not assumed anywhere
in this design.

---

## 2. Money representation

### 2.1 Units and types

| Quantity | Representation | Example column | Notes |
|---|---|---|---|
| Wallet and ledger amounts | `BIGINT` micros of the wallet currency, with a `currency char(3)` next to it | `wallets.balance_micros`, `ledger_entries.amount_micros` | 1 BDT = 1,000,000 micros. The minor unit, 1 poisha (0.01 BDT), is 10,000 micros. |
| Token prices | `NUMERIC(20,10)` USD per 1,000,000 tokens | `*_usd_per_mtok` | "mtok" means one million tokens. |
| Per-request fees | `NUMERIC(20,10)` USD | `per_request_usd` | Optional. |
| Provider cost, absorbed cost and list price of one request | `NUMERIC(20,10)` USD | `usage_records.provider_cost_usd`, `usage_records.absorbed_cost_usd`, `usage_records.list_price_usd` | Reporting values, stored rounded half up to ten decimals (section 2.3). |
| FX rates | `NUMERIC(20,10)`, quote currency per one unit of base currency | `fx_rates.mid_rate`, `fx_rates.rate` | Base USD, quote BDT in v1. |
| Mark-ups, spreads, safety margins | Integer basis points (1 bps = 0.01 %) | `markup_bps`, `spread_bps`, `reservation_safety_bps` | 10,000 bps = 100 %. |
| Token counts | Integers | `usage_records.input_tokens` | |

A signed 64-bit integer holds about 9.2 × 10^18 micros, that is about 9.2 × 10^12 currency units, which is far
beyond any wallet or ledger total this system will see.

Micros were chosen instead of the minor unit (poisha) because a single request typically costs far less than
one poisha (section 4.4 shows charges below 1 BDT). Rounding each request to the poisha would overcharge
small requests by a large factor; micros keep the per-request rounding error below 0.000001 BDT.

### 2.2 Arithmetic and rounding

- All money arithmetic uses arbitrary-precision decimals. Binary floating point is never used for a price, a
  rate, a cost or an amount, neither in Core nor in SQL.
- **There is exactly one rounding per request:** the customer charge is rounded **up** to the next whole micro
  (`ceil`). All intermediate values (token cost in USD, list price in USD, the product with the FX rate) are
  kept exact until that single step.
- Rounding up means BDRouter never undercharges by a fraction of a micro; the customer pays at most one micro
  (0.000001 BDT) more than the exact value per request.
- The hold is also rounded up to a whole micro. The hold is an upper bound, not a charge, so its rounding does
  not count as a rounding of money.
- The ledger account `rounding` exists for rounding differences and is expected to stay at zero, because the
  only rounding happens before the amount is posted. A non-zero balance on it is a finding (section 14).

### 2.3 Stored USD values are for reporting

`usage_records.provider_cost_usd`, `absorbed_cost_usd` and `list_price_usd` are stored with ten decimal
places. A price with ten decimals multiplied by a token count and divided by one million can need more than
ten decimals, so the stored value may be rounded to the column scale. **The charge is never computed from
these stored columns.** It is computed from the token counts and the exact price versions in one
arbitrary-precision expression, so the stored USD figures are reporting and reconciliation values, and a
charge is reproduced from `usage_records` token counts plus the referenced version rows, not from
`list_price_usd`. The stored reporting columns are rounded half up to ten decimal places; this rounding
never feeds a charge.

### 2.4 Currencies

| Role | Currency | Status |
|---|---|---|
| Wallet currency (what customers hold and are charged in) | BDT | Recommended; **owner decision OD-01**. Needs confirmation from finance and legal. |
| Price currency (model list prices and provider costs) | USD | AI providers publish prices in USD per million tokens. |
| FX pair | USD → BDT | One staff-managed rate, versioned (section 3.5). Who sets the rate and the spread is part of OD-01. |

The schema is currency-agnostic: every money row carries its currency, `wallets` is unique on
`(org_id, currency)`, and `fx_rates` stores the base and quote currency. If the owner decides on a different
wallet currency (for example USD wallets with BDT only at top-up), the formulas in this document stay the
same and the FX conversion moves from the request to the top-up. This document describes the recommended BDT
wallet.

Display rounding in the consoles (for example showing two or four decimals of BDT) is presentation only and
never feeds back into stored amounts. The customer-visible balance always comes from `wallets`, never from
usage roll-ups.

### 2.5 Time

Every financially relevant timestamp (reservation expiry, lease expiry, ledger posting time, effective ranges
of prices and FX rates) is assigned or compared with PostgreSQL `now()` inside the transaction that uses it
(P11). Two Core processes with slightly different host clocks therefore still agree on which price version is
current and on whether a hold has expired.

---

## 3. Price book and FX

### 3.1 Overview

The price book consists of three kinds of immutable, versioned rows. Table definitions are in
[DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md).

| Table | What it holds | Key | Used for |
|---|---|---|---|
| `provider_price_versions` | What BDRouter pays a provider for one upstream model (COGS), in USD | `provider_model_id` | `provider_cost_usd`, margin, `cost_plus` list prices |
| `model_price_versions` | The public list price of one catalog model, in USD, and its pricing mode | `model_id` | `list_price_usd`, the charge, the hold |
| `fx_rates` | The USD → BDT rate: mid rate, spread, and the resulting customer rate | `(base_currency, quote_currency)` | converting list price to the charge and the hold |

Rules common to all three:

- **Immutable versions.** A change never updates a price or a rate. It inserts a new version with its own
  `effective_from` and closes the previous one by setting its `effective_to`. Since Phase 4 the end of a version that
  has not ended can move or be taken away, but never into the past. A planned version that is withdrawn ends at the
  moment it would have begun, so it was never in force (migration `0019`).
- **No overlaps.** For one key there is at most one version in force at any instant. This is enforced by the
  database, not by application code.

  ```sql
  -- Illustrative constraint, shown for model_price_versions. Not final DDL.
  ALTER TABLE model_price_versions
    ADD CONSTRAINT model_price_versions_no_overlap
    EXCLUDE USING gist (
      model_id WITH =,
      tstzrange(effective_from, effective_to) WITH &&
    );
  ```

- **Pinned at reservation.** When a request is admitted, the ids of the price versions and the FX rate in
  force at that instant (by the database clock) are written to `wallet_reservations.price_snapshot`. Settlement
  uses those pinned versions even if a new version becomes effective while the request is running. The ids
  are copied to `usage_records` (`provider_price_version_id`, `model_price_version_id`, `fx_rate_id`), which
  makes every charge reproducible.
- **Cached by version id.** Version rows never change, so Core may cache their content by id. Which version
  is current is always decided against the database clock.
- **Approved.** Every version row references the approved approval request that authorised it
  (`approval_request_id`, NOT NULL on all three tables) and the staff member who created it (`created_by`). One
  approval makes one version (unique index, migration `0019`).
  See section 3.6.

### 3.2 Provider cost versions

`provider_price_versions` records the provider's price for one upstream model: `input_usd_per_mtok`,
`output_usd_per_mtok`, optional `cached_read_usd_per_mtok`, optional `cached_write_usd_per_mtok`, optional
`per_request_usd`, the effective range and a `source` (where the figure came from, for example the provider's
published price list or a contract). These rows are entered by staff from the provider's own price
information; they are **not** taken from Bifrost's price sheet. Keeping them versioned means a provider price
change never rewrites the recorded cost of past requests (section 15).

### 3.3 Model list price versions and pricing modes

`model_price_versions` carries the public price of a catalog model and a `pricing_mode`:

| `pricing_mode` | How the list price of a request is obtained | Columns used |
|---|---|---|
| `fixed` | From the version's own five price columns, with the same formula as the provider cost. | The five price columns of the version. `markup_bps` is null. |
| `cost_plus` | The provider cost of the request multiplied by `(1 + markup_bps / 10000)`. The mark-up applies to the whole provider cost, including a per-request fee. | `markup_bps`. The version's own five price columns must be null. The list price follows the pinned provider price version. |

With `cost_plus`, the public per-token prices shown in the catalog are the provider prices of the pinned
provider version multiplied by the same factor; a new provider price version therefore changes the customer
price from its effective time onward, and both versions are pinned per request.

### 3.4 The five price dimensions, and what is excluded

v1 prices exactly these five dimensions, for both provider cost and list price:

| Dimension | Column | Applies to |
|---|---|---|
| Input | `input_usd_per_mtok` | Uncached input tokens |
| Output | `output_usd_per_mtok` | Output tokens, **including reasoning tokens** |
| Cached read | `cached_read_usd_per_mtok` | Input tokens served from the provider's prompt cache |
| Cached write | `cached_write_usd_per_mtok` | Input tokens written to the provider's prompt cache |
| Per request | `per_request_usd` | A flat fee per call, when the provider or BDRouter has one |

Anything a provider bills on another dimension is **not priced**, and is therefore kept out of the product in
one of two ways: either the request allow-list rejects the parameter that would trigger it, or the model is
not listed.

| Excluded dimension | How it is kept out in v1 |
|---|---|
| Long-context price tiers | Not modelled; a model whose provider price depends on prompt length is not listed. |
| Image or audio tokens billed at their own rate | Not modelled; a model or capability whose provider bills such tokens separately from ordinary input tokens is not listed. |
| Audio or image **output** tokens, other modalities | Requests are limited to text output; `audio` and non-text `modalities` are rejected. |
| Server-side tools (for example provider web search) | Only tools of type `function` are accepted; `web_search_options` and non-function tools are rejected. |
| Service tiers (priority, flex) | `service_tier` is rejected. |
| More than one choice per request | `n` greater than 1 is rejected, so output is bounded by one cap. |
| Predicted outputs, provider-side storage, cache-retention options | `prediction`, `store` and `prompt_cache_retention` are rejected. |
| Semantic caching in the gateway | Not used in v1 (ADR-24, no semantic caching in v1). Provider-side prompt caching is priced through the cached-read and cached-write dimensions. |

The full parameter allow-list is in [API_SPECIFICATION.md](./API_SPECIFICATION.md). Image **input** (vision)
is accepted only as inline `data:` content, and only on models that have the vision capability and whose
provider bills image input as ordinary input tokens; those tokens are then priced on the input dimension, and
the hold uses a worst-case token count per image (section 5.1). The rule for the catalog is simple: if a
model's provider bill cannot be reproduced from the five dimensions, the model is not listed.

Planned later, not in v1: `price_tiers` (long-context and volume tiers), `org_price_overrides` (discounts),
`platform_fee_rules` (BYOK fees).

### 3.5 FX rate

`fx_rates` holds, per version:

| Column | Meaning |
|---|---|
| `base_currency`, `quote_currency` | USD and BDT in v1. |
| `mid_rate` | The reference market rate: BDT per 1 USD, without any margin. |
| `spread_bps` | BDRouter's FX margin in basis points. |
| `rate` | `mid_rate × (1 + spread_bps / 10000)`. **This is the rate customers are charged at.** It is stored, not recomputed. The product is rounded half up to ten decimal places once, when the version is created; settlement and holds use the stored value, so this is not a per-request rounding. The schema repeats the same rule as a check constraint, `rate = round(mid_rate * (1 + spread_bps * 0.0001), 10)`, described in [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md) (table `fx_rates`) and created by migration `0003_pricing.sql`. |
| `source` | Where the mid rate came from (recorded as text; no rate provider is assumed). |
| `effective_from`, `effective_to`, `approval_request_id`, `created_by` | As for prices. |

Storing the mid rate and the spread separately, and not only the customer rate, is what allows the margin
reconciliation (R6, section 14) to separate price margin from FX margin and to detect a request whose charge,
converted back at the mid rate, is below its total provider cost (charged plus absorbed, section 15.2).

ILLUSTRATIVE example of an FX version: `mid_rate` 120.0000, `spread_bps` 250 → `rate` = 120.0000 × 1.025 =
123.0000 BDT per USD. These are not real exchange rates.

Who sets the mid rate and the spread, how often, and from which source is part of **OD-01**. The design only
requires that a human with the right role enters the rate through an approval request and that the request
is approved (section 3.6): by a different person, or under the single-operator exception when the change is
within the guard-rail percentage.

### 3.6 Changing a price or an FX rate

A wrong price or FX rate is the most dangerous single input in the system: a slipped decimal undercharges
every request until somebody notices, and no internal consistency check can see it, because every record
agrees with the wrong price. The controls are therefore placed on the change itself.

1. **Approval.** A new price or FX version is created through an approval request (`approval_requests` of
   kind `price_change` or `fx_change`). The request carries the exact change in its payload and a mandatory
   reason. The staff roles that may request and approve are fixed (owner and finance may do both; catalog may
   only request). The approver must be a different person from the requester, except in single-operator mode
   (section 11.2). Every version row carries its approved request (`approval_request_id` is NOT NULL on
   `provider_price_versions`, `model_price_versions` and `fx_rates`), and a trigger refuses a version whose
   request is not approved or is of another kind. Development seed data complies by seeding a staff user and
   approved requests, marked `single_operator` because the seed has one staff user. That user is disabled, so
   nobody can log in as it and it does not count as an active staff user.
2. **Guard rails.** A change that moves a price or the FX rate by more than the configured percentage (a
   `system_settings` value) relative to the version it replaces can never be approved under the
   single-operator exception; it needs a second, different staff user. Who may change that setting is in
   section 11.2.
3. **Fail closed.** Core refuses a request with HTTP 503 and code `pricing_unavailable` when, for the model
   being called, no valid provider price version, model price version or FX rate is in force, or when the FX
   rate in force is older than `system_settings.fx_max_age`. An FX rate therefore cannot silently stay in
   force for ever; somebody has to renew it. The age counts from `effective_from`. **Phase 4** checks it, with 168 hours
   as working default (Q20 in section 18.2).
4. **Detection.** Reconciliation level R6 flags requests and days whose charge, at the mid rate, is below
   total provider cost (charged plus absorbed). R4 compares the same total with provider invoices.

The approval shows the resulting margin of the new version against the prices and the FX rate that will apply with it,
so that a below-cost price is visible before it is approved.

**Phase 4** built all of this except point 4. Every number is a working default, awaiting the owner.

**How a change is made.** Staff ask for a provider price, a list price or a rate through the Admin API with a reason.
The version is made in the transaction of the approval. A price can be planned up to 90 full days ahead, a rate up to
24 hours. A new version takes the place of a planned one of the same subject. The approval is refused with 409, and the
request stays pending, when the versions changed since the request, when the planned time has passed, when a planned
version begins within a minute, or when a rate would begin more than 24 hours after its request. Core refuses a price
above 10,000 USD per 1,000,000 tokens or 100 USD per request, a mark-up above 100,000 bps, a spread above 5,000 bps, a
mid rate that is not above 0 or is above 1,000,000, and every pair other than USD to BDT.

**What one person may not approve alone.** The guard rail is the setting `price_guard_rail_bps`, 500 (5 %). The approval
of one person is refused with 403 `guard_rail_exceeded`, and the request stays pending, in these cases:

| Reason | Meaning |
|---|---|
| `first_version` | There is no version in force to compare with |
| `pricing_mode_changed` | From `fixed` to `cost_plus`, or back |
| `amount_added_or_removed` | An optional amount appears or goes away |
| `zero_amount` | An amount becomes zero or was zero |
| `change_above_guard_rail` | One value moves by more than the guard rail, up or down. Exactly 5 % is within. For `cost_plus` the factor is compared, for a rate the mid rate and the customer rate |
| `drift_above_guard_rail` | The same, measured from the baseline: the last version that has begun and that two people approved, otherwise the first. Small steps therefore do not add up |
| `withdraws_planned_version` | The change takes the place of a planned version |
| `below_cost` | A list price or a rate with which a route sells below cost, or further below it than before. Not for a provider price, which only records what the provider asks |

- **Below cost** is judged amount by amount, at the customer rate against the mid rate, for every route that the change
  concerns, active or stopped. A missing cached price counts as the input price, a missing fee as 0. The mid rate falls
  out of the comparison, so a wrong mid rate is not seen here.
- **From when on.** The judgement starts where the change begins, or where the planned version begins that the change
  takes away, whichever is earlier, and is repeated at each later beginning of a planned price or rate. What would be
  sold without the change (with that plan) is compared with what is sold with it. When a plan is put off, the version in
  force goes on in between, so that time is judged as well. An amount that is free for customers before and after counts
  as a larger loss when it costs more.
- **Mark and alert.** When two people approve such a change, or when it is a provider price, it takes effect. The audit
  row then has `below_cost: true` and the alert `below_cost` is raised: for an active route with any loss, for a stopped
  route only when this change makes the loss or makes it larger.
- **Withdrawal of a plan.** One person with the role owner or finance can withdraw a planned version until a minute
  before it begins (working default). The version before it goes on. The alert is `plan_withdrawn`. When what goes on
  sells below cost, by the same rule as above, the audit row has `below_cost: true` and the alert `below_cost` comes as
  well. Withdrawals wait for each other, so of two at the same moment the second one sees the first.
- **A route needs a price that was approved for it.** A route starts only when the list price in the baseline was
  requested after the route was made, and after the last provider price with which the route would sell below cost,
  now or by a plan. Otherwise its activation is refused with the reason `price_not_confirmed`. The way back is to
  request the list price again and have two people approve it. One operator alone therefore cannot move a model with a
  price to another provider model.
- **What the approver sees**: the version that is replaced, the largest move, the reasons above, what stands in the
  way of the approval, the lowest margin over the active routes with its model, whether anything sells below cost, and
  stopped routes: for a list price those of the model, for a provider price those of the provider model, for a rate only
  those that lose, or lose more, because of the change. For a list price each of them says whether the approval confirms
  the price for it.

**What the guard rail does not stop.** The three kinds are measured apart. One person can move the provider price, the
mark-up factor and the rate by 5 % each, which moves a `cost_plus` charge by up to 15.8 % (1.05³). A mid rate that is
wrong by less than 5 % is not visible before R6 (Phase 6). That two people decided, and the guard rail, are rules of
Core. The database requires an approved request of the right kind, and a decision by another account unless the
request is marked `single_operator`; it does not compare the content of the request with the version.

Tests in `apps/core/internal/pricebook`: `TestTheGuardRailOfOnePerson`, `TestSmallStepsDoNotAddUp`,
`TestWhatAlwaysNeedsASecondPerson`, `TestBelowCost`, `TestAPlannedLossNeedsASecondPerson`,
`TestAWithdrawalThatLeavesALoss`, `TestTwoWithdrawalsAtOnce`, `TestAPlanThatIsPutOff`,
`TestAChangeThatReplacesThePlanOfAStoppedRoute`, `TestAFreeAmountThatCostsMore`, `TestTheReviewNamesTheRouteThatLoses`,
`TestThePriceOfAStoppedRouteWhenAPlanIsPutOff`, `TestApplyRefuses` and
`TestAModelMovesOnlyWithAPriceThatTwoPeopleApprovedAgain`; in `apps/core/migrations`:
`TestARouteNeedsAPriceThatWasApprovedForIt` and `TestARouteThatLosesNeedsItsPriceAgain`; in
`apps/core/internal/inference`: `TestWithoutAPriceNothingIsHeld` and `TestARateGetsTooOldWhileARequestRuns`.

---

## 4. Cost and charge formulas

### 4.1 Token conventions

Core reads token counts from the usage object that Bifrost returns inline.

| Fact | What Bifrost reports | Label |
|---|---|---|
| BF-41 | For chat and text: `usage` with `prompt_tokens`, `completion_tokens`, `total_tokens`, `prompt_tokens_details` (including `cached_read_tokens`, `cached_write_tokens`, `cached_tokens`) and `completion_tokens_details` (including `reasoning_tokens`). `prompt_tokens` is **gross**: it includes cache-read and cache-write tokens. Reasoning tokens are billed inside output. | Verified (main; identifier present at tag) |
| BF-42 | When streaming, for OpenAI-wire providers Bifrost forces `stream_options.include_usage=true` upstream and emits one final synthetic chunk carrying `usage`. A normally completed stream whose provider sent no usage yields a final chunk with zero tokens, so `total_tokens == 0` on success means "usage unknown", not "free". | Verified (tag) for the forced usage option and the stream framing; Verified (main) for the zero-token final chunk, which contract test CT-05 exercises before anything relies on it. The converters of providers that do not use the OpenAI wire format (Anthropic, Gemini, Bedrock and others) are **Unverified** for usage handling. |

Observed on the pinned image with OpenAI-wire providers, custom and built-in (CT-04 and CT-05, both pass): the
prompt count is gross, reasoning tokens are inside the completion count, and Bifrost forces the usage option
whatever the caller asked for. Missing usage arrives as a null `usage` in a non-streaming answer and as
`total_tokens` 0 in the last chunk of a stream, in both cases with status 200 and a log row marked as a success.
`cached_read_tokens` and `cached_tokens` are two names for the same tokens, as are `cached_write_tokens` and
`cache_write_tokens`; `cached_read_tokens` is absent when it is zero. Core must read one name of each pair and
never add them up.

Because the non-OpenAI-wire converters are Unverified, a model may be listed only after a real-provider smoke
test (CT-17) has confirmed, for that model, the usage shape on streaming and non-streaming calls, the gross
prompt-token convention with a cached prompt, and that reasoning tokens are inside the completion count. The
result is recorded as `provider_models.usage_reliability = verified`.

Core normalises the usage object into the fields stored on `usage_records`:

| Stored field | Derived from |
|---|---|
| `input_tokens` | `prompt_tokens` (gross) |
| `cached_read_tokens` | `prompt_tokens_details.cached_read_tokens` |
| `cached_write_tokens` | `prompt_tokens_details.cached_write_tokens` |
| `output_tokens` | `completion_tokens` (includes reasoning) |
| `reasoning_tokens` | `completion_tokens_details.reasoning_tokens` (informational; already inside output) |
| `total_tokens` | `total_tokens` |

The billable quantities are:

```
uncached_input = max(0, prompt_tokens − cached_read − cached_write)
output         = completion_tokens          (reasoning tokens are already included)
```

The `max(0, …)` clamp protects the arithmetic if a provider ever reports cached tokens that exceed the prompt
count. If the clamp fires, the provider is not following the gross convention and the usage is suspect;
recommended handling is to record it as an anomaly for reconciliation level R3 and to review the model's
`usage_reliability`. **Phase 1** charges such usage by the formula above and raises the alert `usage_anomaly`. It
does the same when `total_tokens` differs from the sum of prompt and completion tokens, and when exactly one of the
two counts is zero, because the provider then more likely left a count out. The charge does not change. Embeddings
have no output, so this rule needs an exception for them before they are offered. The alert exists in the serving
process only: the worker of Phase 2 charges the same formula from evidence, but does not raise it.

### 4.2 Formulas

```
provider_cost_usd = (uncached_input × in + cached_read × cr + cached_write × cw + output × out) / 1,000,000
                    + per_request
                    with in, cr, cw, out, per_request taken from the pinned provider_price_versions row

list_price_usd    = the same formula with the pinned model_price_versions row        (pricing_mode = fixed)
                  = provider_cost_usd × (1 + markup_bps / 10000)                     (pricing_mode = cost_plus)

charge_micros     = ceil(list_price_usd × fx_rate × 1,000,000)
                    with fx_rate = the `rate` column of the pinned fx_rates row
```

- In these formulas `provider_cost_usd` and `list_price_usd` are the exact, unrounded intermediate values.
  The columns of the same name store them rounded half up to ten decimal places and are never read back to
  compute a charge (section 2.3).
- A null `cached_read`, `cached_write` or `per_request` price means the dimension does not exist for that
  model. Recommended rule: a model with the prompt-caching capability must have both cached prices set, and
  cached tokens reported for a model without cached prices are treated as an anomaly for review rather than
  silently priced at zero. **Phase 1** leaves the tokens of a class without a price in the prompt count, so they
  are charged at the ordinary input rate, neither free nor twice, and raises the alert `usage_anomaly` (Q11 in
  section 18.2).
- There is one rounding, the `ceil` in `charge_micros` (section 2.2).
- For embeddings there is no output term.
- A request whose computed charge is zero has a usage record but no ledger transaction.
- BYOK requests (later) are not priced with these formulas; see section 16.

### 4.3 Canonical worked example

All numbers in this section and the next are **ILLUSTRATIVE**. They are not real prices and not a real
exchange rate.

Setup: a model with `fixed` pricing and no prompt caching. List price: input 2.50 USD and output 10.00 USD per
1,000,000 tokens; no per-request fee. FX `rate` 125.0000 BDT per USD. `reservation_safety_bps` 500 (5 %). The
request has an estimated input upper bound of 1,200 tokens, and the effective output cap is 4,096 tokens.

**Hold** (the formula is explained in section 5.3):

| Step | Calculation | Result |
|---|---|---|
| Input term | 1,200 × 2.50 | 3,000 |
| Output term | 4,096 × 10.00 | 40,960 |
| Worst-case list price | (3,000 + 40,960) / 1,000,000 | 0.04396 USD |
| Converted | 0.04396 × 125.0000 | 5.495 BDT |
| With safety margin | 5.495 × 1.05 | 5.76975 BDT |
| `hold_micros` | ceil(5.76975 × 1,000,000) | **5,769,750 micros** |

**Charge.** The provider reports `prompt_tokens` 1,000 and `completion_tokens` 500, with no cached tokens.

| Step | Calculation | Result |
|---|---|---|
| Uncached input | max(0, 1,000 − 0 − 0) | 1,000 |
| Input term | 1,000 × 2.50 | 2,500 |
| Output term | 500 × 10.00 | 5,000 |
| `list_price_usd` | (2,500 + 5,000) / 1,000,000 | 0.0075 USD |
| Converted | 0.0075 × 125.0000 | 0.9375 BDT |
| `charge_micros` | ceil(0.9375 × 1,000,000) | **937,500 micros** captured |
| Released | 5,769,750 − 937,500 | **4,832,250 micros** of the hold released |

After settlement the wallet's `balance_micros` is 937,500 lower than before the request and its
`reserved_micros` is back to what it was before the request.

The development seed uses this list price and this rate (mid rate 125, spread 0). This example has no provider
price, so the seed adds one of its own, also ILLUSTRATIVE: input 2.00 USD and output 8.00 USD per 1,000,000
tokens.

### 4.4 Further worked examples

All numbers are **ILLUSTRATIVE**.

Examples B and C share this FX version: `mid_rate` 120.0000, `spread_bps` 250, hence
`rate` = 120.0000 × 1.025 = 123.0000 BDT per USD. `reservation_safety_bps` is 500.

#### Example B — cached tokens, fixed pricing

Setup: a model with prompt caching and `fixed` pricing.

| USD per 1,000,000 tokens | Input | Output | Cached read | Cached write | Per request |
|---|---|---|---|---|---|
| Provider price version (COGS) | 2.40 | 12.00 | 0.24 | 3.00 | none |
| Model price version (list) | 3.00 | 15.00 | 0.30 | 3.75 | none |

The customer sends `max_tokens` 1,000, which is below the model and platform limits, so the effective output
cap is 1,000. The input upper bound is estimated at 6,000 tokens.

**Hold.** The model has prompt caching, so the input is reserved at the highest of the input, cached-read and
cached-write rates: `in_rate` = max(3.00, 0.30, 3.75) = 3.75.

| Step | Calculation | Result |
|---|---|---|
| Input term | 6,000 × 3.75 | 22,500 |
| Output term | 1,000 × 15.00 | 15,000 |
| Worst-case list price | (22,500 + 15,000) / 1,000,000 | 0.0375 USD |
| Converted | 0.0375 × 123.0000 | 4.6125 BDT |
| With safety margin | 4.6125 × 1.05 | 4.843125 BDT |
| `hold_micros` | ceil(4.843125 × 1,000,000) | **4,843,125 micros** |

**Usage reported:** `prompt_tokens` 5,200 (gross), `cached_read_tokens` 4,000, `cached_write_tokens` 800,
`completion_tokens` 640 of which 120 are reasoning tokens.

| Step | Calculation | Result |
|---|---|---|
| Uncached input | max(0, 5,200 − 4,000 − 800) | 400 |
| Output | 640 (the 120 reasoning tokens are already inside) | 640 |

**List price and charge:**

| Step | Calculation | Result |
|---|---|---|
| Uncached input term | 400 × 3.00 | 1,200 |
| Cached read term | 4,000 × 0.30 | 1,200 |
| Cached write term | 800 × 3.75 | 3,000 |
| Output term | 640 × 15.00 | 9,600 |
| Sum | 1,200 + 1,200 + 3,000 + 9,600 | 15,000 |
| `list_price_usd` | 15,000 / 1,000,000 | 0.015 USD |
| Converted | 0.015 × 123.0000 | 1.845 BDT |
| `charge_micros` | ceil(1.845 × 1,000,000) | **1,845,000 micros** |
| Released | 4,843,125 − 1,845,000 | 2,998,125 micros |

**Provider cost and margin:**

| Step | Calculation | Result |
|---|---|---|
| Uncached input term | 400 × 2.40 | 960 |
| Cached read term | 4,000 × 0.24 | 960 |
| Cached write term | 800 × 3.00 | 2,400 |
| Output term | 640 × 12.00 | 7,680 |
| `provider_cost_usd` | (960 + 960 + 2,400 + 7,680) / 1,000,000 = 12,000 / 1,000,000 | 0.012 USD |
| Charge at the mid rate | 1.845 BDT / 120.0000 | 0.015375 USD |
| Margin at the mid rate | 0.015375 − 0.012 | 0.003375 USD |
| of which price margin | 0.015 − 0.012 | 0.003 USD |
| of which FX spread | 0.015375 − 0.015 | 0.000375 USD |

Had the 5,200 prompt tokens been priced as plain input, the list price would have been
(5,200 × 3.00 + 640 × 15.00) / 1,000,000 = 0.0252 USD. Getting the gross-versus-net convention wrong changes
the charge substantially, which is why the convention is verified per model before listing (CT-17).

#### Example C — cost_plus pricing with a per-request fee and a fractional micro

Setup: a model without prompt caching, `pricing_mode = cost_plus`, `markup_bps` 2,000 (20 %).

| | Input | Output | Per request |
|---|---|---|---|
| Provider price version (COGS) | 0.15 USD per 1,000,000 tokens | 0.60 USD per 1,000,000 tokens | 0.0002 USD |
| Effective list rate (provider × 1.2) | 0.18 USD per 1,000,000 tokens | 0.72 USD per 1,000,000 tokens | 0.00024 USD |

The customer sets no output limit, so Core applies the model's `default_output_cap`, here 4,096. The input
upper bound is estimated at 1,500 tokens.

**Hold.** The hold uses the effective list rates.

| Step | Calculation | Result |
|---|---|---|
| Input term | 1,500 × 0.18 | 270 |
| Output term | 4,096 × 0.72 | 2,949.12 |
| Token part | (270 + 2,949.12) / 1,000,000 | 0.00321912 USD |
| Plus per-request fee | 0.00321912 + 0.00024 | 0.00345912 USD |
| Converted | 0.00345912 × 123.0000 | 0.42547176 BDT |
| With safety margin | 0.42547176 × 1.05 | 0.446745348 BDT |
| `hold_micros` | ceil(446,745.348) | **446,746 micros** |

**Usage reported:** `prompt_tokens` 1,234, `completion_tokens` 567, no cached tokens.

| Step | Calculation | Result |
|---|---|---|
| Input term | 1,234 × 0.15 | 185.1 |
| Output term | 567 × 0.60 | 340.2 |
| Token part | (185.1 + 340.2) / 1,000,000 = 525.3 / 1,000,000 | 0.0005253 USD |
| `provider_cost_usd` | 0.0005253 + 0.0002 | 0.0007253 USD |
| `list_price_usd` | 0.0007253 × 1.2 | 0.00087036 USD |
| Converted | 0.00087036 × 123.0000 | 0.10705428 BDT |
| In micros, before rounding | 0.10705428 × 1,000,000 | 107,054.28 |
| `charge_micros` | ceil(107,054.28) | **107,055 micros** |
| Released | 446,746 − 107,055 | 339,691 micros |

This is the single rounding step: the exact value is 107,054.28 micros and the customer is charged 107,055.
The difference, 0.72 micro, is 0.00000072 BDT. Margin at the mid rate: 0.107055 BDT / 120.0000 =
0.000892125 USD, minus the provider cost 0.0007253 USD, equals 0.000166825 USD.

#### Example D — estimator shortfall (overage)

Setup as in the canonical example (section 4.3): hold 5,769,750 micros, computed from an input upper bound of
1,200 tokens. Suppose the estimate was wrong and the provider reports `prompt_tokens` 5,000 and
`completion_tokens` 4,096 (the full cap).

| Step | Calculation | Result |
|---|---|---|
| Input term | 5,000 × 2.50 | 12,500 |
| Output term | 4,096 × 10.00 | 40,960 |
| `list_price_usd` | (12,500 + 40,960) / 1,000,000 | 0.05346 USD |
| Converted | 0.05346 × 125.0000 | 6.6825 BDT |
| `charge_micros` | ceil(6,682,500) | 6,682,500 micros |
| `overage_micros` | 6,682,500 − 5,769,750 | **912,750 micros** |

The actual amount is captured in full, the usage record stores `hold_micros` 5,769,750 and `overage_micros`
912,750, and a metric and an alert are raised (section 6.7). The input estimate is designed as an upper bound
precisely so that this case is rare.

#### Example E — cancelled stream with a shrunken hold

This applies only to models that have been explicitly opted in to the `cancel` disconnect policy
(section 7.3). Setup as in the canonical example: hold 5,769,750 micros, input upper bound 1,200 tokens. The
customer disconnects mid-stream; from what Core has relayed so far, the output cannot exceed 300 tokens.

| Step | Calculation | Result |
|---|---|---|
| Shrunken hold, USD | (1,200 × 2.50 + 300 × 10.00) / 1,000,000 = 6,000 / 1,000,000 | 0.006 USD |
| Shrunken hold | ceil(0.006 × 125.0000 × 1,000,000) | 750,000 micros |
| Released immediately | 5,769,750 − 750,000 | 5,019,750 micros |

Later, gateway evidence reports `prompt_tokens` 1,000 and an estimated 260 completion tokens:

| Step | Calculation | Result |
|---|---|---|
| `list_price_usd` | (1,000 × 2.50 + 260 × 10.00) / 1,000,000 = 5,100 / 1,000,000 | 0.0051 USD |
| `charge_micros` | ceil(0.0051 × 125.0000 × 1,000,000) | 637,500 micros |
| Check against the shrunken hold | 637,500 ≤ 750,000 | charge stands |
| Released at settlement | 750,000 − 637,500 | 112,500 micros |

The usage record is stored with `usage_source = gateway_estimated` and `estimated = true`. Had the evidence
implied more than 750,000 micros, the charge would have been limited to 750,000, because an estimated charge
never exceeds the hold.

---

## 5. Reservation

Before a request is sent to the gateway, Core sets aside an amount that covers the worst case the request can
cost. The request lifecycle as a whole (authentication, rate limits, validation, routing, relay) is described
in [ARCHITECTURE.md](./ARCHITECTURE.md); this section covers the money steps: bound, price, reserve.

### 5.1 Input estimate: an upper bound, not a typical value

Core does not run a provider tokenizer. It computes an estimate that is designed to be **at or above** the
real input token count:

```
est_input = ceil(ascii_bytes / 3)
          + non_ascii_codepoints × k_family          (k_family defaults to 2)
          + per-message overhead
          + tool_and_schema_bytes
          + Σ worst-case image tokens                 (from a per-model-family table)
```

| Term | Why it is shaped this way |
|---|---|
| `ceil(ascii_bytes / 3)` | Assumption to be measured: English-like text is expected to average more than three bytes per token on common tokenizers, so dividing by three should over-estimate. |
| `non_ascii_codepoints × k_family` | Assumption to be measured: Bangla and other non-Latin scripts take three bytes per character in UTF-8 and may take one or more tokens per character, so a bytes-per-token ratio calibrated on English could under-reserve Bangla prompts substantially, which matters for a product aimed first at Bangladesh. Counting code points with a per-family factor addresses this directly. `k_family` is set per model family from measurements against the real provider before a model is listed (the calibration described below, which can be run alongside the real-provider test CT-17); the default of 2 is a starting value, not a measured one. |
| Per-message overhead | Chat formats add a few tokens per message and per role. |
| `tool_and_schema_bytes` | Tool definitions and JSON schemas are dense in punctuation and tokenise worse than prose. Phase 4 counts one token for each byte. |
| Worst-case image tokens | The byte size of an image says nothing about its token count, so a per-family worst case per image is used. |

The inputs of the estimate are stored in `wallet_reservations.price_snapshot` so that estimate quality can be
measured afterwards (estimate versus reported `input_tokens`, per model family). Recommended before a model
family is opened to customers: calibrate `k_family` and the overheads against a corpus of Bangla, English,
mixed and code prompts so that under-estimation is rare. An under-estimate does not lose the charge
(section 6.7), but it can push a wallet negative.

**Phase 1** computes `ceil(ascii_bytes / 3) + 2 × non_ascii_codepoints + 8 × text_parts` for every model. A message
whose content is a string counts as one text part. The three numbers are starting values that nobody has measured.
Text that is mostly digits, punctuation or rare characters may take several times more tokens than the formula gives.
The snapshot keeps the three counts, so that the values can be calibrated from real requests (Q21 in section 18.2).

**Phase 4** accepts tools, JSON output and images for models that have the capability, and adds four terms:

```
+ dense_bytes                      one token for each UTF-8 byte
+ 16 × tools                       definitions of tools and tool calls
+ 512 × instructions               1 when the request has tools or a response format, otherwise 0
+ images × tokens_per_image        from the catalog entry of the provider model
```

- **Dense bytes** are the names, descriptions and parameters of tools, the name, description and schema of a response
  format, tool calls with their arguments and ids, a named tool choice, and the content of messages with the role
  `tool`.
- **Numbers** in `parameters` are written in the form that the gateway gives them (CT-29) before they are counted and
  sent, so the count covers what arrives. A number that has no exact value there is refused with 400.
- **Images.** `tokens_per_image` is `image_input_tokens` of the provider model. Staff enter it with a reason that names
  the source. Without it the model does not take images.
- JSON that a customer writes into ordinary text still counts as prose. This is the shortfall of the paragraph above.

All these numbers are working defaults that nobody has measured. The tests show that the hold covers the constructed
cases (`TestTheHoldCoversDenseInput`, `TestTheHoldCoversImages` and `TestTheHoldCoversTheNumbersThatTheGatewayWrites` in
`apps/core/internal/inference`). They cannot show that a real tokenizer stays below the estimate.

For embeddings the same estimate is applied to the input strings; inputs given as token arrays are rejected,
and the number of items and bytes per request is limited.

### 5.2 Output cap rules

The output side of the worst case is bounded by a cap that Core computes and enforces upstream.

1. `effective_cap = min(customer value, provider_models.max_output_tokens, platform cap)`, where the customer
   value is `max_tokens` or `max_completion_tokens` if the customer sent one, and the platform cap is
   `system_settings.platform_output_cap`. The result is never below **16** (provisional, see below).
2. If the customer sent neither field, Core uses `provider_models.default_output_cap` (initial recommendation:
   4,096), which is set well below the model maximum so that default holds stay small.
3. Core always sends exactly **one** token-limit field upstream, `max_completion_tokens`, carrying the
   effective cap, and exactly one choice is generated (`n` greater than 1 is rejected). The hold formula
   therefore needs only one output term.
4. The applied cap is returned to the customer in the response header `x-bdrouter-max-output-tokens`.
5. A model can be listed only when its cap has been proven to be honoured by the provider
   (`provider_models.cap_verified`, set per model by the real-provider test CT-17: a small cap produces
   `finish_reason = length` and no more completion tokens than the cap, reasoning tokens included). CT-20
   separately tests, on the mock upstream, that the gateway forwards the cap unchanged. It does from 16 upwards.

**The smallest cap is 16.** CT-20 failed for the caps 1 and 15: Bifrost sends 16 instead, for chat and for streams,
with every compat flag off, and reports nothing. A hold computed from a smaller cap would not be an upper bound.
Phase 1 therefore raises a smaller cap to 16 before it computes the hold, so the hold, the value sent upstream and
the response header agree. A customer who asks for fewer tokens can be charged for up to 16. The alternative is to
refuse a value below 16 with 400. **This is provisional; the owner decides** (Q18 in section 18.2).

One Bifrost behaviour could silently defeat the cap, so it is closed off explicitly:

| Fact | What Bifrost does | Label | Design response |
|---|---|---|---|
| BF-63 | The compat plugin, which is on by default when its flags are omitted, may convert chat requests to another API shape, drop parameters that the vendor's model-parameters sheet marks unsupported (including `max_completion_tokens`) and rewrite parameter values. Drops and conversions are reported in the response metadata. | Verified (tag); behaviour not executed | The deployment profile sets every compat flag to false. In addition, if the gateway ever reports a dropped token-limit parameter or a converted request type, Core treats the attempt as a gateway fault: the hold is released, the customer is not charged, an alert fires and the cap counts as not verified, so all routes of the provider model stop (section 6.7). CT-20 tests that the cap reaches the upstream unchanged. |

Observed on the pinned image (CT-20): with every flag off the plugin changes nothing. BF-63 is incomplete in two
points. The minimum of 16 is applied outside the plugin; and for a reasoning model that Bifrost knows by name
(observed for `o3`) it removes `temperature`, `top_p`, `logprobs` and `top_logprobs` without a report. The second point
does not touch the cap or the hold; its treatment is in [API_SPECIFICATION.md](./API_SPECIFICATION.md). Bifrost
does not report a dropped parameter when the provider answers with an error, so Core can detect a dropped cap only
on a successful answer.

The rule was: if CT-20 fails for a provider, that provider is excluded and the guarantee of this section is
restated before any launch. By the source, every OpenAI-wire provider shares the converter with the minimum, so
excluding would exclude all of them. The proposed disposition therefore restates the guarantee: the provider
receives exactly the effective cap, which is never below 16. It awaits the owner's approval.

### 5.3 Hold formula

```
in_rate   = max(input, cached_read, cached_write)   of the prices that the version has
out_rate  = output

hold_micros = ceil( ( (est_input × in_rate + cap × out_rate) / 1,000,000 + per_request )
                    × fx_rate
                    × (1 + reservation_safety_bps / 10000)
                    × 1,000,000 )
```

- The rates are **list** rates from the pinned model price version (for `cost_plus`, the pinned provider rates
  multiplied by `1 + markup_bps / 10000`, as in example C of section 4.4).
- The rates are worst-case: a customer can mark a whole prompt as cacheable, and cache writes can cost more
  than plain input, so the input is reserved at the highest rate that an input token can have. Phase 4 added the
  cached-read rate, because nothing keeps staff from pricing it above the input
  (`TestTheChargeIsNeverAboveTheHold` in `apps/core/internal/pricing`).
- `reservation_safety_bps` is a system setting; it adds a margin on top of the upper-bound estimate. **Phase 2** reads
  it, `platform_output_cap` and `max_request_duration` from `system_settings` (working values 500, 32,768 and 300 s).
  Core remembers them for at most 30 s and refuses with 503 when it cannot read them. Since Phase 4 the role owner can
  change them in the Admin API.
- Embeddings have no output: the hold is the input term (plus a per-request fee, if any).
- The estimate inputs, the cap, the price version ids and the FX rate id are stored in
  `wallet_reservations.price_snapshot`; `original_amount_micros` and `amount_micros` both start at
  `hold_micros`.

Worked holds are shown in sections 4.3 and 4.4.

### 5.4 The single admission statement

The reservation is one short PostgreSQL transaction that inserts the `inference_requests` row (status
`reserved`), inserts the `wallet_reservations` row (status `held`, with a lease and an expiry), and executes
this statement:

```sql
-- Illustrative. This single conditional UPDATE is the only admission gate.
UPDATE wallets
   SET reserved_micros = reserved_micros + :hold
 WHERE id = :wallet_id
   AND status = 'active'
   AND balance_micros - reserved_micros >= :hold;
-- one row updated  → admitted, the transaction commits
-- zero rows        → not admitted, the transaction rolls back; Core then reads the wallet status:
--                    active → HTTP 402 insufficient_balance; frozen or closed → HTTP 403 wallet_inactive
```

Why this shape:

- **There is no read-then-write.** Core never reads the balance, decides, and then writes. The check and the
  increment are one statement on one row, so two concurrent requests cannot both pass on the same money.
  PostgreSQL makes the second statement wait for the first to commit and then re-evaluates the `WHERE` clause
  against the updated row.
- **Valkey is not involved.** Rate-limit counters live in Valkey, but the decision whether money is available
  is taken in PostgreSQL only (P10).
- **A rejected request leaves nothing behind.** On zero rows the transaction rolls back, so no request row, no
  reservation and no ledger entry exist. Rejections are only counted, approximately, in
  `request_rejections_hourly`, so the console can show why calls are failing.
- **Refunds and debit adjustments use the same gate** (sections 9.3 and 11.4), so they cannot race in-flight
  requests either.

### 5.5 Expiry, lease and the timeout hierarchy

Every reservation carries two time limits, both assigned from the database clock:

| Field | Meaning |
|---|---|
| `lease_owner`, `lease_until` | Which Core process is actively handling the request, and until when that claim is valid. The owning process renews the lease while the request is live. A lapsed lease means the owner has probably died or lost the database. |
| `expires_at` | `now() + max request duration + gateway retry budget + evidence grace`. After this instant, a hold that is still `held`, has no live lease and has no terminal evidence may be expired by the sweeper (section 6.5). |

**Phase 2** sets the lease to the maximum request duration plus 1 minute, 6 minutes with the present setting. That
covers a call and the time to close its hold, so a non-streaming request does not renew it. A stream renews it every
minute, to the same length from then on. When the hold turns out to be closed or no longer its own, the process raises
`lease_lost`, stops renewing and goes on with the stream; the settlement finds out how the hold ended. The hold
expires after 20 minutes: 5 for the call (the setting), 5 for the retry budget and 10 for evidence (both constants of
the code). The worker and the sweeper act on both times (section 6.5).

The expiry is deliberately longer than anything that can legitimately keep a request alive. The timeouts are
ordered so that the layer closest to the provider gives up first:

```
Bifrost provider request timeout × (max_retries + number of provider keys) + backoff
        <  Core max request duration (system_settings.max_request_duration)
        <  reservation expiry

Bifrost stream idle timeout  <  Core stream idle timeout
```

| Fact | What Bifrost does | Label |
|---|---|---|
| BF-65 | Defaults: provider request timeout 300 s, stream idle timeout 120 s, `max_retries` 0. The request timeout does not bound a stream's total duration. | Verified (tag) |
| BF-46 (timeouts) | When Bifrost itself ends a stream at its deadline (504 `request_timed_out`) or idle timeout, the caller is still connected and the error carries `billed_usage` inline. Unary (non-streaming) cancels and timeouts record no usage. | Verified (tag) |

Observed on the pinned image (CT-09, CT-12 and CT-26, each a fail with dispositions):

- **Order.** Bifrost's timers fired in time, 120 s per call and 60 s without data, before Core's 300 s.
- **Idle timeout of a stream.** The error event does carry `billed_usage`, but it has no status 504 and no error
  type. Core therefore reads `billed_usage` from every error event and does not depend on the status (working
  default, P1-08 in [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md) section 12.3).
- **Request timeout of a stream.** It ends a stream only while the provider has sent no response headers. The
  answer is a 504 without usage, and nothing was delivered. When headers came but no chunk, the answer is a 500
  without type and usage. In both cases the hold is released.
- **Number of calls.** After a refused key Bifrost tries another one in addition to `max_retries`, so a provider
  with n keys can be called `max_retries` + n times (3 calls were seen with 2 keys and one retry). The formula above
  uses that number. With 120 s per call and one retry, one key stays below 300 s and two keys do not. Working
  default (P1-06): one key per provider. The lint of the gateway configuration checks the formula.

With this ordering Bifrost times out first. When its idle timer ends a stream, the error event carries
`billed_usage` inline and Core captures it (flagged if the gateway marks it estimated). When it times out a
non-streaming request, no usage is recorded: the hold is released and any provider cost is absorbed and visible
only in R4. Core's own timeouts are backstops. If Core's timer fired first, Bifrost would see a client disconnect
instead, and the usage would be available only as weaker evidence. The explicit timeout values are part of the
Bifrost deployment profile in [ARCHITECTURE.md](./ARCHITECTURE.md). Because Bifrost's request timeout
does not bound the total duration of a stream, a stream that keeps producing output is bounded by the output
cap and, as a backstop, by Core's maximum request duration.

**Phase 2** has two limits of its own in Core. The maximum request duration covers the whole call, the wait for the
first output included. The idle limit is 90 s, above the 60 s of the gateway; it starts with the first event of a stream
and is reset by events of the model only, not by heartbeats. Before Core closes a call at one of them, it stores
the cause (section 6.8).

### 5.6 HTTP 402 and 403 behaviour

When the admission statement updates zero rows because the available balance is smaller than the hold, the
customer receives HTTP 402 with error type and code `insufficient_balance`, and the error states the required
amount and the available amount. This is a deliberate deviation from the OpenAI API, which answers 429
`insufficient_quota`: OpenAI-compatible SDKs retry 429 automatically, and an automatic retry loop on an empty
wallet helps nobody. The error contract is specified in [API_SPECIFICATION.md](./API_SPECIFICATION.md).

The admission statement also refuses a wallet that is not `active` (frozen or closed). It returns zero rows
for both a shortage and an inactive wallet, so after a zero-row result Core reads the wallet status: an
active wallet gives 402 `insufficient_balance`; a frozen or closed wallet gives HTTP 403, type
`permission_error`, code `wallet_inactive`, not retryable. Both are refused before a hold is placed.

Wallet status takes precedence over the balance block of section 6.7: the derived condition evaluated at
authentication refuses with 402 only while the wallet is `active`. For a frozen or closed wallet Core answers
403 `wallet_inactive` at that step too (the auth cache entry carries the wallet status; it can only refuse
early, never admit). A frozen wallet with a negative balance is therefore answered with 403, not 402. The
only exception lies within the cache bound. After a freeze, a cached entry that still shows the wallet as active
may answer 402 at authentication for at most 2 seconds, or for at most 30 seconds let the request pass on to the
admission statement, which refuses it with 403 `wallet_inactive`.

**Phase 3** has the auth cache. An entry says whether the organization and the wallet are active and whether anything
is available (`balance_micros > reserved_micros`), without an amount. Core looks at it right after it has verified the
key, before the limits and before it reads the body, in this order: suspended organization (403 `account_suspended`),
inactive wallet (403 `wallet_inactive`), nothing available (402). The error of this early 402 names no amounts; the 402
of the admission statement states the required and the available amount.

- An entry is believed for at most 30 seconds. A freeze, or a wallet that runs empty, may therefore pass the early look
  for that long. The admission statement refuses the request all the same.
- An entry that refuses because of the organization or the wallet is believed for at most 2 seconds. A credit, or the
  end of a freeze, is therefore seen after 2 seconds at the latest. Within them a request can be refused although
  the money is there.
- Without Valkey, Core reads PostgreSQL for every request.

Both times are working defaults that await the owner. The early look only refuses; the admission statement decides.
Tests: `TestAnEntryIsBelievedForThirtySeconds` and `TestARefusalOfTheAccountEndsSoon` in `apikeys`,
`TestAdmissionDoesNotTrustTheEarlyLook` in `inference`.

### 5.7 Why there is no automatic cap lowering

An obvious convenience would be: "if the wallet cannot afford a hold for 4,096 output tokens, lower the cap to
what it can afford". This is deliberately **not** done.

- A lowered cap silently truncates the response (`finish_reason = length`). The customer would pay for an
  answer that is cut off, with no clear signal why.
- If the customer set the limit explicitly, changing it breaks the contract of the API call.
- The honest answer is the 402 with the required and available amounts. The customer can then top up, or send
  a smaller `max_tokens`, knowingly. The applied cap is always visible in `x-bdrouter-max-output-tokens`.

### 5.8 Holds and available balance

Holds are worst-case amounts, so a wallet with a small balance can admit only a few concurrent requests even
though each will probably cost a fraction of its hold. This is the price of never overspending. Three things
keep it tolerable: the default output cap is modest; a customer who knows the answer will be short can send a
small `max_tokens` and get a proportionally small hold; and the unused part of every hold is returned in the
same transaction that settles the request, normally within the duration of the request itself.

**Phase 3** adds limits per organization on requests a minute, tokens a minute and requests at once. A request takes a
slot right after authentication and before its hold. **The slot is not the hold.** The slot lives in Valkey and limits
load; the hold lives in PostgreSQL and protects money.

- Core gives the slot back at every ending: an answer, a refusal, a disconnect, a fault. Without streaming this is after
  the settlement and just before the answer is written. With streaming it is just before the last event is written, and
  the settlement follows. After a disconnect the slot stays taken until the drained call has ended.
- The next request of a streaming customer can therefore start while the hold of the last one is still open. That costs
  no money: the new request needs a hold of its own, and the admission statement counts the open one.
- Losing the slots, or all of Valkey, changes no hold and no balance. A slot that a crashed process held ends by itself
  after 60 seconds; its hold ends as section 6 says.

The default of 20 requests at once is a working default that awaits the owner. With small balances the holds are the
tighter limit. Tests in `inference`: `TestEveryEndingGivesTheSlotBack`, `TestTheSlotIsFreeBeforeTheAnswerEnds`,
`TestRequestsWithoutValkey`.

---

## 6. Settlement

### 6.1 The reservation row is the single gate

Several actors can try to close the same request: the Core process that served it, its in-process retries
after a database error, the deferred settlement worker, the sweeper, and evidence that arrives late. If each of
them independently "decremented the reserved amount and posted a charge", a release followed by a capture
would decrement `reserved_micros` twice or drop a real charge.

ADR-17 (the reservation row is the single settlement gate) removes the problem at its root. **Every close of a
hold is one compare-and-set update of the reservation row, and only the transaction that wins that update may
touch the wallet and the ledger.**

```sql
-- Illustrative compare-and-set. Zero rows returned means: somebody else already closed this hold;
-- do nothing to the wallet or the ledger.
UPDATE wallet_reservations
   SET status = :to, closed_by = :actor, closed_at = now(), captured_micros = :charge
 WHERE request_id = :request_id
   AND status = ANY (:allowed_from)
RETURNING wallet_id, amount_micros;
```

The amounts applied to the wallet are derived only from the row that this statement returns, never from
values the actor remembered from earlier. Further rules of the database back the gate up, so that a programming
error in one layer still cannot produce a second charge:

| Layer | Guarantee |
|---|---|
| Reservation compare-and-set | Only one transaction can move a hold out of `held` (or out of `expired`). |
| `usage_records` primary key = `request_id` | A second usage record for the same request cannot be inserted. |
| Ledger idempotency key `usage:<request_id>` (unique) | A second capture transaction for the same request cannot be posted. |
| Trigger on `wallet_reservations` (migration `0008_settlement.sql`) | Refuses every transition that section 6.2 does not list, for every role. A closed row cannot change, and closing a hold cannot change its amount. |

One request therefore leads to at most one capture.

### 6.2 Reservation states and allowed transitions

| From | To | Who | Effect on the wallet | When |
|---|---|---|---|---|
| — | `held` | Reserve transaction | `reserved_micros += hold` | Admission (section 5.4) |
| `held` | `captured` | Inline settle, worker | `balance_micros −= charge`, `reserved_micros −= amount_micros` | Chargeable usage is known |
| `held` | `released` | Inline settle, worker; staff only as the exceptional manual resolution of a reconciliation item | `reserved_micros −= amount_micros` | Terminal outcome with nothing to charge |
| `held` | `expired` | Sweeper only | `reserved_micros −= amount_micros`; a reconciliation item is created | Past `expires_at`, no live lease, and no usable provider-reported usage in the evidence, or the request waits for a person (section 6.5) |
| `expired` | `captured` | Late capture (worker) | `balance_micros −= charge` only; `reserved_micros` is **not** touched | Chargeable evidence (section 7.1) arrives after the hold was expired |

`captured` and `released` are terminal. `released` means "closed with knowledge that nothing is chargeable";
`expired` means "closed by the sweeper without knowing what happened", which is why only `expired` can still be
captured later. While a reservation is `held`, its `amount_micros` may only shrink (section 7.3), never grow.
`closed_by` records which layer closed the hold: `inline`, `worker`, `sweeper` or `staff`. Closure by `staff`
is an exceptional path (`held → released` only), used when a reconciliation item has to be resolved by hand. No staff
function exists yet, and nothing in Core shrinks a hold: `cancel` is not built, and no role of a running process may
change `amount_micros`.

```mermaid
stateDiagram-v2
    [*] --> held: reserve transaction
    held --> captured: capture
    held --> released: release, nothing chargeable
    held --> expired: sweeper, past the expiry
    expired --> captured: late capture
    captured --> [*]
    released --> [*]
```

### 6.3 Request states

`inference_requests.status` describes where the request is in its lifecycle. It is separate from the
`outcome` column, which says how the request ended (`success`, `upstream_error`, `gateway_error`,
`platform_error`, `client_cancelled`, `timeout`, `content_filtered`, `abandoned`).

| Request status | Meaning | Reservation status at that time |
|---|---|---|
| `reserved` | Admitted; hold placed; not yet dispatched | `held` |
| `in_flight` | Dispatched to the gateway; response being relayed | `held` |
| `settling` | The response has ended but the usage is not yet known or must not be charged without a person; settlement is deferred (`settle_rule` and `settle_after` are set, section 6.5) | `held` (possibly shrunk) |
| `settled` | Closed with a usage record | `captured` |
| `released` | Closed without a charge; there is no usage record, or a zero-charge one that documents absorbed cost | `released` or `expired` |

```mermaid
stateDiagram-v2
    [*] --> reserved: reserve transaction commits
    reserved --> in_flight: dispatch starts
    reserved --> released: never dispatched
    in_flight --> settled: capture, inline or by the worker after a crash
    in_flight --> released: release, or expiry by the sweeper
    in_flight --> settling: usage not yet known, or manual review
    settling --> settled: capture by the worker
    settling --> released: release by the worker, or expiry by the sweeper
    released --> settled: late capture after expiry
    settled --> [*]
    released --> [*]
```

When the sweeper expires a hold, the request becomes `released` with outcome `abandoned`. A late capture
moves it `released → settled`; this is the only way out of `released`, and it exists only together with the
reservation transition `expired → captured`. A request whose reservation is `released` stays released.
`reserved → released` is allowed: it is the case in which dispatch never happened.

### 6.4 The settle transaction, step by step

**Capture.** The charge and the provider cost are computed first, outside any lock, from the usage and the
price and FX versions pinned in `price_snapshot` (the versions are immutable, so this needs no lock). Then, in
one PostgreSQL transaction:

1. **Win the reservation row.** Compare-and-set `held → captured` with `captured_micros`, `closed_by` and
   `closed_at`. If zero rows are returned, stop: the hold has already been closed by another actor. Inline
   settlement attempts only `held → captured`; a hold that the sweeper has already expired is captured only
   by the worker, on the late-capture path below (`closed_by = worker`).
2. **Update the wallet once.** The only statement that touches the wallet row:

   ```sql
   -- Illustrative.
   UPDATE wallets
      SET balance_micros        = balance_micros - :charge,
          reserved_micros       = reserved_micros - :amount_micros_returned_in_step_1,
          non_refundable_micros = greatest(0, non_refundable_micros - :charge)
    WHERE id = :wallet_id
   RETURNING balance_micros;
   ```

   The unused part of the hold is released by this same update. The non-refundable part of the balance is
   consumed first (section 10.3).
3. **Insert the usage record** (`usage_records`, primary key `request_id`): token counts, `usage_source`,
   `estimated`, `provider_cost_usd`, `list_price_usd`, `charge_micros`, `hold_micros`, `overage_micros`, the
   currency, the three pinned version ids, and `ledger_transaction_id`: the id of the ledger transaction of
   step 4, generated by Core beforehand and null when the charge is zero (the foreign key is
   checked at commit; [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md) section 7.3).
4. **Post the ledger transaction** if the charge is greater than zero: type `usage_capture`, idempotency key
   `usage:<request_id>`, debit `customer_wallet`, credit `revenue_usage`. The `customer_wallet` entry stores
   the wallet balance returned in step 2 as `wallet_balance_after_micros`. A zero charge posts nothing.
5. **Close the request:** status `settled`, `outcome`, completion timestamps.
6. **Insert outbox events** (`outbox_events`, ids only) in the same transaction. They drive roll-up
   recomputation, low-balance notices and `last_used_at` updates after commit. **Phase 2** writes one event for each
   close, `request_settled` or `request_released`; a late capture is a second close. Its consumer checks the request
   (section 14.3) and updates `last_used_at`; roll-ups and notices are not built.
7. **Commit.** The deferred constraint that requires debits to equal credits per ledger transaction and
   currency is checked here.

The locks are always taken in the order reservation → wallet → ledger → request row (section 13.2); the
`inference_requests` row is touched last.

**Release.** Compare-and-set `held → released`; `reserved_micros −= amount_micros`; optionally a
zero-charge usage record when a provider cost was incurred and absorbed (`absorbed_cost_usd`, section 15.2);
then the request row, touched last: status `released` with its `outcome`; outbox event. No ledger
transaction. A release by the worker also opens a reconciliation item, unless the request was never dispatched: it
follows a Core crash, a limit or shutdown of Core, or a lost answer (section 7.1, rule 4).

**Expiry.** Compare-and-set `held → expired` by the sweeper (`closed_by = sweeper`);
`reserved_micros −= amount_micros`; request status `released` with outcome `abandoned`; a reconciliation item
is created, because a request was dispatched and nobody knows what it cost. The worker goes on looking for evidence of
a dispatched request for 24 hours (a constant of the code), except when the request waits for a person.

**Late capture.** Performed by the worker (`closed_by = worker`): compare-and-set `expired → captured`; the
wallet update subtracts the charge from `balance_micros` only and leaves `reserved_micros` untouched, because
the expiry already returned the hold; usage record and `usage_capture` posting as above; request status
`released → settled` (the only transition out of `released`); a reconciliation item records the late capture.
The balance may go negative (section 10.4). A late capture follows the usage-source rules of section 7.1 like
any other capture: where the hold expired after a Core crash or a Core backstop timeout, only evidence with
provider-reported usage (`gateway_reported`) is captured; estimate-only evidence is never captured late, and
the request stays `released`. Where an estimate is allowed (a success without usable usage), a finished record that
appears within the 24 hours leads to a late capture too, flagged and at most the hold. Without any record nothing is
captured late.

### 6.5 Delivery layers

Settlement is attempted by three layers in turn. Each one uses the same gate, so it does not matter which one
gets there first or whether two of them try at once.

| Layer | Runs in | Handles | `closed_by` |
|---|---|---|---|
| 1. Inline settle | The `bdrouter edge` process that served the request | The normal case: usage arrived inline, or the outcome is terminal with nothing to charge. A bounded in-process retry covers short PostgreSQL interruptions (see below). | `inline` |
| 2. Deferred settlement worker | `bdrouter worker` | Requests explicitly parked in `settling` because usage was not available inline: success with zero, absent or impossible usage, a cancelled stream on an opted-in model, a lost answer of the gateway, a limit or the shutdown of Core. It also handles holds that are still `held` after their lease has lapsed (Core crashed mid-request, or PostgreSQL was unavailable at settlement for longer than the in-process retry): it fetches evidence by `attempt_id`, then captures or releases. | `worker` |
| 3. Sweeper | `bdrouter worker` | Holds past `expires_at` with no live lease: looks up the evidence once more, captures provider-reported usage if there is any (`closed_by` is then `worker`), and otherwise expires the hold and opens a reconciliation item. The only layer that may expire a hold. | `sweeper` |

A late capture (chargeable evidence, section 7.1, that arrives after the sweeper expired a hold) is performed
by the worker and is the only transition out of `expired`.

**Phase 2 has all three layers.** In development, `bdrouter serve` runs them in one process. The worker makes a round
every 5 s and the sweeper every 30 s; both intervals are configuration and working values.

**In-process retry (Phase 1).** Settle, release and park are repeated when the database refuses or drops the
connection, times out, or reports a temporary error. The first pause is 250 ms, each further one is twice as long,
and the last try starts at most 10 s after the first. This bridges a refusal of about 7.75 s. One try may take
5 s, so a request can wait about 15 s in the worst case. The retry is safe because of the gate: when the answer to
a commit was lost and the next try finds the hold closed by it, the first try had succeeded. An answer from the
model is sent after its settlement; a stream sends its last event first and settles afterwards. If the settlement
fails in the end, the customer still gets the answer, the hold stays, an alert is raised, and the worker recovers the
request from evidence after the lease has lapsed. An error that a repetition cannot cure, for example a missing ledger
account, is not repeated.

**Deferred settlement.** The transaction that parks a request sets status `settling` and `settle_after`. The
worker claims due rows with `FOR UPDATE SKIP LOCKED`, so several worker instances never process the same
request. The claim is its own short transaction: it advances `settle_after`, increments `settle_attempts` and
commits. With no transaction open, the worker then calls the gateway port's `FetchEvidence(attempt_id)`. It
repeats claim and fetch with back-off until the evidence grace period ends; the grace period is longer than
the maximum request duration plus Bifrost's log batch interval. If no usable evidence appears, it falls down
the usage source hierarchy (section 7.1) and captures an estimate where that is allowed, or releases. The
close is the settle transaction of section 6.4, with `closed_by = worker`.

**What the worker may do (Phase 2).** Evidence cannot tell a success without usage from a crash of Core. The serving
process therefore stores a rule, `inference_requests.settle_rule`, in the statement that parks the request:

| `settle_rule` | Set when | What may be charged |
|---|---|---|
| `estimate_allowed` | The model answered, and its usage is absent, zero, marked as estimated or impossible (Q22) | Provider usage from evidence, else an estimate, at most the hold |
| `provider_usage_only` | The answer was lost, or Core closed the call itself; `termination_cause` says which | Provider usage from evidence only |
| `manual_review` | The reported output is above the cap that Core sent (Q19) | Nothing without a person. The hold ends by its expiry. |
| none | Core died before it could park or close the request | As `provider_usage_only` |

With the rule, the process stores the outcome it saw (`pending_outcome`), an upper bound of the output it received
(`output_estimate`, a count) and the end of the wait for evidence (`evidence_until`, 10 minutes later). The database
refuses `estimate_allowed` together with a termination cause, or with an outcome other than `success`,
`client_cancelled` or `content_filtered`.

- A claim comes back after 5 s, then after twice as long each time, at most after 5 minutes. A round takes up to 50
  requests at a time, one after the other. After three failed lookups in a row the rest of the round does not ask
  the gateway. A record that the gateway returns but nobody can read does not count as one.
- Before the worker changes a request, it locks the row and checks it again. When the serving process has renewed its
  lease or parked the request in the meantime, the worker steps back.
- A request that was never dispatched is released without a lookup and without a reconciliation item.

**Lapsed leases and the sweeper.** For a hold that is still `held` after its lease has lapsed, the worker
fetches evidence by `attempt_id` and applies the table in section 6.6. It never treats "no evidence yet" as
"zero usage". Only after `expires_at`, with still no provider-reported usage to charge, does the sweeper expire the
hold and create a reconciliation item. The sweeper also ends a hold when the evidence cannot be read, because a
customer's money must not stay blocked while the gateway is away; a late capture can still follow.

**Wake-up hints.** Valkey may carry a hint that a request needs deferred settlement, so the worker reacts
faster. A hint contains ids only, never amounts, and losing it changes nothing: the worker also finds the work
by querying PostgreSQL. Hints are not built. Since Phase 3 Core uses Valkey, but only for the auth cache, limits and login throttles.

### 6.6 Reading gateway evidence

| Fact | What Bifrost does | Label |
|---|---|---|
| BF-44 | The `x-request-id` supplied by the caller becomes Bifrost's request id and the primary key of its log row. Duplicate ids are silently dropped. | Verified (tag) |
| BF-45 | The `token_usage` JSON of a log row is the complete usage record; the denormalised token columns are lossy. Log writes are asynchronous, batched (5 s by default) and can be dropped. | Verified (tag) for the routes; the remaining behaviour Verified (main) |
| BF-67 | A log row is written only after the request completes. "No row" can mean not finished, dropped, or never arrived. A row in status `processing` is not evidence. A counter of dropped log rows is available at `GET /api/logs/dropped`. | Verified (tag) for the routes; field contents read on main |

Observed on the pinned image:

- **BF-45, BF-67** (CT-07, CT-13 and CT-25): all 60 rows of the test were readable within 10 s of the answer, the
  slowest after about 5 s. An unknown id, and a request that still runs, give 404. When the process is killed, the
  rows of the last seconds are lost; an orderly stop loses none. The counter of dropped rows starts at zero again
  after a restart, so a reader must keep the previous value.
- **BF-44** (CT-10, a fail with a disposition fixed in advance): a duplicate is not always dropped. When a request
  ends after the row of another request with the same id was written, its token counts replace those of the
  finished row. Uniqueness therefore rests on Core alone: **an `attempt_id` is never used twice**, not even for a
  new try after an error whose outcome is unknown.

Because Core generates a fresh `attempt_id` for every upstream call and sends it as `x-request-id`, the
evidence row of a request can be fetched by key, and a customer can never collide with or overwrite it.

The table is what the code of Phase 2 does. The rules are those of section 6.5; a request without a rule is a crash
orphan.

| What `FetchEvidence(attempt_id)` returns | Interpretation | Action |
|---|---|---|
| Terminal row with provider-reported usage | The call completed or ended with billed usage | Capture with `usage_source = gateway_reported`, also as a late capture, whatever the rule. Only `manual_review` is never looked up |
| The same, with an output above the cap | The count contradicts the request (Q19) | No capture: rule `manual_review`, `critical` item and alert `usage_above_cap`; the hold ends by its expiry |
| Terminal row whose usage is flagged as estimated by the gateway | Bifrost's tokenizer estimate after it cut a stream | `estimate_allowed`: capture with `usage_source = gateway_estimated`, at most the hold. Any other rule, a Core crash included: release, record absorbed cost and open a reconciliation item |
| Terminal row with no tokens, or with impossible counts (Q22) | No usable count | `estimate_allowed`: capture a `core_estimate`, at most the hold. Any other rule: release with a reconciliation item; absorbed cost from Core's own estimate, if the serving process left one |
| Row in status `processing`, or no row, before `evidence_until` and `expires_at` | Not finished, or the log batch has not been written | Not yet; poll again |
| The same after `evidence_until` or `expires_at`, parked request | Evidence dropped or never written | `estimate_allowed`: capture a `core_estimate`. `provider_usage_only`: release with a reconciliation item |
| The same after `expires_at`, crash orphan | Unknown | The worker leaves it to the sweeper, which expires the hold; reconciliation item |
| Lookup failed | Says nothing about the request | Poll again; never an estimate because the gateway is away. The sweeper ends the hold at its expiry. A record that cannot be read ends the search after 24 hours |
| After an expiry, within 24 hours: a terminal row | Late evidence | Late capture as in section 6.4. If nothing in it may be charged, the search ends |
| After an expiry, 24 hours without a usable answer | Nothing more to expect | The search ends; the request stays `released` with outcome `abandoned`. While the gateway does not answer at all, the search goes on |

### 6.7 Overage: actual charge above the hold

If the charge computed from **reported** usage exceeds the hold (the input estimate was too low, example D in
section 4.4):

1. The actual amount is captured in full. The hold is an admission control, not a price cap. The wallet
   balance may go negative as a result.
2. `usage_records.hold_micros` and `overage_micros` record the shortfall.
3. A metric and an alert are raised; repeated overage for a model family means its estimator needs
   recalibration.
4. While the organization's available balance is at or below zero, new requests are refused with 402
   `insufficient_balance` for an active wallet (not 401 or 403), both by the admission statement and by a
   derived condition
   (`balance_micros − reserved_micros <= 0`) that Core evaluates when it loads the organization at
   authentication (lifecycle step 2) and keeps in the short-lived auth cache; no column stores it, and the
   admission statement remains the authority. A stale cached value can only refuse a request early, for at
   most the lifetime of the cache entry; it can never admit one. A frozen or closed wallet is answered with
   403 `wallet_inactive` instead (section 5.6). **Phase 3** built this
   cache; a stale value refuses for at most 2 seconds.

A charge based on an **estimated** usage source is treated differently: it is capped by the hold and can
never create an overage (section 7.1).

**Absurd usage.** Reported counts are text from a provider, and rule 1 alone would charge whatever they say. Two
working defaults of Phase 2 limit that. Both belong to OD-03 and await the owner (Q19 and Q22 in section 18.2).

- **Output above the cap (Q19)** is not captured, inline or by the worker, because a provider that honours the cap
  cannot report it. The request is parked with the rule `manual_review`; an alert (`output_above_cap` inline,
  `usage_above_cap` from evidence) and a `critical` item with the reported counts ask for a person. The customer has the
  answer and sees the reported usage. The hold ends by its expiry, and the platform bears the cost unless staff
  post an `adjustment`. No staff function for that exists yet. **Phase 4** also stops serving the model: see below.
- **Impossible counts (Q22)** are those that no request can have: a negative one, or one above 2,147,483,647. They
  count as unknown usage: evidence first, then an estimate, flagged and at most the hold; alert `usage_invalid`. In an
  answer without streaming the check sees them. In a stream the pinned gateway replaces a negative count by zero
  before Core sees it (observed in the pinned adapter tests), so the request is charged for the other count only,
  with the alert `usage_anomaly`.

A wrong **input** count below that limit is still captured in full. 2,147,483,647 input tokens at the ILLUSTRATIVE
price and rate of section 4.3 come to about 0.67 million BDT. The alert is `overage`; the correction is an approved
`adjustment`.

**A cap that does not hold (Phase 4).** An output above the cap, or a report of the gateway that it dropped the cap,
shows that a hold is no upper bound for this provider model. Whoever finds it (the inference path, the settlement
worker, a probe or the drift check) then does the same: the mark `cap_verified` is withdrawn, all routes of the
provider model stop, their checks count no longer, and the audit log gets the row `provider_model.cap_withdrawn`. The
alert is `route_stopped`, or `route_not_disabled` when this could not be stored. Requests for the models concerned get
503 `model_unavailable`. A person must verify the cap again with a reason, probe the route and activate it. Only
counts of the provider do this, never an estimate. Tests: `TestOutputAboveTheCap`, `TestManyAnswersAboveTheCap` and
`TestWhatIsNoProofAgainstTheCap` in `apps/core/internal/inference`, `TestWithdrawCap` in `apps/core/internal/catalog`.

### 6.8 How every dispatched request ends

Every dispatched request ends in exactly one of: capture, release, or deferred settlement (which itself ends
in capture, release or expiry). The lifecycle and its error mapping are specified in
[ARCHITECTURE.md](./ARCHITECTURE.md) and [API_SPECIFICATION.md](./API_SPECIFICATION.md); the table below is
the money view.

| Situation | Settlement | Layer |
|---|---|---|
| Rejected before reservation (400, 401, 402, 403, 404, 413, 429, and 503 raised before a hold exists: drain mode, pricing unavailable, model unavailable) | Nothing stored, nothing charged | — |
| Success with reported usage | Capture | Inline |
| Gateway unreachable, or gateway fault before any upstream work | Release | Inline |
| Provider error with no usage | Release | Inline |
| Gateway policy refusal (a Bifrost guard tripped or is misconfigured) | Release; alert | Inline |
| Gateway reports a dropped cap parameter or a converted request type | Release; alert; all routes of the provider model stop | Inline |
| Stream ended by Bifrost's idle timeout (error event with inline billed usage; no status, CT-09) | Capture that usage (flagged if the gateway marks it estimated) | Inline |
| Stream ended by Bifrost's request timeout, or silent before its first chunk (504 or 500 without usage, CT-09) | Release; nothing was delivered; provider cost, if any, absorbed and visible only in R4 | Inline |
| Bifrost-side timeout on a non-streaming request (no usage recorded) | Release; provider cost, if any, absorbed and visible only in R4 | Inline |
| Success with zero or absent usage | Park in `settling`; evidence, then Core estimate (flagged); model alerted for delisting | Deferred |
| Success with an impossible count (negative, or above 2,147,483,647) | As zero or absent usage; alert `usage_invalid` (working default, Q22) | Deferred |
| Success with an output above the cap | Not captured: park for a person with a `critical` item and an alert; all routes of the provider model stop; the hold ends by its expiry (working default, section 6.7; Q19) | Sweeper |
| The gateway's answer was lost or unreadable after dispatch | Park in `settling` with cause `gateway_connection_lost`; the customer gets 502, or an error event in a stream that has begun. Settled like a Core backstop timeout | Deferred |
| Customer disconnect, drain | Core keeps reading; capture exact usage; outcome `client_cancelled` | Inline |
| Customer disconnect, cancel (opted-in models only) | Shrink the hold, park in `settling`; capture from evidence or estimate, never above the shrunken hold | Deferred |
| Core backstop timeout; Core idle limit of a stream; Core stops before the call has ended | Park in `settling`; capture only from provider-reported usage found in gateway evidence (`gateway_reported`); evidence that carries only an estimate, or no evidence → release with a reconciliation item (cost absorbed) | Deferred |
| Core crash mid-request | Hold stays `held`; after the lease lapses: evidence with provider-reported usage → capture; evidence with only an estimate → release, cost absorbed, reconciliation item (section 7.1); `processing` → wait; nothing after `expires_at` → expire with a reconciliation item | Worker; sweeper for expiry |
| Evidence arrives after expiry | Late capture with a reconciliation item, only from evidence that may be charged under section 7.1 (after a crash or backstop timeout: provider-reported usage only) | Worker |
| PostgreSQL unavailable at settlement | Bounded in-process retry; then the lease lapses and the request is recovered from evidence | Inline, then worker |
| Actual charge above the hold | Capture the actual amount; `overage_micros`; alert; block while available ≤ 0 | Inline, worker |
| Content-filter refusal that carries usage | Capture the reported usage; outcome `content_filtered` | Inline |
| Stream truncated by the provider after output began | Release; no charge in v1; provider cost recorded as absorbed (`absorbed_cost_usd`) when the gateway reports usage; outcome `upstream_error` | Inline |
| Stream that breaks after its reported usage has arrived | Capture that usage: only the end marker is missing | Inline |

Before Core itself closes an upstream connection (cancel policy, backstop timeout), it first writes
`inference_requests.termination_cause` durably. Gateway evidence alone cannot tell who ended a call: a Core
crash, a network drop and a customer cancel all look the same in Bifrost's log. The recorded cause is what
lets the worker apply the right charging rule later.

**Phase 2** implements every row except the cancel row, for requests with and without streaming. The causes are
`core_backstop_timeout`, `core_idle_timeout`, `core_shutdown` and `gateway_connection_lost`; the database fixes the
list. A customer who disconnects is not a cause, because every call is drained.

---

## 7. Usage source hierarchy and disconnect policy

### 7.1 Usage source hierarchy (ADR-15)

Settlement takes usage from the best available source, in this order, and stores the source on the usage
record (`usage_records.usage_source`):

| Rank | `usage_source` | What it is | Exact? |
|---|---|---|---|
| 1 | `provider_reported` | The usage object received inline in the response or in the final stream chunk | Yes |
| 2 | `gateway_reported` | A Bifrost log row that carries the provider's usage, fetched as evidence | Yes |
| 3 | `gateway_estimated` | Bifrost's own tokenizer estimate, made when Bifrost ended a stream before the provider reported usage | No |
| 4 | `core_estimate` | Core's own estimate from what it sent and relayed: the input estimate of the reservation and an upper bound of the output it relayed | No |
| 5 | `none` | Nothing usable | — |

Rules for the two estimated sources:

1. An estimated source may be charged in exactly three cases: (a) a customer-initiated termination; (b) a
   success whose usage is zero, absent or impossible (impossible counts are a working default, Q22); (c) a stream
   that Bifrost itself ended on its deadline or idle
   timeout and whose inline `billed_usage` is marked estimated (charging policy row in section 8; the owner
   confirms it under OD-03).
2. An estimated charge is always flagged: `usage_records.estimated = true`, with `estimation_detail`
   recording which fields were estimated and how.
3. An estimated charge is capped by the hold (by the shrunken hold after a cancel). It can lower the charge
   below the hold, never raise it above.
4. **After a Core crash, a Core backstop or idle timeout, a shutdown of Core or a lost answer of the gateway, a
   request is captured only from provider-reported usage found in gateway evidence (`gateway_reported`).**
   Estimate-only evidence is never charged in these cases:
   the hold is released, or expired when nothing terminal is found by `expires_at`, the cost is recorded as
   absorbed and a reconciliation item is opened. Other platform and provider faults are likewise never
   charged from an estimate; case (c) of rule 1 is the only exception.
5. `none` after a dispatch means release (or, for a crash orphan, expiry) and a reconciliation item where a
   provider cost may have been incurred.

```mermaid
flowchart TD
    A["Request ended"] --> B{"Inline usage present and non-zero?"}
    B -- yes --> P["provider_reported: settle inline"]
    B -- no --> C{"Terminal outcome with nothing billable?"}
    C -- yes --> R["Release"]
    C -- no --> D["Park in settling and fetch evidence"]
    D --> E{"Evidence row with provider usage?"}
    E -- yes --> G["gateway_reported: capture"]
    E -- no --> F{"May an estimate be charged for this termination?"}
    F -- no --> R2["Release with a reconciliation item; absorbed cost where an estimate exists"]
    F -- yes --> H{"Evidence row with gateway estimate?"}
    H -- yes --> GE["gateway_estimated: capture, flagged, capped by hold"]
    H -- no --> CE["core_estimate: capture, flagged, capped by hold"]
```

The diagram shows the deferred paths. A stream that Bifrost ended on its deadline or idle timeout is settled
inline from its inline `billed_usage`; when the gateway marks that usage estimated, the capture is flagged
`estimated` and capped by the hold (rule 1, case (c)).

"Usage unknown" is one predicate, applied to streaming and non-streaming responses alike: a 2xx response whose
`total_tokens` is zero or whose usage object is absent. Such a response is never settled as "free". It goes to
deferred settlement, and an alert asks staff to delist the model, because a model that does not report usage
reliably must not be listed (`provider_models.usage_reliability`; contract test CT-05 and, per launch model,
CT-17). If CT-05 shows that a provider yields zero usage, that provider's models are not listable. CT-05 passed:
usage that the provider reports arrives, and missing usage can be recognised.

**Phase 2** parks a successful request and raises an alert in four cases. The first three get the rule
`estimate_allowed` (section 6.5):

| Reported usage | Alert |
|---|---|
| Absent, `total_tokens` zero, or prompt and completion count both zero | `usage_unknown` |
| Marked as estimated by the gateway | `usage_unknown` |
| A count that is negative or above 2,147,483,647 | `usage_invalid` |
| Output above the cap: rule `manual_review` (section 6.7) | `output_above_cap` |

In the first three cases the customer gets the answer without a `usage` object. Since Phase 4 a route starts and
serves only when `cap_verified` is set and `usage_reliability` is `verified`. Staff set both with a reason. No real
provider has been measured (CT-17 is open), so today they rest on the mock.

A `core_estimate` is the input estimate of the reservation plus an upper bound of the output, computed from the text
that Core received with the formula of section 5.1, at most the output cap. The tool calls that Core received count as
dense bytes. `estimation_detail` records the method
(`gateway_tokenizer` or `core_upper_bound`), the estimated fields and the charge before it was limited to the hold.

### 7.2 What Bifrost does when a caller disconnects

| Fact | What Bifrost does | Label |
|---|---|---|
| BF-46 | Bifrost detects a client disconnect and by default cancels the upstream call, then records a 499 `request_cancelled` error whose `billed_usage` holds the provider-reported usage topped up by a local tokenizer estimate (flagged as an estimate). A disconnected caller can only see this through the logs. The estimate needs the logging plugin, covers chat, text and responses streams only, and counts the first choice only. It is skipped when the vendor's sheet marks the model's cancel billing as none and when no chunk had been received; it uses OpenAI tokenizers unless others are configured. A cancelled-stream evidence row may therefore carry no tokens. Unary cancels and timeouts, and streams that the provider itself failed, record no usage. | Verified (tag) for the cancel and timeout path, the estimator and the per-provider disconnect setting. The estimate also works when content logging is disabled (observed: CT-08 and CT-22). |
| BF-42 | For OpenAI-wire streams the usage arrives only in one final chunk after the content. | Verified (tag) |
| BF-43 | Errors on streams that Bifrost ended carry `billed_usage` in `extra_fields` when the placement of extra fields is the response body; with header placement `billed_usage` is dropped. | Verified (tag) |

Observed on the pinned image: CT-08 and CT-19 pass. The upstream call was cancelled within 2 s and the row was
readable within 10 s. In streams that were cut off in mid-answer, the flagged estimate was 1 to 22 tokens above the
output that had been delivered. Usage that the provider had already reported is kept exactly. A disconnect before
the first chunk, or during a non-streaming call, leaves a cancelled row without tokens, while a drained request
gives exact usage.

Three consequences drive the policy:

- For a **non-streaming** call, cancelling upstream leaves no usage and no evidence, while the provider may
  bill the whole response. A customer could send maximum-output requests and close the connection each time:
  billed to the platform, free for the customer.
- For a stream cancelled **before the first chunk**, nothing is estimated at all.
- For a stream cancelled **after** output has started, the exact usage is lost (it would have come in the
  final chunk) and only an estimate with known blind spots remains. A client can read the whole answer and
  disconnect just before the usage chunk.

BDRouter disables content logging in Bifrost and stores no prompt or response content (ADR-25, no content is
persisted). Bifrost's cancel estimate works in that configuration (CT-22). The same test failed on another
point: Bifrost still stores the text of a provider's error and the names of called functions, which is a privacy
question for the owner ([SECURITY.md](./SECURITY.md)), not a billing one.

### 7.3 Disconnect policy (ADR-16): drain by default

Core is Bifrost's client. When the customer goes away, Core can simply keep its own connection to Bifrost open
and read the response to the end; Bifrost then sees no disconnect and reports exact usage as usual.

| Case | Policy | Settlement |
|---|---|---|
| Non-streaming request | **Always drain.** Core keeps the gateway call open to completion, bounded by the output cap and the maximum request duration, and discards the body. | Exact inline usage; outcome `client_cancelled` |
| Stream, before the first output chunk | **Always drain.** | Exact inline usage |
| Stream, after the first chunk, model `on_disconnect = drain` (default) | Drain: Core keeps reading to the end. | Exact inline usage; outcome `client_cancelled` |
| Stream, after the first chunk, model `on_disconnect = cancel` | Core writes `termination_cause`, closes the upstream connection, and in the same transaction that sets `settling` shrinks the hold to the charge for (input upper bound, upper bound of the output relayed so far). | From evidence per section 7.1, never above the shrunken hold; flagged estimated |

`cancel` is an explicit per-model opt-in (`provider_models.on_disconnect`). It is allowed only when the
provider's behaviour after a cancel has been verified and recorded in `provider_models.cancel_billing` as
`partial` or `none`. The default value `unknown` forces drain, and so does `full` (a provider that keeps
generating and bills the whole response after a cancel). Bifrost's own per-provider disconnect setting is left
at its default; Core decides by keeping or closing its own connection.

Shrinking the hold immediately on cancel (example E in section 4.4) matters for clients that cancel often,
such as editor completions or a "stop" button: without it, each cancelled stream would keep its full
worst-case hold until evidence arrives, and the customer would see 402 with money in the wallet.

If the contract tests for cancel evidence (CT-08, CT-19, CT-22) fail, `cancel` is never enabled and the
platform runs drain only. Their checks of cancel evidence passed, so the option stays open; it still needs OD-02
and a verified provider. **Phase 2** drains every request, streams included; `cancel` and the shrinking of a hold are
not built. A customer who takes nothing for 30 s, or falls more than 4 MiB behind, counts as disconnected: a slow
reader cannot push a stream into Core's time limit, after which hardly anything is charged.

### 7.4 The trade-off the owner must decide (OD-02)

| | Drain (recommended default) | Cancel (per-model opt-in) |
|---|---|---|
| What the customer is charged | The exact usage of the completed call, including output generated after they left | An estimate of what was generated up to the cancel |
| Basis | Provider-reported, exact | Tokenizer estimate (gateway or Core), flagged |
| Worst case for the customer | Pays for output not received, bounded by the output cap | Pays an estimate that may differ from the provider's count |
| Worst case for the platform | None on money; the upstream call keeps running, bounded by the cap and the maximum duration | Under-recovery where the estimate is below what the provider bills; open to deliberate early disconnects |
| Hold | Kept until the call completes, then settled exactly | Shrunk at once, settled when evidence arrives |
| Depends on | Nothing beyond normal usage reporting | Verified `cancel_billing` per model; cancel evidence working with content logging off (CT-08, CT-19, CT-22) |

The recommendation is drain everywhere at launch, with `cancel` enabled model by model only after
verification. **The owner decides (OD-02)**, because drain means a customer who presses "stop" is still
charged for the rest of the answer, up to the cap, and that has to be stated in the customer-facing terms.

---

## 8. Charging policy

The table below states, for each situation, what the customer is charged. These are **recommended defaults**.
They are commercial rules as much as technical ones, so **the owner confirms each row (OD-03)**. Phase 2 implements them
as working defaults, except the cancel row and BYOK. None of them has been decided.

| Situation | Customer charge | Notes |
|---|---|---|
| Success with reported usage | Reported usage | Normal path |
| Success with zero or absent usage | Gateway evidence, else Core estimate (flagged) | At most the hold; alert, so that staff can delist the model |
| Success with an impossible count (Q22) | As the row above | Alert |
| Success with an output above the cap (Q19) | None without a person | Hold kept for review; it ends by its expiry; `critical` item |
| Provider error before any output | None | Hold released |
| Platform, gateway or policy error | None | Never charged |
| Bifrost-ended stream timeout with inline billed usage | That usage | Flagged if estimated; the third case in which an estimate may be charged (section 7.1) |
| Bifrost-side timeout on a non-streaming request | None | Bifrost records no usage; hold released; provider cost, if any, absorbed and visible only in R4 |
| Core backstop or idle timeout, shutdown of Core, lost answer of the gateway | Provider-reported usage found in gateway evidence (`gateway_reported`), else none; never an estimate | Hold released; cost absorbed, reconciliation item |
| Core crash mid-request | Provider-reported usage found in gateway evidence (`gateway_reported`), else none; never an estimate | Hold released or expired; cost absorbed, reconciliation item |
| Customer disconnect, drain | Exact usage of the completed call | Bounded by the cap |
| Customer disconnect, cancel (opt-in models) | Evidence, else Core estimate, at most the shrunken hold | Flagged estimated |
| Stream truncated by the provider | None in v1 | COGS absorbed (`absorbed_cost_usd`) |
| Retry inside Bifrost | One charge for the serving attempt | Earlier attempts' COGS absorbed, visible in R4 |
| Content-filter refusal with usage | Reported usage | `finish_reason` passed through |
| BYOK credential invalid (later) | No fee | 400 `byok_credential_error` |

**Principle.** Charge for provider-reported or evidenced usage of a request the platform dispatched correctly.
Never charge for platform faults. Charge from an estimate only where the usage source hierarchy allows it
(section 7.1), and always flag it.

Notes on individual rows:

- **Retry inside Bifrost.** Bifrost retries a failed upstream call on the same provider, possibly with another
  platform key, and one customer request can therefore cause several upstream calls (BF-47; the default of
  zero retries is Verified (tag), the remaining retry behaviour Verified (main)). BDRouter's deployment sets a
  small retry count (1 recommended). A provider with n keys can be called `max_retries` + n times (CT-12). The
  customer is charged once, for the attempt that served the response; CT-12 observed that Bifrost reports the
  usage of that attempt only.
  The retry detail exists only in Bifrost's logs, so any provider cost of the failed attempts is visible only
  through evidence (R3) and provider invoices (R4).
- **Stream truncated by the provider.** The customer received a partial answer through no fault of their own.
  v1 charges nothing; the platform absorbs the provider cost. The owner may prefer to charge the delivered
  part; that would be a change to this row under OD-03.
- **Core backstop or idle timeout, shutdown, lost gateway answer** and **Core crash** are platform-side events.
  They are charged only when evidence
  shows provider-reported usage (`gateway_reported`), never from an estimate (section 7.1, rule 4). With
  estimate-only evidence or none, the hold is released or expired, the cost is absorbed and a reconciliation
  item is opened.
- **Bifrost timeouts.** Bifrost attaches `billed_usage` only from usage accumulated on a stream (BF-46,
  Verified (tag)). A stream that Bifrost ends on its idle timeout carries inline `billed_usage` in its error event,
  which is charged. A stream that it ends before any output, and a non-streaming request that it times out, carry
  no usage and are not charged (CT-09; section 5.5).
- **Customer retries.** v1 does not de-duplicate retries of inference calls. If a customer's client retries a
  request that in fact succeeded, both requests are charged. This is documented to customers; an inference
  `Idempotency-Key` is planned later.
- **Rejected requests** (validation, authentication, insufficient balance, inactive wallet, rate limit)
  never reach a provider and are never charged.

**Known limits of the working defaults (Phase 2).** The owner should know them before confirming OD-03:

| # | Limit | Effect | Alternative |
|---|---|---|---|
| 1 | Usage that is lost after a platform fault is absorbed. When Core dies during a request or loses the answer, and the evidence has no provider-reported usage, nothing is charged, although the customer may have received the whole answer. The same answer is charged by an estimate when Core survives. If PostgreSQL is away for Core and the gateway at once, the evidence itself can be lost | The platform bears the provider cost; one reconciliation item for each request, the cost only where it can be estimated | Charge an estimate after faults too. That contradicts the principle above |
| 2 | A broken stream is charged differently inline and by the worker. Inline, a stream that the provider breaks after output is free, even when the gateway reports billed usage with the error; only usage that had already arrived in the stream is charged. If Core has died or has closed the call, the worker captures provider-reported usage from evidence, whatever ended the call. The reverse holds for a stream that Bifrost ended: its estimate is charged inline, and not by the worker after a crash | The same event can cost the customer something or nothing, depending on whether Core survived | One rule for both, in either direction |
| 3 | The sweeper can come before the worker. When the worker or the gateway was away until the hold expired, a success without usable usage is no longer charged by an estimate, unless a finished gateway record is found within 24 hours. A worker that comes first charges the estimate | The platform bears the cost; item `hold_expired` | The sweeper leaves such a request to the worker for one more round |
| 4 | A request held for review always ends without a charge, because no staff function can capture or release it yet | The platform bears the cost until an approved `adjustment` corrects it | Staff functions of the Admin API |
| 5 | Ids carry the time of the host. A Core host whose clock is more than 10 minutes behind can write ledger entries that sort before a balance checkpoint | False `wallet_balance_mismatch` and `checkpoint_mismatch` items until a later full run has set a new checkpoint. Its postings can miss the incremental runs, and the daily full run finds them. Charges and expiries are not affected: they use the clock of the database | Clock synchronisation on every host, which is required; Core has no check of its own |

---

## 9. Ledger

### 9.1 Double entry

All balance-changing events are recorded in an append-only, double-entry ledger.

- A **ledger transaction** (`ledger_transactions`) is one business event: a capture, a top-up, a refund, and
  so on. It has a `type`, a unique `idempotency_key`, a reference to the business object that caused it, and,
  for staff-initiated events, the approval that authorised it.
- A **ledger entry** (`ledger_entries`) is one line of a transaction: an account, a direction (`debit` or
  `credit`) and a positive amount in micros with its currency.
- **Invariant I1:** within one transaction and currency, the sum of debits equals the sum of credits. The
  database checks this at commit with a deferred constraint trigger. It also refuses an entry for a ledger
  transaction that another database transaction wrote, so a posted transaction is complete (migration
  `0006_ledger_and_price_guards.sql`).
- Each **account** (`ledger_accounts`) has a `kind` and a normal side. Per-wallet and per-payment-provider
  accounts are distinguished by `wallet_id` or `ref`; the combination `(kind, wallet_id, ref, currency)` is
  unique, with null values treated as equal (`UNIQUE NULLS NOT DISTINCT`), so a racing code path cannot
  create a second revenue account or a second wallet account. A wallet's `customer_wallet` account is created in
  the same transaction as the wallet, and the system accounts are seeded by a migration. **Phase 3:** the
  transaction that creates an organization at sign-up opens its wallet and this account (`TestOpen` in `wallet`).
  The wallet is empty, active and in BDT, the working default of OD-01. No ledger transaction is written, because no
  money has moved.
- **Holds are not in the ledger** (P4). A hold is `wallet_reservations` plus `wallets.reserved_micros`. This
  keeps the ledger at one transaction per charged request instead of three, and keeps unconfirmed amounts out
  of the books.

### 9.2 Chart of accounts

| `kind` | Normal side | Meaning |
|---|---|---|
| `customer_wallet` (one per wallet) | credit | Prepaid balance owed to the customer |
| `gateway_clearing` (one per payment provider, including `manual`) | debit | Money verified as paid, not yet matched to a bank settlement |
| `bank_settlement` | debit | Money confirmed in the bank |
| `payment_fee_expense` | debit | Payment gateway fees |
| `tax_payable` | credit | VAT or other tax collected (used only if OD-05 says so) |
| `revenue_usage` | credit | Captured managed-credit usage |
| `revenue_byok_fee` | credit | BYOK platform fees (later) |
| `promo_expense` | debit | Goodwill and promotional credit granted |
| `refund_payable` | credit | Refunds approved, not yet paid out |
| `chargeback_loss` | debit | Chargebacks not recovered |
| `bad_debt_expense` | debit | Negative balances written off |
| `adjustment` | debit | Manual corrections |
| `rounding` | debit | Rounding differences (expected to stay zero) |

A customer's wallet is a liability of BDRouter: money the customer has paid in advance. That is why its normal
side is credit, a top-up credits it and usage debits it.

### 9.3 Postings

Ledger transaction types are `usage_capture`, `topup`, `payout`, `refund`, `refund_payout`, `chargeback`,
`adjustment`, `goodwill_credit`, `writeoff` and `reversal`. All amounts in the examples are **ILLUSTRATIVE**
and shown in micros of BDT (1 BDT = 1,000,000 micros).

**`usage_capture`** — a request is settled with a charge (0.9375 BDT, the canonical example).

| Account | Debit | Credit |
|---|---|---|
| `customer_wallet` (the organization's wallet) | 937,500 | |
| `revenue_usage` | | 937,500 |

**`topup`** — a payment has been verified (500 BDT, no tax).

| Account | Debit | Credit |
|---|---|---|
| `gateway_clearing` (`manual`, or the gateway) | 500,000,000 | |
| `customer_wallet` | | 500,000,000 |

**`topup` with tax** — only if OD-05 decides that tax is collected at top-up. The payer pays 520 BDT, the
wallet receives 500 BDT, 20 BDT is tax. The amounts illustrate the mechanics only; they are **not** a real tax
rate.

| Account | Debit | Credit |
|---|---|---|
| `gateway_clearing` | 520,000,000 | |
| `customer_wallet` | | 500,000,000 |
| `tax_payable` | | 20,000,000 |

**`payout`** — a gateway settlement has been matched to the bank (R5): gross 500 BDT, gateway fee 10 BDT, net
490 BDT received. For a manual top-up the fee is zero and the posting moves the full amount from
`gateway_clearing` (`manual`) to `bank_settlement` when the transfer is matched to the bank statement.

| Account | Debit | Credit |
|---|---|---|
| `bank_settlement` | 490,000,000 | |
| `payment_fee_expense` | 10,000,000 | |
| `gateway_clearing` | | 500,000,000 |

**`refund`** — a refund of 100 BDT has been approved. The wallet debit is admitted with the conditional update
described in section 11.4.

| Account | Debit | Credit |
|---|---|---|
| `customer_wallet` | 100,000,000 | |
| `refund_payable` | | 100,000,000 |

**`refund_payout`** — the refund has been paid out, through the gateway or directly from the bank.

| Account | Debit | Credit |
|---|---|---|
| `refund_payable` | 100,000,000 | |
| `gateway_clearing` or `bank_settlement` | | 100,000,000 |

**`chargeback`** — a payment of 500 BDT is clawed back by the payment provider. The wallet may go negative and
is frozen.

| Account | Debit | Credit |
|---|---|---|
| `customer_wallet` | 500,000,000 | |
| `gateway_clearing` | | 500,000,000 |

**`writeoff` of an unrecovered chargeback** — the part of the chargeback that the wallet could not cover
(here 120 BDT) is recognised as a loss, which brings the wallet back to zero.

| Account | Debit | Credit |
|---|---|---|
| `chargeback_loss` | 120,000,000 | |
| `customer_wallet` | | 120,000,000 |

**`goodwill_credit`** — staff grant 50 BDT of goodwill. In the same transaction
`wallets.non_refundable_micros` is increased by the same amount, unless the approval payload explicitly marks
the credit refundable. v1 has no automatic sign-up or promotional credit (OD-06). The starting balance of the
development seed (500 BDT) is a posting of this type, because a `topup` would need a payment intent (I6).
**Phase 3:** the seed program can post the same credit to an organization that signed up:
`make credit ORG=<id>`, once for each call. It needs the option `-dev` and refuses an API key pepper that is not a
placeholder of the development environment. The request it records is approved and marked `single_operator`; nobody
decided it, so it is no example of maker-checker. Until Phase 5 builds top-ups there is no other way to a balance, and the Admin API cannot
grant a credit.

| Account | Debit | Credit |
|---|---|---|
| `promo_expense` | 50,000,000 | |
| `customer_wallet` | | 50,000,000 |

**`adjustment`** — a manual correction with a mandatory reason. Credit direction (10 BDT in the customer's
favour):

| Account | Debit | Credit |
|---|---|---|
| `adjustment` | 10,000,000 | |
| `customer_wallet` | | 10,000,000 |

A credit-direction adjustment increases `non_refundable_micros` by its amount in the same transaction, unless
the approval payload explicitly marks it refundable (for example because it restores money the customer
paid).

Debit direction (10 BDT taken from the customer) is the mirror image: debit `customer_wallet`, credit
`adjustment`. A debit adjustment is admitted with the same conditional update as a reservation, so it cannot
take money that in-flight requests have reserved and cannot make the balance negative.

**`writeoff` of a negative balance** — a wallet stands at −0.912750 BDT after an overage (example D) and the
debt is written off.

| Account | Debit | Credit |
|---|---|---|
| `bad_debt_expense` | 912,750 | |
| `customer_wallet` | | 912,750 |

**`reversal`** — the exact mirror of an earlier transaction (every debit becomes a credit and vice versa),
referencing it through `reverses_transaction_id`. Example: a refund whose payout failed is reversed, which
returns the amount to the wallet and restores the payment's refundable remainder (section 11.4, rule 6).

| Account | Debit | Credit |
|---|---|---|
| `refund_payable` | 100,000,000 | |
| `customer_wallet` | | 100,000,000 |

Summary of who can cause each posting:

| Type | Caused by | Approval required (invariant I9) | Ledger idempotency key |
|---|---|---|---|
| `usage_capture` | Settlement of a request | No (system) | `usage:<request_id>` |
| `topup` | Verified payment: approved manual claim, or (later) server-side verified gateway payment | Staff-entered top-up without a customer claim: yes, approval kind `manual_topup`. Customer-filed claim: no `approval_requests` row; the maker is the customer and the checker is one staff user with the finance capability, recorded on the intent (`reviewed_by_staff_id`, `reviewed_at`, `verified_amount_micros`, `verified_at`, `rejected_reason`) and in the audit log, and shown in the daily review list; covered by I6, not I9. Gateway top-up (later): authorised by server-side verification. | `topup:<intent_id>` |
| `payout` | Matching a settlement report or bank statement (R5) | Bookkeeping of the gateway phase (R5); the approval path is decided then | One per matched settlement (format fixed with R5) |
| `refund` | Approved refund | Yes; approval kind `refund` | One per refund row |
| `refund_payout` | Refund paid out | Gateway-driven postings are bookkeeping of the gateway phase (R5) and their approval path is decided then; the manual payout made before a gateway exists is the open point Q16, fixed before refunds are built | One per refund row |
| `chargeback` | Payment provider dispute (later) | Yes; staff-initiated postings use approval kind `wallet_adjustment` with the ledger type named in the payload. A posting of this type made by the system (gateway phase) is the open point Q16 | One per dispute |
| `goodwill_credit` | Staff | Yes; approval kind `goodwill_credit` | Derived from the approval id |
| `adjustment` | Staff | Yes; approval kind `wallet_adjustment` | Derived from the approval id |
| `writeoff` | Staff | Yes; approval kind `wallet_adjustment` with the ledger type named in the payload | Derived from the approval id |
| `reversal` | Staff, or a failed payout | Yes; staff-initiated postings use approval kind `wallet_adjustment` with the ledger type named in the payload. A posting of this type made by the system (gateway phase) is the open point Q16 | Derived from the reversed transaction |

Only the two key formats `usage:<request_id>` and `topup:<intent_id>` are fixed at this stage; the others are
described by what they must be unique on, and their exact format is still to be fixed in
[DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md), which lists proposed spellings (open point Q8 in section 18.2).
Invariant I9 covers ledger types `adjustment`, `goodwill_credit`, `refund`, `writeoff`, `reversal` and
`chargeback` and staff-entered `topup`: each
references an approved `approval_requests` row (section 11.2). A `topup` that follows a customer-filed claim
is covered by I6. One sub-question stays open (Q16 in section 18.2): how a manual refund payout made before a
gateway exists, and a system-caused `reversal` after a failed payout or a `chargeback` recorded by the system
from a gateway dispute, are authorised.

### 9.4 Immutability and corrections

- The database roles of the running processes (`bdrouter_app` for `edge` and `api`, `bdrouter_worker` for `worker`,
  `bdrouter_staff` for `admin` and the operator commands) have no `UPDATE` or `DELETE` privilege on
  `ledger_transactions` and `ledger_entries`, and a trigger blocks such statements as a second barrier. The trigger
  also blocks `TRUNCATE`, and it applies to the owner role as well (migration `0004_wallet_and_ledger.sql`). Migration
  `0006` protects `ledger_accounts` in the same way.
- Since migration `0017` a process of customers can only take money out of a wallet through the ledger: the database lets
  `bdrouter_app` post the type `usage_capture` alone, refuses it a credit of a `customer_wallet` account, and takes from
  it neither an approval nor the name of a staff user. `bdrouter_staff` cannot post at all yet. The development seed posts
  its goodwill credit as the owner role. The phase that builds another posting (top-ups in Phase 5, adjustments and refunds
  in Phase 6) has to grant it to the role that makes it. The same limits hold for `bdrouter_worker`, which exists since
  Phase 4 (migration `0018`). The test for both roles is `TestOnlyStaffCreditAWallet` in
  `apps/core/migrations`.
- `ledger_transactions.idempotency_key` is unique, so replaying an operation cannot post twice.
- A mistake is never edited away. It is corrected by a new `reversal` or `adjustment` transaction that
  references what it corrects, so the history of what was believed at each moment stays intact.
- If late evidence shows that a captured request was charged the wrong amount (for example an estimated
  capture that later proves too low or too high), the difference is a reconciliation item, and any correction
  is an approved `adjustment` that references it. The original `usage_capture` is not touched and no second
  capture is posted.

The role model and the hash-chained audit log that records who did what are described in
[SECURITY.md](./SECURITY.md) and [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md).

### 9.5 Ledger and wallet balance

`wallets.balance_micros` is the posted ledger balance of the wallet's `customer_wallet` account, kept on the
wallet row so that admission is a single-row check. It is updated in the same transaction as every posting
that touches the account.

- **Invariant I2:** `wallets.balance_micros` equals the net of all ledger entries on that wallet's
  `customer_wallet` account.
- Every `customer_wallet` entry stores `wallet_balance_after_micros`, written while the wallet row is locked.
  The incremental check is then cheap: from the last checkpoint on, the entries must add up to the wallet's balance,
  and their balance-after values must form one unbroken chain. The check does not depend on the order of the ids,
  because the ids of two processes need not follow the order of the postings.
- **Known gap.** I2 is a rule of Core and not of the database: `bdrouter_app` may update `wallets.balance_micros`
  without a ledger entry. The change can be made today, and R1 finds it afterwards (`TestTheEdgeCannotHideABalance` in
  `apps/core/internal/reconciliation`). Since Phase 4 the worker has the role
  `bdrouter_worker` ([DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md) section 2.3). `bdrouter_app` can no longer write a
  checkpoint or a run, and the one item that it may open (`usage_above_cap`) never takes the place of a finding of the
  worker (`TestTheRoleOfCustomersCannotHideWhatTheJobsFind` and `TestAFindingOfTheEdgeStopsNoFindingOfTheWorker` in
  `apps/core/migrations`). An attacker who has taken over the worker itself can still hide such a change.
- `ledger_balance_checkpoints` stores periodic per-account balances so that the full daily verification does
  not have to sum the whole history every time. **Phase 2** sets a checkpoint only at an entry older than 10 minutes
  whose balance-after equals the sum up to it. The full run does not rely on checkpoints: it sums the whole history and
  verifies the newest checkpoint.

### 9.6 This is an operational sub-ledger

The ledger described here is the **operational sub-ledger of the prepaid wallet business**: customer
balances, the clearing accounts around payments, and the revenue and expense accounts those movements touch.
It is not the company's statutory books. It does not record provider invoices as payables, salaries, assets or
tax filings. How these accounts map to the company's chart of accounts, when revenue is recognised for
accounting purposes, and how tax is treated are decisions for an accountant (OD-05). The design goal is that
the sub-ledger is internally consistent, immutable and exportable, so that an accountant can rely on it.

---

## 10. Wallet semantics

### 10.1 Fields

| Field | Meaning | Constraint |
|---|---|---|
| `balance_micros` | Posted ledger balance: everything paid in or credited, minus everything captured, refunded or charged back | May be negative only in the cases of section 10.4 |
| `reserved_micros` | Sum of the current holds (**invariant I3:** equals the sum of `amount_micros` over the wallet's reservations in status `held`) | `>= 0` |
| `non_refundable_micros` | The part of the balance the customer did not pay in: goodwill credits and credit-direction adjustments that were not marked refundable | `>= 0` (**invariant I8**) |
| `status` | `active`, `frozen` or `closed` | Only an `active` wallet admits new holds; otherwise 403 `wallet_inactive` |
| `low_balance_threshold_micros` | Threshold for the low-balance notice | |

Derived values:

```
available  = balance_micros − reserved_micros
refundable = balance_micros − reserved_micros − non_refundable_micros
```

`available` is what a new request can reserve. `refundable` is the most that can be refunded (section 11.4).
v1 has one wallet per organization, in the wallet currency. It is opened at sign-up and starts empty (section 9.1).

### 10.2 What changes each field

| Event | `balance_micros` | `reserved_micros` | `non_refundable_micros` |
|---|---|---|---|
| Reserve | — | + hold | — |
| Hold shrunk on cancel | — | − (old hold − new hold) | — |
| Capture | − charge | − hold | − charge, not below zero |
| Release, expiry | — | − hold | — |
| Late capture | − charge | — | − charge, not below zero |
| Top-up | + credit | — | — |
| Goodwill credit | + amount | — | + amount, unless marked refundable in the approval payload |
| Refund approved | − amount | — | — |
| Chargeback | − amount | — | — |
| Adjustment, credit direction | + amount | — | + amount, unless marked refundable in the approval payload |
| Adjustment, debit direction | − amount | — | — |
| Write-off | + amount | — | — |

Every row that changes `balance_micros` has a ledger transaction; the rows that change only `reserved_micros`
have none.

### 10.3 Non-refundable balance

Goodwill credit is money the customer did not pay. If it were indistinguishable from paid money, a customer
could top up, receive a credit, spend the equivalent of the top-up and then ask for the top-up back, turning
the credit into cash. The wallet therefore tracks how much of its balance is non-refundable.

- A goodwill credit or a credit-direction adjustment increases `non_refundable_micros` by its amount unless
  its approval payload explicitly marks it refundable.
- Usage **consumes the non-refundable part first**: every capture reduces it by the charge, down to zero.
- A refund can never draw on it (section 11.4).

This is deliberately the simplest structure that prevents cash-out: one counter, not a list of grants. Its
limit is that individual grants have no identity, so a credit cannot expire on its own date and campaigns
cannot be tracked separately. v1 has no automatic sign-up credit, no promotional campaigns and no credit
expiry. If the owner wants any of these (OD-06), a per-grant structure has to be designed first.

### 10.4 Negative balances

`balance_micros` may go negative **only** through:

1. a settlement overage (actual charge above the hold, section 6.7),
2. a late capture (the hold had already been expired, section 6.4),
3. a chargeback (section 11.5).

No other operation can produce a negative balance, because reservations, refunds and debit adjustments all
pass the conditional admission statement.

When available balance is at or below zero, the organization is refused at authentication (lifecycle
step 2), when its wallet is active, with 402 `insufficient_balance` (the derived condition of section 6.7,
not a stored flag) and by the admission statement (a frozen or closed wallet answers 403, section 5.6); an
alert fires; the wallet appears in a daily report of negative balances. Phase 2 raises `overage` and `late_capture`,
which name the request; the daily report is not built. The next top-up first brings the
balance back above zero, simply because it credits the same account. A debt that will not be recovered is
closed with a `writeoff` against `bad_debt_expense`, approved under kind `wallet_adjustment`.

### 10.5 Freezing

A wallet in status `frozen` admits no new holds and no refunds. A request against a frozen or closed wallet
is refused before a hold is placed with 403 `wallet_inactive` (section 5.6). Requests that are already in
flight still settle: settlement never depends on the wallet status, otherwise a freeze would turn valid
charges into lost ones. No role of a running process can change `wallets.status` yet; the migration that brings the freeze
function grants it ([DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md) section 4.6). A wallet is frozen when a chargeback
arrives and can be frozen by staff during a
payment dispute or a fraud investigation; unfreezing is a staff action recorded in the audit log. Suspending
an organization for abuse is a separate control on the organization itself ([SECURITY.md](./SECURITY.md)).

### 10.6 Low-balance notices

After a settlement commits, an outbox consumer compares the new available balance with
`low_balance_threshold_micros`. If the notice is enabled for the organization
(`org_notification_settings.low_balance_enabled`) and one has not been sent recently
(`low_balance_last_sent_at` de-duplicates), a notice is sent to the organization's billing addresses. Notices
are driven by the outbox, never sent inside the settlement transaction, so a mail problem cannot delay or
fail a settlement. Email delivery sits behind a port and no email provider is chosen yet (OD-12). The notices are not
built: the consumer of the outbox does not look at the threshold, and nothing in Core sets it. A customer can already
change the setting and the billing addresses (Phase 3).

### 10.7 What the customer sees

The customer console reads the wallet (`balance`, `reserved`, `available`) and the wallet's transaction
history from the management API ([API_SPECIFICATION.md](./API_SPECIFICATION.md)). The balance always comes
from `wallets`. Usage charts come from roll-up tables that are derived data, recomputed from the usage
records, and may briefly lag behind the wallet.

---

## 11. Payments

No payment gateway has been chosen, no merchant account exists, and no public HTTPS origin exists for
callbacks. The launch payment path is therefore a manual top-up claim that needs none of these. Automated
gateway payments are designed as a later phase behind an interface.

### 11.1 Manual top-up (v1)

The customer pays BDRouter outside the platform, by bank transfer or by a manual mobile-financial-service
(MFS) transfer, to an account that the owner will publish (none is assumed here), and then files a claim.

```mermaid
sequenceDiagram
    autonumber
    actor Customer
    participant Console as Customer console
    participant API as Core management API
    participant DB as PostgreSQL bdrouter
    participant AdminAPI as Core admin API
    actor Finance as Finance staff
    Customer->>Customer: Pays by bank transfer or MFS, outside BDRouter
    Customer->>Console: Enters method, amount, payer reference, transaction reference
    Console->>API: POST topups claim with Idempotency-Key
    API->>DB: Insert payment intent, provider manual, status pending
    API-->>Console: Claim accepted, pending review
    Finance->>AdminAPI: Opens the pending claim
    Finance->>Finance: Checks the claim against the bank or MFS statement
    alt Statement confirms amount and reference
        Finance->>AdminAPI: Approve, recording the verified amount
        AdminAPI->>DB: One transaction - intent succeeded, topup posted, wallet credited
        AdminAPI-->>Finance: Approved
        API-->>Customer: Balance updated, visible in console
    else No match
        Finance->>AdminAPI: Reject with reason
        AdminAPI->>DB: Intent rejected, reason stored
        API-->>Customer: Claim rejected, reason visible in console
    end
```

Rules:

| Rule | How it is enforced |
|---|---|
| The claim is `POST /orgs/{org_id}/topups` with `method` (`bank_transfer` or `mfs_manual`), `amount_micros` and `currency`, `payer_reference` and `transaction_reference`. It creates a `payment_intents` row with provider `manual` in status `pending`. | Management API; `Idempotency-Key` header |
| Claims are rate-limited per organization. | Management API |
| A claim never credits anything by itself. | Only the transaction in which finance staff approve the claim posts a `topup` |
| Staff with the finance capability check the claim against the bank or MFS statement and approve or reject it with a reason. | Admin API; fixed staff roles |
| The review is one staff decision with no `approval_requests` row: the customer is the maker, one staff user with the finance capability is the checker. | `reviewed_by_staff_id`, `reviewed_at`, `verified_amount_micros`, `verified_at`, `rejected_reason` on the intent; audit log; daily review list |
| One bank or MFS transaction reference can credit only once, for any organization. | Partial unique index on `(provider, method, provider_reference)` over intents that are not `rejected`, `cancelled` or `expired`; the reference is mandatory before approval. A rejected claim does not block its reference. |
| Nothing is credited unless the statement confirms the amount and the reference; what was verified is recorded. | `verified_amount_micros`, `verified_at` on the intent. A claim whose verified amount differs from the claimed amount is rejected; the customer files a corrected claim. |
| Approval is one transaction: the intent moves to `succeeded`, the `topup` ledger transaction is posted with key `topup:<intent_id>`, the wallet balance is increased. | Ledger idempotency key; **invariant I6** (every verified, succeeded intent has exactly one `topup` transaction, and every `topup` references exactly one such intent) |
| A top-up entered by staff **without** a customer claim needs a second approver, or single-operator mode with its cap and daily review. | `approval_requests` (approval kind `manual_topup`, section 11.2) |

A minimum top-up amount is part of OD-04. Which bank or MFS accounts receive the money, and what a customer
must write as reference, are operational decisions of the owner; nothing is assumed here about any bank or
MFS operator.

### 11.2 Maker-checker and single-operator mode

Financially sensitive staff actions do not take effect when a staff member enters them. They create an
**approval request** (`approval_requests`) that a second staff member decides. This is the maker-checker
rule.

| Aspect | Design |
|---|---|
| Kinds | `manual_topup`, `wallet_adjustment`, `goodwill_credit`, `refund`, `price_change`, `fx_change`, `org_limit_change`, `setting_change` (Phase 4). `manual_topup` is the kind of a staff-entered top-up without a customer claim. `wallet_adjustment` also carries staff-initiated `writeoff`, `reversal` and `chargeback` postings, with the ledger type named in the payload. |
| Content | The exact change as a payload, the amount and its currency where there is one (`amount_micros`, `currency`), and a mandatory reason |
| States | `pending` → `approved`, `rejected`, `cancelled` or `expired` |
| Two-person rule | The deciding staff member must differ from the requesting one, unless the request is marked `single_operator`. This is a database constraint. When the mark is allowed is a rule of Core, so a process that uses the staff role of the database wrongly could set it. |
| Who may request and approve | Fixed role matrix: for staff-entered top-ups, adjustments and refunds, owner and finance may request and approve, support may only request; for prices and FX, owner and finance may do both, catalog may only request; for a setting, owner requests, owner and finance may approve. The full staff permission matrix is part of the staff model ([SECURITY.md](./SECURITY.md), [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md)). |
| Link to the ledger | Every ledger transaction of type `adjustment`, `goodwill_credit`, `refund`, `writeoff`, `reversal` or `chargeback`, and every staff-entered `topup`, references an approved request (**invariant I9**), checked by R1. Customer-claim top-ups are covered by I6. |
| Audit | Every request and decision is written to the hash-chained audit log |

The review of a customer-filed top-up claim is not an approval request (section 11.1): the customer is the
maker, one staff user with the finance capability is the checker, and the decision is recorded on the intent
and in the audit log.

**Single-operator mode.** A company that starts with one staff member cannot have a second approver. For that
period only, an approval may be decided by its requester, under these conditions:

- it is allowed only while exactly one active staff user exists;
- the request is marked `single_operator = true`, so it is permanently distinguishable;
- the total amount approved this way per day is capped (`system_settings.single_operator_daily_cap_micros`);
- every such approval appears in a daily review list;
- it never applies to a price or FX change beyond the guard-rail percentage (section 3.6), which always needs
  a second, different staff user.

The guard-rail percentage and `single_operator_daily_cap_micros` are themselves system settings, so the one operator
could widen them and then approve their own request. **Phase 4** closes this in Core: to raise either of them is an
approval request of the kind `setting_change`, which two people decide, always. To lower them takes effect at once.
Every change is audited, appears in the daily review and raises the alert `money_guard_changed`. Residual risk: this is
a rule of Core and not of the database, whose role for staff may update the value. To raise `fx_max_age` or the level of
the spend alarm takes one person. All of this is a working default, awaiting the owner (OD-17; Q17 in section 18.2;
[SECURITY.md](./SECURITY.md) section 5.5). Tests in `apps/core/internal/control`: `TestARaiseNeedsTwoPeople` and
`TestADirectChangeThatBecameARaise`.

Reviews of customer-filed top-up claims appear in the same daily review list.

**Phase 3** built requests, decisions, cancellation and expiry with the kind `org_limit_change`. **Phase 4** added
`price_change`, `fx_change` and `setting_change`. None of the four has an amount of money, and no staff function moves
money yet. The daily cap is `0`, so no request with an amount can be approved alone; two people can raise it in the
Admin API. Two more rules are working defaults of 7 days: an account that was made or changed in the Admin API takes
no part in an approval between two people, and nobody approves alone after another staff user was disabled there
([DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md) section 4.2). Undecided requests expire after 168 hours, also a working
default. The database accepts one posting of each type for one approval. That the posting matches the payload is not
checked by any code yet, and must be before the first staff posting.

Single-operator mode is a temporary exception, not a second operating model. When a second staff member is
added, the two-person rule applies automatically. Staffing for maker-checker is owner decision OD-17.

### 11.3 Gateway payments (later)

Gateway payments are a later phase, blocked on owner decision OD-04. **Prerequisites, none of which exists
today:** a gateway chosen by the owner, merchant onboarding completed, a public HTTPS origin for callbacks,
and sandbox credentials.

**Candidate gateways in Bangladesh — to be evaluated; nothing about them has been verified or is assumed:**
SSLCommerz, bKash, Nagad, aamarPay, ShurjoPay, PortWallet. Their APIs, fees, settlement times, refund
capabilities, callback formats and onboarding requirements are open questions for the evaluation.

**The port.** Core talks to any gateway through one interface, `payments.Provider`, with these operations:

| Operation | Purpose |
|---|---|
| `CreateCheckout` | Start a payment for an intent and obtain where to send the customer |
| `HandleReturn` | Handle the customer's browser coming back: performs a **server-side** confirmation; idempotent |
| `ParseWebhook` | Authenticate and parse a server-to-server notification |
| `Query` | Ask the gateway for the authoritative state of a payment |
| `Refund` | Request a refund through the gateway, where supported |
| `Capabilities` | Declare what the gateway supports, so Core does not assume features |

**States** of a gateway payment intent:

```mermaid
stateDiagram-v2
    [*] --> initiated: checkout created
    initiated --> pending: customer sent to the gateway
    pending --> succeeded: server-side verification confirms the payment
    pending --> failed
    pending --> cancelled
    pending --> expired: no confirmation in time
    pending --> needs_review: verified data does not match the intent
    expired --> succeeded: late success, verified and matching
    expired --> needs_review: late success with a mismatch
    succeeded --> [*]
    failed --> [*]
    cancelled --> [*]
```

Manual claims use the same table with a shorter path: `pending` → `succeeded` or `rejected`.

**Verification rule.** The status of an intent is derived **only** from server-side verification: a `Query`
to the gateway that confirms the amount, the currency and the merchant reference. Neither a browser redirect
nor a webhook body is trusted for the amount or the outcome.

| Rule | Detail |
|---|---|
| A browser return never credits | It may trigger `HandleReturn`, which performs the server-side confirmation. The credit follows from the verified result, not from the redirect. |
| Webhooks are stored first | Every notification is written to `payment_events` before it is processed, with whether its signature was valid. Duplicates are discarded by `unique (provider, dedupe_key)`, where the key is the gateway's event id or, when the gateway supplies none, a hash of the canonical payload. The stored payload is minimised and never contains card or wallet credentials. |
| A webhook is a trigger, not a fact | Processing a webhook means running `Query` for the intent it names. |
| Polling closes the gap | A polling job queries intents whose webhook never arrived, and expires those that were never paid. |
| A late success still credits | If the gateway confirms a payment after the intent expired locally, the customer has paid and is credited. If anything does not match (amount, currency, reference), the intent goes to `needs_review` and nothing is credited automatically. |
| Crediting is exactly-once | The credit is one transaction that locks the intent row, changes its status conditionally, and posts the `topup` with ledger key `topup:<intent_id>`. A webhook, the poller and a staff retry racing each other produce one credit. |
| `needs_review` is resolved by staff | Through the approval workflow, with the verified amount recorded on the intent. |
| Amounts | `charged_micros` (what the payer pays) = `credit_micros` (what the wallet receives) + `tax_micros`. `gateway_fee_micros` is the merchant-side fee, known from the settlement report, and does not change what the customer is credited. |

Abuse controls for the callback endpoint (signature handling, body limits, rate limits) are specified in
[SECURITY.md](./SECURITY.md).

### 11.4 Refunds and the refundable rule

Whether, when and how BDRouter refunds unused balance is a policy the owner sets (OD-06). The design fixes
only the safety rules that any policy must respect.

1. **A refund is always against one payment intent.** There is no free-floating "refund of balance".
2. **Limit per payment:** the amount may not exceed
   `credit_micros − refunded_micros − charged_back_micros` of that intent. The intent's `refunded_micros` is
   increased in the refund transaction, and a database constraint keeps
   `refunded_micros + charged_back_micros <= credit_micros`, so concurrent refunds cannot exceed what was
   paid.
3. **Limit per wallet:** the amount may not exceed the refundable balance,
   `balance − reserved − non_refundable`. Goodwill credit is never paid out, and money reserved by in-flight
   requests is never paid out.
4. **Same admission gate as a reservation.** The wallet debit is one conditional update, so a refund cannot
   race in-flight requests:

   ```sql
   -- Illustrative.
   UPDATE wallets
      SET balance_micros = balance_micros - :amount
    WHERE id = :wallet_id
      AND status = 'active'
      AND balance_micros - reserved_micros - non_refundable_micros >= :amount;
   -- zero rows → the refund is not admitted
   ```

5. **Approval.** A refund is an approval request of kind `refund`; the posting references it.
6. **Two postings.** Approval posts `refund` (wallet → `refund_payable`). When the money has actually left,
   `refund_payout` clears `refund_payable`. If the payout fails, a `reversal` returns the amount to the
   wallet. The same transaction decreases the intent's `refunded_micros` by the reversed amount and sets the
   refund row to `failed`, so the payment's refundable remainder is restored. A refund row moves through
   `requested`, `approved`, `processing`, and `succeeded`, `failed` or `rejected`.

Until a gateway exists, refunds are paid out manually by finance staff and recorded with the bank or MFS
reference of the outgoing transfer. Refund amounts should be amounts that can actually be paid (whole minor
units); any smaller remainder stays in the wallet.

### 11.5 Chargebacks

A chargeback is a payment that the payment provider takes back after it was credited. It becomes relevant
with gateway payments; whether and how the candidate gateways handle disputes is part of their evaluation.

- Posting: debit `customer_wallet`, credit `gateway_clearing`; the intent's `charged_back_micros` is
  increased.
- The money may already be spent, so the wallet may go negative; the wallet is frozen, so new requests are
  refused with 403 `wallet_inactive`.
- What cannot be recovered is written off against `chargeback_loss` through a `writeoff` approved under kind
  `wallet_adjustment`. A chargeback posting entered by staff uses the same kind, with the ledger type named
  in the payload.
- Refunds and chargebacks share one cap per intent (rule 2 of section 11.4), so a payment cannot be both
  refunded and charged back in full.

### 11.6 Tax

Whether VAT or any other tax applies to top-ups or to usage, at what point it arises, and what receipts or
invoices must look like are **open (OD-05)** and need an accountant's and a legal opinion. Nothing about
Bangladesh tax law is asserted in this document.

The design keeps the question open without blocking it:

- `payment_intents` separates what the payer pays (`charged_micros`), what the wallet receives
  (`credit_micros`) and tax (`tax_micros`, zero by default).
- The `tax_payable` account exists and is used only if OD-05 says so.
- With tax at zero, the top-up posting has two lines and `charged_micros` equals `credit_micros`.

These hooks express tax collected **at top-up**. If the opinion is that tax arises at consumption, per
request, the usage record and the capture posting need an additional tax component; that is a schema change to
make before launch, not after balances exist.

---

## 12. Idempotency map

Every operation that moves money, or that could be repeated by a retry, has one named idempotency anchor and
one place where the database enforces it. Application-level checks may exist in addition, but the guarantee
never rests on them alone, and never on Valkey.

| Operation | Idempotency anchor | Where it is enforced | Effect of a repeat |
|---|---|---|---|
| Admit a request (reserve) | `request_id`, generated by Core for each incoming HTTP request | `inference_requests` primary key; `wallet_reservations.request_id` unique | Cannot happen twice for one `request_id`. A customer's retry is a new HTTP request with a new `request_id`. |
| Upstream call | `attempt_id` (UUIDv7), generated by Core and sent as `x-request-id`; never a customer-supplied value | Core makes exactly one upstream call per request in v1; in Bifrost the id is the primary key of the log row (BF-44, Verified (tag)) | Evidence for the call can be fetched by key; a customer cannot collide with it. |
| Settle a request (capture) | `request_id` | Reservation compare-and-set; `usage_records` primary key; ledger key `usage:<request_id>` | The second actor gets zero rows and does nothing. |
| Release or expire a hold | `request_id` | Reservation compare-and-set | No-op. |
| Late capture | `request_id` | Compare-and-set `expired → captured`; the same primary key and ledger key | No-op. |
| Shrink a hold on cancel | `request_id` | Conditional update on a reservation that is still `held`; the amount may only shrink | No-op. |
| Create a manual top-up claim | `Idempotency-Key` header; the transaction reference | `idempotency_keys`; partial unique index on `(provider, method, provider_reference)` over intents that are not `rejected`, `cancelled` or `expired`; `merchant_reference` unique | The original claim is returned; a second claim for the same transaction reference is refused while an earlier claim that is not rejected, cancelled or expired holds it. |
| Credit a top-up | Payment intent id | Conditional status change on the locked intent row; ledger key `topup:<intent_id>` | One credit, whoever triggers it (staff approval, webhook, poller). |
| Receive a payment webhook (later) | `(provider, dedupe_key)` | Unique constraint on `payment_events` | The duplicate event is discarded before processing. |
| Refund | Refund row; the intent's amount columns | Unique ledger key per refund; `refunded_micros + charged_back_micros <= credit_micros`; conditional wallet update | No second debit; no refund beyond what was paid. |
| Decide an approval request | Approval id | Conditional status change from `pending`; the resulting ledger key is derived from the approval id | A second decision is refused; the posting cannot repeat. |
| Create a price or FX version | Approval id | Unique index on the approval of a version; the exclusion constraint forbids overlapping ranges | A repeat cannot create a second version. |
| Other management and admin `POST` requests | `Idempotency-Key` header | `idempotency_keys`, primary key `(scope, key)` | See below. |
| Open a reconciliation item | Code, subject type, subject id and the database role that opened it | Partial unique index over open items | One open item for each finding; an automatic repeat adds nothing. |
| Outbox delivery | Event id | Delivery is at least once; consumers are idempotent by construction | Roll-ups are **recomputed** from the source rows for the affected bucket, never incremented; low-balance notices are de-duplicated by `low_balance_last_sent_at`. |
| Inference `Idempotency-Key` | — | **Not in v1** | v1 does not de-duplicate client retries of inference calls; documented to customers. |

**The `idempotency_keys` table.**

- The **scope** of a key is `principal : organization : HTTP method : route`. A key is unique only within its
  scope, so two tenants that happen to send the same key never see each other's result.
- A `request_hash` is stored with the key. The same key with a different request body is rejected instead of
  being answered with the earlier result.
- A row is `in_progress` with a `locked_until` while the first request runs, and `completed` afterwards. A
  duplicate that arrives while the first is still running is told to retry later rather than executed in
  parallel.
- The response body is stored for replay **only** for endpoints on an explicit allow-list of responses that
  contain no secret (top-up claim creation is a candidate; approval requests are on it since Phase 3). Endpoints whose
  response contains a secret (API key creation, API key rotation, TOTP enrolment, recovery-code generation, creation of
  a staff user, and later BYOK credential creation) never store the response: a replay returns 409 `idempotency_replay` with the resource id, and the
  caller revokes and recreates the secret if it was lost. Otherwise the replay store would keep plaintext API
  keys, TOTP secrets and recovery codes in the database.
- Keys expire (`expires_at`), 24 hours after the first use (working default, OD-14). The table and its rules are built
  since Phase 3.

The endpoint contracts are in [API_SPECIFICATION.md](./API_SPECIFICATION.md).

---

## 13. Concurrency design

### 13.1 The admission gate

The one statement in section 5.4 is the only place where the system decides whether money is available. It
relies on a standard PostgreSQL guarantee: an `UPDATE` takes a row lock; a concurrent `UPDATE` of the same row
waits until the first transaction commits or rolls back and then re-evaluates its `WHERE` clause against the
new row version. Two requests competing for the last available amount therefore cannot both succeed. No
explicit `SELECT … FOR UPDATE`, no optimistic version column and no retry loop is needed on the hot path.

Refunds and debit adjustments use the same conditional form on the same row, so every operation that reduces
what is available competes through one mechanism.

### 13.2 Lock order

Within any transaction, locks are taken in this order, always:

```
reservation row  →  wallet row  →  ledger rows  →  request row
```

- Settlement first wins the reservation (compare-and-set), then updates the wallet, then inserts the usage
  record and the ledger rows, then updates the `inference_requests` row, which is always touched last, and
  finally inserts the outbox event.
- The deferred-settlement claim updates only the request row, in its own short transaction that commits
  before anything else is locked, so no transaction holds a request-row lock while it waits for a
  reservation.
- The reserve transaction inserts the request and reservation rows (new rows, visible to nobody else yet) and
  then updates the wallet.
- A fixed order rules out deadlocks between settlement, the worker and the sweeper.

Proposed extension for payment and staff transactions (not yet fixed): approval request or payment intent
row → wallet row → ledger rows. Inference transactions never lock approval or intent rows, so the two orders
cannot form a cycle.

### 13.3 Transaction discipline

| Rule | Reason |
|---|---|
| A settlement touches the wallet row exactly once | One row lock per settlement, held for the shortest possible time |
| No network call inside a database transaction | Evidence is fetched and the charge is computed before the transaction begins; a slow gateway must never hold a wallet lock |
| Reserve and settle are separate short transactions | The wallet row is not locked while the provider is generating |
| Outbox rows are written inside the business transaction | An event exists if and only if the money movement committed |
| All deadlines use the database clock | Host clock skew cannot expire a hold early or select a different price version |
| Background jobs claim work with `FOR UPDATE SKIP LOCKED` | Several worker instances never process the same request, and never queue behind each other |
| The deferred-settlement claim is its own short transaction: advance `settle_after`, increment `settle_attempts`, commit | Evidence is then fetched with no transaction open, and the settle transaction runs afterwards; a claim never holds a lock across a gateway call |
| A live lease protects a request from the worker's lapsed-lease recovery and from the sweeper | A slow but healthy request is neither recovered from evidence nor swept; the lease is renewed by the process that owns it |

### 13.4 Hot wallets

Each billable request updates its wallet row twice (reserve, settle). For an organization with many
concurrent requests, that single row becomes a point of contention: the updates queue on its row lock.

- The `wallets` table uses a lowered fill factor so that these frequent updates can stay within the same
  page (heap-only tuple updates), which keeps them cheap.
- Hot-wallet contention is **measured** in the load test with one organization at the target concurrency on a
  single wallet. The target scale is an owner input (OD-15). Phase 2 has a measurement (T16 in section 13.5), not
  yet a load test at a target.
- If measurement shows a limit, the documented scale path, **not built in v1**, has two options. *Leased
  sub-balances*: an edge process leases a slice of the available balance and admits requests against that
  slice locally, returning what it does not use. *Micro-batched captures*: several captures on one wallet are
  combined into one wallet update and one ledger transaction. Both trade simplicity and immediacy for
  throughput, so neither is adopted without data showing that it is needed.

### 13.5 Tests required

The money core is accepted on tests, not on review alone. The property test of settlement interleavings is an
exit criterion of the money-core phase in [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md).

| # | Test | What it must show |
|---|---|---|
| T1 | Admission race | N concurrent reservations against a wallet that can afford k of them: exactly k are admitted; `reserved_micros` never exceeds the balance; invariant I3 holds. A frozen or closed wallet admits none; the admission statement answers 403 `wallet_inactive`, not 402, also when the balance is zero or negative (an early 402 from a cached entry is possible only within the 30-second cache bound after a freeze). |
| T2 | Settlement interleavings (property test) | For one request, every ordering and overlap of inline settle, in-process retry, deferred worker, sweeper and late evidence gives the same final wallet change, at most one usage record and at most one capture. Invariants I1 to I4 and I7 hold after every run. The request status follows only the transitions of section 6.3. |
| T3 | Release, then capture attempt | The capture is a no-op; nothing is debited. |
| T4 | Expiry, then late capture | The balance is reduced by the charge; `reserved_micros` is not reduced a second time. The request is `released` with outcome `abandoned` after the expiry and moves `released → settled` on the late capture; a request whose reservation is `released` never becomes `settled`. |
| T5 | Hold shrink racing settlement | The released amount plus the captured amount always equals the original hold; I3 holds. |
| T6 | Refund racing reservations | The sum of admitted holds and the refund never exceeds what was available; the refund never draws on non-refundable or reserved money. |
| T7 | Concurrent refunds on one intent | The total refunded never exceeds the intent's credit. |
| T8 | Top-up credit race | Approval retried, or (later) webhook, poller and staff retry at once: exactly one `topup` posting. |
| T9 | Duplicate transaction reference | Two claims with the same bank or MFS reference: at most one can be credited; after the first is rejected, a corrected claim with the same reference can be filed and credited once. |
| T10 | Crash injection | Killing the process between any two statements of reserve or settle leaves a state from which the worker (settlement from evidence) or the sweeper (expiry) recovers, with all invariants intact. After a crash, estimate-only evidence is never captured. |
| T11 | PostgreSQL outage at settlement | The request is recovered from evidence after the lease lapses; charged once. |
| T12 | Valkey loss or flush under load | No effect on balances, holds or the ledger. |
| T13 | Price or FX version change during a request | The request is settled on the versions pinned at reservation. |
| T14 | Arithmetic properties | The charge equals the exact decimal result rounded up; no floating point; the charge never decreases when a token count increases; the hold is at least the charge whenever actual tokens are within the estimate and the cap; `cost_plus` equals the provider cost times the factor. The worked examples of section 4 are fixed test vectors. |
| T15 | Clock skew | An application host clock that is wrong by minutes changes no expiry and no price selection. |
| T16 | Hot-wallet load | Latency and throughput of reserve and settle for one wallet at the target concurrency. |

**Status after Phase 4.** Paths are below `apps/core/internal`, except `tests/e2e`. The end-to-end tests use the pinned
gateway and a mock provider; no real provider has been called. The results of the last runs are in the
[Phase 4 report](./PHASE4_REPORT.md).

| # | State | Where, and what is not covered |
|---|---|---|
| T1 | Covered | `billing`: `TestAdmissionRace`. `inference`: `TestConcurrentAdmission`, `TestAdmissionDoesNotTrustTheEarlyLook`, `TestRefusedRequestsLeaveNoTrace`. The bounds of the auth cache are tested in `apikeys`: `TestAnEntryIsBelievedForThirtySeconds`, `TestARefusalOfTheAccountEndsSoon` |
| T2 | Covered | `settlement`: `TestEveryOrder` (every order of the steps of three cases), `TestRandomOrders` (random orders with fixed seeds), `TestRealConcurrency` (two workers at once, with breaking connections) |
| T3 | Covered | `billing`: `TestReleaseThenCapture` |
| T4 | Covered | `billing`: `TestExpiryThenLateCapture`. `settlement`: `TestLateEvidence` |
| T5 | Open | Nothing shrinks a hold yet. Only the trigger is tested: a hold cannot grow |
| T6 to T9 | Open | Refunds and top-ups do not exist |
| T10 | Covered | `settlement`: `TestCrashAtEveryStatement`, `TestCrashDuringReservation`. `tests/e2e`: `TestFaults` kills the processes at chosen steps |
| T11 | Covered | `settlement`: `TestDatabaseOutageAtSettlement`. `inference`: `TestDatabaseFailureAtSettlement`. `tests/e2e`: `TestFaults` |
| T12 | In part | `inference`: `TestRequestsWithoutValkey`. `tests/e2e`: `TestWithoutValkey` stops Valkey, refuses a frozen wallet at the next request, sends 40 requests at once that the wallet cannot all cover, and then checks the balance, the holds and reconciliation. No test stops or empties Valkey while many requests are running |
| T13 | Covered | `settlement`: `TestPriceChangeDuringTheRequest`. `tests/e2e`: `TestPricesChangeDuringAStream`. `inference`: `TestARateGetsTooOldWhileARequestRuns` |
| T14 | In part | `pricing`: `TestCharge`, `TestChargeIsTheExactAmountRoundedUp`, `TestQuote`, `TestTheChargeIsNeverAboveTheHold`. No test of its own shows that the charge never falls when a count rises |
| T15 | Covered | `billing`: `TestNoHostTimeReachesTheDatabase`. `settlement`: `TestHostClockIsYearsOff`. Ids still carry the time of the host (section 8, known limit 5) |
| T16 | Measured, no pass mark | `billing`: `TestMeasureHotWallet`, run by `make measure-wallet`. It needs a target (OD-15). The numbers are in the [Phase 2 report](./PHASE2_REPORT.md#5-one-busy-wallet-t16) |

---

## 14. Reconciliation

Controls prevent errors; reconciliation proves that none slipped through. Each level compares two things that
should agree and turns every disagreement into a tracked item.

### 14.1 Invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | Per ledger transaction and currency, the sum of debits equals the sum of credits | Deferred constraint trigger; entries only together with their header | R1 |
| I2 | `wallets.balance_micros` equals the net of all ledger entries on the wallet's `customer_wallet` account | Same-transaction update | R1: incrementally from the last checkpoint, fully in the daily job; the sum of the entries and the chain of the balance-after values |
| I3 | `wallets.reserved_micros` equals the sum of `amount_micros` of the wallet's `held` reservations | Same-transaction update behind the reservation gate | R1 |
| I4 | Every request in status `settled` has exactly one usage record; a `released` request has none, or a zero-charge one | Settle transaction; primary key | R2 |
| I5 | No reservation stays `held` past `expires_at` plus the sweeper interval without a live lease | Lease renewal by the serving process; the worker settles lapsed-lease holds from evidence and the sweeper expires what is left | R2 |
| I6 | Every payment intent that is verified and `succeeded` has exactly one `topup` ledger transaction, and every `topup` references exactly one such intent | Credit transaction; ledger key | R5 (see the note in section 14.2) |
| I7 | Every usage record with a charge greater than zero has exactly one `usage_capture` ledger transaction of the same amount, and vice versa | Settle transaction; ledger key | R1 |
| I8 | `non_refundable_micros` is never negative; refunds never exceed the refundable balance | Check constraint; conditional update | R1 checks that it is not negative; the refund limits come with refunds |
| I9 | Every ledger transaction of type `adjustment`, `goodwill_credit`, `refund`, `writeoff`, `reversal` or `chargeback`, and every staff-entered `topup`, references an approved approval request. Customer-claim top-ups are covered by I6. | Posting code; approval reference; a constraint trigger that checks at commit that a named approval is approved and of the right kind | R1. For a `topup` it checks those that name an approval or were created by staff |

### 14.2 Reconciliation levels

| Level | What is compared | Source of the other side | Frequency | A mismatch produces | Arrives in |
|---|---|---|---|---|---|
| **R1** Ledger integrity | The ledger against itself and against wallets: I1, I2, I3, I7, I8, I9 | Core database only | Continuous (incremental) and a full daily run | A `critical` reconciliation item and an alert. A broken ledger invariant is treated as an incident. | Phase 2 |
| **R2** Request settlement completeness | Requests against usage records and reservations: I4, I5. Finds requests that were dispatched and never closed, and closed holds that disagree with their request. | Core database only | Continuous (incremental), and a full daily run | A `critical` item per stuck or inconsistent request and an alert; the worker retries settlement on its own | Phase 2 |
| **R3** Core usage versus gateway evidence | Per request: tokens, the provider and model that served, and Bifrost's logged cost as a cross-check against Core's provider cost | Bifrost logs, pulled **in bulk by time window** through the gateway port (`ListEvidence(window)`); a snapshot of the evidence is stored with the item | Periodic, per time window, within Bifrost's log retention | An item when tokens or the served route differ. **Missing evidence means "unverified", not "error".** A window in which Bifrost's dropped-log counter rose is marked `evidence_incomplete`. | Phase 6 |
| **R3b** Gateway evidence without a Core request | Bifrost log rows that match no Core request, using the opaque request id that Core attaches as log metadata to the upstream call of every customer request (platform-initiated calls carry `x-bf-lh-purpose` instead) | Bifrost logs, same windows | With R3 | An item: traffic that reached the gateway without passing through Core (for example a leaked gateway credential), or a Core request row that was lost. Rows carrying `x-bf-lh-purpose` (`probe`, `canary` or `drift-check`; section 15.2) are excluded from R3b and their cost is summed per provider as platform expense. | Phase 6, delivered together with R3 |
| **R4** Provider cost versus provider invoices | The sum of recorded provider cost (charged and absorbed) per provider, and per model and day where the provider's export allows, against the provider's invoice or usage export | Provider invoices or usage exports, **imported manually at first** | Per invoice period | An item per difference above tolerance. This is the only level that can detect a wrong provider price version, a mis-normalised token count or upstream calls that Core never priced. | Phase 9 (the hardening phase of v1) |
| **R5** Payments versus settlement reports | Payment intents and `gateway_clearing` against the gateway's settlement reports and the bank statement; I6 | Gateway settlement reports; bank statements | Per settlement | An item per unmatched payment, fee difference or missing credit; the `payout` posting when matched | With Phase 7 (payment gateway) |
| **R6** Margin | Requests or days where the customer charge, converted at the FX **mid** rate, is below total COGS (`provider_cost_usd + coalesce(absorbed_cost_usd, 0)`, section 15.2) | Core database only | Daily; per request for outliers | A `warning` or `critical` item and an alert: a wrong price, a wrong FX rate, a stale provider price or an estimator problem | Phase 6 |

R1 and R2 are built (Phase 2; section 14.3); R3 (with R3b) and R6 in Phase 6; R4 in Phase 9, the hardening phase of v1; R5
with Phase 7 (payment gateway), an increment that may come before or after the v1 launch gate. Phase ordering
is in [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md).

Note on manual top-ups: the external comparison of R5 needs settlement reports that only exist with a
gateway. The internal half of invariant I6 (each succeeded manual intent has exactly one `topup` posting, and
the reverse) needs only Core's own data. Recommended: run that check together with R1 from the moment manual
top-ups exist, and have finance match `gateway_clearing` (`manual`) against the bank statement as part of the
daily review, until R5 automates it.

### 14.3 Runs, items and corrections

- Each execution is a row in `reconciliation_runs` with its kind (`ledger_integrity`, `request_settlement`,
  `gateway_evidence`, `margin`, `provider_invoice`, `payments`), its time window, its status and a summary.
- Each finding is a row in `reconciliation_items` with the expected and observed values, the difference in
  micros where it applies, a severity (`info`, `warning`, `critical`) and a status (`open`, `resolved`,
  `ignored`).
- **Corrections are made only through new ledger transactions**, never by editing rows: an approved
  `adjustment` or `reversal`, linked from the item (`resolution_ledger_transaction_id`).
- Staff with the owner or finance role work the items; other roles can read them. The functions for that come in
  Phase 6. Today Core can only add and read items.

**Phase 2** runs R1 and R2 in the worker process. Every 5 minutes (configuration, a working value; first after one
interval) an incremental run looks at the ids since the last successful run, reaching back 10 minutes further. The
first run and one every 24 hours is a full run over the whole database. Each run reads one snapshot in a read-only
transaction and stores its items afterwards. A failed run leaves no gap: the next one starts where the last successful run
ended.

| Level | Item code | Finding |
|---|---|---|
| R1 | `ledger_unbalanced` | I1: debits and credits differ, or a transaction has no entries |
| R1 | `wallet_balance_mismatch` | I2: the balance differs from the sum of the entries, or the chain of balance-after values is broken |
| R1 | `wallet_reserved_mismatch` | I3 |
| R1 | `usage_without_capture`, `capture_without_usage`, `capture_amount_mismatch` | I7 |
| R1 | `non_refundable_negative` | I8 |
| R1 | `posting_without_approval` | I9 |
| R1 | `checkpoint_mismatch` | The newest checkpoint of an account differs from the sum of its entries (full run only) |
| R2 | `request_without_usage`, `unexpected_usage` | I4 |
| R2 | `hold_overdue` | I5, one sweeper interval and one minute after the later of expiry and lease end |
| R2 | `request_never_closed` | An open request whose hold is not `held` |
| R2 | `hold_request_mismatch` | A closed request whose hold is missing or ended another way, or was captured with another amount than the charge of the usage record |

All of them are `critical`. Settlement opens items of its own, in the transaction that they describe:

| Item code | Severity | Opened when |
|---|---|---|
| `hold_expired` | `warning` | The sweeper expired a hold |
| `late_capture` | `info` | A request was charged after its hold had expired |
| `released_after_platform_fault` | `warning` | The worker released a dispatched request without a charge |
| `usage_above_cap` | `critical` | The reported output is above the cap (section 6.7) |

- **One open item for each code and subject**, and since Phase 4 for each database role that opens it. A repeated run
  adds nothing. A finding whose item was resolved, but whose cause remains, opens a new item in the next run that
  looks at it.
- One check reports at most 1,000 findings in a run; the summary of the run names the checks that reached the limit.
- **Outbox.** Its consumer checks each closed request for `request_without_usage`, `unexpected_usage`,
  `hold_request_mismatch` and `usage_without_capture`. An event that fails comes back after 1 minute, then later each
  time, at most after 64 minutes. Done events are deleted after 7 days.
- **Dropped log rows.** The summary of an R2 run holds the dropped-log counter of the gateway. `evidence_incomplete` is set
  when the counter has risen, or has fallen because the gateway restarted; `evidence_unknown` when the gateway did not
  answer. A restart that leaves the counter at the same value is not seen.

**Alerts.** An alert is a structured log line and a counter in the metrics. Nothing evaluates or sends it yet; that
needs an operating environment.

| Metric | Values of `event` |
|---|---|
| `bdrouter_settlement_alerts_total` | `settlement_failed`, `evidence_unavailable`, `hold_expired`, `late_capture`, `uncharged_after_fault`, `usage_above_cap`, `overage`; since Phase 4 `route_stopped`, `route_not_disabled` |
| `bdrouter_reconciliation_alerts_total` | `item_opened` (once for each new item of a run or of the outbox check), `run_failed`, `outbox_stuck` (an event older than 15 minutes), `evidence_incomplete` |
| `bdrouter_inference_alerts_total` | The alerts of the serving process, among them `overage`, `usage_unknown`, `usage_invalid`, `usage_anomaly`, `output_above_cap`, `outcome_unknown`, `lease_lost`, `settlement_failed` and `pricing_unavailable` (since Phase 4 the log line says whether a version is missing or the rate is too old); since Phase 4 also `route_stopped`, `route_not_disabled` |
| `bdrouter_pricing_alerts_total` (Phase 4) | `below_cost`, `plan_withdrawn` (section 3.6) |
| `bdrouter_settings_alerts_total` (Phase 4) | `money_guard_changed`, `drain_on`, `drain_off` |
| `bdrouter_gateway_alerts_total` (Phase 4) | The alerts of the worker about the gateway. Those about money: `provider_spend_rate`, `platform_call_unpriced`, `spend_evidence_unavailable` (section 15.4), `route_stopped`, `route_not_disabled` |

Gauges show the backlog: `bdrouter_settlement_queue_depth` and `bdrouter_settlement_oldest_seconds` for each queue,
`bdrouter_reconciliation_open_items` for each severity, `bdrouter_outbox_pending` and
`bdrouter_outbox_oldest_seconds`. `bdrouter_provider_spend_usd` shows the parts of the spend alarm for each provider.

### 14.4 What reconciliation can and cannot show

| Limitation | Consequence |
|---|---|
| R3 is not independent of Core's own usage: the inline usage and the log row come from the same Bifrost parse of the same provider response. | R3 catches lost, duplicated or mis-attributed requests and transport errors. It cannot catch a systematic mis-normalisation of a provider's token counts. Only R4 can. |
| Bifrost's logged cost is computed from the vendor's price sheet, not from BDRouter's price book. | It is a plausibility cross-check with a tolerance, never an authority. A difference prompts a look at Core's provider price version. |
| Gateway evidence is lossy: log writes are asynchronous and droppable, and rows expire by retention (BF-45 and BF-67; labels in section 6.6). | Missing evidence is recorded as unverified. The dropped-log counter bounds how much is missing per window, except across a restart: it then starts at zero, and rows lost by a killed process are not counted (CT-13, CT-25). A window that contains a restart is therefore `evidence_incomplete` too. Phase 2 marks it only when the counter has fallen (section 14.3). R3 windows must run within the configured log retention. |
| Retries inside Bifrost are visible only in its logs (BF-47; the default of zero retries is Verified (tag), the remaining retry behaviour Verified (main)). | The provider cost of failed attempts appears in R3 as extra evidence and in R4 as a difference, not on the customer's usage record. |
| R1, R2 and R6 compare Core with itself. | They prove internal consistency, not that the inputs (prices, FX, token counts) were right. That is why price and FX changes are controlled at the source (section 3.6). |

The worker reads evidence through Bifrost's management API with a session it logs in to once and reuses (the
session login route is BF-69, Verified (tag)); how that credential is protected is described in
[ARCHITECTURE.md](./ARCHITECTURE.md) and [SECURITY.md](./SECURITY.md). Core never reads Bifrost's database
directly.

---

## 15. Provider cost and margin

BDRouter buys tokens from providers in USD and sells them to customers in BDT. The margin between the two is
the business, so the cost side is recorded with the same care as the charge.

### 15.1 Recording COGS

- Every usage record stores `provider_cost_usd`, computed by Core from the usage and the pinned
  `provider_price_versions` row with the formula of section 4.2. It is never taken from Bifrost's logged cost
  and never from a provider-reported `usage.cost`. On a zero-charge record it is 0 and the cost is carried
  by `absorbed_cost_usd` (section 15.2).
- The provider price version id is stored on the usage record, so the cost of any past request can be
  explained even after the provider has changed its prices.
- A provider price change is a **new version** with its own effective date. Existing versions are never
  edited, so historical cost and margin do not move retroactively.
- The roll-up tables carry `provider_cost_usd`, `absorbed_cost_usd` and `charge_micros` per organization,
  key, model, provider, billing mode and endpoint, which gives margin by any of these dimensions without
  touching the per-request tables.

### 15.2 Absorbed cost

Some provider cost is borne by BDRouter without a matching customer charge. It is not hidden inside the
margin; it is recorded explicitly as `usage_records.absorbed_cost_usd`: the provider cost that Core knows, or
estimates from evidence, to have been incurred for a request that was not charged for it.

| Case | Why it is absorbed | How it becomes visible |
|---|---|---|
| Stream truncated by the provider | The customer is not charged in v1 (section 8) | A zero-charge usage record with `absorbed_cost_usd` |
| Core crash, Core backstop or idle timeout, shutdown of Core or lost answer, without provider-reported evidence (no evidence, or evidence that carries only an estimate) | Platform-side event; an estimate is never charged here (section 7.1) | Reconciliation item; `absorbed_cost_usd` where evidence gives a figure |
| Bifrost-side timeout on a non-streaming request | Bifrost records no usage for it, so nothing can be charged | No usage record and no evidence figure; visible only in R4 |
| Platform or provider fault where only an estimate exists | Estimates are never charged for faults (section 7.1) | Zero-charge usage record with `absorbed_cost_usd` |
| Failed attempts retried inside Bifrost | The customer pays for the serving attempt only | Not known per request at settlement time; visible in R3 evidence and in R4 |
| Hold expired with no evidence | Nobody knows what the provider billed | Reconciliation item; R4 |
| Estimated charge below the provider's real bill (cancel policy) | Estimate blind spots | R4 |
| Probes, canaries and drift checks | Platform-initiated calls through the gateway with no customer, and therefore no request row and no usage record. Where such a call reaches a real provider, its cost is a platform expense. | Each call carries the log-metadata header `x-bf-lh-purpose` with the value `probe`, `canary` or `drift-check` (BF-55, Verified (main; identifier present at tag); its presence in the log row was observed by CT-22). The canary never reaches a provider and costs nothing (Q15). Probes and drift checks exist since Phase 4: a short request with an output cap of 16, at most 60 probes an hour, and a check of every active route every 15 minutes (working defaults). R3b excludes these rows; their evidence is summed per provider as platform expense, included in the spend-rate alarm (section 15.4) and expected in R4 |

The two cost columns of a usage record are disjoint. `provider_cost_usd` is the provider cost of the usage
that was charged to the customer; `absorbed_cost_usd` is provider cost known or evidenced for the request and
not charged. Total COGS of a request = `provider_cost_usd + coalesce(absorbed_cost_usd, 0)`. On a zero-charge
row `provider_cost_usd` is 0 and the whole cost is in `absorbed_cost_usd`.

Absorbed cost is a first-class measure: it is summed in the roll-ups, reported per model and provider, and a
rising trend for one model is a reason to change its disconnect policy, its retry setting or its listing.

### 15.3 Margin monitoring

```
cogs_usd   (per request) = provider_cost_usd + coalesce(absorbed_cost_usd, 0)
margin_usd (per request) = charge_micros / 1,000,000 / mid_rate  −  cogs_usd
```

The charge is converted back at the **mid** rate of the pinned FX version, not at the customer rate, so the
result is the full margin, of which the FX spread is one part and the price mark-up the other (example B in
section 4.4 shows the split). R6 flags:

- any request whose margin is negative,
- any model or day whose aggregate margin is negative or below a configured threshold.

Margin always uses total COGS, the sum of the two disjoint cost columns (section 15.2); there is no margin
figure that leaves absorbed cost out.

A negative margin has few possible causes, each with its own remedy: a wrong or stale list price, a wrong or
stale provider price version, a wrong FX rate, a `cost_plus` mark-up that is too low, or absorbed cost that is
too high.

### 15.4 Provider spend-rate alarm

The primary guard against a runaway bill on the platform's provider keys is on the Core side: a per-provider
spend-rate alarm computed from total COGS per provider, `provider_cost_usd + coalesce(absorbed_cost_usd, 0)`
summed over `usage_records`, plus the cost of platform-initiated calls priced from their evidence (below),
which alerts when spend per unit of time exceeds a threshold. Bifrost's own provider-level budgets may be
configured as an additional net, but they are approximate (BF-32: floating-point USD, checked against
already-recorded usage, overshoot under concurrency — Verified (main; identifier present at tag)) and
ineffective for custom providers, which get no catalog pricing (BF-48 — Verified (main; identifier present at
tag)). They are never used for customer limits.

Probes, canaries and drift checks have no request row and no usage record (section 15.2), so the alarm would
not see them. Probe, canary and drift-check volume is therefore rate-limited by Core and included in the
alarm from evidence: Core finds their evidence rows by the `x-bf-lh-purpose` value and prices their tokens
with its own provider price versions, as it does for any request.

**Phase 4** built the alarm in the worker. Every minute it adds up, for each provider, the cost of the last hour from
three parts:

| Part | What it is |
|---|---|
| `recorded` | `provider_cost_usd` and `absorbed_cost_usd` of the usage records of the hour |
| `unsettled` | The worst case of the dispatched requests of the hour whose cost is not recorded, or is recorded only by Core's own estimate that nobody was charged: requests in settlement, requests whose process has died, and requests that ended with a timeout or that the worker released without usage. What was absorbed is subtracted, because it is in `recorded`. The input is priced at the dearest of input, cached read and cached write, the output at the cap. When the provider reported more output than the cap, the usage that it reported is priced instead |
| `platform` | Probes and drift checks, from the evidence of the gateway, at the provider price of their time |

- **Level**: `provider_spend_alarm_usd_micros`, 20 USD for one provider in one hour (working default, awaiting the
  owner). Above it the alert `provider_spend_rate` comes at once and then every hour. **The alarm only alerts. It
  stops nothing**, and nothing sends the alert to a person yet (section 14.3).
- **How to read it.** A large `unsettled` part after timeouts or a crash of the gateway means that the cost is not
  known, not that it was billed. It leaves the sum one hour after the requests.
- **What it does not see.** Requests that still run under a live lease, attempts repeated inside the gateway, and
  calls that did not come through Core and so carry no purpose. Without the evidence of the gateway the first two
  parts are still judged, with the alert `spend_evidence_unavailable`. A platform call of a provider model without a
  price counts nothing and raises `platform_call_unpriced`.
- **Tests** in `apps/core/internal/gatewaywatch`: `TestTheSpendAlarm`,
  `TestChargedAndAbsorbedCostTogetherAreAboveTheLevel`, `TestCostThatWaitsForSettlement`,
  `TestReleasedRequestsStayInTheAlarm`, `TestTheWorstCaseOfTheAlarm` and `TestTheSpendAlarmWithoutTheGateway`. Budgets
  of the gateway are not configured.

### 15.5 Provider invoices (R4)

R4 is the only fully independent check of the cost side. The provider's invoice or usage export is imported
(manually at first) and compared with the sum of recorded provider cost and absorbed cost for the same
provider and period, per model and day where the export allows, with a tolerance. Differences beyond the
tolerance become reconciliation items. Typical findings: a provider price change that was not entered as a
new version, a billing dimension that the five-dimension price book does not cover, token counts that were
normalised wrongly, or upstream calls that were billed but never priced by Core.

### 15.6 Procurement and currency exposure

How provider accounts are funded in USD from Bangladesh, by which legal entity, and what each provider's
terms say about resale are owner decisions that need the bank's and legal advice (OD-13). Nothing is assumed
here. One structural point follows from the design itself and belongs in that discussion: customers hold
balances in BDT, and each request is converted at the FX version in force when it is made. An exchange-rate
movement between a customer's top-up and their usage is therefore reflected in the price of later requests,
while a movement between the usage and the date BDRouter pays the provider's USD invoice is borne by
BDRouter. The FX spread and the frequency of FX updates (OD-01) are the levers for that exposure.

---

## 16. BYOK billing

BYOK ("bring your own key") means a customer's own provider API key is used for their requests, so the
provider bills the customer directly. It is a **later phase**, and whether to offer it at all and with which
fee model is an owner decision (**OD-08**). The shape is agreed now so that v1 does not block it.

| Aspect | Design intent |
|---|---|
| How it runs | ADR-23 (BYOK as a direct key injected by Core through a separate Bifrost instance): Core decrypts the customer's key per request and passes it to a second Bifrost instance that holds no platform keys. Details and the key-handling controls are in [ARCHITECTURE.md](./ARCHITECTURE.md) and [SECURITY.md](./SECURITY.md). |
| What BDRouter charges | A platform fee according to a fee rule (`platform_fee_rules`, later). The token cost is between the customer and their provider. |
| Fee model | **Open (OD-08).** Possible shapes include a fee per request, a percentage of the list price of the usage, or a flat fee. None is chosen. |
| Records | `billing_mode = byok` on the request and the usage record. Tokens are recorded as for managed requests. BDRouter has no provider cost for the request. |
| Ledger | The fee is captured from the wallet to `revenue_byok_fee`, through the same reserve → dispatch → settle path; the hold covers the maximum fee. |
| Invalid customer credential | No fee. The customer receives 400 `byok_credential_error`. |
| No silent switch to managed keys | An organization's setting per provider is either `managed` or `byok`; there is no mixed mode and no fallback. A BYOK request can therefore never turn into a managed request at full list price. |
| Wrong key served | If the gateway reports that a request was not served with the customer's key, Core treats it as a gateway fault: not billed, alert raised. |

| Fact | What Bifrost does | Label |
|---|---|---|
| BF-56 | Direct keys per request exist behind a client setting that is off by default; they work for single-string API-key providers only and apply to the first provider only. | Verified (tag) |
| BF-68 | A request served by a direct key reports the key id `header-provided` in its routing information. A header value that starts with `sk-bf-` is never treated as a direct key. | Verified (tag) |

Open points for the BYOK design, to be settled with OD-08: the fee for cancelled or zero-usage requests, the
list price to use for a percentage fee on a model that has no managed route, and whether BYOK usage counts
toward the same rate limits. Contract test CT-16 covers the gateway side.

---

## 17. Financial risk register

"Residual risk" is what remains after the preventive control and the detection are both in place.

| # | Risk | Preventive control | Detection | Residual risk |
|---|---|---|---|---|
| F1 | **Double spend on reservation**: concurrent requests admitted against the same money | Single conditional `UPDATE` as the only admission gate; no read-then-write; not dependent on Valkey | R1 (I3); admission race test T1 | Low. Limited to a defect in that one statement, which is covered by tests. |
| F2 | **Double settlement**: a request charged twice, or released and then charged with a double decrement of the reserved amount | Reservation compare-and-set as the single gate; `usage_records` primary key; ledger key `usage:<request_id>` | R1 (I7); property test T2 | Low. Three independent barriers. |
| F3 | **Lost settlement**: a dispatched request is never closed (crash, database outage) | Lease, deferred worker, sweeper; outbox inside the transaction | R2 (I4, I5) | Low. A hold may stay in place until expiry, which temporarily reduces the customer's available balance. The worker and the sweeper are built (Phase 2); without a running worker process such a hold stays for good. |
| F4 | **Unbilled dispatch**: the provider billed, Core charged nothing (expiry without evidence, release on a fault) | Evidence lookup before release or expiry; late capture; drain policy | R3 and R3b items; R4 | Medium until R4 exists. Bounded by the output cap, and by the rate and concurrency limits of Phase 3 (working defaults). Under the working defaults usage that is lost after a platform fault is absorbed (section 8, known limits). |
| F5 | **Estimator shortfall**: real input tokens exceed the estimate, the charge exceeds the hold, the balance goes negative | Upper-bound estimate, with tool and schema text at one token per byte; worst-case rates; safety margin; block while available ≤ 0 | `overage_micros` metric and alert | Medium for Bangla and mixed-script prompts, for prompts of digits, punctuation, JSON or rare characters, and for images (one number per provider model, entered by staff), until the estimator is calibrated per model family (Q21). Loss per request is bounded by the context window. |
| F6 | **Missing or zero usage**: a successful response without usage is treated as free | `usage_reliability` gate before listing; "usage unknown" predicate; deferred settlement; flagged estimate | R3; delisting alert | Low to medium. CT-05 passed with the mock; what remains depends on per-provider verification (CT-17). |
| F7 | **Output cap not honoured**: the provider generates beyond the cap and the hold is exceeded | `cap_verified` before listing; all compat flags off; gateway fault if a cap parameter is reported dropped; never a cap below 16, which the gateway would raise without a report (CT-20, provisional, Q18) | R6; overage metric; alert `output_above_cap`. The first proof stops all routes of the provider model (Phase 4, section 6.7) | Low for verified models. Converters for providers outside the OpenAI wire format are unverified until CT-17 runs for each. |
| F8 | **Disconnect abuse**: a customer disconnects to avoid the charge while the provider still bills | Drain by default; non-streaming and pre-first-chunk always drained; cancel only per verified model, with estimates capped and flagged | Absorbed-cost trend; ratio of cancelled requests per organization (recommended metric) | Low under drain. Under cancel: the difference between estimate and provider bill. |
| F9 | **Forged or replayed payment callback** (later) | Status only from server-side `Query`; events stored and de-duplicated; browser return never credits | R5 | Low once implemented. Depends on the capabilities of the gateway chosen, which are not yet evaluated. |
| F10 | **Manual top-up fraud**: a false claim, or one bank or MFS transaction claimed twice or by another organization | Unique transaction reference; staff verification against the statement; rate-limited claims | Daily review; I6; matching `gateway_clearing` (`manual`) to the bank statement | Medium. Rests on the diligence of the reviewer; a statement can be misread. |
| F11 | **Insider adjustment**: staff create balance for themselves or others | Maker-checker with a database constraint; fixed roles; mandatory reasons; hash-chained audit log | R1 (I9); daily review of credit-creating postings | Medium in single-operator mode (cap and daily review only; to raise the cap or the guard-rail percentage takes two people since Phase 4, by a rule of Core; section 11.2); low with two or more staff. |
| F12 | **Wrong price or FX rate** (slipped decimal, wrong column) | Approval; guard rail on the size of a change and on a sale below cost (Phase 4, section 3.6); fail closed when no valid version exists | Alert `below_cost`; R6 (Phase 6) | Medium. A plausible but wrong value within the guard rail is found only by R6 or R4, after the fact, and neither is built. One person can move a `cost_plus` charge by up to 15.8 % within it. |
| F13 | **Stale FX rate** | `fx_max_age`, 168 hours (Phase 4, working default): requests are refused when the rate is too old | Alert `pricing_unavailable` when it has happened. An alert before the limit is recommended and not built | Low. The failure mode is an outage of inference, not a loss; someone must renew the rate. |
| F14 | **Rounding drift** | Decimal arithmetic; exactly one rounding per request, upward | `rounding` account stays at zero; test T14 | Negligible: under one micro per request, in the platform's favour. |
| F15 | **Provider price change not reflected** | Versioned provider prices with a `source`; a review routine for provider price announcements | R4; R6 | Medium until R4 exists. Margin erodes silently in between. |
| F16 | **Billing dimension not in the price book** (tiers, modalities, tools, service tiers) | Five fixed dimensions; request allow-list; models whose bill cannot be reproduced are not listed | R4 | Low to medium. A provider can introduce a new dimension for an already listed model. |
| F17 | **Refund or chargeback abuse**: goodwill credit turned into cash; refund racing usage; refund followed by a chargeback | Refundable rule; non-refundable balance consumed first; one cap per intent shared by refunds and chargebacks; wallet freeze | R5; negative-balance report | Low for refunds. Chargebacks are unknown until a gateway is evaluated. |
| F18 | **Negative balance not recovered** | Block new requests; alert; freeze on chargeback | Daily negative-balance report | Low per account (bounded by one request's overage or one payment). Higher if many accounts are created to exploit it; no free credit in v1 limits that. |
| F19 | **Retries inside Bifrost billed upstream** | `max_retries` kept at 1; absorbed cost recorded where known | R3; R4 | Low. Bounded by the configured retry count plus the number of platform keys Bifrost may rotate through (CT-12). |
| F20 | **Evidence loss**: Bifrost drops or expires log rows | Inline usage is the primary source; evidence is only the fallback | Dropped-log counter; windows marked `evidence_incomplete` | Medium for the deferred paths: zero usage and cancel fall back to flagged estimates; after a Core crash, a limit of Core or a lost answer the hold is released or expires, the cost is absorbed and a reconciliation item opened (section 8, known limits 1 and 3). |
| F21 | **Upstream-controlled cost figures** (`usage.cost`) influence the charge | Core never reads cost from a response; `ignore_provider_cost: true` for custom upstreams | R3 cross-check | Negligible for the charge. |
| F22 | **Vendor price or parameter sheet changes gateway behaviour** (the content of Bifrost's vendor-synchronised sheets drives its parameter handling and cancel billing: BF-72, Verified (main; identifier present at tag)) | Sheets pinned to BDRouter-held copies; updates gated by contract tests | Contract tests; R3 | Low. Pinning works (CT-01, pass). An address that somebody changes through the gateway's management API survives a restart (CT-21), so the drift check must compare it. |
| F23 | **Cache loss or corruption (Valkey)** affects money | Valkey holds no amounts and takes no money decisions | Test T12 | Negligible for money. Rate limiting degrades to a conservative in-process limiter. |
| F24 | **Clock skew** expires holds early or selects the wrong price version | Database clock for every deadline and effective date | Test T15 | Negligible for deadlines and prices. Ids carry the time of the host: a clock more than 10 minutes behind can cause false findings of R1 (section 8, known limit 5). |
| F25 | **Customer retries charged twice** (no inference idempotency in v1) | Documented to customers; Core never retries a dispatched request on its own | Support cases | Accepted in v1. Removed when inference `Idempotency-Key` is built. |
| F26 | **Hot-wallet contention** slows or fails settlement for a busy organization | Short transactions; one wallet update per settlement; lowered fill factor | Load test T16; settlement latency metric | Measured once on a development machine (T16), not at a target scale (OD-15). Scale path documented, not built. |
| F27 | **Traffic reaches the gateway without Core** (leaked gateway credential): provider cost with no customer | Gateway never exposed; credentials restricted ([SECURITY.md](./SECURITY.md)) | R3b (not built). The spend alarm of Phase 4 sees only calls of Core | Low. |
| F28 | **Tax treatment decided late** | Tax fields and account present from the start | — | Open (OD-05). Tax at consumption would need a schema change. |
| F29 | **Absurd usage**: a provider reports a count that is possible but wrong by orders of magnitude, and the wallet is charged for it | Impossible counts are never charged; output above the cap is parked instead of charged (working default, Q19); all routes of the provider model stop after an output above the cap (Phase 4); new requests are blocked while available ≤ 0 | Alerts `output_above_cap`, `route_stopped` and `overage`; R4 | Medium: a wrong input count is still charged in full. The charge can be corrected by an approved `adjustment`, but the customer is blocked until then. |
| F30 | **One bad answer stops the gateway**: a non-streamed answer with a negative token count ends the Bifrost process (CT-13), and every request in flight loses its answer while its provider may bill it | Core keeps the holds of requests whose outcome is unknown; the gateway is restarted. The plugin that fails is switched off in the gateway's template (working default, P1-05 in [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md) section 12.3) | Alert when the process ends; R3, R4 | Low while the plugin is off. After any other crash of the gateway, the cost of the interrupted requests is absorbed when no evidence was written. |
| F31 | **Balance changed outside the ledger**: somebody who has taken over `edge` or `api` writes `wallets.balance_micros` (section 9.5) | Parameterised SQL and the custody of the database password. The ledger itself accepts no credit from that role (migration `0017`) | R1 (I2). Since Phase 4 the worker has a database role of its own, so `edge` and `api` cannot write its runs, checkpoints or findings | Medium. The change can still be made, and requests can use the money until R1 finds it (SR-32 in [SECURITY.md](./SECURITY.md)). An attacker who has taken over the worker can still hide it. |

---

## 18. Open questions and owner decisions

### 18.1 Owner decisions that affect billing

[PRD.md](./PRD.md) is the home of the full list. None of these is resolved by this document; each row states
the recommendation and what depends on the decision. For OD-01, OD-02 and OD-03 the code follows the recommendation as
a working default.

| Id | Decision | Recommendation | What in this document depends on it |
|---|---|---|---|
| OD-01 | Wallet currency, and who sets the FX rate and spread | BDT wallets; list prices in USD; a staff-managed, approved FX version (mid rate plus spread). Needs finance and legal confirmation. | Sections 2.4, 3.5, 3.6, 15.6; every amount in micros; the guard rail and `fx_max_age` (Q20) |
| OD-02 | Disconnect policy: drain or cancel per model | Drain everywhere at launch; cancel only per model after verification | Section 7; customer terms must say that a stopped request is charged up to the cap |
| OD-03 | Charging policy table | The defaults in section 8 | Section 8, row by row; in particular truncated streams, timeouts with estimated usage, estimated charges, Q19, Q22 to Q24 and the known limits in section 8 |
| OD-04 | Payment gateway or gateways for BDT; merchant onboarding; minimum top-up amount | None; manual top-up first. Candidates are listed unevaluated in section 11.3. | Sections 11.3, 11.5; R5 |
| OD-05 | VAT or other tax treatment; invoice and receipt format | None; needs an accountant's and a legal opinion | Sections 9.2, 11.6; whether tax arises at top-up or at consumption decides whether the schema must change |
| OD-06 | Refund policy; promotional or sign-up credit; credit expiry | v1: no automatic credit, no expiry; staff-approved goodwill credit only; refunds limited by the refundable rule; a goodwill credit or credit-direction adjustment is non-refundable unless its approval payload explicitly marks it refundable | Sections 10.3, 11.4; a per-grant credit structure is needed before any campaign or expiry |
| OD-07 | Launch providers and models | — | The price book cannot be filled, and CT-17 cannot run, until these are known |
| OD-08 | Whether to offer BYOK, and its fee model | Later phase | Section 16 |
| OD-12 | Transactional email provider and sender domain | — | Low-balance notices (section 10.6) are sent through a mail port; no provider is assumed |
| OD-13 | Provider procurement: funding provider accounts in USD from Bangladesh; legal entity; provider terms on resale | Confirm with bank and legal advisers | Sections 15.5, 15.6; R4 |
| OD-14 | Data-retention periods | — | How long financial records, usage records and payment evidence are kept |
| OD-15 | Target scale | — | Hot-wallet load test (section 13.4) |
| OD-17 | Staffing for maker-checker | At least two staff with money roles as soon as possible; single-operator mode is a temporary exception | Section 11.2; risk F11 |

### 18.2 Open design points

Except where a row says "owner", these are not owner decisions. They are details this document deliberately
leaves open, or settles only as a recommendation, and that must be fixed in the schema or the API specification
before implementation. Points
Q1 to Q6, Q9, Q10, Q12, Q14 and Q15 have been settled and are listed in section 18.3; the numbers are kept so
that references to them stay valid.

| # | Open point | Recommendation |
|---|---|---|
| Q7 | The exact set of values for `termination_cause` | Built in Phase 2 (section 6.8), and fixed by a constraint of the database: `core_backstop_timeout`, `core_idle_timeout`, `core_shutdown`, `gateway_connection_lost`. The value is cleared when the request is closed inline after all. Still open: a value for a customer's disconnect, which is needed only with the `cancel` policy. |
| Q8 | Ledger idempotency key formats other than `usage:<request_id>` and `topup:<intent_id>` | Fix one format per ledger type in the schema document. Still open: the development seed writes `goodwill_credit:<approval_request_id>`, which does not fix the format. |
| Q11 | Handling of cached tokens reported for a model that has no cached prices, and of the uncached-input clamp firing | Record as a usage anomaly for R3; review the model's listing. Phase 1 raises an alert and charges cached tokens without a price as ordinary input (sections 4.1 and 4.2). To confirm: that this price is right for the customer, and whether such a model must be taken off the list at once. |
| Q13 | Frequencies of R2 and R3, and tolerances for R3, R4 and R6 | R2 runs every 5 minutes and in full once a day, as working values. Set the rest when volume data exists; R3 windows must stay within Bifrost's log retention. |
| Q16 | How a manual refund payout made before a gateway exists (`refund_payout`), and a system-caused `reversal` after a failed payout or a `chargeback` recorded by the system from a gateway dispute, are authorised | `payout` and `refund_payout` are bookkeeping of the gateway phase (R5) and their approval path is decided then. For the time before a gateway exists, recommended: finance staff record the payout against the approved refund with the bank or MFS reference of the outgoing transfer, and it appears in the daily review list. Invariant I9 lists `reversal` and `chargeback`, so such a system posting must either reference an approval or be excluded from I9 explicitly. Fix both before refunds are built. |
| Q17 | Whether a change of the guard-rail percentage or of `single_operator_daily_cap_micros` must itself go through approval, so that a single operator cannot widen a limit and then approve their own request (section 11.2) | Built in Phase 4 as a working default: to raise either of them takes two people. It is a rule of Core and not of the database. Open for the owner (OD-17): whether this is wanted, and whether raising `fx_max_age` or the level of the spend alarm needs two people as well. Tracked in [SECURITY.md](./SECURITY.md) section 20.2. |
| Q18 | **Owner:** what happens to an output cap below 16, which the gateway raises to 16 without a report (CT-20, section 5.2) | Raise it to 16 and show the effective cap in the response header, as Phase 1 does. The alternative, 400 for a value below 16, is stricter but refuses clients that send a very small value, for example as a test call. The same question is P1-01 in [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md) section 12.3. |
| Q19 | **Owner:** whether reported usage that contradicts the request is charged, in particular an output above the cap (section 6.7) | Do not capture it; park the request and raise an alert, so that staff decide. Phase 2 does this as a working default, and since Phase 4 all routes of the provider model stop as well (section 6.7); until staff functions exist, the hold ends uncharged by its expiry. Relates to OD-03. |
| Q20 | The value of `fx_max_age`, and the phase that enforces it (section 3.6) | Enforced since Phase 4 with 168 hours, a working default that awaits the owner. The value follows from how often the rate is renewed, so it belongs to OD-01. |
| Q21 | Calibration of the input estimate: `k_family`, the ASCII divisor, the overhead per text part and, since Phase 4, the numbers for tools, schemas and images (section 5.1) | Measure against a corpus and the first real provider (CT-17), then store the values per model family. Needed before a customer uses the platform. |
| Q22 | How a request with impossible counts is settled after it was parked (section 7.1). Its evidence row, if there is one, comes from the same answer and has the same counts. | Treat it as usage unknown: Core estimate, flagged and at most the hold, if the owner accepts that under OD-03; otherwise release and absorb the cost. Phase 2 follows the first as a working default. |
| Q23 | **Owner:** whether a broken stream is charged by one rule, inline and by the worker (section 8, known limit 2) | Free in both cases, because the customer received a partial answer through no fault of their own. Not built; to be decided with the row "Stream truncated by the provider" of OD-03 (P2-05 in the [Phase 2 report](./PHASE2_REPORT.md)). |
| Q24 | **Owner:** whether the sweeper leaves a success without usable usage to the worker for one more round, so that the estimate can still be charged (section 8, known limit 3) | Yes. Not built (P2-06 in the [Phase 2 report](./PHASE2_REPORT.md)). It matters only after an outage that lasts until the hold expires. |
| Q25 | Whether Core checks its host clock against the database, and refuses to start or raises an alert when they differ by minutes (section 8, known limit 5) | An alert, before a second host runs Core. Not built. |

### 18.3 Design points settled in this document

| # | Point | Decision |
|---|---|---|
| Q1 | Whether a credit-direction `adjustment` increases `non_refundable_micros` | Settled: a credit-direction adjustment or goodwill credit increases `non_refundable_micros` unless the approval payload explicitly marks it refundable (sections 9.3, 10.2). |
| Q2 | Which approval kind covers staff-initiated `writeoff` and `reversal` postings | Settled: staff-initiated `writeoff`, `reversal` and `chargeback` use approval kind `wallet_adjustment` with the ledger type named in the payload. |
| Q3 | How a manual claim is handled when the statement shows a different amount than claimed | Settled: the claim is rejected and the customer files a corrected claim. |
| Q4 | Whether a rejected manual claim keeps blocking its transaction reference | Settled: no; the uniqueness applies to intents that are not `rejected`, `cancelled` or `expired` (partial unique index). |
| Q5 | How the two-person rule applies to a customer-filed claim that one finance staff member verifies | Settled: one staff user with the finance capability decides; no `approval_requests` row; recorded on the intent (`reviewed_by_staff_id`, `reviewed_at`, `verified_amount_micros`, `verified_at`, `rejected_reason`) and in the audit log; shown in the daily review list; covered by I6, not I9. |
| Q6 | Which error a customer receives when the wallet is frozen rather than short of funds | Settled (section 5.6): HTTP 403, type `permission_error`, code `wallet_inactive`, not retryable; Core reads the wallet status after a zero-row admission to choose between 402 and 403. Wallet status takes precedence over the balance block evaluated at authentication: a frozen or closed wallet answers 403 there too, also when its balance is negative. |
| Q9 | Request status on expiry and late capture | Settled (section 6.3): an expired hold makes the request `released` with outcome `abandoned`; a late capture moves it `released → settled`, the only way out of `released`; `reserved → released` is allowed. Exercised by tests T2 and T4. |
| Q10 | Rounding of the stored USD reporting columns and of `fx_rates.rate` | Settled. `fx_rates.rate` is rounded half up to ten decimal places once, when the version is created (section 3.5); the three USD reporting columns are stored rounded half up to ten decimal places and never feed a charge (section 2.3). |
| Q12 | Whether a guard-rail breach on a price or FX change can ever be approved in single-operator mode | Settled (section 3.6): never; a change beyond the configured percentage needs a second, different staff user. Built in Phase 4. Who may change the percentage itself is the separate point Q17. |
| Q14 | Charging a Bifrost-ended stream timeout whose inline `billed_usage` is marked estimated | Settled: it is charged, flagged estimated, as the third case in which an estimate may be charged (section 7.1, rule 1). After a Core crash or a Core backstop timeout an estimate is never charged. The charging-policy row itself is confirmed by the owner under OD-03. |
| Q15 | The marker that identifies platform-initiated gateway calls in gateway evidence | Settled: the log-metadata header `x-bf-lh-purpose` with the value `probe`, `canary` or `drift-check` (section 15.2). These calls have no request row and no usage record. The value is present on the log row (observed: CT-22; BF-55, Verified (main; identifier present at tag)). Phase 1 chose the route of the per-profile canary: a chat request, sent with the profile key, for a model that the key does not allow. Only the refusal of that model counts as success. The request never reaches a provider and costs nothing. |
