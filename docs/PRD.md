# BDRouter — Product Requirements Document

| | |
|---|---|
| **Status** | Draft for owner review |
| **Phase** | Phases 1 to 4 are built and await the owner's review |
| **Date** | 2026-12-20; notes on Phases 1 to 3 added 2026-12-24, on Phase 4 2026-12-25 |
| **Related** | [ARCHITECTURE.md](./ARCHITECTURE.md) · [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md) · [API_SPECIFICATION.md](./API_SPECIFICATION.md) · [BILLING_DESIGN.md](./BILLING_DESIGN.md) · [SECURITY.md](./SECURITY.md) · [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md) |

## Purpose and scope

This document states what BDRouter is, who it is for, what the first release must do, what is deliberately
left for later, and which decisions only the owner can take. It is the home of the product scope, the
functional and non-functional requirements (each with a stable identifier), the key user journeys, and the
list of owner decisions (OD-01 to OD-17) that every other document refers to. It does not describe how the
system is built: the design lives in the six sibling documents linked above, and this document summarises
and links to them instead of repeating them.

BDRouter is at an early stage. Phase 0 produced documentation only. Phases 1 to 4 are built: the repository holds a
development environment, continuous-integration workflows, contract tests of the gateway and a backend that bills chat
requests, with and without streaming, against a mock provider, and settles them after crashes and outages too. Since
Phase 3 it has customer accounts, API keys, limits, staff accounts with approvals and an audit log, and a first staff
console. Since Phase 4 staff maintain the catalog, prices and exchange rates, probe routes and switch drain mode, and
the catalog can be read without signing in. The customer console is still a placeholder. The rules on who pays in
which case (OD-02, OD-03) and every number of Phases 3 and 4 are working defaults. The only provider and model are
those of the development seed on the mock provider. Nothing is deployed, so no customer can use it, and the owner has
not reviewed the four phases yet; the state is in [PHASE4_REPORT.md](./PHASE4_REPORT.md). There is no licence file, no
production server, no domain, no hosting environment, no payment gateway, no merchant account, no AI provider account
and no email provider. Nothing in this document assumes that any of them exists.

Conventions used throughout:

- **v1** means the first release offered to customers. In roadmap terms it is the scope delivered by Phases 1
  to 6 and hardened in Phase 9 (see [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md)). **Later** means a
  capability that is designed for but not part of v1; some Later items already have a roadmap phase (payment
  gateway in Phase 7, bring-your-own-key in Phase 8), the rest are unscheduled. These two phases depend on
  owner decisions (OD-04, OD-08) and may come before or after the v1 launch gate; Phase 9 can follow Phase 6
  directly. "v1" and "first release" mean the same thing in all seven documents.
- Identifiers: **FR-…** functional requirement, **NFR-…** non-functional requirement, **OD-…** owner
  decision, **ADR-…** architecture decision record (home: ARCHITECTURE.md), **BF-…** a fact about Bifrost
  established during the Phase 0 research (home: ARCHITECTURE.md), **CT-…** a Bifrost contract test (home:
  ARCHITECTURE.md), **R1…R6** reconciliation levels (home: BILLING_DESIGN.md) and **I1…I9** data invariants
  (home: DATABASE_SCHEMA.md).
- Every statement about what Bifrost does carries a verification label: *Verified (tag)* (read in the source
  of release tag `transports/v2.9.2`), *Verified (main; identifier present at tag)* (read on the main branch
  and spot-checked by identifier at the tag), *Verified (main)* (read on main only), *Docs-only*,
  *Unverified*, *Enterprise-only* or *Not supported*. "Verified" always means **read in source, not
  executed**: nothing was built or run in Phase 0. The contract tests turn a reading into a tested fact.
  Section 11 is the labelled summary of the gateway facts this document relies on. A sentence about how
  BDRouter configures or uses the gateway is a design decision, not a claim about gateway behaviour; where
  such a sentence rests on a gateway fact, the label is given inline or in section 11.
- Prices, exchange rates and volumes in examples are marked **ILLUSTRATIVE**. They are not real prices and
  not a real exchange rate.
- Hostnames are placeholders such as `{INFERENCE_BASE_URL}` and `{CONSOLE_BASE_URL}`. Key formats are shown
  with angle-bracket placeholders only.

## Table of contents

1. [Summary and vision](#1-summary-and-vision)
2. [Problem and opportunity](#2-problem-and-opportunity)
3. [Target users and personas](#3-target-users-and-personas)
4. [Product principles](#4-product-principles)
5. [Scope: v1, Later, Not offered](#5-scope-v1-later-not-offered)
6. [Functional requirements](#6-functional-requirements)
7. [Non-functional requirements](#7-non-functional-requirements)
8. [Key user journeys](#8-key-user-journeys)
9. [Success metrics](#9-success-metrics)
10. [Assumptions and constraints](#10-assumptions-and-constraints)
11. [Dependency on Bifrost OSS in product terms](#11-dependency-on-bifrost-oss-in-product-terms)
12. [Owner decisions OD-01 to OD-17](#12-owner-decisions-od-01-to-od-17)
13. [Out of scope](#13-out-of-scope)
14. [Glossary](#14-glossary)
15. [Open questions and owner decisions](#15-open-questions-and-owner-decisions)

---

## 1. Summary and vision

**BDRouter** is a unified AI model gateway and marketplace built by Route Technologies, aimed first at
Bangladesh. A customer signs up, tops up a prepaid wallet in Bangladeshi taka (BDT), creates an API key, and
calls many AI models from different providers through one OpenAI-compatible API. Every request is priced by
BDRouter, paid from the wallet, and shown to the customer with its token counts and its charge.

The vision is that a developer or a small team in Bangladesh can use leading AI models without a foreign
currency card, without one account per provider, and without surprises on the bill: one key, one wallet in
local currency, published prices, and a per-request usage record that the customer can check.

The product has three parts (ADR-01, the decision that the system has three components):

| Part | What it is | Who uses it |
|---|---|---|
| **BDRouter Core** | A Go service that owns all business logic: accounts, API keys, the model catalog, prices, the wallet and ledger, payments, usage records, and the public inference entry point. | Customer applications, the two web consoles |
| **Bifrost OSS** | An open-source AI gateway (Apache-2.0; *Verified (main; identifier present at tag)*) used as a private data plane behind Core: provider adapters, provider key selection, same-provider retries, streaming normalisation (each labelled in section 11). It is never exposed to customers. | BDRouter Core only |
| **Web frontends** | Two Vue 3 + TypeScript applications: the customer console with the public marketplace catalog, and a separate staff console. | Customers, BDRouter staff |

The technology stack is fixed by the owner: Go backend, Vue 3 + TypeScript frontend, PostgreSQL, Valkey,
Bifrost OSS as the AI gateway, and Docker.

The diagram shows the product context. It is a logical view; no hosting environment has been chosen
(owner decision OD-11).

```mermaid
flowchart LR
    app["Customer application"] -->|"OpenAI-compatible API, BDRouter key"| core["BDRouter Core"]
    cust["Customer in a browser"] --> web["Customer console and marketplace catalog"]
    web --> core
    staff["BDRouter staff"] --> adminui["Staff console, separate listener"]
    adminui --> core
    core -->|"private HTTP only"| gw["Bifrost OSS gateway"]
    gw --> prov["AI providers"]
    core --> pg[("PostgreSQL")]
    core --> vk[("Valkey")]
```

Three product-level consequences of the design are worth stating at the start, because they shape almost
every requirement below:

1. **BDRouter Core is the only financial source of truth** (ADR-05). The gateway's own cost figures and
   budget features are not used to bill customers.
2. **Every billable request follows reserve → dispatch → settle** (ADR-08). Before a request is sent to a
   provider, Core places a hold on the wallet that is large enough for the worst case; after the response, Core
   charges the actual usage and releases the rest.
3. **Core does not depend on the gateway's internals** (ADR-03 and ADR-04). Core talks to the stock,
   unmodified gateway image over private HTTP through one adapter, so the gateway can be upgraded or replaced
   without touching billing, identity or the catalog.

## 2. Problem and opportunity

Nothing in this section has been validated with customers or market data. The statements are **hypotheses**:
each needs evidence before it is used to justify spending. The right-hand column proposes how to test each one.

| # | Hypothesis | Why it matters to the product | How to validate (proposed) |
|---|---|---|---|
| H1 | Developers and small teams in Bangladesh find it difficult or inconvenient to pay AI providers directly in foreign currency. | It is the core reason for a prepaid BDT wallet. If it is false, the product competes on convenience only. | Interviews with target developers; a waiting list with a short survey. |
| H2 | These users would rather prepay in BDT through payment methods they already use than hold a foreign-currency card. | It decides the payment design and which payment methods must come first (OD-04). | Ask which methods they use today; observe which top-up method early users choose. |
| H3 | One OpenAI-compatible endpoint for many models lowers integration effort enough to influence the choice of supplier. | It justifies the compatibility principle and the catalog. | Measure time from sign-up to first successful request in the private beta. |
| H4 | Published prices and a per-request usage record increase trust and reduce billing disputes. | It justifies the transparency principle and the usage screens. | Count billing-related support contacts per active organization. |
| H5 | Customers accept a margin over provider prices (a markup, a currency conversion spread, or both) in exchange for local payment and one account. | It decides whether the business has a margin at all (OD-01, OD-07). | Price sensitivity questions before launch; retention and repeat top-ups after launch. |
| H6 | A manual top-up (bank or mobile financial service transfer, checked by staff) is acceptable to early customers while no payment gateway is integrated. | It allows a launch without a payment gateway (OD-04). | Private beta: top-up completion rate and time to credit. |
| H7 | BDRouter can lawfully buy provider capacity and resell access from Bangladesh, on terms that the launch providers allow. | Without this there is no managed-credits product (OD-13). | Legal, bank and provider-terms review. This is an owner task, not an engineering task. |
| H8 | Target customers accept that prompts are relayed to the selected provider, provided that BDRouter itself stores no prompt or response content. | It shapes the privacy position (OD-14). | Review with early customers; privacy policy feedback. |

Opportunity, stated conditionally: if H1, H2, H5 and H7 hold, there is room for a locally payable gateway whose
differentiators are billing accuracy, price transparency and local payment, not model quality (the models
are the providers'). If H7 does not hold for a provider, that provider cannot be offered on managed credits.

Known alternatives a customer has today, listed without any claim about their availability or popularity in
Bangladesh: paying each provider directly, using an international model aggregator, or running open models on
their own hardware. BDRouter does not need to beat these on features; it needs to be easier to pay for and
easier to trust for its target users. This positioning is itself a hypothesis.

## 3. Target users and personas

### 3.1 Customers

These personas are working assumptions, not research findings. None has been validated with customers in
Bangladesh; they are tested together with hypotheses H1 to H8 (section 2).

| Persona | Description | What they need from BDRouter | Release |
|---|---|---|---|
| **Individual developer** | One person building an application, a prototype or a study project. Owns one personal organization. Pays small amounts from personal funds. | Sign up quickly; top up a small amount in BDT; one key; clear per-request cost; a hard stop when the balance runs out instead of debt. | v1 |
| **Small team or startup** | A few developers with a product in production. In v1 they share one personal organization owned by one person (several API keys, one wallet). | Several keys with separate limits and model restrictions; usage broken down by key and model; low-balance warnings; predictable prices; reliable settlement of every request. | v1 (as a personal organization); team organizations with members and roles are Later |
| **Enterprise** | A larger organization with procurement, finance and security review. | Team organizations with roles, invoices that satisfy their finance team, negotiated prices, possibly their own provider keys, service commitments. | Later. Not a v1 target; several of their needs depend on open owner decisions (OD-05, OD-08, OD-14). |

Every billable object (wallet, API keys, usage, and later customer-supplied provider keys) belongs to an
**organization**, not to a user (ADR-28). v1 ships **personal organizations only**: one is created at
sign-up with the user as its single owner. The data model already contains a membership table so that team
organizations can be added later without migrating data.

### 3.2 BDRouter staff

Staff are a separate population from customers: separate accounts, a separate console on a separate
listener, mandatory two-factor authentication and a fixed set of roles (ADR-31, the decision that staff
identity is separate from customer identity). Staff cannot impersonate customers in v1.

| Staff role | Typical person | Main jobs in the product |
|---|---|---|
| **owner** | The business owner or a delegated administrator | Manages staff users and roles; changes system settings, including drain mode; can do everything the other roles can. |
| **finance** | Finance or operations | Verifies manual top-up claims against bank or mobile-financial-service statements; requests and approves adjustments, refunds, price and exchange-rate changes; works reconciliation items. |
| **support** | Customer support | Looks up organizations, wallets, requests and usage; suspends organizations and changes their limits; can request (not approve) staff-entered top-ups, adjustments and refunds. |
| **catalog** | Model catalog maintainer | Maintains providers, provider models, public models and routes; runs route probes; can request (not approve) price changes. |
| **readonly** | Observer, for example an accountant | Read access to settings, catalog, prices, wallets, usage, reconciliation and the audit log. No writes. |

The complete permission matrix is in [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md) and
[SECURITY.md](./SECURITY.md). Financially sensitive staff actions follow **maker-checker**: one staff member
requests, a different one approves. A team with a single operator needs a documented temporary exception
(owner decision OD-17).

## 4. Product principles

When requirements conflict, the principle higher in this list wins.

1. **Billing accuracy first.** A customer is charged exactly once for a request the platform dispatched
   correctly, from provider-reported or evidenced usage, and never for a platform fault. Money is stored as
   integers (micro-units of the wallet currency) and computed with exact decimal arithmetic. Holds, captures
   and releases are designed so that a crash, a retry or a race cannot charge twice or lose a charge silently.
   A feature that cannot be billed correctly is not shipped: a model is listed only when its usage reporting
   and its output cap have been verified.
2. **OpenAI compatibility for the inference API.** A customer who uses an OpenAI-compatible client library
   changes the base URL and the key, and supported requests work. Deviations are few, deliberate and
   documented (for example, an insufficient balance returns HTTP 402, not 429, so that client libraries do not
   retry in a loop).
3. **Prepaid wallet in BDT.** Customers pay first and spend down. There is no credit line and no post-paid
   invoice in v1. BDT as the wallet currency is the recommendation; the owner confirms it (OD-01).
4. **Transparency of prices and usage.** List prices are public. Every request has a usage record the
   customer can see: tokens by type, the charge, whether the charge is based on an estimate, and the request
   identifier to quote to support. The output cap that was applied is returned with every response.
5. **No content retention.** BDRouter does not persist prompt or response content; only metadata and token
   counts are stored (ADR-25). Content exists in memory for the duration of a request. Providers do receive
   the prompts, and the product says so.
6. **Core independent of the gateway.** Bifrost is a replaceable component behind one adapter. No product
   promise depends on a gateway feature that has not been verified, and no Enterprise-only gateway feature is
   assumed.
7. **Fail closed on money and on access.** If no valid price or exchange rate exists, or the balance cannot
   be reserved, the request is refused; it is never served "for free now, reconciled later".
8. **Small, verifiable steps.** v1 is deliberately narrow (see section 5). Capabilities are added when the
   previous ones are proven correct, not when they are merely built.

## 5. Scope: v1, Later, Not offered

### 5.1 The v1 cut decisions

These decisions keep the first release small enough to be made correct. Each is a deliberate cut, not an
oversight.

| Decision | What it means for the product | Reference |
|---|---|---|
| **Personal organizations only** | One owner per organization. No invitations, no members, no customer roles in v1. | ADR-28 |
| **No promotional or sign-up credit** | A new account starts with a zero balance. Staff can grant a goodwill credit to an existing customer through an approval; nothing is granted automatically. | OD-06 |
| **Manual top-up first** | The launch payment path is a top-up claim that finance staff verify. No payment gateway is chosen or assumed. | ADR-22, OD-04 |
| **Managed credits first, BYOK later** | In v1 every request uses BDRouter's own provider keys and is paid from the wallet. Bring-your-own-key is a later phase and an owner decision. | ADR-23, OD-08 |
| **One route per model** | Each public model maps to exactly one upstream provider model. | ADR-14 |
| **No fallbacks** | Core always names one explicit provider and model. There is no cross-provider fallback chain. A small number of same-provider retries inside the gateway stays enabled. | ADR-14 |
| **No semantic cache** | Responses are never served from a cache. Provider-side prompt caching is supported and priced through cached-token price dimensions. | ADR-24 |
| **Fixed staff roles** | Five roles with a fixed permission matrix; no configurable role editor. | ADR-31 |
| **No stateful provider objects** | No files, batches, stored responses, asynchronous jobs or realtime sessions. The gateway scopes such objects to the gateway credential that created them *(Verified (main))*, and BDRouter uses one shared credential profile for all customers, so the gateway would not isolate one BDRouter customer's objects from another's. | ADR-06 |

### 5.2 Scope table

| Area | v1 | Later | Not offered |
|---|---|---|---|
| **Inference endpoints** | `POST /v1/chat/completions` (streaming and non-streaming), `POST /v1/embeddings`, `GET /v1/models`, `GET /v1/models/{model...}` | `/v1/responses`, `/v1/completions`, images, audio, an Anthropic-compatible `/v1/messages`, an `Idempotency-Key` for inference calls | Files, batches, stored responses, realtime, asynchronous jobs, provider passthrough |
| **Request features** | Text chat; images only as `data:` URIs and only for models with vision; function tools (a forced tool choice is closed for now, see FR-INF-05); JSON output modes where the model supports them; one choice per request (`n` = 1); a hard output cap on every request | — | Content fetched from http(s) URLs in v1; more than one choice per request; non-function tools; provider service tiers |
| **Customer accounts** | Email and password, email verification (enforcement is a setting), optional TOTP with recovery codes, session management, personal organization; account deletion on request, carried out by staff (no self-service endpoint) | Team organizations, members, roles, invitations; SMS or phone sign-up only if the owner decides so (OD-12); self-service email change and self-service account deletion | — |
| **API keys** | Live keys only (there is no test key environment in v1): create, list, rename, rotate, revoke; optional per-key model allow-list, IP allow-list, expiry, request and token rate limits | Per-key spend limits | — |
| **Catalog and marketplace** | A public catalog of models with capabilities and list prices, operated by BDRouter only | Third-party provider listings, reviews, revenue share, if the owner wants a broader marketplace (OD-09) | — |
| **Routing** | One active route per model; explicit provider and model; same-provider retry in the gateway | Fallback chains written by Core and priced by the route that actually served; data-plane high availability | Customer-controlled gateway routing headers or fallback lists |
| **Pricing** | Versioned provider cost and list price in USD per 1,000,000 tokens; five price dimensions (input, output, cached read, cached write, per request); fixed or cost-plus list price; versioned USD→BDT exchange rate with spread | Tiered prices, per-organization discounts, BYOK platform fee rules | Models whose provider bills on a dimension v1 cannot price (the model is not listed) |
| **Wallet and ledger** | One prepaid wallet per organization; immutable double-entry ledger; holds; low-balance notice | Promotional credit with expiry, if decided (OD-06) | Credit lines, post-paid billing |
| **Payments** | Manual top-up claim (bank transfer or manual mobile-financial-service transfer) verified by staff; refunds and goodwill credits through approvals | A payment gateway adapter for the gateway the owner selects (Phase 7); chargeback handling; reconciliation against gateway settlement reports | Crediting a wallet from a browser redirect alone |
| **Key mode** | Managed credits | BYOK through a separate gateway instance (Phase 8), if the owner decides to offer it (OD-08) | A mixed mode in which a request tries the customer's key and then falls back to managed credits (the key mode is either managed or BYOK) |
| **Usage analytics** | Per-request records; hourly and daily rollups by key, model, provider and endpoint; rejection counts | — | Analytics over prompt or response content (none is stored) |
| **Staff administration** | Separate console and listener; fixed roles; mandatory TOTP; approvals; audit log; catalog, price and exchange-rate management; top-up review; reconciliation levels R1, R2, R3 (with R3b), R6 and, from Phase 9, R4 (provider invoices) | Reconciliation against payment gateway settlements (R5, with Phase 7) | Customer impersonation in v1 |
| **Caching** | Provider-side prompt caching, priced | Semantic caching | — |

The detailed parameter lists, error codes and endpoint tables are in
[API_SPECIFICATION.md](./API_SPECIFICATION.md). The phase plan is in
[DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md).

### 5.3 Roadmap phases referenced by the requirements

Phases are ordered by risk and dependency. There are no dates. Phases 1 to 4 are built and await the owner's review;
their state is in sections 4 and 5.1 to 5.3 of [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md).

| Phase | Name | What it delivers, in product terms |
|---|---|---|
| 0 | Repository analysis and architecture | The seven documents. Gate: owner review. |
| 1 | Foundation, verification and a walking skeleton | Repository scaffold, development environment, the Bifrost contract tests, and one non-streaming chat request through Core and the gateway to a mock provider with a reserve and a settle. Needs nothing from outside. |
| 2 | Money core hardening | The full wallet, ledger and reservation model; streaming; disconnect handling; deferred settlement; reconciliation R1 and R2. Milestone, not reached: first staging deployment, which needs the hosting decision (OD-11). |
| 3 | Identity and access | Customer accounts, sessions, optional TOTP, personal organizations, API keys, rate limits; staff users, fixed roles, audit log, approvals; minimal staff screens. |
| 4 | Catalog and pricing | Providers, provider models, models, routes with probe, price versions, exchange rates with guard rails, drift check, drain mode, provider spend alarm, public catalog API. |
| 5 | Top-ups, console, analytics | Manual top-up claims and review, the customer console, usage rollups, the embeddings endpoint, the staff-run account-deletion procedure. A private beta is possible here, given real provider accounts (OD-07, OD-13). |
| 6 | Reconciliation and admin console | Reconciliation R3 (with R3b) and R6, the reconciliation items workflow, refunds, goodwill credits, wallet adjustments, the full staff console. |
| 7 | Payment gateway | An adapter for the gateway the owner selects; webhooks; reconciliation R5. Blocked on OD-04 and its prerequisites. |
| 8 | BYOK | A second gateway instance, a credential vault, fee rules. |
| 9 | Hardening and launch readiness | Load test, reconciliation R4, security review, backup and restore drill, runbooks, a production deployment plan (target to be decided). |
| Later | Unscheduled | Responses API, Anthropic-compatible endpoint, images and audio, fallback chains, semantic caching, team organizations, per-key spend limits, inference idempotency, tiered prices and discounts, data-plane high availability, third-party provider listings, self-service email change and self-service account deletion. |

## 6. Functional requirements

### 6.0 How to read the requirement tables

Each requirement has a stable identifier that the other documents and future test plans can quote. The
**Release** column is `v1` or `Later`. The **Phase** column names the roadmap phase from section 5.3 that
first delivers the requirement; where a requirement appears in a minimal form earlier, both phases are
given. "Later, unscheduled" means that no phase has been assigned. The word "must" states a requirement
of the release named in the row.

Sections 6.1 to 6.13 cover the thirteen product areas. Section 6.14 adds the requirements of the inference
API surface itself, which the thirteen areas all rely on.

### 6.1 Customer authentication

Customers sign in to the console with an email address and a password. The console talks to the
**Management API** (`/api/v1`), which uses a session cookie and a CSRF header (ADR-27, the decision that the
product has three API surfaces with different contracts). Security detail is in
[SECURITY.md](./SECURITY.md); endpoints are in [API_SPECIFICATION.md](./API_SPECIFICATION.md).

| ID | Requirement | Release | Phase |
|---|---|---|---|
| FR-AUTH-01 | A person must be able to register with an email address and a password. Registration creates the user and a personal organization with that user as its single owner. | v1 | 3 |
| FR-AUTH-02 | The system must verify email addresses with a single-use, expiring token and must let the user request the message again. Whether verification is enforced before the account can be used is a system setting (`email_verification_required`). | v1 | 3 |
| FR-AUTH-03 | A user must be able to sign in and sign out. Passwords are stored only as argon2id hashes. Responses must not reveal whether an email address is registered, and sign-in and reset attempts must be throttled. | v1 | 3 |
| FR-AUTH-04 | Sessions must use opaque tokens that are stored hashed, delivered in HttpOnly, Secure, SameSite cookies, protected by a CSRF token header, and rotated on sign-in and on privilege change. | v1 | 3 |
| FR-AUTH-05 | A user must be able to list their active sessions and revoke any of them. | v1 | 3 |
| FR-AUTH-06 | A user must be able to reset a forgotten password through an emailed single-use token and to change the password while signed in. | v1 | 3 |
| FR-AUTH-07 | A user may enable a time-based one-time password (TOTP) as a second factor, receives recovery codes, completes a second step at sign-in when TOTP is enabled, and can disable TOTP. The second factor is optional for customers. | v1 | 3 |
| FR-AUTH-08 | A user must be able to view their own profile and view and edit their organization's profile (name, billing email, country) and notification settings. | v1 | 3 |
| FR-AUTH-09 | v1 must support personal organizations only. The membership model exists in the data model, but creating further organizations, managing members and sending invitations are not available. | v1 | 3 |
| FR-AUTH-10 | An organization has a status (active, suspended or closed) and a user has a status (active, suspended or deleted). A suspended organization's inference requests must be refused with HTTP 403 `account_suspended`. | v1 | 3 |
| FR-AUTH-11 | All customer email (verification, password reset, low-balance notice) must go through a mail port with a development adapter. No email provider or sender domain is chosen (OD-12). | v1 | 3, 5 (low-balance notice) |
| FR-AUTH-12 | Team organizations: creating organizations, members with the roles admin, developer, billing and viewer, and invitations. | Later | Later, unscheduled |
| FR-AUTH-13 | Sign-up or verification by SMS or phone number. Not in v1 unless the owner decides so (OD-12). | Later | Later, unscheduled |
| FR-AUTH-14 | v1 has no self-service endpoint for changing the email address or for deleting an account. Account deletion is a staff-run procedure, described in [SECURITY.md](./SECURITY.md) (section 12.6): pseudonymise the user, close the organization once its wallet is settled according to the refund policy (OD-06), and keep the financial records. The procedure must be available from Phase 5, before any private beta. Whether it is sufficient is part of the legal review (OD-14). | v1 | 5 |
| FR-AUTH-15 | Self-service email change (with re-verification) and self-service account deletion. | Later | Later, unscheduled |

### 6.2 API key management

An API key authenticates a customer application to the **Inference API**. A key belongs to an organization.

Key format, shown exactly once at creation (placeholders only, not a real key):

```text
bdr_live_<key_prefix>_<secret><checksum>
```

`<key_prefix>` is a 12-character public lookup identifier, `<secret>` is 256 random bits, and `<checksum>`
is 6 characters so that a malformed key is rejected before any lookup and so that secret scanners can match
the pattern.

| ID | Requirement | Release | Phase |
|---|---|---|---|
| FR-KEY-01 | An organization owner must be able to create an API key with a name. The full key is displayed once and can never be retrieved again. | v1 | 3 (a seeded key in Phase 1) |
| FR-KEY-02 | The system must store only a keyed hash of the secret (HMAC-SHA-256 with a versioned server-side pepper), the public prefix and the last four characters. | v1 | 3 |
| FR-KEY-03 | The owner must be able to list keys (name, prefix, last four characters, status, last used time, restrictions), rename a key, rotate a key and revoke a key. | v1 | 3 |
| FR-KEY-04 | A key may carry optional restrictions: scopes (`inference`, `models.read`), an allow-list of models, an allow-list of IP ranges, an expiry time, and per-key requests-per-minute and tokens-per-minute limits. | v1 | 3 |
| FR-KEY-05 | On every inference request the system must check the key's checksum, status, expiry, scope and IP allow-list and the organization's status, comparing secrets in constant time. A failure returns HTTP 401 `invalid_api_key` or HTTP 403. An organization with an active wallet whose available balance is zero or negative is refused by this same check with HTTP 402 `insufficient_balance`; the balance flag it uses is cached and can only refuse early, never admit (the atomic hold of FR-RES-02 stays the authority). | v1 | 3 |
| FR-KEY-06 | Revoking a key must take effect quickly: the authentication cache is invalidated on revocation and no cache entry lives longer than 30 seconds. | v1 | 3 |
| FR-KEY-07 | Rate and concurrency limits must be enforced per key (requests per minute), per organization (requests per minute, concurrent requests) and on estimated tokens per minute. A refusal returns HTTP 429 with `retry-after`; responses carry rate-limit headers. | v1 | 3 |
| FR-KEY-08 | Responses that contain a secret (API key creation, API key rotation, TOTP enrolment, recovery-code generation, creation of a staff user, and later BYOK credential creation) must never be stored for idempotent replay: a repeated call with the same `Idempotency-Key` returns HTTP 409 `idempotency_replay` with the identifier of the resource and without the secret. | v1 | 3 |
| FR-KEY-09 | A BDRouter key must never begin with `sk-bf-`, the prefix of the gateway's own virtual keys *(Verified (tag))*, so that it can never be mistaken for a gateway credential. | v1 | 3 |
| FR-KEY-10 | Per-key spend limits. | Later | Later, unscheduled |

### 6.3 Provider management

"Provider management" in BDRouter means maintaining **Core's catalog** of providers and of the upstream
models they offer. It does not mean editing the gateway from the staff console. Gateway configuration is
config-as-code (ADR-29): providers, BDRouter's own provider keys ("platform keys") and gateway credential
profiles are declared only in the gateway's configuration file with environment references, and Core never
changes the gateway at run time. A change to that file needs a gateway restart, which is done under a
drain mode. This restart is an accepted operational limit of v1.

**State after Phase 4:** FR-PROV-01, -02, -04 to -06 and -08 to -10 are built and tested against the mock provider on
the pinned gateway image. No real provider has been configured, and FR-PROV-07 is open.

| ID | Requirement | Release | Phase |
|---|---|---|---|
| FR-PROV-01 | Staff with the catalog or owner role must be able to create and edit providers in Core's catalog: slug, display name, the provider's name in the gateway, kind (built-in or custom), status (active or disabled) and whether BYOK is supported. | v1 | 4 |
| FR-PROV-02 | Staff must be able to create and edit provider models: upstream model identifier, modality (chat or embedding), context window, maximum output tokens, default output cap, capabilities (streaming, tools, vision, JSON mode, reasoning, prompt caching), usage reliability (verified or unverified), whether the output cap is verified, the disconnect policy (drain or cancel) and status. *Phase 4:* staff mark usage reliability and the output cap as verified in a request of its own, with a reason; a change of a value that the mark rests on takes it back. The disconnect policy is always drain and cannot be set, because cancel is not built. | v1 | 4 |
| FR-PROV-03 | Platform provider keys must exist only in the gateway's configuration as environment references. They must never be stored in Core's database, committed to the repository, or shown in any console. | v1 | 1 |
| FR-PROV-04 | A route to a provider model must not become active without a successful probe through the gateway. Staff must be able to trigger a probe and see its time, status and error. *Phase 4:* the database refuses to start a route without a passed probe. The migration of Phase 4 stops every route that was active before it, until it is probed. | v1 | 4 |
| FR-PROV-05 | A background drift check must verify that every active route stays routable and must alert staff when one does not. *Phase 4:* every 15 minutes (working default). A failed check raises an alert and does not stop the route, except when it shows that the output cap does not hold. Alerts are counters and log lines; nothing sends them yet. | v1 | 4 |
| FR-PROV-06 | Staff with the owner role must be able to switch on a drain mode: new inference requests receive HTTP 503 with `retry-after`, in-flight requests are allowed to finish, the operator restarts the gateway, probes pass, and drain ends. *Phase 4:* the staff console shows when no request runs any more and the gateway can be restarted. The restart itself is a manual step. | v1 | 4 |
| FR-PROV-07 | Before any model is made active, a real-provider smoke test for that model (contract test CT-17) must confirm usage reporting on streaming and non-streaming calls, cached-token and reasoning-token conventions, and that a small output cap is honoured. Its result sets the usage-reliability and cap-verified flags. This needs owner-provided provider accounts (OD-07, OD-13). | v1 | 5 |
| FR-PROV-08 | Staff must be able to see gateway health: the authenticated canary for each gateway credential profile, the drift check result and the gateway's dropped-log counter. | v1 | 4 |
| FR-PROV-09 | The system must raise an alarm when the spend rate at one provider, computed from Core's own usage records (provider cost plus absorbed cost) plus the cost of the platform's own probe, canary and drift-check calls, exceeds a configured level. This is the main guard against a runaway cost at a provider. *Phase 4:* 20 USD for one provider in one hour (working default, awaiting the owner). It also counts the worst case of requests whose cost is not known yet. The alarm only alerts; it stops nothing ([BILLING_DESIGN.md](./BILLING_DESIGN.md) section 15.4). | v1 | 4 |
| FR-PROV-10 | Disabling a provider or a provider model must stop its routes from serving; affected models answer HTTP 503 `model_unavailable`. | v1 | 4 |
| FR-PROV-11 | Data-plane high availability (more than one gateway instance, or another data plane). | Later | Later, unscheduled |

### 6.4 Model catalog (marketplace)

In v1 "marketplace" means **a public catalog of models with prices, operated by BDRouter only**. Whether it
should later include third-party provider listings, reviews or revenue share is an owner decision (OD-09).

A public model has a slug that customers use as the `model` value, for example `openai/gpt-4o` (an example
of the slug format, not a commitment to list that model; launch models are OD-07). The slug is BDRouter's
public identifier; it is mapped to an upstream provider model through a route.

**State after Phase 4:** FR-CAT-01 to -04 and -06 to -08 are built. The catalog pages of the customer console
(FR-CAT-05) come in Phase 5.

| ID | Requirement | Release | Phase |
|---|---|---|---|
| FR-CAT-01 | Staff must be able to create and edit public models: slug, display name, description, family, modality, status (draft, active, deprecated or disabled) and visibility (public or private). | v1 | 4 |
| FR-CAT-02 | Each model must have exactly one active route in v1, to one provider model through one gateway credential profile. | v1 | 4 |
| FR-CAT-03 | A model may be active only if its route is active and probed and its provider model has verified usage reliability and a verified output cap. *Phase 4:* the database enforces this. When an output cap turns out not to hold, all routes of the provider model stop, until a person verifies the cap again and the route passes a new probe. A route of a model with a list price also needs a list price that was approved for it (FR-PRICE-07). | v1 | 4 |
| FR-CAT-04 | The catalog must be readable without signing in and must be cacheable: list of models, one model by slug, list of providers. Each model shows its capabilities, context window and list prices. *Phase 4:* the public catalog is part of the Management API and lists active models only. A deprecated model leaves the list, but requests for it still work. | v1 | 4 |
| FR-CAT-05 | The customer web application must present the public catalog as marketplace pages: browse models, see capabilities and prices, and see the slug to use in the API. | v1 | 5 |
| FR-CAT-06 | The Inference API must list models (`GET /v1/models`) and return one model (`GET /v1/models/{model...}`) from Core's catalog, filtered to active models that the calling key may use. Slugs contain a slash, so the path accepts both a literal slash and `%2F`. | v1 | 4 |
| FR-CAT-07 | A request that uses a capability the model does not have (for example an image part sent to a model without vision) must be rejected with HTTP 400 before any money is reserved. | v1 | 4 |
| FR-CAT-08 | A model whose provider bills on a dimension that v1 cannot price (for example long-context tiers, audio or image tokens, server-side tools, service tiers) must either have that feature excluded by the request allow-list or not be listed. | v1 | 4 |
| FR-CAT-09 | Third-party provider listings, reviews and revenue share, if the owner chooses a broader marketplace (OD-09). | Later | Later, unscheduled |
| FR-CAT-10 | More than one route per model, with fallback chains written by Core and priced by the route that actually served. | Later | Later, unscheduled |

### 6.5 Pricing engine

Core prices every request itself (ADR-07): from the token counts of the request and Core's own decimal price
book. It never uses a cost figure computed by the gateway or reported by a provider. Formulas, rounding and
the worked example are in [BILLING_DESIGN.md](./BILLING_DESIGN.md).

**State after Phase 4:** FR-PRICE-01 to -09 are built. No real price and no real exchange rate has been entered.

| ID | Requirement | Release | Phase |
|---|---|---|---|
| FR-PRICE-01 | The system must keep two separate price books: **provider prices** (what BDRouter pays; cost of goods sold) per provider model, and **list prices** (what customers are charged before currency conversion) per public model. Both are in USD per 1,000,000 tokens, as exact decimals. | v1 | 4 (seeded prices in Phase 1) |
| FR-PRICE-02 | v1 price dimensions are exactly: input, output (which includes reasoning tokens), cached read, cached write and a per-request fee. | v1 | 4 |
| FR-PRICE-03 | A list price is either **fixed** (its own five price values) or **cost-plus** (provider cost multiplied by one plus a markup in basis points). | v1 | 4 |
| FR-PRICE-04 | Prices are immutable versions with an effective period. A change inserts a new version and closes the previous one; effective periods for the same model must not overlap; history is never edited. A planned version can be withdrawn before it begins. | v1 | 4 |
| FR-PRICE-05 | The system must keep a versioned, staff-managed exchange rate from USD to the wallet currency, made of a mid rate and a spread in basis points. The resulting rate is the one customers are charged at. Who sets the rate and the spread is an owner decision (OD-01). | v1 | 4 |
| FR-PRICE-06 | The price versions and the exchange rate that apply to a request are pinned when its hold is placed, and the request is settled with exactly those versions, even if a price changes while the request is running. | v1 | 2 |
| FR-PRICE-07 | Every price version and exchange-rate version requires an approved approval request. A change beyond the configured percentage (a system setting) can never be approved under the single-operator exception; it needs a second, different staff user. *Phase 4:* the percentage is 5 % (working default, awaiting the owner). A second person is also needed for a first version, a change of the pricing mode, an amount that appears, goes away or is zero, small steps that add up to more than the percentage, a change that replaces a planned version, and a list price or rate with which a model sells below cost. One person can withdraw a planned version (working default). The rules are in [BILLING_DESIGN.md](./BILLING_DESIGN.md) section 3.6. | v1 | 4 |
| FR-PRICE-08 | The system must fail closed: when no valid price version or exchange rate exists, or the exchange rate is older than a configured maximum age, inference requests are refused with HTTP 503 `pricing_unavailable`. *Phase 4:* the maximum age is 168 hours (working default, awaiting the owner). No alert comes before the limit is reached. | v1 | 4 |
| FR-PRICE-09 | All price arithmetic must use arbitrary-precision decimals, never binary floating point, with exactly one rounding per request: the customer charge is rounded up to the next micro-unit. | v1 | 1 |
| FR-PRICE-10 | The customer must be able to see, for each charged request, the list price and the exchange rate that were applied (proposed; the usage record stores the identifiers of both versions). | v1 | 5 |
| FR-PRICE-11 | Tiered prices, per-organization price overrides (discounts) and BYOK platform fee rules. | Later | Later, unscheduled (fee rules with Phase 8) |

### 6.6 Wallet and immutable ledger

Each organization has one prepaid **wallet** per currency. Amounts are integers in **micros** of the wallet
currency: with BDT as the wallet currency, 1 BDT = 1,000,000 micros (ADR-10, the decision that money is
integer micro-units). The wallet's history is an **immutable double-entry ledger**. The ledger is an
operational sub-ledger, not the company's statutory books; mapping it to the company's accounts is an
accountant's decision. The chart of accounts and every posting are in
[BILLING_DESIGN.md](./BILLING_DESIGN.md); tables are in [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md).

| ID | Requirement | Release | Phase |
|---|---|---|---|
| FR-WAL-01 | Each organization must have one wallet in the wallet currency with three amounts: the posted balance, the amount currently reserved by holds, and the non-refundable part of the balance. The **available** amount is balance minus reserved. | v1 | 2 (a minimal wallet in Phase 1) |
| FR-WAL-02 | Every change to a wallet balance must be a ledger transaction with balanced debit and credit entries (per transaction and currency, total debits equal total credits). | v1 | 2 (minimal in Phase 1) |
| FR-WAL-03 | The ledger must be append-only: entries can be neither updated nor deleted, which is enforced in the database and not only in application code. A correction is a new reversal or adjustment transaction that references the original. | v1 | 2 |
| FR-WAL-04 | Every ledger transaction must carry a unique idempotency key, so that the same business event cannot post twice. | v1 | 2 |
| FR-WAL-05 | A hold is not a ledger entry (ADR-09). Only captures, top-ups, refunds, credits and adjustments post to the ledger. | v1 | 2 |
| FR-WAL-06 | The balance may become negative only through a settlement overage, a late capture or a chargeback. While the available amount of an active wallet is zero or below, the organization's new inference requests are refused with HTTP 402 `insufficient_balance`; a frozen or closed wallet is answered as in FR-WAL-09. | v1 | 2 |
| FR-WAL-07 | The customer must be able to see the wallet's balance, reserved and available amounts, and a paginated list of wallet transactions. | v1 | 5 |
| FR-WAL-08 | A wallet has a low-balance threshold. When the available balance (balance minus holds) falls below it, the organization receives one low-balance notice (not one per request), if notices are enabled in its notification settings. | v1 | 5 |
| FR-WAL-09 | A wallet has a status (active, frozen or closed). Only an active wallet can place holds. A request against a frozen or closed wallet is refused before a hold is placed with HTTP 403 `wallet_inactive` (type `permission_error`, not retryable), distinct from HTTP 402 `insufficient_balance`. Wallet status takes precedence over the balance block of FR-KEY-05: a frozen or closed wallet is answered with HTTP 403 `wallet_inactive` whatever its balance, including when its available amount is zero or negative. | v1 | 2 |
| FR-WAL-10 | Staff must be able to post a manual adjustment or a goodwill credit to a wallet only through an approved approval request with a mandatory reason. A goodwill credit or a credit-direction adjustment increases the non-refundable part of the balance, which is consumed first by later usage, unless the approval explicitly marks it refundable. | v1 | 6 |
| FR-WAL-11 | The system must continuously verify that the wallet balance equals the net of its ledger entries and that the reserved amount equals the sum of open holds (invariants I2 and I3, checked by reconciliation level R1). | v1 | 2 |
| FR-WAL-12 | Automatic promotional or sign-up credit, and credit expiry, if the owner decides to offer them (OD-06). | Later | Later, unscheduled |

### 6.7 Credit reservation and settlement

Every billable request follows **reserve → dispatch → settle** (ADR-08). The hold is sized for the worst
case that the request can cost, which is why every request carries a hard output cap. The complete
lifecycle, including every failure branch, is in [ARCHITECTURE.md](./ARCHITECTURE.md); the money rules are
in [BILLING_DESIGN.md](./BILLING_DESIGN.md).

A hold moves through these states. The reservation record is the single settlement gate (ADR-17): only the
operation that wins the state change may touch the wallet and the ledger.

```mermaid
stateDiagram-v2
    [*] --> held: reserve
    held --> captured: settle with a charge
    held --> released: settle with no charge
    held --> expired: sweeper, past expiry with no terminal evidence
    expired --> captured: late capture
    captured --> [*]
    released --> [*]
    expired --> [*]
```

| ID | Requirement | Release | Phase |
|---|---|---|---|
| FR-RES-01 | Before a request is sent to the gateway, the system must place a hold on the wallet. If the available amount is less than the hold, the request is refused with HTTP 402 `insufficient_balance`, stating the required and the available amount. | v1 | 1 |
| FR-RES-02 | The admission check and the hold must be one atomic database operation, so that concurrent requests cannot spend the same balance twice. There is no read-then-write. | v1 | 1 |
| FR-RES-03 | The hold must be an upper bound: an upper-bound estimate of input tokens, the effective output cap, worst-case rates (the highest of the input, cached-read and cached-write rate), the pinned exchange rate and a configurable safety margin. For embeddings the hold covers estimated input only. *Phase 4:* the estimate also covers tools, JSON schemas and images. Its numbers have not been measured against a real provider. | v1 | 2 (simple form in Phase 1), 4 (tools and images) |
| FR-RES-04 | The effective output cap is the smallest of the customer's own limit (if given), the model's maximum output and a platform cap; if the customer gave none, the model's default output cap applies. The system never lowers the cap silently to make a request affordable. The applied cap is returned in the response header `x-bdrouter-max-output-tokens`. *Observed by CT-20:* the gateway cannot enforce a cap below 16. Core raises a smaller customer limit to 16; the alternative is to refuse it. The owner decides (proposal P1-01, question Q9). | v1 | 2 |
| FR-RES-05 | After the response, the system must settle: charge the actual usage, release the unused part of the hold, write the usage record and post the ledger transaction, all in one database transaction. | v1 | 1 |
| FR-RES-06 | One request must lead to at most one capture, whatever combination of retries, crashes and background workers occurs. | v1 | 2 |
| FR-RES-07 | Every dispatched request must end in exactly one of: capture, release, or deferred settlement. Settlement has three delivery layers: inline at the end of the request; the worker, which performs deferred settlement, recovers holds whose lease has lapsed and performs late captures; and the sweeper, which only expires holds that are past their expiry with no terminal evidence. | v1 | 2 |
| FR-RES-08 | When usage is not available inline (for example after a crash or a zero-usage response), settlement is deferred and uses the best available source in a fixed order (ADR-15): usage reported by the provider inline, then the gateway's log record of provider usage, then the gateway's own estimate, then Core's own estimate, then none. The source is stored on every usage record. | v1 | 2 |
| FR-RES-09 | An estimated source may be charged in three cases only: the customer ended the request; a successful response carried no usage; or the gateway itself ended a stream on its deadline or idle timeout and marked the usage it reported inline as estimated (a charging-policy row the owner confirms under OD-03). The charge is flagged as estimated and can never exceed the hold. After a Core crash or a Core backstop timeout a request is charged only from provider-reported usage found in gateway evidence, never from an estimate: the hold is released or expired, the cost is absorbed and a reconciliation item is created. | v1 | 2 |
| FR-RES-10 | When a customer disconnects, the default policy is **drain** (ADR-16): Core lets the provider call finish, within the output cap and the maximum duration, and settles on exact usage. **Cancel** is an opt-in per upstream model, allowed only where the provider's billing of cancelled calls has been verified. The policy is an owner decision (OD-02). | v1 | 2 |
| FR-RES-11 | If the actual charge exceeds the hold, the actual amount is captured, the overage is recorded and alerted, and the organization is blocked from new requests with HTTP 402 `insufficient_balance` while its available amount is zero or below. | v1 | 2 |
| FR-RES-12 | A hold that passes its expiry with no terminal evidence is expired by the sweeper; the request is then released with outcome `abandoned` and a reconciliation item is created. If evidence of usage arrives afterwards, the worker captures the charge late, the request moves from released to settled (the only way out of released), and a reconciliation item is created for staff. | v1 | 2 |
| FR-RES-13 | Money safety must not depend on Valkey (ADR-18): losing or corrupting the cache must neither create nor lose money nor grant access. | v1 | 2 |
| FR-RES-14 | An `Idempotency-Key` for inference requests, so that a client retry of the same call is not charged twice. v1 does not deduplicate client retries of inference calls, and this is documented to customers. | Later | Later, unscheduled |

### 6.8 Provider cost calculation

Provider cost is what BDRouter owes a provider for a request: its cost of goods sold. Core computes it for
every request from the same token counts it uses for the customer charge, with the provider price book.
The gateway also computes a cost figure, but BDRouter treats it only as a cross-check during
reconciliation (ADR-05, ADR-07), for three reasons taken from the gateway's source: it does not return its
computed cost to the caller, and the figure is a binary floating-point USD value derived from a price sheet
that the vendor maintains and the gateway synchronises remotely *(both Verified (main; identifier present
at tag))*; and the gateway's log records, where the figure is kept, can be re-priced in place, deleted in
bulk, and expire by retention *(Verified (tag) for the log endpoints; record contents read on main)*.

Token conventions used for both cost and charge: the prompt token count reported through the gateway is
gross, that is, it includes cached-read and cached-write tokens *(Verified (main; identifier present at
tag))*; Core computes uncached input as prompt tokens minus cached-read minus cached-write tokens (never
below zero), and output tokens include reasoning tokens.

| ID | Requirement | Release | Phase |
|---|---|---|---|
| FR-COST-01 | For every settled request the system must compute the provider cost in USD from the usage tokens and the provider price version pinned at reservation: uncached input, cached read, cached write and output tokens at their rates, plus any per-request fee. | v1 | 2 (simple form in Phase 1) |
| FR-COST-02 | Provider cost must never be taken from the gateway's computed cost or from a cost value reported by a provider in the response. | v1 | 1 |
| FR-COST-03 | The provider cost and the identifiers of the price versions used must be stored on the request's usage record, as decimals (never binary floating point), rounded half up to ten decimal places; the stored figures are reporting values and are never an input to the charge. | v1 | 2 |
| FR-COST-04 | Cost that BDRouter pays but does not charge to the customer must be recorded as **absorbed cost** on the request: a stream truncated by the provider, and a Core crash or Core backstop timeout for which gateway evidence shows no provider-reported usage (no evidence, or an estimate only; with a cost figure where evidence gives one). The cost of earlier attempts of a retry inside the gateway is not known per request; it is made visible through reconciliation (R3, R4). A gateway-side timeout on a non-streaming request records no usage at the gateway: the hold is released, no absorbed-cost figure can be recorded for the request, and any provider cost is visible only through provider-invoice reconciliation (R4). Provider cost and absorbed cost are disjoint: a request that was not charged records a provider cost of zero and carries its whole cost as absorbed cost; the total provider cost of a request is the sum of the two. | v1 | 2 |
| FR-COST-05 | The system must report margin (reconciliation level R6): requests or days where the customer charge, converted at the mid exchange rate, is below the total provider cost of the request, that is the provider cost of the charged usage plus any absorbed cost. | v1 | 6 |
| FR-COST-06 | The gateway's cost figure and token counts must be compared with Core's records in bulk by time window (reconciliation level R3), and gateway log records with no matching Core request must be reported (R3b); calls the platform itself makes through the gateway (route probes, readiness canaries, drift checks) have no request record and no usage record, are marked by Core in the gateway's log metadata, are excluded from R3b, and their cost is summed per provider as a platform expense. Missing gateway evidence means "unverified", not "error". | v1 | 6 |
| FR-COST-07 | Provider cost must be reconciled against provider invoices or usage exports (reconciliation level R4), starting with a manual import. It arrives in Phase 9, after the levels of Phases 2 and 6 (R1, R2, R3 with R3b, R6). | v1 | 9 |
| FR-COST-08 | When a provider changes its prices, staff record a new provider price version with its effective time; earlier requests keep the version they were settled with. The change is approved like any other price; when a model then sells below cost, an alert is raised, but the price is not refused. | v1 | 4 |

### 6.9 Customer usage billing

The customer charge for a request is the list price of its usage in USD, converted at the pinned exchange
rate and rounded up once to the next micro-unit of the wallet currency.

Worked example with **ILLUSTRATIVE** numbers (not real prices and not a real exchange rate): list price
2.50 USD per 1,000,000 input tokens and 10.00 USD per 1,000,000 output tokens; exchange rate 125.0000 BDT per
USD; safety margin 500 basis points; estimated input 1,200 tokens; output cap 4,096 tokens; no per-request fee.

| Step | Calculation | Result |
|---|---|---|
| Hold | (1,200 × 2.50 + 4,096 × 10.00) / 1,000,000 = 0.04396 USD; × 125 = 5.495 BDT; × 1.05 | 5.76975 BDT = 5,769,750 micros |
| Actual usage | 1,000 prompt tokens and 500 completion tokens: (1,000 × 2.50 + 500 × 10.00) / 1,000,000 = 0.0075 USD; × 125 | 0.9375 BDT = 937,500 micros captured |
| Release | 5,769,750 − 937,500 | 4,832,250 micros returned to the available amount |

The charging policy (which situations are charged and which are not) is a recommended default that the
owner confirms row by row (OD-03). Its home is [BILLING_DESIGN.md](./BILLING_DESIGN.md). In summary:
successful requests are charged for reported usage; errors of the platform, the gateway or the provider
before any output are not charged; a customer disconnect is charged for the exact usage of the completed
call under the drain policy; a stream truncated by the provider is not charged in v1; and one request is
charged once even if the gateway retried it.

| ID | Requirement | Release | Phase |
|---|---|---|---|
| FR-BILL-01 | The customer charge must be computed from usage tokens and the list price version pinned at reservation (fixed prices, or provider cost plus markup for cost-plus models), converted at the pinned exchange rate and rounded up once to the next micro. | v1 | 1 |
| FR-BILL-02 | Every settled request must have exactly one usage record: token counts by type (input, output, cached read, cached write, reasoning, total), the usage source, whether the charge is estimated, provider cost, list price, the charge, the hold, any overage, the currency, and the price and exchange-rate versions used. The usage record is the per-request system of record. | v1 | 2 |
| FR-BILL-03 | The system must apply the charging policy table in BILLING_DESIGN.md. Principle: charge for provider-reported or evidenced usage of a request the platform dispatched correctly; never charge for a platform, gateway or policy fault; charge an estimate only in the permitted cases and always flag it. | v1 | 2 |
| FR-BILL-04 | A request whose charge is zero must have a usage record but no ledger transaction. | v1 | 2 |
| FR-BILL-05 | A successful response that carries no usage must not be treated as free. Its settlement is deferred, evidence is sought, an estimate is charged and flagged if none is found, and the model is flagged to staff for delisting. | v1 | 2 |
| FR-BILL-06 | A request that is refused before a hold is placed (HTTP 400, 401, 402, 403, 404, 413 or 429, or 503 raised before a hold exists: drain mode, pricing unavailable, model unavailable) is not stored as a request and is never charged; it is counted in approximate hourly rejection counts. | v1 | 2 |
| FR-BILL-07 | A content-filter refusal for which the provider reports usage is charged for that usage, and the finish reason is passed to the customer. | v1 | 2 |
| FR-BILL-08 | The customer must be able to list their requests and open one request to see its model, status, token counts, charge, whether the charge is estimated, timing, and the request identifier. | v1 | 5 |
| FR-BILL-09 | Every inference response must carry the header `x-request-id`, which identifies the request in the console and to support. | v1 | 1 |
| FR-BILL-10 | The system must verify that every settled request has exactly one usage record and every charged usage record has exactly one ledger capture of the same amount, and that no hold stays open past its expiry (reconciliation levels R1 and R2). | v1 | 2 |
| FR-BILL-11 | Receipts, invoices and any tax shown on them. Format and tax treatment are an owner decision that needs an accountant's or lawyer's opinion (OD-05); the amount model already separates what the payer pays, what the wallet receives and tax, with tax at zero unless the owner decides otherwise. | Later | Not scheduled; depends on OD-05 |

### 6.10 BDT payment architecture

No payment gateway has been chosen, no merchant account exists, and no fact about any payment gateway in
Bangladesh has been verified. The design therefore puts payments behind a **port** (ADR-22): an interface
with the operations create checkout, handle return (a server-side confirmation), parse webhook, query,
refund and capabilities. The launch payment path is the **manual top-up claim**, which needs no gateway.
One rule holds for every payment method: **a wallet is credited only after server-side verification of the
amount, the currency and the merchant reference.** A browser returning from a payment page may trigger a
server-side confirmation call, but it never credits a wallet by itself.

| ID | Requirement | Release | Phase |
|---|---|---|---|
| FR-PAY-01 | A customer must be able to submit a manual top-up claim for their organization: method (bank transfer or manual mobile-financial-service transfer), amount, payer reference and the transaction reference of the transfer. The claim starts in the status pending. | v1 | 5 |
| FR-PAY-02 | Claims must be rate-limited per organization. | v1 | 5 |
| FR-PAY-03 | Staff with the finance capability must be able to check a claim against the bank or mobile-financial-service statement and approve it or reject it with a reason. Approval posts the top-up to the ledger and credits the wallet; the customer sees the outcome. The review is one decision by one staff user with the finance capability; it is not a staff approval request. It is recorded on the payment (reviewer, time, verified amount, rejection reason) and in the audit log and appears in the daily review list. A claim whose verified amount differs from the claimed amount is rejected, and the customer files a corrected claim. | v1 | 5 |
| FR-PAY-04 | One transaction reference must credit a wallet at most once, across all organizations. A rejected, cancelled or expired claim does not block its transaction reference. | v1 | 5 |
| FR-PAY-05 | A top-up entered by staff without a customer claim must be approved by a second staff member, or, while there is exactly one active staff user, is allowed in single-operator mode under a per-day amount cap and with a daily review. | v1 | 5 |
| FR-PAY-06 | The amount model must distinguish what the payer pays, what the wallet receives and tax (paid amount = credited amount + tax), and must record gateway fees on the merchant side when they are known. Tax is zero unless OD-05 decides otherwise. | v1 | 5 |
| FR-PAY-07 | The customer must be able to list their top-ups and see the status of each. | v1 | 5 |
| FR-PAY-08 | Staff must be able to refund a payment through an approval. A refund is always against one payment; it cannot exceed what remains of that payment after earlier refunds and chargebacks, and it cannot exceed the refundable balance (balance minus reserved minus non-refundable). It is admitted with the same atomic check as a hold, so it cannot race in-flight requests. The refund policy itself is an owner decision (OD-06). | v1 | 6 |
| FR-PAY-09 | Payment gateway integration through the payments port for the gateway the owner selects: payment states initiated, pending, succeeded, failed, cancelled, expired and needs-review; status derived only from server-side verification; webhooks stored and de-duplicated before processing; a polling job for payments whose webhook never arrives; a success that arrives after local expiry still credits, or goes to review if anything mismatches. | Later | 7 |
| FR-PAY-10 | Chargeback handling: the wallet is debited (it may become negative) and set to status frozen, so new requests are refused with HTTP 403 `wallet_inactive`; an unrecovered amount is written off through an approval. | Later | 7 |
| FR-PAY-11 | Reconciliation of payments against gateway settlement reports (reconciliation level R5). | Later | 7 |
| FR-PAY-12 | If the owner sets a minimum top-up amount (OD-04), a claim below it must be refused with a clear message. | v1 | 5 |

Candidate gateways to be **evaluated** by the owner, with nothing verified or assumed about any of them:
SSLCommerz, bKash, Nagad, aamarPay, ShurjoPay, PortWallet. Prerequisites for Phase 7: a gateway chosen,
merchant onboarding completed, a public HTTPS origin, and sandbox credentials. None of these exists today.

### 6.11 BYOK and managed credits

BDRouter has two possible key modes. **Managed credits**: the request is served with BDRouter's own
provider key and the customer pays BDRouter from the wallet. **BYOK** (bring your own key): the request is
served with the customer's own provider key, the provider bills the customer directly, and BDRouter may
charge a platform fee. v1 offers managed credits only. Whether BYOK is offered at all, and its fee model, is
an owner decision (OD-08).

| ID | Requirement | Release | Phase |
|---|---|---|---|
| FR-BYOK-01 | In v1 every request must be served in managed mode: with a platform key held in the gateway, charged to the organization's wallet. | v1 | 1 |
| FR-BYOK-02 | The gateway instance that holds platform keys must refuse provider keys supplied in a request: the gateway's "direct key" feature, which is off by default *(Verified (tag))*, is explicitly kept off on it, so that no customer input can select or replace a platform credential. | v1 | 1 |
| FR-BYOK-03 | The request and usage records must carry the billing mode (managed or BYOK) from v1 on, so that BYOK can be added without changing history. | v1 | 2 |
| FR-BYOK-04 | A customer can register, label, validate and revoke their own provider key for a provider that supports BYOK. The key is shown only as its last four characters after registration. | Later | 8 |
| FR-BYOK-05 | Customer provider keys are envelope-encrypted in Core's database, bound to their organization, provider and record, and decrypted only for the duration of a request. | Later | 8 |
| FR-BYOK-06 | BYOK requests go through a **separate gateway instance** that holds no platform keys (ADR-23). A platform key can therefore never serve a BYOK request, and a customer key never passes through the managed instance. | Later | 8 |
| FR-BYOK-07 | Per organization and provider the key mode is either managed or BYOK. There is no fallback from one to the other and no fallback between providers on BYOK requests. BYOK is limited to built-in providers that authenticate with a single API key. | Later | 8 |
| FR-BYOK-08 | On every BYOK response the system verifies that the key that served the request was the customer's key; if not, the request is treated as a gateway fault, an alert is raised and nothing is billed. | Later | 8 |
| FR-BYOK-09 | A BYOK request is charged a platform fee according to a fee rule (model to be decided under OD-08). An invalid customer credential returns HTTP 400 `byok_credential_error` and no fee. | Later | 8 |
| FR-BYOK-10 | A credential that begins with `sk-bf-` is rejected at registration and at dispatch, because the gateway consumes any header value with that prefix as one of its own virtual keys and never as a customer provider key *(Verified (tag))*. | Later | 8 |

### 6.12 Usage analytics

Analytics are built only from request metadata and token counts. No prompt or response content is stored,
so none can be analysed.

| ID | Requirement | Release | Phase |
|---|---|---|---|
| FR-ANA-01 | The system must maintain hourly and daily usage rollups by organization, API key, model, provider, billing mode and endpoint, with these measures: requests, errors, cancelled requests, tokens by type, charge, provider cost, absorbed cost, and latency and time-to-first-byte sums. | v1 | 5 |
| FR-ANA-02 | Rollups are derived data: a rollup bucket is recomputed from the request and usage records whenever it is marked dirty, never incremented, and can be rebuilt completely. The usage records, not the rollups, are authoritative. | v1 | 5 |
| FR-ANA-03 | The customer must be able to see usage over time for their organization, broken down by key and by model, together with counts of rejected requests by error code. | v1 | 5 |
| FR-ANA-04 | Counts of requests rejected before a hold (for example invalid key, rate limit, insufficient balance) are approximate by design and are labelled as such. | v1 | 5 |
| FR-ANA-05 | Staff in every role must be able to search requests and usage across organizations. | v1 | 3 (minimal), 6 (full) |
| FR-ANA-06 | Staff must be able to see provider cost, absorbed cost and margin by model and provider. Customers never see provider cost. | v1 | 6 |
| FR-ANA-07 | Latency and time to first byte must be recorded per request, so that performance can be reported per model. | v1 | 2 |

### 6.13 Admin management

Staff work through the **Admin API** (`/admin/v1`) and the staff console, on a listener that is separate
from the customer-facing ones and that the public proxy does not route by default (ADR-30, ADR-31). Every
write is audited.

| ID | Requirement | Release | Phase |
|---|---|---|---|
| FR-ADM-01 | Staff accounts must be separate from customer accounts: separate tables, separate sessions, a separate cookie, a separate listener. | v1 | 3 |
| FR-ADM-02 | Every staff user must use TOTP; a staff session without a completed second factor has no access. | v1 | 3 |
| FR-ADM-03 | The first staff user must be created with an operator command (`bdrouter staff create`), not through a public sign-up. Only the owner role can manage staff users and their roles afterwards. | v1 | 3 |
| FR-ADM-04 | Staff roles are fixed: owner, finance, support, catalog and readonly, with a fixed permission matrix. | v1 | 3 |
| FR-ADM-05 | Financially sensitive actions must be approval requests (maker-checker) of these kinds: staff-entered manual top-up (the review of a customer-filed claim is one staff decision recorded on the payment, FR-PAY-03), wallet adjustment, goodwill credit, refund, price change, exchange-rate change, organization limit change and the raise of one of the two settings named in FR-ADM-13. Each carries the exact change and a mandatory reason. The approver must be a different staff user from the requester. Staff-initiated write-offs, reversals and chargebacks use the wallet-adjustment kind. | v1 | 3 (the mechanism and organization limit changes), 4 (prices, exchange rates, settings), 5 (manual top-up), 6 (the others) |
| FR-ADM-06 | Single-operator mode: while exactly one active staff user exists, that user may approve their own request, under a per-day amount cap, and every such approval appears in a daily review list. This is a temporary exception (OD-17). It never applies to a price or exchange-rate change beyond the configured percentage (FR-PRICE-07), nor to a raise of the two settings of FR-ADM-13. | v1 | 3 |
| FR-ADM-07 | Every staff write and every security-relevant customer action must be recorded in an append-only, hash-chained audit log with actor, action, target, and the redacted state before and after. The chain head is exported periodically outside the database. A scheduled job verifies the chain against the exported heads and raises an alert on a mismatch. Export and verification are delivered in Phase 3, with the audit log. | v1 | 3 |
| FR-ADM-08 | Staff must be able to view organizations and users, suspend an organization, disable a user and change an organization's limits, according to their role. | v1 | 3 |
| FR-ADM-09 | Staff must be able to view wallets and their ledger, according to their role. | v1 | 3 (minimal), 6 (full) |
| FR-ADM-10 | Staff must be able to list payments, review manual top-up claims and process refunds. | v1 | 5 (top-ups), 6 (refunds) |
| FR-ADM-11 | Staff must be able to manage the catalog, routes and probes, provider prices, list prices and exchange rates (see 6.3 to 6.5). | v1 | 4 |
| FR-ADM-12 | Staff must be able to see reconciliation runs and work reconciliation items: each item shows what was expected and what was observed, has a severity, and is resolved or ignored with a record of who did it. A money correction is always a new ledger transaction. | v1 | 2 (runs), 6 (item workflow) |
| FR-ADM-13 | The owner role must be able to change system settings, including drain mode, the maximum exchange-rate age, the reservation safety margin, the platform output cap, the maximum request duration, the single-operator daily cap and the email verification requirement. The percentage of FR-PRICE-07 and the single-operator daily cap are themselves settings, so that one operator could widen them and then approve their own request. *Phase 4:* to raise one of these two therefore needs an approval by two people, always; to lower it takes effect at once. This is a working default, awaiting the owner (OD-17), and a rule of Core, not of the database. Every change of a setting is audited and shown in the daily review, and a change of these two, of the maximum exchange-rate age or of the spend level raises an alert. | v1 | 4 |
| FR-ADM-14 | Staff must not be able to impersonate a customer in v1. | v1 | 3 |
| FR-ADM-15 | The staff console: minimal screens first, then the full console. | v1 | 3 (minimal), 6 (full) |

### 6.14 Inference API surface (supporting requirements)

The Inference API is OpenAI-compatible, lives under `/v1` at `{INFERENCE_BASE_URL}`, and authenticates with
`Authorization: Bearer <BDRouter API key>`. Its complete contract is in
[API_SPECIFICATION.md](./API_SPECIFICATION.md).

| ID | Requirement | Release | Phase |
|---|---|---|---|
| FR-INF-01 | `POST /v1/chat/completions` without streaming. | v1 | 1 |
| FR-INF-02 | `POST /v1/chat/completions` with streaming (server-sent events). If the customer asks for usage in the stream, a final chunk with usage is sent before `data: [DONE]`. On a failure in mid-stream, one error event written by Core is sent and the stream closes without `[DONE]`. | v1 | 2 |
| FR-INF-03 | `POST /v1/embeddings` with string or array-of-strings input. | v1 | 5 |
| FR-INF-04 | `GET /v1/models` and `GET /v1/models/{model...}` (see FR-CAT-06). | v1 | 4 |
| FR-INF-05 | Requests are validated against a positive allow-list of parameters per endpoint (ADR-13). An unknown or unsupported parameter is rejected with HTTP 400 `unsupported_parameter`; it is not passed on and not silently ignored, with the exception of a short documented list of fields that are dropped (`user`, `safety_identifier`, `metadata`). *Phase 4:* a form of a request is accepted only when a contract test has shown that the gateway passes it on unchanged. For now this refuses, for every model, the values `required` and a named function of `tool_choice`, and the values `none`, `minimal`, `xhigh` and `max` of `reasoning_effort` (CT-29). | v1 | 1 (minimal allow-list), 4 (full) |
| FR-INF-06 | Errors use the OpenAI error shape (`error.message`, `error.type`, `error.code`, `error.param`) and the documented codes. All error messages are written by Core; no gateway or provider error text is passed through. | v1 | 1 |
| FR-INF-07 | An insufficient balance returns HTTP 402 `insufficient_balance`. This is a deliberate deviation from OpenAI, which answers HTTP 429 for an exhausted quota, so that client libraries do not retry automatically. | v1 | 1 |
| FR-INF-08 | No customer header is forwarded to the gateway and no gateway or provider header or internal field reaches the customer: Core builds the upstream request from scratch and re-encodes every response. | v1 | 1 |
| FR-INF-09 | Image content is accepted only as `data:` URIs and only for models with vision; content addressed by an http(s) URL is rejected in v1. | v1 | 4 |
| FR-INF-10 | `/v1/responses`, `/v1/completions`, images, audio and an Anthropic-compatible `/v1/messages`. | Later | Later, unscheduled |

## 7. Non-functional requirements

Numeric targets are deliberately absent where no basis for a number exists yet. The target scale of the
product (requests per second, number of tenants) is an owner decision (OD-15), the hosting target is another
(OD-11), and no performance has been measured. Where a target is missing, the requirement says what has to
be set and when it will be measured.

### 7.1 Billing correctness and reconciliation

| ID | Requirement |
|---|---|
| NFR-BILL-01 | **The ledger always balances.** For every ledger transaction and currency, total debits equal total credits (invariant I1). This is enforced by a database constraint, not only by application code. |
| NFR-BILL-02 | **At most one capture per request**, under any interleaving of the inline settlement, the deferred settlement worker, the sweeper and late evidence. A property test of these interleavings is an exit criterion of Phase 2. |
| NFR-BILL-03 | **No silent loss.** Every dispatched request ends in a capture, a release or a deferred settlement; a hold that cannot be resolved becomes a reconciliation item that a person must close. |
| NFR-BILL-04 | **No double spend.** Admission to the wallet is a single atomic conditional update; concurrent requests and refunds cannot together exceed the available amount. |
| NFR-BILL-05 | **Exact arithmetic.** Money is integer micros; prices are exact decimals; no binary floating point anywhere in a money path; one rounding per request, upwards. The ledger's rounding account is expected to stay at zero. |
| NFR-BILL-06 | **Reconciliation runs continuously and daily.** R1 (ledger integrity) and R2 (request settlement completeness) from Phase 2; R3 (Core usage against gateway evidence) with R3b (gateway records with no Core request) and R6 (margin) from Phase 6. R4 (provider invoices) from Phase 9. R5 (payment gateway settlements) with Phase 7. Corrections are made only through new ledger transactions. |
| NFR-BILL-07 | **The database clock is the authority** for every expiry and effective-date decision, so that clock differences between processes cannot change a price or expire a hold early. |
| NFR-BILL-08 | **The cache is never trusted for money.** Valkey holds rate-limit counters, a sealed authentication cache, concurrency leases and wake-up hints only. Its loss or corruption must not create or lose money or grant access. |
| NFR-BILL-09 | **Fail closed.** Without a valid price, a fresh exchange rate and a successful hold, a request is not dispatched. |
| NFR-BILL-10 | **Gateway evidence is evidence, not a ledger.** Gateway log records can be dropped, re-priced, deleted or expire *(Verified (tag) for the log endpoints; record contents read on main)*, so no financial record depends on them existing; a time window in which the gateway reports dropped logs is marked as having incomplete evidence. |

### 7.2 Availability

The honest position for v1 is stated here so that no one plans around an availability the design cannot
give.

| ID | Requirement |
|---|---|
| NFR-AVAIL-01 | **The gateway runs as a single replica in v1 (ADR-20) and is a single point of failure for inference.** The open-source gateway keeps its configuration, credential profiles and counters in process memory with no synchronisation between processes *(Verified (main))*; its vendor documentation describes multi-node operation of the open-source edition on a PostgreSQL configuration store as unsupported *(Docs-only)*; clustering and high availability are *Enterprise-only*. |
| NFR-AVAIL-02 | **Clean degradation.** When the gateway is unreachable, inference requests receive HTTP 503 (or 502) with a Core-written error, the hold is released, and nothing is charged. |
| NFR-AVAIL-03 | **The console does not depend on the gateway.** Sign-in, key management, wallet, top-up claims and usage screens keep working while the gateway is down or being restarted. |
| NFR-AVAIL-04 | **Planned gateway restarts use drain mode.** Every gateway configuration change needs a restart; during the drain, new inference requests receive HTTP 503 with `retry-after` and in-flight requests finish. This is an accepted operational limit of v1. |
| NFR-AVAIL-05 | **PostgreSQL is required for inference.** If the database is unavailable, no hold can be placed and requests are refused. If it becomes unavailable at settlement time, the request is recovered later from gateway evidence. |
| NFR-AVAIL-06 | **Valkey is not required for correctness.** If it is unavailable, Core falls back to a conservative in-process rate limiter. |
| NFR-AVAIL-07 | **No availability target is set in Phase 0.** A target can be set once the hosting target (OD-11) and the target scale (OD-15) are decided. Options for data-plane high availability (independent gateway instances, the gateway's commercial edition, or a different data plane) are evaluated later; each needs its own contract-test run. |

### 7.3 Latency and capacity

| ID | Requirement |
|---|---|
| NFR-PERF-01 | **Targets still to be set (OD-15).** The owner sets the target scale; from it the team sets: the added latency of BDRouter on a non-streaming request (median and 95th percentile), the added time to first byte on a streaming request, the sustained request rate, and the number of concurrent streams. None of these has a number today. |
| NFR-PERF-02 | **Known cost of the design.** Every billable request performs a short database transaction before dispatch (the hold) and one after (the settlement). This is the price of prepaid correctness and is accepted; its latency contribution is measured, not assumed. |
| NFR-PERF-03 | **Measurement.** A load test in Phase 9 (contract test CT-15) measures latency overhead, the gateway's log-drop behaviour at the target request rate, and contention on a busy wallet. A first measurement of the busy wallet, on a small machine and without a target, is in section 5 of [PHASE2_REPORT.md](./PHASE2_REPORT.md). |
| NFR-PERF-04 | **Vendor figures are not used.** The gateway vendor's published overhead figures were measured by the vendor against mocked providers and are *Unverified*; no BDRouter target is derived from them. |
| NFR-PERF-05 | **Bounded duration.** Every request has a maximum duration and every stream an idle timeout, both configurable; the gateway's timeouts are set shorter than Core's so that the gateway ends a stuck call first and, for a stream, reports the usage billed so far with its error; a non-streaming timeout reports no usage and, under the recommended charging policy (OD-03), is not charged *(Verified (tag))*. *Observed by CT-09 and CT-26, which failed:* the gateway's timeouts fire first, but only a stream that ends on the idle timeout reports usage; one that ends on the request deadline does not, and its cost is absorbed. |
| NFR-PERF-06 | **Streaming must not be buffered.** Chunks are relayed as they arrive; BDRouter adds per-chunk decoding and re-encoding but does not wait for the full response. |

### 7.4 Security

Security requirements are owned by [SECURITY.md](./SECURITY.md), which carries the trust boundaries, the
secrets inventory and the risk register. The product-level requirements are:

| ID | Requirement |
|---|---|
| NFR-SEC-01 | The gateway is never reachable from the internet; only Core talks to it, over a private network. |
| NFR-SEC-02 | No real secret is ever committed to the public repository. Example configuration holds only obviously fake development placeholders. Secret scanning runs in continuous integration and before commits. Phase 1 status: the scan runs on every push, and a pre-commit hook exists that each clone has to enable; the code host's own push protection needs the owner's action ([SECURITY.md](./SECURITY.md) section 15.2). |
| NFR-SEC-03 | Every query for customer data is scoped to the caller's organization; one tenant can never read another tenant's keys, wallet, requests or usage. |
| NFR-SEC-04 | Customers cannot influence gateway behaviour: no customer header is forwarded, request bodies are checked against a positive allow-list, and content URLs that would make the gateway fetch from the network are refused in v1. |
| NFR-SEC-05 | Staff access is separate, uses mandatory TOTP, is not publicly routed by default, and financially sensitive actions need two people (or the audited single-operator exception). |
| NFR-SEC-06 | Each process receives only the secrets it needs; the gateway's administrator credential, which is equivalent to full control of the data plane and all platform provider keys, is held only by the background worker. The gateway credential profile is held only by the inference ingress and the background worker, the only two processes with a network route to the gateway. The management API and the admin API processes hold no gateway credential and have no route to the gateway; a route probe requested by staff is queued and executed by the background worker. |
| NFR-SEC-07 | Abuse controls exist from the first customer: verified sign-up (when enforced), rate and concurrency limits, low-balance blocks, no free credit, limits on top-up claims, and a procedure to suspend an organization, revoke its keys and preserve evidence. |

### 7.5 Privacy and data handling

| ID | Requirement |
|---|---|
| NFR-PRIV-01 | BDRouter persists no prompt or response content (ADR-25). Only metadata and token counts are stored. Content logging in the gateway is disabled globally; the gateway has a switch for this *(Verified (tag))*, and that its log records then hold no content is confirmed by contract test CT-22 before it is relied on. *Observed by CT-22, which failed:* prompts and answers are not stored, but two fragments are: the text of a provider's error, which may quote a part of the request, and the names of the functions a model calls. This requirement is therefore **not met without exceptions**. Accepting and disclosing them is proposal P1-02 (question Q9, related to OD-14). |
| NFR-PRIV-02 | Application logs carry identifiers and counts only: no content, no keys, no secrets. Attribution sent to the gateway for its logs consists of opaque identifiers, never email addresses or names. |
| NFR-PRIV-03 | Email addresses and IP addresses are personal data. A data inventory and a retention schedule with proposed defaults are in SECURITY.md; the periods are an owner decision (OD-14). |
| NFR-PRIV-04 | The product must tell customers that their prompts are sent to the provider of the model they choose (sub-processor disclosure). |
| NFR-PRIV-05 | Legal review is needed for data protection, e-commerce, payment and tax rules in Bangladesh. This document asserts nothing about those rules. |

### 7.6 Observability

| ID | Requirement |
|---|---|
| NFR-OBS-01 | Every inference request has a customer-visible `request_id` (returned as `x-request-id`) and a separate internal identifier for the upstream call, so that one request can be traced from the customer's report to the gateway's evidence. |
| NFR-OBS-02 | Each process exposes health, readiness and metrics endpoints on an internal interface only. Readiness of the inference path includes an authenticated canary request through the gateway for each gateway credential profile. |
| NFR-OBS-03 | Alerts exist at least for: a failed ledger invariant, a hold past its expiry, a settlement overage, a negative balance, a model returning success with zero usage, a tripped gateway guard, a gateway misconfiguration, a route that stopped being routable, a stale exchange rate, a rising dropped-log counter at the gateway, and a provider spend rate above its alarm level. State after Phase 4: Core counts and logs these alerts, with two gaps: a negative balance has no alert of its own (the overage has one), and the exchange rate raises one only when requests are already refused. Nothing evaluates or sends them, because no operating environment exists. |
| NFR-OBS-04 | Security-relevant events (failed sign-ins, failed second factor, bursts of failed key authentication, revoked sessions, staff sign-ins, permission denials) are recorded separately from the audit log. |
| NFR-OBS-05 | Staff can answer "what happened to this request and what was charged" from the staff console with the `request_id` alone. |

### 7.7 Operability

| ID | Requirement |
|---|---|
| NFR-OPS-01 | Everything runs in Docker containers. The development environment starts with one Compose command and needs nothing from outside: no provider account, no domain, no server, no payment gateway. A scriptable mock provider stands in for real providers. |
| NFR-OPS-02 | All hostnames and origins are configuration (ADR-30). No domain appears in code or documentation. |
| NFR-OPS-03 | Database migrations are forward-only and are run by a dedicated command (`bdrouter migrate`). |
| NFR-OPS-04 | The first deployed environment is a single-host staging environment; the production topology is decided together with the hosting target (OD-11). Phase 9 delivers runbooks, a backup and restore drill, and a production deployment plan. |
| NFR-OPS-05 | A small team can operate the product: one binary with subcommands, one database server, one cache, one gateway container, two static web applications. |
| NFR-OPS-06 | Backups are encrypted. The gateway's at-rest encryption is opt-in and its key cannot be changed later without wiping the gateway's database *(Verified (main); observed by CT-28: with the key set, no stored secret is in plaintext, and the gateway does not start with another key)*; the key is therefore set before the first start, backed up separately and treated as permanent. |

### 7.8 Maintainability and gateway replaceability

| ID | Requirement |
|---|---|
| NFR-MAINT-01 | Core is a modular monolith: one Go module and one binary, `bdrouter`, with the subcommands `edge`, `api`, `admin`, `worker`, `migrate`, `staff` and `serve` (ADR-21). No microservices in v1. |
| NFR-MAINT-02 | All knowledge of the gateway lives in one adapter package behind one port (ADR-04, the anti-corruption layer). No other part of Core may mention gateway header names, gateway credentials or gateway response fields. Replacing the gateway means writing another adapter. |
| NFR-MAINT-03 | Core integrates with the gateway over HTTP only (ADR-03): the stock, unmodified image; no fork, no custom plugin, no embedded gateway library, no SQL against the gateway's database. |
| NFR-MAINT-04 | The gateway is pinned by version and image digest (ADR-26). The first pin is v2.9.2; its digest was recorded in Phase 1 in `deploy/bifrost/VERSION` when the image was first pulled. The image is not mirrored yet: the proposed location awaits the owner's confirmation. An upgrade is a deliberate change that must pass the contract tests. |
| NFR-MAINT-05 | Every assumption about gateway behaviour is covered by a contract test (CT-01 to CT-30) that runs against the pinned image. A failing contract test has a documented consequence for the design (see DEVELOPMENT_ROADMAP.md). 25 of the first 28 tests have run: 14 passed and 11 failed in Phase 1; 15 pass and 10 fail since a change of the gateway configuration in Phase 2. Phase 4 added CT-29, which fails, and CT-30, which passes. CT-17, with a real provider, is open. Each failure has a consequence; most of these await the owner's approval. |
| NFR-MAINT-06 | The three API surfaces are described in OpenAPI 3.1, and the TypeScript client used by the web applications is generated from those descriptions. |
| NFR-MAINT-07 | The data model keeps room for later features without migration of existing data where that is cheap (organization membership, billing mode, currency-agnostic amounts) and defers everything else explicitly. |

## 8. Key user journeys

The journeys describe v1. Screens are not designed in Phase 0; each journey lists what the user does, what
the system must do, and the requirements it exercises.

### 8.1 Sign up

1. The visitor opens the customer console at `{CONSOLE_BASE_URL}` and registers with an email address and a
   password.
2. The system creates the user and a personal organization and sends a verification email through the mail
   port. No email provider is chosen yet (OD-12); in development the message goes to a local mail catcher.
3. The user follows the verification link. If verification is enforced by the system setting, the account
   cannot be used until this is done.
4. The user lands in the console with a zero balance. There is no sign-up credit in v1.
5. Optionally, the user enables TOTP and stores the recovery codes.

Exercises: FR-AUTH-01 to FR-AUTH-07, FR-AUTH-11.

### 8.2 Create an API key

1. In the console the user opens "API keys" and creates a key with a name, and optionally a model
   allow-list, an IP allow-list, an expiry and rate limits.
2. The system shows the full key once, in the format `bdr_live_<key_prefix>_<secret><checksum>`, with a clear
   warning that it cannot be shown again.
3. The key list afterwards shows only the name, the prefix, the last four characters, the status and the
   last used time.
4. If the key is ever exposed, the user rotates or revokes it; revocation takes effect within seconds.

Exercises: FR-KEY-01 to FR-KEY-06, FR-KEY-08.

### 8.3 Top up by manual claim

1. The user opens "Wallet" and chooses to top up. The console shows the payment instructions that the owner
   has configured. (The receiving bank or mobile-financial-service account is an operational detail the
   owner must supply; none exists today.)
2. The user makes the transfer outside BDRouter and then submits a claim: method, amount, payer reference
   and the transaction reference of the transfer.
3. The claim appears in the user's top-up list as pending. The wallet is **not** credited yet.
4. After staff verification (journey 8.7) the claim becomes succeeded and the wallet balance increases, or
   it becomes rejected with a reason the user can read. A rejected claim does not block its transaction
   reference, so the user can file a corrected claim.

```mermaid
stateDiagram-v2
    [*] --> pending: customer submits a claim
    pending --> succeeded: finance approves and the wallet is credited
    pending --> rejected: finance rejects with a reason
    succeeded --> [*]
    rejected --> [*]
```

Exercises: FR-PAY-01 to FR-PAY-07, FR-WAL-02, FR-WAL-07.

### 8.4 First request

1. The developer points an OpenAI-compatible client at `{INFERENCE_BASE_URL}/v1`, sets the BDRouter key, and
   chooses a model slug from the catalog.
2. The developer sends a chat completion request.
3. BDRouter authenticates the key, applies rate limits, validates the request, prices it, places a hold,
   sends exactly one upstream request, relays the answer, and settles.
4. The response is OpenAI-shaped and carries `x-request-id` and `x-bdrouter-max-output-tokens`.
5. If the balance is too low for the hold, the developer receives HTTP 402 `insufficient_balance` with the
   required and the available amount, and nothing is sent to a provider.

```mermaid
sequenceDiagram
    participant A as Customer application
    participant C as BDRouter Core
    participant W as Wallet and ledger
    participant G as Bifrost gateway
    participant P as AI provider
    A->>C: POST /v1/chat/completions with a BDRouter key
    C->>C: Authenticate, rate limit, validate, price
    C->>W: Reserve a hold for the worst case
    W-->>C: Hold accepted
    C->>G: One upstream request with an explicit provider and model
    G->>P: Provider call
    P-->>G: Response with usage tokens
    G-->>C: Response with usage tokens
    C->>W: Settle, capture the charge and release the rest
    C-->>A: OpenAI-shaped response with x-request-id
```

Illustrative request shape (placeholders only; the model slug is an example of the format):

```text
POST {INFERENCE_BASE_URL}/v1/chat/completions
Authorization: Bearer bdr_live_<key_prefix>_<secret><checksum>
Content-Type: application/json

{"model": "<provider>/<model>", "messages": [{"role": "user", "content": "Hello"}], "max_completion_tokens": 256}
```

Exercises: FR-INF-01, FR-INF-05 to FR-INF-08, FR-KEY-05, FR-KEY-07, FR-RES-01 to FR-RES-05, FR-BILL-01,
FR-BILL-02, FR-BILL-09.

### 8.5 View usage

1. The user opens "Usage" and sees requests, tokens and spend over time, by key and by model, with a count
   of rejected requests by reason.
2. The user opens the request list, finds a request by its `x-request-id`, and sees its model, status, token
   counts by type, charge, whether the charge is an estimate, and timing.
3. The user opens "Wallet" and sees the same charge as a wallet transaction, together with top-ups and any
   refunds or credits.

Exercises: FR-ANA-01 to FR-ANA-04, FR-BILL-08, FR-WAL-07, FR-PRICE-10.

### 8.6 Low balance

1. The available balance falls below the wallet's low-balance threshold. The organization receives one
   notice by email (if enabled), not one per request.
2. Requests keep working while the available amount covers their holds.
3. When a hold can no longer be covered, requests are refused with HTTP 402 `insufficient_balance` and the
   required and available amounts. Because holds are sized for the worst case, a request can be refused
   although the balance is above zero; the message shows why, and lowering the request's own output limit
   lowers the hold.
4. The user tops up (journey 8.3) and requests work again without any other action.

Exercises: FR-WAL-06, FR-WAL-08, FR-RES-01, FR-RES-04, FR-INF-07.

### 8.7 Staff verifies a top-up

1. A staff member with the finance role signs in to the staff console (password and TOTP) and opens the
   list of pending top-up claims.
2. They compare a claim with the bank or mobile-financial-service statement: amount, transaction reference,
   payer reference.
3. If it matches, they approve. The system posts the top-up to the ledger, credits the wallet, and records
   the action in the audit log. The same transaction reference can never credit a second time. The review
   is recorded on the payment with the reviewer and time and appears in the daily review list.
4. If it does not match, including when the statement shows a different amount than the claim, they reject
   with a reason that the customer sees. The customer can file a corrected claim with the same transaction
   reference; a rejected claim does not block it.
5. A top-up that staff enter themselves, without a customer claim, needs a second staff member to approve it
   (or the single-operator exception with its daily cap and daily review).

Exercises: FR-PAY-03 to FR-PAY-05, FR-ADM-02, FR-ADM-05 to FR-ADM-07, FR-ADM-10.

### 8.8 Staff changes a price

1. A staff member with the catalog, finance or owner role opens a model's price history and requests a new list price
   (or a new provider price) with an effective time and a reason. An exchange rate is requested in the same way.
2. The request is an approval request. A staff member with the finance or owner role approves it; a change
   beyond the configured percentage, and the other cases of FR-PRICE-07, always need a second, different staff member,
   even while single-operator mode is in use. The approver sees the change in percent, the margin and whether a model
   would sell below cost.
3. On approval the system inserts a new price version and closes the previous one. History is not edited.
4. Requests that already hold a reservation are settled at the price pinned when their hold was placed;
   requests that arrive after the effective time use the new version.
5. The public catalog shows the new price after a short time. An alert is raised when a model now sells below its
   provider cost. The margin report (R6, Phase 6) will show it from the real requests.

Built in Phase 4, in the Admin API and the staff console.

Exercises: FR-PRICE-04 to FR-PRICE-07, FR-ADM-05, FR-ADM-07, FR-ADM-11, FR-COST-05.

## 9. Success metrics

All metrics are **proposed and to be confirmed** by the owner. No target value is given where there is no
basis for one yet; targets are set after the private beta produces a baseline and after OD-15 is decided.

### 9.1 Billing correctness (guard metrics; these must hold before any growth metric matters)

| Metric | Definition | Proposed target |
|---|---|---|
| Ledger imbalance | Ledger transactions whose debits and credits differ | Zero, always |
| Wallet drift | Wallets whose balance differs from the net of their ledger entries, or whose reserved amount differs from their open holds | Zero at every daily reconciliation |
| Rounding account balance | Balance of the ledger's rounding account | Zero |
| Double captures | Requests with more than one capture | Zero, always |
| Open critical reconciliation items | Critical items not resolved or ignored, and their age | Zero older than a period the owner sets |
| Estimated-charge share | Share of charged requests whose usage source is an estimate | As low as possible; baseline from the beta |
| Overage rate | Share of requests whose charge exceeded the hold | As low as possible; baseline from the beta |
| Absorbed cost share | Absorbed provider cost as a share of total provider cost | Baseline from the beta |
| Negative-margin requests | Requests or days reported by R6 | Zero unintended |
| Unverified evidence share | Share of requests for which no gateway evidence was found in R3 | Baseline from the beta |

### 9.2 Customer success

| Metric | Definition |
|---|---|
| Time to first successful request | From completed sign-up to the first settled request |
| Activation rate | Share of new organizations that make a first top-up and a first successful request |
| Top-up turnaround | Time from a manual claim to its approval or rejection |
| Top-up rejection rate | Share of claims rejected, by reason |
| Repeat top-up rate | Share of organizations that top up a second time |
| Billing-related support contacts | Per active organization |
| Requests refused for insufficient balance | Count and share, as a sign of friction in topping up |

### 9.3 Service quality

| Metric | Definition |
|---|---|
| Inference success rate | Share of dispatched requests that end in success, by model |
| Platform-fault rate | Share of dispatched requests that end in a platform or gateway error |
| Added latency and time to first byte | As defined under NFR-PERF-01, once targets exist |
| Gateway unavailability | Time during which the readiness canary fails, including planned drains |

### 9.4 Business

| Metric | Definition |
|---|---|
| Active paying organizations | Organizations with at least one charged request in the period |
| Top-up volume and captured usage | In the wallet currency, per period |
| Gross margin | Captured usage at the mid exchange rate minus provider cost and absorbed cost |

## 10. Assumptions and constraints

### 10.1 What does not exist today

Nothing in the following list exists. No requirement in this document may be read as assuming otherwise, and
Phases 1 to 4 were built without it.

| Does not exist | Consequence for the plan | Decision |
|---|---|---|
| A domain or any public hostname | All hostnames are configuration; documents use placeholders such as `{INFERENCE_BASE_URL}`. | OD-11 |
| A server, a hosting account, a region | Development runs locally in Docker Compose; the first staging deployment waits for the hosting decision. | OD-11 |
| A public HTTPS origin | Payment gateway callbacks and webhooks are impossible until one exists. | OD-11, OD-04 |
| A payment gateway or merchant account | The launch payment path is the manual top-up claim. | OD-04 |
| A receiving bank or mobile-financial-service account for manual top-ups | The owner must supply it and the instructions shown to customers before the first real top-up. | Related to OD-04; open question Q2 in section 15 |
| AI provider accounts funded for resale | Phases 1 to 4 run against a mock provider; no model can be made active until real accounts exist and each launch model passes its smoke test. | OD-07, OD-13 |
| An email provider or sender domain | Email goes through a port with a development adapter. | OD-12 |
| A licence for the repository | The repository is public and has no licence file. | OD-10 |
| A legal, tax or regulatory opinion | Nothing about Bangladesh law, tax, banking or payment rules is asserted anywhere in the documentation. | OD-05, OD-13, OD-14 |
| Measured performance or usage data | No numeric performance target is set. | OD-15 |

Phase 1 took one entry off this list: the first application code with its configuration, `.gitignore` and README. It is not
a usable service, also after Phase 4. The continuous-integration workflows exist too and have passed on GitHub on
`main` for the state after Phase 3 (run 51767722659 of `ci.yml`); the pull request of Phase 4 shows its result for this phase.

### 10.2 Fixed constraints

| Constraint | Source |
|---|---|
| Technology stack: Go, Vue 3 + TypeScript, PostgreSQL (version 16 or newer), Valkey, Bifrost OSS, Docker | Owner |
| BDRouter Core must stay independent of the gateway's internals | Owner; ADR-03, ADR-04 |
| Only gateway functionality that has been verified may be relied on; no Enterprise-only gateway feature may be assumed | Owner |
| No real secrets in the repository; the repository is public | Owner |
| No production deployment, and no implementation of the whole application in one pass | Owner |
| Phase 0 produces documentation only and ends with an owner review | Owner |

### 10.3 Working assumptions (to be confirmed)

| Assumption | If it is wrong |
|---|---|
| The wallet currency is BDT (OD-01). | The schema is currency-agnostic; prices, exchange-rate handling and customer wording change, the ledger design does not. |
| "Marketplace" means a public model catalog operated by BDRouter only (OD-09). | Third-party listings would add onboarding, payouts and revenue share: a different product scope and data model. |
| A manual top-up verified by staff is acceptable to early customers (hypothesis H6). | The payment gateway phase moves earlier and its prerequisites become launch blockers. |
| The gateway behaves at the pinned release as it was read in source. | Each assumption has a contract test with a documented consequence if it fails; several product features (for example the cancel policy) are disabled until their tests pass. Phase 1 has run the tests: the design holds, with the deviations of section 11.3. |
| Launch providers allow resale and can be paid for from Bangladesh (OD-13). | The affected provider cannot be offered on managed credits. |
| A small staff team operates the product, possibly a single person at first (OD-17). | Single-operator mode exists as a capped, reviewed exception; it weakens the maker-checker control and should end as soon as a second approver exists. |

## 11. Dependency on Bifrost OSS in product terms

Bifrost is an open-source AI gateway. BDRouter uses its open-source edition as a private data plane behind
Core. This section says what that gives the product and what it does not. The technical detail, the full
list of verified facts (BF-01 to BF-77), the hardened deployment profile and the contract tests are in
[ARCHITECTURE.md](./ARCHITECTURE.md).

Basis of every statement below: the gateway's source was read at release tag `transports/v2.9.2` and on the
main branch. The main branch differs substantially from the release. The vendor's documentation site was not
reachable; the documentation source in the repository was read instead. **Nothing was built or run in Phase 0.**
Each statement carries its verification label, and "Verified" means read in source, not executed. Notes marked
"Observed in Phase 1" come from running the image `maximhq/bifrost:v2.9.2` at the digest
`sha256:1d0a243bf1d1c3e52c4673e0b8a0fca937774c3172e46023d1b5865cde76352e` on 2026-12-24. Notes "Observed by CT-xx" are
results of the contract tests against the same digest. A note does not change a label.

### 11.1 What the gateway gives the product

| Capability | Why the product wants it | Label |
|---|---|---|
| A stable release to pin: gateway v2.9.2 | A fixed version to build and test against | Verified (tag) |
| Apache-2.0 licence for the whole repository; commercial hosting, modification and embedding are permitted. This is a reading of the licence file, not legal advice. | BDRouter can run it commercially | Verified (main; identifier present at tag) |
| Adapters for many AI providers behind one request format: 42 built-in provider identifiers, plus custom providers defined over a base type with their own base URL | A wide catalog without writing a client per provider | Verified (main), not compared with the tag |
| OpenAI-style native routes for chat completions, embeddings and model listing. Support differs per provider, and the vendor's capability matrix is out of date in places. | The basis of BDRouter's OpenAI-compatible API | Verified (main; identifier present at tag) |
| Token usage returned inline with each response, including cached and reasoning token details | Core can price each request itself | Verified (main; identifier present at tag) |
| For providers that speak the OpenAI wire format: usage is requested upstream on every stream and delivered in one final chunk | Streaming requests can be billed exactly | Verified (tag) |
| The same streaming usage behaviour for other provider families (for example Anthropic, Gemini, Bedrock) | Needed before such a provider can be listed | Unverified; covered only by the per-model smoke test CT-17 |
| Retries against the same provider with provider-key rotation (off by default; the recommended BDRouter setting is one retry) | Fewer transient failures reach the customer | Verified (tag) for the default; Verified (main) for the mechanism |
| Request log records readable over the gateway's management API: tokens, cost, status | Evidence for deferred settlement and reconciliation | Verified (tag) for the endpoints |
| For a stream that the gateway itself ends on its deadline or idle timeout, the usage billed so far is reported inline with the error; non-streaming timeouts and cancels record no usage. On a client disconnect during a stream the gateway cancels the upstream call and may record usage, partly estimated, in its logs; the estimate is skipped when no chunk had been received or when the model's cancel billing is marked as none | Some requests that end abnormally can still be settled from gateway data; the others are released and the cost absorbed, which is why drain is the default (ADR-15, ADR-16) | Verified (tag). Observed by CT-08 and CT-22: the estimate also appears with content logging disabled. Observed by CT-09 and CT-26: on the request deadline a stream reports no usage; only the idle timeout does |
| Errors classified by fault domain (caller, policy, provider, gateway) | Core can decide who is at fault, and therefore whether to charge | Verified (tag). Observed by CT-06 and CT-18, which failed: an error passed on from a provider carries no class, so Core derives it from the status |
| Configuration as a file with environment references for secrets, which can be made authoritative at every start | Gateway configuration as reviewed code, no secrets in the file | Verified (tag). Observed by CT-21, which failed: a few settings changed at run time survive a restart, and changing the gateway credential has no overlap by default |

### 11.2 What the gateway does not give the product

| Missing or unsuitable | Product consequence | Label |
|---|---|---|
| The gateway does not return its computed cost to the caller: no cost header and no cost field, unless the provider itself reported one | Core must price every request itself (ADR-07) | Verified (main; identifier present at tag) |
| Gateway budgets are post-paid caps in USD held as floating-point numbers, with no currency field, no hold and no estimate of the incoming request; concurrent requests can overshoot them | They cannot implement a prepaid BDT wallet; Core owns the wallet and the reservation (ADR-05, ADR-08) | Verified (main; identifier present at tag) |
| No customer-facing idempotency feature; a repeated request identifier is silently dropped from the logs | Core generates a unique identifier for every upstream call (ADR-12) | Verified (tag). Observed by CT-10, which failed: it can also overwrite the finished record |
| No webhook for per-request usage (webhooks exist only for asynchronous job events) | Core reads usage inline and fetches evidence by polling | Verified (main; identifier present at tag) |
| Clustering, high availability and synchronisation between nodes | One gateway replica in v1; a single point of failure for inference (NFR-AVAIL-01) | Enterprise-only |
| The open-source edition keeps configuration, credential profiles and counters in process memory, with no synchronisation between processes | Several replicas would each enforce limits independently and overwrite each other's state | Verified (main) |
| Multi-node operation of the open-source edition on a PostgreSQL configuration store | Not usable; the vendor's own documentation calls it unsupported | Docs-only |
| Role-based access control, administrator API keys, single sign-on, audit logs, alerting, guardrails, vault secret backends, adaptive load balancing, circuit breaker | BDRouter builds its own staff roles, approvals and audit log in Core and does not rely on any of these | Enterprise-only |
| Administration of the open-source edition is protected by one administrator username and password | The credential is held by one Core process only, and the gateway is never exposed | Verified (tag) |
| One listener serves inference, the management API, the dashboard and metrics; there is no separate administration port, no TLS, and no switch to disable the dashboard | The gateway must stay on a private network behind Core (ADR-02) | Verified (main; identifier present at tag) |
| Callers can change gateway behaviour with request headers and a `fallbacks` body field | Core forwards no customer header and validates bodies against an allow-list (ADR-13) | Verified (main; identifier present at tag) |
| Isolation between BDRouter's customers for stateful objects (files, batches and similar). The gateway scopes such objects to the virtual key that created them, and BDRouter uses one shared credential profile for all customers | Files, batches, stored responses, asynchronous jobs and realtime are not offered (ADR-06) | Verified (main) |
| A moderation endpoint | Not offered | Not supported (absence read on main; identifier checked at the tag) |
| Semantic caching on plain Valkey: the semantic cache needs a vector store, and Valkey without a search module does not work | No semantic cache in v1 (ADR-24) | Not supported with plain Valkey; Verified (main; identifier present at tag) |
| Loading custom plugins into the stock image: only Go shared-object plugins are loaded and the stock image is statically linked, so a plugin needs a self-built gateway binary | BDRouter uses no gateway plugin (ADR-03) | Verified (main; identifier present at tag) |
| Vendor performance figures (tens of microseconds of overhead at thousands of requests per second, measured by the vendor against mocked providers) | Not used for any BDRouter target (NFR-PERF-04) | Unverified |
| Whether the published v2.9.2 image is signed | The image is pinned by digest and will be mirrored once the owner confirms the location; signing is not relied on. A check of the two registries in Phase 1 found no signature | Unverified |

### 11.3 Product risks that come with the dependency

| Risk | What the product does about it | Label of the underlying fact |
|---|---|---|
| The gateway releases often, and a patch release has contained breaking changes | Pin by version and digest; upgrade only through the contract tests (ADR-26) | Docs-only |
| An unreleased version 3.0.0 on the main branch changes interfaces and defaults | HTTP-only integration behind one adapter limits the impact (ADR-03, ADR-04) | Verified (main) |
| The gateway's vendor-maintained data sheets (prices and model parameters) influence what it sends to providers, and both must be reachable on the first start with an empty database | Pin BDRouter-held copies of both data sheets; updating them is a reviewed change. Observed by CT-01: the gateway starts from copies mounted as files, without internet access. The copies are the vendor's five-model sample; the full data sheets must be pinned before a real model is configured | Verified (main; identifier present at tag) |
| A compatibility feature that is on by default can drop or rewrite request parameters, including the output-token limit that bounds the cost of a request | All compatibility switches are set to off, and Core treats any reported drop or conversion as a gateway fault (ADR-08; contract test CT-20) | Verified (tag). Observed by CT-20, which failed: with all switches off, a limit below 16 still becomes 16, and some reasoning models lose sampling parameters, both without a report. Observed by CT-29: a forced tool choice and some values of the reasoning effort are changed for some model names without a report, so Core refuses them |
| Every gateway fact was read in Phase 0, not executed | The contract tests (CT-01 to CT-30) run against the pinned image before implementation relies on a fact. Of the 25 tests of Phase 1, 11 deviated from the reading, and 10 do so since Phase 2; of the two tests that Phase 4 added, one deviates. The consequences are in DEVELOPMENT_ROADMAP.md section 7.5. Every upgrade repeats the tests | — |
| One faulty provider answer (a negative token count) can stop the gateway for all customers | Since Phase 2 the gateway plugin that fails is switched off (P1-05, working default), and the gateway restarts by itself. Core never charges an impossible count as reported; it uses an estimate (working default, OD-03) | Observed by CT-13, which failed in Phase 1 and passes with the plugin off |
| One provider-native route of the gateway ignores the lock-down once a built-in OpenAI provider is configured | The gateway gets a path-filtering proxy in front of it before such a provider is configured | Observed by CT-14, which failed |
| The name "Bifrost" is the vendor's; the Apache-2.0 licence grants no trademark rights | Owner decision on any use of the name in marketing (OD-16) | Verified (main; identifier present at tag) |

In one sentence: the gateway gives BDRouter provider reach and protocol normalisation; BDRouter builds
identity, limits, pricing, the wallet, billing, staff controls and the audit trail itself, and would keep all
of them if the gateway were replaced.

## 12. Owner decisions OD-01 to OD-17

This table is the home of the owner-decision list. The other six documents refer to these identifiers and
must not resolve any of them by assumption. For each decision the table gives the options that the design
can support, the recommendation, and what the decision blocks. **A recommendation is not a decision: the
owner decides.** Where the roadmap does not name a blocking phase explicitly, the "Needed before" column is a
proposal derived from the phase contents in section 5.3.

| ID | Decision needed | Options the design supports | Recommendation | Needed before |
|---|---|---|---|---|
| **OD-01** | The wallet currency, and who sets the exchange rate and its spread. | (a) A BDT wallet; model prices stay in USD and are converted at request time with a versioned, staff-managed rate (mid rate plus spread). (b) Another wallet currency; the schema is currency-agnostic. | (a) BDT (ADR-11). The rate and spread are proposed and approved by staff through the approval workflow. Needs confirmation from finance and legal advisers. | Any real price, exchange rate or top-up. Phase 4 is built on (a) as a working default: any rate needs an approval, one person may move it by at most 5 %, and a rate older than 168 hours stops inference. These two numbers await the owner. |
| **OD-02** | What happens to the charge when a customer disconnects during a request. | (a) **Drain**: the provider call finishes and the customer pays for the exact usage, including output they did not receive, bounded by the output cap. (b) **Cancel**, per model: the upstream call is stopped and the customer pays an estimate; allowed only for models whose cancel billing is verified. | Drain as the default everywhere; cancel as an explicit per-model opt-in after verification (ADR-16). | Phase 2 exit for the default (Phase 2 builds drain meanwhile); before any model is switched to cancel; before customer-facing terms are written. |
| **OD-03** | The charging policy: confirm each row (success, zero usage, provider error, platform error, timeouts, disconnects, truncated streams, retries, content-filter refusals, invalid BYOK credential). | Accept the recommended defaults, or change individual rows. | The defaults in BILLING_DESIGN.md: charge reported or evidenced usage of correctly dispatched requests; never charge platform faults; estimates only where permitted and always flagged. | Phase 2 (settlement behaviour) for the rows it implements; all rows before the private beta in Phase 5. |
| **OD-04** | The payment gateway or gateways for BDT, merchant onboarding, and the minimum top-up amount. | Stay on manual top-ups; or integrate one or more gateways. Candidates to **evaluate**, with nothing verified or assumed about any of them: SSLCommerz, bKash, Nagad, aamarPay, ShurjoPay, PortWallet. | Launch on the manual top-up claim. No particular gateway is recommended; the choice needs an evaluation of fees, settlement, interfaces and onboarding that has not been done. | Phase 7 (gateway). The minimum amount is needed before the first real top-up in Phase 5, together with the receiving account and instructions for manual top-ups (open question Q2 in section 15). |
| **OD-05** | VAT or other tax treatment of top-ups and usage, and the format of invoices and receipts. | The amount model supports a tax component on a payment (paid = credited + tax) or none. | Obtain an accountant's or lawyer's opinion. Until decided, tax is recorded as zero and no invoice feature is built. | Accepting real payments (Phase 5 private beta); any invoice or receipt feature. |
| **OD-06** | The refund policy, promotional or sign-up credit, and credit expiry. | Refunds: the mechanism supports refunds against a single payment up to the refundable balance; the policy (when, how much, how fast) is open. Promotional credit: none, or granted by rule. Expiry: none, or time-based. | No automatic sign-up or promotional credit and no expiry in v1; goodwill credits by staff approval; a goodwill credit or credit-direction adjustment is non-refundable unless its approval payload explicitly marks it refundable. The refund policy is written by the owner. | Phase 6 start (refunds and goodwill credits); the customer-facing policy text before the private beta. |
| **OD-07** | Launch providers and models. | Any provider and model for which a real account exists (OD-13), whose billing dimensions v1 can price, and which passes the per-model smoke test CT-17. | Start with a small set. Gateway behaviour is best verified for providers that speak the OpenAI wire format; other provider families are Unverified until CT-17 passes for them. | Activating any real model; the private beta in Phase 5. Phases 1 to 4 use a mock provider. |
| **OD-08** | Whether to offer BYOK, and its fee model. | Do not offer it; offer it without a fee; offer it with a platform fee defined by fee rules. | Managed credits first; decide on BYOK after v1 is proven. The design (a separate gateway instance, an encrypted credential vault) is agreed in outline so that the decision is not blocked by architecture. | Phase 8. |
| **OD-09** | What "marketplace" means beyond a public model catalog. | (a) A public catalog of models with prices, operated by BDRouter only. (b) Additionally third-party provider listings, reviews, or revenue share. | (a) for v1; this is what every document assumes. | Confirmation of (a) before Phase 4 is closed; Phase 4 is built on (a) as a working default. If (b), the catalog phases (4 and 5) and the data model must be re-planned first. |
| **OD-10** | The licence for this public repository, and whether the code should stay public. | An open-source licence, a source-available licence, or a private repository with no public licence. | No specific licence is recommended; it is a business and legal choice. Decide before or during Phase 1, because the repository is already public and code published without a licence is "all rights reserved" by default. Core does not copy gateway code (integration is over HTTP), so the gateway's licence does not dictate the choice; confirm with a lawyer. | Does not block Phase 1 work. The `LICENSE` file is added as soon as the owner decides; until then its absence is listed as outstanding in each phase report. |
| **OD-11** | The hosting target, region and deployment model. | Open. The design assumes only Docker; the first deployment is a single host with Compose. | No vendor is recommended. Decide once the target scale (OD-15) and any data-location requirements (OD-14) are known. | The first staging deployment (milestone of Phase 2); a public HTTPS origin for Phase 7; the production plan in Phase 9. |
| **OD-12** | The transactional email provider and sender domain; whether to offer SMS or phone sign-up. | Any provider behind the mail port; SMS or phone sign-up only if decided. | Build against the mail port with the development adapter; choose a provider before real customers sign up. SMS and phone sign-up are not in v1 unless the owner decides otherwise. | Real customer email (private beta in Phase 5). Phase 3 works with the development adapter. |
| **OD-13** | Provider procurement: how provider accounts are funded in USD from Bangladesh, by which legal entity, and each provider's terms on resale and supported regions. | Open. To be established with the bank, a lawyer and each provider's terms. | Treat this as a precondition of the managed-credits product and start it early; it is independent of engineering. | CT-17 and activating any model; the private beta in Phase 5. |
| **OD-14** | Data-retention periods, the privacy policy, and whether any customer identity verification (KYC) is required. | Accept the proposed retention defaults in SECURITY.md or set others; KYC: none, or as required. | Obtain a legal review; nothing is asserted about the applicable rules. Content is not retained in any option. | Real customers (private beta in Phase 5); launch readiness in Phase 9. |
| **OD-15** | The target scale: requests per second and number of tenants. | Open. | Give a first estimate early, even a rough one, so that latency and capacity targets (NFR-PERF-01) can be set; refine after the private beta. | The load test in Phase 9 (CT-15); sizing for OD-11. |
| **OD-16** | Use of the Bifrost name in marketing. | No use of the name; a factual mention; a use agreed with the vendor. | Do not use the name or logo in marketing until a lawyer has confirmed what is permissible: the Apache-2.0 licence grants no trademark rights. | Public launch material. No engineering phase is blocked. |
| **OD-17** | Staffing for maker-checker: who the approvers are. | Two or more staff with approving roles; or single-operator mode with a daily amount cap and a daily review. | At least two approvers before real money is handled. Single-operator mode is a temporary exception. | Real-money operations in Phase 5. Phase 3 built both modes. Since Phase 4 some changes of prices, rates and two settings cannot be approved by a single operator at all (FR-PRICE-07, FR-ADM-13; working defaults), so with one staff member no first price can be approved. |

## 13. Out of scope

Section 5 lists what the product does not offer in v1. This section lists what is outside this document set
or outside the product altogether.

| Out of scope | Note |
|---|---|
| Application code, production deployment, and choosing or configuring a domain, server or hosting provider in Phase 0 | Phase 0 is documentation only. |
| Selecting a payment gateway, and any statement about gateway fees, settlement or interfaces | Owner evaluation under OD-04. |
| Legal, tax, banking or regulatory advice | OD-05, OD-13, OD-14, OD-16. The documents flag where advice is needed and assert nothing. |
| Statutory accounting | The ledger is an operational sub-ledger; mapping to the company's books is an accountant's decision. |
| Hosting, training or fine-tuning models | BDRouter resells access to providers' models. |
| Storing, searching or analysing prompt and response content | Excluded by principle (ADR-25). |
| Content moderation or guardrail features of BDRouter's own | The gateway's guardrails are *Enterprise-only* and it has no moderation endpoint *(Not supported; absence read on main, identifier checked at the tag)*; none is planned in v1. Providers' own content filters apply, and the finish reason is passed to the customer. |
| Exposing the gateway's dashboard, management API, or its other open-source features (MCP gateway, prompt repository, relays, asynchronous inference; their presence in the open-source edition is *Verified (main; identifier present at tag)*) to customers | Not configured; the gateway is private. |
| The gateway's commercial edition | Not assumed anywhere. It is listed only as one later option for data-plane high availability. |
| Using the gateway's virtual keys, budgets or rate limits to represent BDRouter customers | Customer identity and limits are Core's (ADR-05, ADR-06). |
| Credit lines, post-paid billing, subscriptions | The product is prepaid. |
| Customer impersonation by staff | Not in v1 (ADR-31). |
| Native mobile applications and BDRouter-branded client libraries | Customers use existing OpenAI-compatible clients. Not planned in this document set. |

## 14. Glossary

| Term | Meaning |
|---|---|
| **Absorbed cost** | Provider cost that BDRouter pays and does not charge to the customer, for example for a stream the provider truncated. Recorded per request, separately from provider cost; the total provider cost of a request is the sum of the two. |
| **ADR** | Architecture decision record. ADR-01 to ADR-32 are defined in ARCHITECTURE.md. |
| **Admin API** | The staff API under `/admin/v1`, on a separate listener. |
| **API key** | A BDRouter credential for the Inference API, format `bdr_live_<key_prefix>_<secret><checksum>`. |
| **Approval request** | A record of a financially sensitive staff action that a different staff member must approve before it takes effect. |
| **Available amount** | Wallet balance minus the amount reserved by open holds. |
| **Basis point (bps)** | One hundredth of one percent. Markups, spreads and safety margins are expressed in basis points. |
| **BF** | A fact about Bifrost established by reading its source in Phase 0 or, from BF-73, by a contract test. BF-01 to BF-77 are listed in ARCHITECTURE.md with their verification labels. |
| **Bifrost OSS** | The open-source edition of the Bifrost AI gateway (Apache-2.0), used as BDRouter's private data plane. Also called "the gateway" in this document. |
| **BYOK** | Bring your own key: a request served with the customer's own provider key. Later phase. |
| **Cancel** | A disconnect policy: the upstream call is stopped when the customer disconnects, and an estimate is charged. Opt-in per model. |
| **Capture** | Turning all or part of a hold into a charge: a ledger transaction that debits the customer's wallet. |
| **Catalog** | Core's list of providers, provider models, public models and routes. Its public part is the marketplace. |
| **Contract test (CT)** | A test that runs the pinned gateway image against a mock provider to confirm a behaviour the design relies on. CT-01 to CT-30. |
| **Core** | BDRouter Core, the Go service that owns all business logic and is the public entry point for inference. |
| **Cost-plus** | A list-price mode: provider cost multiplied by one plus a markup. |
| **Data plane** | The component that carries requests to providers: the gateway. |
| **Drain** | (1) A disconnect policy: the provider call is allowed to finish and exact usage is charged. (2) Drain mode: a system setting under which new inference requests are refused while in-flight requests finish, used for gateway restarts. |
| **Estimated charge** | A charge based on an estimate of usage and not on provider-reported usage. Always flagged. |
| **Evidence** | The gateway's log record of a request (tokens, status, cost), fetched over its management API. Used for deferred settlement and reconciliation; never a financial record by itself. |
| **Exchange rate (FX rate)** | The versioned USD-to-wallet-currency rate customers are charged at: a mid rate plus a spread. |
| **Gateway credential profile** | A static credential declared in the gateway's configuration that selects which providers, models and platform keys a request may use. In the gateway's own terms, a virtual key. v1 has one, named `managed-default`. |
| **Goodwill credit** | A credit granted to a wallet by staff through an approval. Non-refundable unless the approval explicitly marks it refundable. |
| **Hold (reservation)** | An amount set aside on a wallet for one request before it is dispatched. Not a ledger entry. States: held, captured, released, expired. |
| **Inference API** | The OpenAI-compatible customer API under `/v1`. |
| **Invariant (I1 to I9)** | A rule the data must always satisfy, checked by a constraint or by reconciliation. Listed in DATABASE_SCHEMA.md. |
| **Ledger** | The immutable, append-only double-entry record of every money movement. |
| **List price** | The public price of a model in USD per 1,000,000 tokens, before currency conversion. |
| **Maker-checker** | A control in which one person requests an action and a different person approves it. |
| **Managed credits** | The v1 key mode: requests are served with BDRouter's provider keys and paid from the wallet. |
| **Management API** | The customer console API under `/api/v1`, authenticated by session cookie and CSRF header. |
| **Manual top-up claim** | A customer's statement that they transferred money, with the transaction reference, which finance staff verify before the wallet is credited. |
| **Micros** | Integer millionths of a currency unit. 1 BDT = 1,000,000 micros. |
| **Mobile financial service (MFS)** | A mobile-phone-based payment service. Used here only as a generic term for one manual top-up method. |
| **Model** | A public catalog entry with a slug that customers use as the `model` value. |
| **OD** | Owner decision. OD-01 to OD-17 are listed in section 12. |
| **Organization** | The owner of everything billable: wallet, API keys, usage. v1 has personal organizations only. |
| **Output cap** | The hard upper limit on output tokens that Core sends with every request; it bounds the worst-case cost. |
| **Overage** | The amount by which an actual charge exceeded its hold. |
| **Platform key** | A provider API key owned by BDRouter, held only in the gateway's configuration. |
| **Provider** | A company whose AI models are reached through the gateway. |
| **Provider cost** | What BDRouter owes a provider; cost of goods sold. As a stored per-request figure it is the provider cost of the usage the customer was charged for (zero when nothing was charged); cost that is not charged is recorded as absorbed cost. |
| **Provider model** | A specific upstream model at a provider, with its limits, capabilities and verification flags. |
| **Reconciliation (R1 to R6)** | Scheduled comparisons: R1 ledger integrity; R2 request settlement completeness; R3 Core usage against gateway evidence (with R3b: gateway records that match no Core request); R4 provider cost against provider invoices; R5 payments against gateway settlement reports; R6 margin. |
| **Release** | Closing a hold without a charge, or returning the unused part of a hold. |
| **`request_id`** | The customer-visible identifier of an inference request, returned as `x-request-id`. |
| **Route** | The mapping of a public model to one provider model through one gateway credential profile. Exactly one active route per model in v1. |
| **Settlement** | Closing a hold after a request: charge actual usage, release the rest, write the usage record and the ledger transaction. |
| **Single-operator mode** | A temporary exception to maker-checker while exactly one active staff user exists, with a daily amount cap and a daily review. It never covers a price or exchange-rate change beyond the configured percentage, nor the other cases of FR-PRICE-07. |
| **Spread** | The margin added to the mid exchange rate, in basis points. |
| **TOTP** | Time-based one-time password, the second factor used for sign-in. Optional for customers, mandatory for staff. |
| **Usage record** | The per-request system of record: tokens, usage source, provider cost, list price, charge. |
| **Usage source** | Where a request's token counts came from: provider-reported, gateway-reported, gateway-estimated, Core estimate, or none. |
| **Valkey** | An in-memory data store used for rate limits, a short-lived authentication cache, concurrency leases and hints. Never trusted for money. |
| **Virtual key** | The gateway's own credential type (prefix `sk-bf-`). BDRouter uses virtual keys only as gateway credential profiles, never as customer identities. |
| **Wallet** | An organization's prepaid balance in the wallet currency. |

## 15. Open questions and owner decisions

**Owner decisions.** All seventeen owner decisions (OD-01 to OD-17) are relevant to this document, because
this document is their home. They are listed in full, with options, recommendation and what each blocks, in
[section 12](#12-owner-decisions-od-01-to-od-17). The decisions that the earliest work needs or benefits
from are:

| Decision | Why it comes first |
|---|---|
| OD-10 (repository licence) | Recommended before or during Phase 1: the repository is already public, and code published without a licence is "all rights reserved" by default. It does not block Phase 1 work; the licence file is added as soon as the owner decides. |
| OD-11 (hosting target) | Needed for the first staging deployment, the milestone of Phase 2, which is carried forward until then. |
| OD-03 (charging policy) and OD-02 (disconnect policy) | Shape the settlement behaviour. Phase 2 is built with the recommendations as working defaults and cannot be closed before the owner confirms or changes them. |
| OD-13 (provider procurement) and OD-07 (launch providers and models) | Have long lead times outside engineering and gate the private beta. |
| OD-01 (wallet currency) | BDT is the recommendation used as the working basis throughout (ADR-11); the owner decides, and confirmation is needed before real prices and exchange rates are configured. Phase 4 built the functions for them without waiting. |
| OD-17 (staffing for approvals) | Decides whether real-money operations start with two approvers or with the single-operator exception. |

**Further open questions.** These are not owner-decision identifiers; they are product questions that this
document leaves open and that should be answered during the owner review or in the phase named. A row
marked "Settled" has been decided by the design; it is kept so that the question numbers stay stable.

| # | Question | Where it is settled |
|---|---|---|
| Q1 | Settled: v1 is the scope of Phases 1 to 6, hardened in Phase 9. The v1 launch gate is the review at the end of Phase 9, which can follow Phase 6 directly. A private beta, possible from Phase 5, is a milestone before that gate. Phases 7 and 8 may come before or after it. | The conventions at the top of this document and section 5.3; [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md), section 2.2. Passing each gate remains the owner's decision. |
| Q2 | What exactly do customers see for a manual top-up: the receiving account, the instructions, the minimum amount, and the expected time to credit? The receiving account is not covered by any owner-decision identifier yet; it belongs with OD-04. | Owner; before Phase 5 |
| Q3 | Settled: every price and exchange-rate version needs an approved request; a small change may be approved under the single-operator exception while it applies, and a change beyond the configured percentage can never be: it needs a second, different staff user (FR-PRICE-07). Built in Phase 4; the percentage of 5 % is a working default. | BILLING_DESIGN.md section 3.6 |
| Q4 | Should the public catalog show an indicative BDT price next to the USD list price? The charge is always computed from the USD price and the exchange rate in force at the time of the request, so a displayed BDT price can only be indicative. | Before Phase 5 |
| Q5 | Who writes the customer-facing terms: terms of service, acceptable-use policy, privacy policy, refund policy, and the disclosure that prompts are sent to providers? | OD-06, OD-14; before the private beta |
| Q6 | Are hypotheses H1 to H8 in section 2 true? None has been validated. | Owner; before and during the private beta |
| Q7 | Which target values apply to the proposed success metrics in section 9? | After the private beta produces a baseline; OD-15 |
| Q8 | Settled: v1 has no self-service endpoint for email change or account deletion. Account deletion is a staff-run procedure (SECURITY.md section 12.6) available from Phase 5, before any private beta; the self-service versions are Later (FR-AUTH-14, FR-AUTH-15). | Only the sufficiency of the procedure remains, under OD-14 |
| Q9 | Does the owner accept the nine proposals from Phase 1 (P1-01 to P1-09), the working defaults of Phase 3 (P3-01 to P3-17) and those of Phase 4? All choices of Phases 3 and 4 and some of the proposals of Phase 1 are built as working defaults. Of the proposals, customers would notice these: the smallest output limit of 16, the two stored fragments that the privacy statement would have to name, and the refusal of sampling parameters for some reasoning models. | Owner: P1-01, P1-02, P1-04 and P1-08 at the Phase 1 review, the others at the dates given in [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md), section 12.3. The open questions are in section 8 of [PHASE2_REPORT.md](./PHASE2_REPORT.md), in sections 7 and 8 of [PHASE3_REPORT.md](./PHASE3_REPORT.md) and in [PHASE4_REPORT.md](./PHASE4_REPORT.md) |
