# BDRouter — Security Architecture and Risk Register

| Field | Value |
|---|---|
| Status | Draft for owner review |
| Phase | 0 (architecture planning); updated in Phases 1 to 4 |
| Date | 2026-12-20; Phase 1, Phase 2 and Phase 3 notes added 2026-12-24; the database role of staff (P3-16) and the Phase 4 notes added 2026-12-25 |
| Related | [PRD](./PRD.md) · [ARCHITECTURE](./ARCHITECTURE.md) · [DATABASE_SCHEMA](./DATABASE_SCHEMA.md) · [API_SPECIFICATION](./API_SPECIFICATION.md) · [BILLING_DESIGN](./BILLING_DESIGN.md) · [DEVELOPMENT_ROADMAP](./DEVELOPMENT_ROADMAP.md) |

## Purpose and scope

This document describes how BDRouter is meant to be secured: what has to be protected, where the trust boundaries
are, which controls are required at each boundary, how secrets are handled, what is logged and detected, and which
security risks remain open. It is a design document. The repository holds a development environment, CI workflows,
migrations, contract tests of the gateway and a Core that bills chat requests, streamed or not, against a mock
provider. Since Phase 3 it also holds customer accounts, API keys, limits, staff accounts with approvals, the audit
chain and a staff console, and since Phase 4 the catalog, prices, settings and a watch over the gateway. The console
pages for customers are not built, and neither is the staging milestone of Phase 2. There is still no production
server, domain, hosting environment, payment gateway, provider account, email provider or customer. A control below is
a requirement, not a description of something that runs, unless a note marked **Phase 1 status** to **Phase 4 status**
says that it exists. Nothing here assumes a domain or a server; base URLs are written as placeholders such as
`{INFERENCE_BASE_URL}`.

Every number that Phase 3 or Phase 4 chose is a **working default, awaiting the owner**. This holds for all lifetimes,
limits, waits, counts and intervals below, also where the words are not repeated. What a note of Phase 4 says about
the gateway was tested against the pinned image with the mock provider, never against a real provider: CT-17 has not
run.

This document owns the security architecture, the secrets inventory, the privacy and data-retention
proposals, the abuse-response procedure and the security risk register. Topics owned by other documents
(component design, schema, API contracts, billing rules, roadmap) are summarised in a few sentences and
linked.

### Conventions used in this document

| Prefix | Meaning | Defined in |
|---|---|---|
| ADR-xx | An architecture decision | [ARCHITECTURE.md](./ARCHITECTURE.md) |
| BF-xx | A fact about Bifrost established by reading its source code or, from BF-73, by a contract test | [ARCHITECTURE.md](./ARCHITECTURE.md) |
| CT-xx | A contract test that must pass against the pinned Bifrost image before the design relies on a BF fact | [ARCHITECTURE.md](./ARCHITECTURE.md) |
| OD-xx | A decision that only the owner can take | [PRD.md](./PRD.md) |
| I1–I9 | Financial invariants | [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md) |
| R1–R6 | Reconciliation jobs | [BILLING_DESIGN.md](./BILLING_DESIGN.md) |
| TB-x, SR-xx | Trust boundaries and security risks, numbered locally in this document | sections 2 and 17 |

"v1" and "first release" mean the same thing: the first release offered to customers, as scoped in
[PRD.md](./PRD.md), that is the scope of Phases 1 to 6 of
[DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md), hardened in Phase 9. Phase 7 (payment gateway) and
Phase 8 (BYOK) are increments that depend on owner decisions OD-04 and OD-08 and may come before or after
the v1 launch gate. "later" means designed for but not part of v1.

Every statement about what Bifrost does carries one of these verification labels:

| Label | Meaning |
|---|---|
| Verified (tag) | Read in the source of the pinned release, gateway v2.9.2 (tag `transports/v2.9.2`) |
| Verified (main; identifier present at tag) | Read on the `main` branch; the same identifiers were found at the release tag |
| Verified (main) | Read on the `main` branch only; not compared with the release tag |
| Docs-only | Stated in Bifrost's documentation; not confirmed in code |
| Unverified | Not confirmed; must not be relied on |
| Enterprise-only | Exists only in the closed Bifrost Enterprise module; not available to BDRouter |
| Not supported | Does not exist in Bifrost OSS |

"Verified" always means "read in source code". Nothing was built or executed in Phase 0. The `main` branch is
not the release (it is a pre-v3.0.0 tree that differs from the tag in many files), so every Bifrost-dependent
control is backed by a contract test (CT-xx) that turns a reading into a tested fact during Phase 1.

A fact that running the gateway confirmed or contradicted keeps its Phase 0 label and gains a note marked
**Observed in Phase 1**, or **Observed by CT-xx** when a contract test established it. All these observations were
made on 2026-12-24 on the image `maximhq/bifrost:v2.9.2` with the digest
`sha256:1d0a243bf1d1c3e52c4673e0b8a0fca937774c3172e46023d1b5865cde76352e`. A note without a test id is a single
observation and not a contract-test result. A contract test with a deviation is a failure, also when its
consequence was defined in advance; section 7.13 gives the outcomes.

The overview tables in sections 2, 3, 17 and 19 repeat Bifrost facts in short form. The label for each fact
is given where the fact is explained, mainly in sections 6 and 7.

## Table of contents

1. [Scope, security objectives and principles](#1-scope-security-objectives-and-principles)
2. [Assets and trust boundaries](#2-assets-and-trust-boundaries)
3. [Threat model](#3-threat-model)
4. [Authentication](#4-authentication)
5. [Authorization](#5-authorization)
6. [Inference path security](#6-inference-path-security)
7. [Bifrost hardening and isolation](#7-bifrost-hardening-and-isolation)
8. [Network architecture](#8-network-architecture)
9. [Data stores](#9-data-stores)
10. [Secrets management](#10-secrets-management)
11. [Cryptography requirements](#11-cryptography-requirements)
12. [Privacy and data protection](#12-privacy-and-data-protection)
13. [Abuse and fraud controls](#13-abuse-and-fraud-controls)
14. [Audit and detection](#14-audit-and-detection)
15. [Supply chain and public-repository rules](#15-supply-chain-and-public-repository-rules)
16. [Operational security](#16-operational-security)
17. [Security risk register](#17-security-risk-register)
18. [Financial risks](#18-financial-risks)
19. [Security work per roadmap phase](#19-security-work-per-roadmap-phase)
20. [Open questions and owner decisions](#20-open-questions-and-owner-decisions)

---

## 1. Scope, security objectives and principles

### 1.1 System in scope

BDRouter has three components (ADR-01):

- **BDRouter Core** — one Go binary named `bdrouter` with the subcommands `edge` (public inference
  ingress), `api` (customer management API and payment webhooks), `admin` (staff admin API on its own
  listener), `worker` (background jobs), `migrate`, `staff` (operator command line) and `serve` (all
  listeners and the background jobs in one process, for development only). In a split deployment these run as the
  containers `core-edge`, `core-api`, `core-admin` and `core-worker`.
- **Bifrost OSS** — an open-source AI gateway used as a private data plane (container `bifrost`). It holds
  the platform's AI provider keys and talks to the AI providers.
- **Two Vue 3 + TypeScript frontends** — `apps/web` (customer console and public catalog, container `web`)
  and `apps/admin` (staff console, container `admin`).

Data stores are PostgreSQL (one server, two databases: `bdrouter` for Core and `bifrost` for Bifrost) and
Valkey (rate-limit counters and short-lived caches). The component design is described in
[ARCHITECTURE.md](./ARCHITECTURE.md).

In scope: the v1 design above and the development Docker Compose environment. Payment gateway integration
and "bring your own key" (BYOK, where a customer supplies their own provider key) are later phases; their
security requirements are stated here so the shape is agreed early. Out of scope: the production topology
(it depends on the hosting decision, OD-11) and any legal conclusion (section 12.5).

### 1.2 Security objectives

| # | Objective | What failure looks like |
|---|---|---|
| 1 | **Money integrity.** Wallet value is created, moved or consumed only through the double-entry ledger, exactly once per event. | Double spend, double charge, free inference, staff-created balance without approval |
| 2 | **Tenant isolation.** An organization can read and change only its own keys, wallet, usage and requests. | One customer sees or spends another customer's resources |
| 3 | **Protection of provider credentials.** Platform provider keys (and later customers' BYOK keys) never leave the component that needs them. | A leaked provider key is used outside BDRouter at the platform's or the customer's cost |
| 4 | **Content confidentiality.** Prompts and completions are relayed but never stored by BDRouter (ADR-25). | Customer content found in a database, a log or a backup |
| 5 | **Bounded exposure.** The worst-case cost of any single request is known and reserved before it is dispatched. | A request costs the platform a multiple of what the customer can pay |
| 6 | **Accountability.** Every staff action and every security-relevant customer action is attributable and tamper-evident. | A balance changes and nobody can prove who did it |
| 7 | **Fail closed, degrade cleanly.** When a dependency is missing, BDRouter refuses work rather than guessing about identity or money. | Requests served without a price, a balance check or an authenticated key |
| 8 | **Public-repository hygiene.** The repository is public; it never contains secrets, customer data or operational detail useful to an attacker. | A credential or internal address is committed and indexed |

### 1.3 Security principles

1. **Core is the only public surface; Bifrost is never exposed.** ADR-02 puts Core in the inference path.
   The reasons are listed with their evidence in section 7.1.
2. **Positive allow-lists, never deny-lists.** Core builds every upstream request from scratch out of
   validated fields (ADR-13) and builds every customer response from typed data (ADR-04). Nothing is passed
   through because it "looked harmless".
3. **Core is the only financial source of truth** (ADR-05). Bifrost budgets, rate limits and cost figures are
   not used to protect customer money.
4. **Valkey is never trusted for money, identity or amounts** (ADR-18). Losing or corrupting it must not
   create money, lose money or grant access.
5. **Least privilege per process.** Each Core process receives only the secrets and network paths it needs
   (section 10.3). The internet-facing processes hold no gateway admin credential.
6. **Staff are a separate identity domain** (ADR-31): separate tables, listener, cookie and mandatory second
   factor; financially sensitive actions need a second person.
7. **Configuration as code for the gateway** (ADR-29). The gateway's configuration file is authoritative on
   every start; out-of-band changes are reverted and detected.
8. **Read is not tested.** A Bifrost behaviour read in source is treated as an assumption until its contract
   test passes against the pinned image.
9. **No hostnames, no secrets, no real data in the repository** (ADR-30 and section 15).

### 1.4 Decisions this document relies on

The table gives a one-line reminder of each architecture decision referenced below. The full text and
rationale are in [ARCHITECTURE.md](./ARCHITECTURE.md).

| Decision | One-line summary |
|---|---|
| ADR-01 | Three components: BDRouter Core, Bifrost OSS as a private data plane, and the Vue frontends |
| ADR-02 | Core is in the inference path; Bifrost is never exposed publicly |
| ADR-03 | Core talks to the stock, unmodified Bifrost image over private HTTP only; no fork, plugin, SDK import or SQL against Bifrost's database |
| ADR-04 | All Bifrost knowledge sits behind one adapter; gateway bytes (headers, bodies, stream frames, error messages) are never forwarded to customers |
| ADR-05 | Core is the only financial source of truth |
| ADR-06 | Bifrost virtual keys are routing and credential profiles, not customer identities; v1 has one static profile, `managed-default` |
| ADR-08 | Reserve, dispatch, settle for every billable request, with a hard output cap: exactly one cap field is sent upstream and `n` is 1 |
| ADR-12 | Core generates every upstream request id (`attempt_id`); customer-supplied ids never reach Bifrost |
| ADR-13 | Positive allow-list for headers and body; content URLs must be `data:` URIs in v1; responses are re-encoded; errors are Core-authored |
| ADR-14 | Core always sends an explicit `provider/model` and no `fallbacks` in v1 |
| ADR-16 | Customer disconnects are drained by default; cancelling the upstream call is a verified per-model opt-in |
| ADR-17 | The reservation row is the single settlement gate (one compare-and-set decides who may touch the wallet) |
| ADR-18 | Valkey is never trusted for money, identity or amounts |
| ADR-19 | One PostgreSQL server, two databases, separate roles, no cross grants |
| ADR-20 | Bifrost runs as a single replica in v1 |
| ADR-21 | Core is a modular monolith: one binary with the subcommands `edge`, `api`, `admin`, `worker`, `migrate`, `staff` and `serve` |
| ADR-22 | Payments sit behind a port; manual top-up is the launch path; a wallet is credited only after server-side verification |
| ADR-23 | BYOK (later) uses a separate Bifrost instance that holds no platform keys |
| ADR-25 | No prompt or response content is persisted by BDRouter |
| ADR-26 | Bifrost is pinned by version and image digest |
| ADR-27 | Three API surfaces with different contracts: inference (`/v1`), management (`/api/v1`), admin (`/admin/v1`) |
| ADR-28 | Organizations own everything billable; v1 ships personal organizations only |
| ADR-29 | Gateway configuration is config-as-code; changes need a restart under drain mode |
| ADR-30 | All hostnames and origins are configuration |
| ADR-31 | Staff identity is separate from customer identity |
| ADR-32 | Email is behind a port; no provider or sender domain is chosen |

---

## 2. Assets and trust boundaries

### 2.1 Trust boundaries

A trust boundary is a place where data crosses between parties that do not trust each other equally. The
boundaries are numbered TB-1 to TB-8 for use in the threat model (section 3).

```mermaid
flowchart LR
  subgraph PUB["Untrusted: internet"]
    CLIENT["Customer API clients"]
    BROWSER["Customer browsers"]
    PAYGW["Payment gateway - later"]
  end
  subgraph STAFFNET["Restricted: staff network"]
    STAFF["Staff browsers"]
  end
  subgraph EDGEZ["Edge zone"]
    PROXY["Reverse proxy, TLS termination"]
  end
  subgraph APPZ["Application zone: BDRouter Core"]
    EDGE["core-edge"]
    API["core-api"]
    ADMIN["core-admin"]
    WORKER["core-worker"]
  end
  subgraph GWZ["Gateway zone: private"]
    BIFROST["bifrost, holds provider keys"]
  end
  subgraph DATAZ["Data zone"]
    PG[("postgres: bdrouter and bifrost databases")]
    VALKEY[("valkey")]
  end
  subgraph EXT["External services"]
    PROVIDERS["AI providers"]
    MAIL["Mail provider - later"]
  end
  CLIENT -->|"TB-1: HTTPS, Bearer API key"| PROXY
  BROWSER -->|"TB-1: HTTPS, session cookie and CSRF token"| PROXY
  PAYGW -->|"TB-6: webhooks - later"| PROXY
  PROXY --> EDGE
  PROXY --> API
  STAFF -->|"TB-2: separate listener"| ADMIN
  EDGE -->|"TB-3: private HTTP, profile credential"| BIFROST
  WORKER -->|"TB-3: private HTTP, admin session, and the profile credential for probes and drift checks"| BIFROST
  WORKER -->|"TB-4: all Core processes"| PG
  EDGE -->|"TB-4: core-edge, core-api, core-admin"| VALKEY
  BIFROST -->|"TB-4: database bifrost only"| PG
  BIFROST -->|"TB-5: HTTPS, provider keys"| PROVIDERS
  API -->|"TB-6: server-side verification - later"| PAYGW
  API -->|"TB-7: later"| MAIL
```

For readability, two edges are drawn from one process only: every Core process connects to PostgreSQL, and every one
except `core-worker` connects to Valkey.

The eighth boundary, TB-8, is between the public source repository and the CI system that builds from it;
it is not a runtime path and is not drawn.

| Id | Boundary | Who is on each side | Why it matters |
|---|---|---|---|
| TB-1 | Internet ↔ reverse proxy ↔ `core-edge` / `core-api` | Anonymous callers, customers ↔ Core | The only public entry. Everything arriving here is hostile until authenticated and validated. |
| TB-2 | Staff network ↔ `core-admin` | Staff ↔ Core admin API | Staff can change prices, credit wallets and suspend organizations. |
| TB-3 | Core ↔ Bifrost | Core ↔ the component that holds provider keys | Bifrost's admin credential equals full control of the data plane; its inference port accepts a shared credential with no Core billing behind it. |
| TB-4 | Core ↔ PostgreSQL and Valkey; Bifrost ↔ PostgreSQL | Application ↔ state | PostgreSQL holds money and identity. Valkey is deliberately untrusted. |
| TB-5 | Bifrost ↔ AI providers | Platform ↔ third parties | Customer prompts leave the platform here; provider keys are used here. |
| TB-6 | Core ↔ payment gateway (later) | Core ↔ a third party that asserts "money was paid" | A forged or replayed assertion creates money. |
| TB-7 | Core ↔ mail provider (later) | Core ↔ a third party that carries reset links | Account recovery depends on it. |
| TB-8 | CI ↔ public repository | Anyone who can open a pull request ↔ the build pipeline | A public repository accepts changes from strangers. |

### 2.2 Assets

Sensitivity: **Critical** = compromise threatens the whole platform or all tenants; **High** = compromise
harms one or more tenants or the platform's money; **Medium** = limited, recoverable harm.

| Asset | Where it lives | Sensitivity | Main property to protect |
|---|---|---|---|
| Wallet balances, reservations, ledger | Database `bdrouter` | Critical | Integrity |
| Prices, FX rates, model routes | Database `bdrouter` | High | Integrity (a wrong price or rate is money creation) |
| Platform provider keys | Bifrost's environment; database `bifrost` | Critical | Confidentiality |
| Bifrost admin credential | Secret store; `core-worker` and `bifrost` environments | Critical | Confidentiality |
| Bifrost setup token | Secret store; `bifrost` environment only | Critical | Confidentiality |
| `BIFROST_ENCRYPTION_KEY` (protects secrets stored in database `bifrost`) | Secret store; `bifrost` environment | Critical | Confidentiality, availability (it cannot be rotated) |
| Gateway profile credentials (Bifrost virtual key values) | Secret store; `core-edge`, `core-worker` and `bifrost` environments | High | Confidentiality (a shared bearer for the platform keys behind the profile) |
| Customer API keys | Plaintext shown once to the customer; database holds a keyed hash only | High | Confidentiality |
| API-key pepper, session key, CSRF key, auth-cache MAC key, TOTP encryption key | Secret store; per-process environments | High | Confidentiality |
| Customer credentials: password hashes, TOTP secrets, recovery-code hashes, session tokens | Database `bdrouter` | High | Confidentiality |
| Staff credentials and sessions | Database `bdrouter` | Critical | Confidentiality |
| Customer prompts and completions | In memory in Core and Bifrost for the duration of a request; at the AI provider | High | Confidentiality |
| Personal data: email, display name, IP address, user agent, billing email, country, payer references | Database `bdrouter`; logs | High | Confidentiality, lawful handling |
| Usage metadata: token counts, model, timing, charge | Database `bdrouter`; Bifrost logs in database `bifrost` | Medium | Integrity, confidentiality between tenants |
| Audit log and security events | Database `bdrouter`; exported chain head | High | Integrity |
| Payment evidence: transaction references, later gateway credentials | Database `bdrouter`; secret store | High | Integrity, confidentiality |
| Customers' own provider keys (BYOK, later) | Database `bdrouter`, envelope-encrypted | Critical | Confidentiality |
| Gateway configuration: `config.json` template, pinned datasheets | Repository `deploy/bifrost/` (no secret values) | High | Integrity |
| Source code and build pipeline | Public repository | High | Integrity (confidentiality is not expected) |
| Backups | Backup storage (to be decided, OD-11) | Critical | Confidentiality (a backup aggregates most of the above) |

---

## 3. Threat model

The table lists, per trust boundary, the main threats by STRIDE category (Spoofing, Tampering, Repudiation,
Information disclosure, Denial of service, Elevation of privilege) and the control that answers each. It is
deliberately compact; the controls are specified in the sections named in the last column.

| Boundary | Category | Threat | Control | Section |
|---|---|---|---|---|
| TB-1 | S | Stolen, leaked or guessed API key | 256-bit secret, keyed hash, checksum, revocation within 30 s, per-key limits and allow-lists | 4.3 |
| TB-1 | S | Credential stuffing or password guessing on the console | argon2id, throttling per address of the account and per network, optional TOTP, uniform responses | 4.1 |
| TB-1 | S | Session theft | HttpOnly + Secure cookies, hashed opaque tokens, rotation, session list and revoke | 4.1 |
| TB-1 | T | Smuggling gateway controls through request headers or body fields | Core builds the upstream request from scratch; unknown fields rejected | 6.2, 6.5 |
| TB-1 | R | Customer disputes a charge | `request_id` on every response, per-request usage record, immutable ledger | 14, [BILLING_DESIGN.md](./BILLING_DESIGN.md) |
| TB-1 | I | Tenant data leak through a missing organization scope | Organization derived from the authenticated principal on every query | 5.1 |
| TB-1 | I | Gateway or provider details leak in responses and errors | Re-encoding; Core-authored error messages | 6.6 |
| TB-1 | D | Floods, garbage keys, slow readers, many concurrent maximum-size requests | Pre-auth per-IP limiter, checksum, size and time limits, concurrency leases | 6.7, 6.8 |
| TB-1 | E | Cross-site request forgery; a customer session reaching staff functions | CSRF token and same-site cookies; staff API on a separate listener with separate identities | 4.1, 4.2 |
| TB-2 | S | Staff account takeover | Mandatory TOTP, short sessions, listener not routed publicly, CLI bootstrap | 4.2, 8 |
| TB-2 | T, E | Insider creates balance, changes a price or FX rate, or lifts a limit | Fixed roles, maker-checker approvals, invariant I9 | 5.4, 5.5 |
| TB-2 | R | Staff member denies an action | Hash-chained audit log with an externally exported chain head | 14.1 |
| TB-2 | I | Staff browse tenant data without need | Permission matrix, no impersonation, no stored content; reads of customer data are audited | 5.4, 5.6 |
| TB-3 | S | Anything that can reach Bifrost with a profile credential spends platform keys with no Core billing | Bifrost port never published, segmented network, credential held only by `core-edge` and `core-worker`, reconciliation of gateway logs without a Core request (R3b) | 7, 8, 14.3 |
| TB-3 | T | Gateway configuration changed through its admin API or dashboard | Configuration file authoritative on every start; drift check (since Phase 4, section 7.4 says what it compares); admin credential only in `core-worker` | 7.3, 7.4 |
| TB-3 | T | Gateway silently alters a request (drops the output cap, converts the request type) | Compatibility plugin fully disabled; adapter treats any reported drop or conversion as a gateway fault | 6.3, 7.7 |
| TB-3 | I | Admin API discloses credentials; gateway metadata reaches customers | Admin credential custody; response re-encoding | 7.3, 6.6 |
| TB-3 | D | Bifrost is a single replica and can fail or be restarted | Core returns 503 and releases holds; drain mode for planned restarts | 7.12 |
| TB-3 | E | Customer-controlled headers change gateway behaviour | No customer header is forwarded | 6.5 |
| TB-4 | T | Valkey poisoning (forged cache entry, flipped revocation, reset counters) | Sealed cache entries with a Core-held MAC key and a Core-enforced maximum age; no money or identity decisions from Valkey alone | 4.3, 9.3 |
| TB-4 | T | Rewriting ledger or audit history | The running processes do not have the owner role; no UPDATE/DELETE grants, triggers, hash chain | 9.1, 9.2, 14.1 |
| TB-4 | I | Database dump or backup theft | Secrets stored as hashes or ciphertext; encrypted backups; keys held outside the backup | 9.4, 16.1 |
| TB-4 | E | A flaw in a customer process writes a staff account, an approval, a limit or a price | A database role of its own for the staff processes (`bdrouter_staff`); `bdrouter_app` has no right on the staff tables and only reads what staff decide. The one thing it can do is to take a model out of service | 9.1 |
| TB-4 | T | A flaw in a customer process changes a balance without a ledger entry | **Not prevented, but found.** `bdrouter_app` can still write a balance. Since Phase 4 the worker has a role of its own (`bdrouter_worker`), so a customer process can no longer hide the change from reconciliation | 9.1 |
| TB-4 | E | The `bifrost` database role reaching Core's tables, or the reverse | No cross-database grants; connection rights restricted per role | 9.1 |
| TB-4 | D | PostgreSQL unavailable | Fail closed for new requests; settlement recovers from the reservation lease and gateway evidence | [ARCHITECTURE.md](./ARCHITECTURE.md) |
| TB-5 | I | Customer prompts are sent to third-party providers | By design; disclosed as sub-processing; provider-side storage disabled where the provider honours it | 12.4 |
| TB-5 | T, I | Server-side request forgery through content URLs fetched by the gateway | Only `data:` URIs accepted in v1; gateway egress restricted to provider hosts | 6.4, 8.3 |
| TB-5 | S | Provider key theft and use elsewhere | Keys exist only in Bifrost's environment and database; egress restriction; per-provider spend-rate alarm | 7, 14.3 |
| TB-5 | T | A vendor-side datasheet change alters what the gateway sends upstream | Datasheets pinned to BDRouter-held copies; updates reviewed and contract-tested | 7.6 |
| TB-5 | D | An abusive tenant gets a platform provider key suspended for everyone | Abuse-response procedure; rate and concurrency limits; no free credit | 13 |
| TB-6 | S | Forged webhook or forged browser return claims a payment succeeded | Server-side verification of amount, currency and merchant reference before any credit | 13.3 |
| TB-6 | T, R | Replayed callback; mismatching amount | De-duplication key; `needs_review` state; one credit per payment intent | 13.3 |
| TB-6 | S | False manual top-up claim | Unique transaction reference; verification against the statement by a finance staff user, recorded on the intent and in the audit log | 13.3 |
| TB-7 | S, I | Phishing with look-alike mail; reset links intercepted | Single-use, short-lived, hashed tokens; sender authentication once a domain exists (OD-12) | 4.1 |
| TB-7 | D | Mail bombing through resend and forgot-password endpoints | Throttling per account and per IP | 4.1 |
| TB-8 | T | Malicious pull request, compromised action or dependency | Actions pinned by commit SHA, lockfiles, review, branch protection | 15 |
| TB-8 | I | Secrets committed or exposed to fork pull requests | Secret scanning in CI and pre-commit; no secrets in fork-triggered workflows | 15 |
| TB-8 | E | CI token abused to publish images or change the repository | Read-only default token; protected environments with approval | 15 |

---

## 4. Authentication

BDRouter has three kinds of principal, each with its own credential and its own API surface (ADR-27). The
surfaces never accept each other's credentials: the inference API authenticates only by API key and ignores
cookies; the management API authenticates only by customer session and never accepts an API key; the admin
API authenticates only by staff session.

| Principal | Surface | Credential | Second factor |
|---|---|---|---|
| Customer application | Inference API `/v1` | API key in `Authorization: Bearer` | Not applicable |
| Customer (person) | Management API `/api/v1` | Session cookie plus CSRF token | Optional TOTP |
| Staff member | Admin API `/admin/v1` on a separate listener | Staff session cookie plus CSRF token | Mandatory TOTP |

Endpoint paths and payloads are defined in [API_SPECIFICATION.md](./API_SPECIFICATION.md); table and column
definitions are in [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md). This section states the security requirements
those documents implement.

### 4.1 Customers

**Passwords**

- Passwords are hashed with argon2id and stored in `users.password_hash`. The parameters are recorded inside
  the hash string so they can be raised later; a hash made with old parameters is upgraded at the next
  successful login.
- The policy favours length over composition rules: 12 to 128 characters and nothing else. A check against a list of
  known-breached passwords is recommended and **not built**; it must not send the password, a hash prefix tied to a
  user, or the email address to an outside service.
- A process computes only as many hashes at the same time as it has processors, less one. A few more wait; the rest get
  503. A flood of logins therefore cannot take all memory of the process, but it can delay the logins of others.
- Passwords are never logged, never returned and never stored in idempotency records, audit rows or outbox
  payloads.

**Sessions**

- A session is an opaque random token of at least 256 bits from a cryptographically secure generator. Only a
  hash of the token is stored (`sessions.token_hash`); a database dump does not yield usable sessions.
- The session row records `ip`, `user_agent`, `mfa_verified_at`, `created_at`, `last_seen_at`, `expires_at`
  and `revoked_at`. Sessions have both an idle limit and an absolute limit; the values are configuration
  (the defaults are in section 20.2). `last_seen_at` is written at most once a minute.
- The token is replaced (session rotation) at login, after the second factor is verified, and on any
  privilege change. Logout revokes the row. A password change revokes every other session of the user, and a
  password reset revokes all of them. A login that was still being checked while the password changed gets no session.
- Customers can list and revoke their own sessions (`GET /auth/sessions`, `DELETE /auth/sessions/{id}`). The number of
  sessions of one user has no limit.

**Cookies**

- `HttpOnly`, `Secure`, a `SameSite` attribute, `Path=/`, no `Domain` attribute. The names begin with `__Host-`,
  because the browser then enforces these properties: `__Host-bdrouter_session` for customers (`SameSite=Lax`) and
  `__Host-bdrouter_staff_session` for staff (`SameSite=Strict`).
- A login, the verification of the address and a password reset also set `__Host-bdrouter_device` for ninety days. It
  is no credential and opens nothing. It is bound to the email address and gives this browser a count of its own for
  failed logins, so that a stranger who types wrong passwords cannot keep the owner out. It stays after a logout, so
  it is personal data (section 12.2).
- The recommended deployment (ADR-30) serves the console and the management API from one origin with
  path routing, so cookies can be `SameSite=Lax` and no cross-origin resource sharing (CORS) is needed. If
  the owner later chooses separate origins, CORS must use an exact-origin allow-list with credentials for
  `/api/v1` only, never a wildcard, and never for `/v1`.
- Customer and staff cookies have distinct names and are issued by different listeners, so neither can be
  replayed against the other surface.

**Cross-site request forgery (CSRF)**

- Every state-changing management request must carry a CSRF token in a request header. The token is bound
  to the session and authenticated with a server-side CSRF key, so a token minted for one session is useless
  with another.
- As defence in depth, both cookie APIs also reject state-changing requests whose `Origin` (or `Sec-Fetch-Site`)
  header shows a cross-site origin. The console's own origin is the only one trusted. This covers the login, which has
  no CSRF token yet.
- The inference API is not exposed to CSRF because it never reads cookies.

**Browser-side protections**

- Both frontends are served with a content security policy that allows scripts only from their own origin
  (no inline script, no third-party script), forbids framing, and limits where requests may be sent. The
  usual hardening headers (no content-type sniffing, a strict referrer policy) are set by the reverse proxy
  or by Core. **Not built:** nothing serves the built consoles yet, so nothing sets these headers. They come with the
  hosting decision (OD-11) and are needed before a console is reachable by anyone outside development.
- Session tokens are never readable by script (HttpOnly) and are never placed in browser storage. A newly
  created API key is shown once and is not kept in browser storage either.
- The customer console and the staff console are separate applications on separate listeners, so a
  cross-site scripting flaw in the customer console cannot ride a staff session.

**Optional second factor (TOTP)**

- A customer may enrol a time-based one-time password (TOTP) authenticator. The shared secret is stored
  encrypted (`user_mfa_factors.secret_encrypted`, section 11) and the factor counts only after it has been
  confirmed with a valid code (`confirmed_at`).
- After a correct password, a user with a confirmed factor receives a session that is not yet
  second-factor-verified. Such a session may call only the second-factor step (`POST /auth/login/mfa`) and
  logout until `mfa_verified_at` is set.
- A code is not accepted twice. The row remembers the last accepted time step (`last_used_step`), and only a later
  step counts. Codes of the step before and after the present one are accepted too.
- Ten wrong codes in a row, recovery codes included, end every session that waits for the second factor, and the user
  gets an email. The count is in PostgreSQL. A correct password or a password reset does not forgive it.
- Recovery codes are generated by a separate call (`POST /auth/mfa/recovery-codes`) that is possible only
  after the factor has been confirmed; the console makes this call as the last step of enrolment. The codes
  are shown once, stored only as hashes (`user_recovery_codes`) and are single-use. Regenerating codes
  invalidates the previous set. The response is never stored for idempotent replay (section 9.4). There are ten codes
  of 80 bits each.
- The enrolment response contains the TOTP secret and is therefore never stored for idempotent replay
  (section 9.4).

**Recovery**

- Email verification and password reset use single-use tokens stored as hashes (`email_tokens`, purposes
  `verify_email` and `reset_password`) with a short expiry: 24 hours and 1 hour. Using a token marks it used;
  requesting a new one invalidates older tokens of the same purpose.
- Verifying an address needs the token and the password of the registration. Somebody who registers with a foreign
  address therefore gets no account when the owner of the address opens the link.
- A reset of an account whose address was never verified also verifies the address, removes a second factor and
  revokes the API keys of the account: whoever made them did not own the address.
- A password reset does not remove the second factor. A user with TOTP enabled must still present a code or
  a recovery code after resetting the password.
- A user who has lost both the authenticator and the recovery codes needs a support procedure with identity
  checks. That procedure is not written, and Core has no function for it: neither the Admin API nor the operator
  command line can remove the second factor of a customer. It is a social-engineering target; it must be written, and
  audited when used, before TOTP is offered to customers (section 20.2, item 4).
- Whether an unverified email address may use the product is a system setting
  (`email_verification_required`, ADR-32). No email provider exists yet (OD-12); development uses a local
  mail catcher.

**Throttling and enumeration resistance**

- Login, second-factor, registration, verification-resend and forgot-password endpoints are throttled per
  account and per client IP. Counters live in Valkey with a conservative in-process fallback when Valkey is
  unavailable. Throttling uses increasing delays rather than permanent lock-out, so an attacker cannot lock
  a victim out indefinitely. The table below has the numbers.
- Failed attempts are recorded in `security_events` (`login_failed`, `mfa_failed`).
- Registration, login, forgot-password and resend return the same response whether or not the email exists,
  and the server performs comparable work in both cases (for example a dummy argon2id computation) so that
  timing does not reveal it. A login gives one answer for an unknown address, a wrong password, a suspended account
  and an address that is not verified. Forgot-password and resend do not touch the database before they answer: the
  work goes to the queue for email.
- The client IP is taken from proxy headers only when the connection comes from a configured trusted proxy
  address; otherwise the socket address is used. A spoofed forwarding header must not bypass a per-IP limit.

| Attempts at | Free, then the longest wait: per account | Per network |
|---|---|---|
| Login | 5, then up to 60 s | 50, then up to 15 min |
| Second factor, and the password asked again | 5, then up to 1 h | 50, then up to 15 min |
| Registration; an email requested | 3, then up to 15 min | 20, then up to 15 min |
| A token from an email | No count | 20, then up to 15 min |

The first wait is 1 second and doubles. A network is an IPv4 address or an IPv6 /64; an IPv6 /48 has a second count
with four times the allowance. A refused attempt is not counted, so nobody makes a wait longer by knocking. A right
attempt is given back to its network, up to 20 for one account and one per minute after that, and the count of a
network goes down with time, so that one busy office address is not shut out for good. Without Valkey each process
counts by itself and allows half. The counters hold keyed hashes, not addresses.

**Phase 3 status.** Section 4.1 is built, with the exceptions that it names. The management API is
`apps/core/internal/management`, the accounts are in `apps/core/internal/identity`. Tests with PostgreSQL and Valkey
are next to the code; among others they compare the answers for known and unknown addresses, and they run resets,
logins and codes at the same time. They show that the answers are the same. For the timing there is one unit test: the
password check for an unknown account costs what it costs for a known one, within a factor of two. The test
compares measured times, so the load of the machine matters: in the final runs of 2026-12-24 it passed in `make test` and
failed in `make test-integration` (93 ms against 192 ms). Nobody has measured the timing over a network as an attacker
would. What is left:

- No list of breached passwords, no browser-side headers, no customer pages, no support procedure (above).
- Whoever knows an address can end the link of somebody who is signing up with it. The owner gets in with a reset.
- An account that was never verified is never deleted (section 12.3).
- With `email_verification_required` off, notices about API keys go to an address that nobody has verified.
- Emails wait in the memory of `core-api`. When the process ends it has five seconds for those that wait; the rest are
  lost, and the user asks again. The same holds for an email that failed three times, which raises an alert.

### 4.2 Staff (ADR-31)

Staff identity is separate from customer identity so that no bug in the customer surface can produce a staff
session.

| Requirement | Detail |
|---|---|
| Separate storage | `staff_users`, `staff_recovery_codes`, `staff_sessions`. A customer row can never become a staff row. |
| Separate listener | The admin API and the staff console are served by `bdrouter admin` on its own listener, which the public reverse proxy does not route by default (section 8.4). |
| Separate cookie | A distinct cookie name, issued only by the admin listener, with `SameSite=Strict`. |
| Mandatory TOTP | A staff user without a confirmed factor (`totp_confirmed_at`) can do nothing except enrol. The secret is stored encrypted (`totp_secret_encrypted`). |
| Bootstrap | The first staff user is created with the operator command line (`bdrouter staff create`) by someone with access to the deployment. There is no sign-up and no default account or default password. |
| Fixed roles | `owner`, `finance`, `support`, `catalog`, `readonly`; the permission matrix is in section 5.4. Roles are not editable at run time in v1. |
| Short sessions | 30 minutes idle, 12 hours absolute, and 10 minutes for a session that waits for the second factor; rotation at login and after the second factor. |
| No self-service recovery | Staff do not use the public email reset flow. A staff password or second factor is reset on the operator command line only, and the reset is audited. The Admin API cannot reset either, also not for the `owner` role. |
| Fresh role | The role and the status are read from PostgreSQL on every request, and read again under a lock in the transaction of every write. A staff user who is disabled or gets another role loses all sessions. |
| Last owner | The last active `owner` cannot be disabled or given another role. |
| No impersonation | Staff cannot act as a customer in v1. |
| Dual control | Financially sensitive actions create an approval request that a second staff user must decide (section 5.5). |
| Wrong second factors | Ten wrong codes in a row end the sessions that wait for the factor and raise an alert. From 50 on no code is accepted until the operator resets the account. |
| Logging | Staff logins are recorded in `security_events` (`staff_login`); every admin write is recorded in `audit_logs`. |

A phishing-resistant second factor (WebAuthn / passkeys) for staff is recommended as a later improvement; it
is not part of v1.

**Phase 3 status.** Section 4.2 is built (`apps/core/internal/staff`, `apps/core/internal/admin`, `apps/admin`).
`TestEveryRoleOnEveryEndpointWithRealSessions` calls every endpoint with every role. What is left:

- The separation goes on in the database: the staff processes have a role of their own, `bdrouter_staff` (section 9.1).
  The database does not force two people to decide, so a compromised staff process can still approve a request alone.
- The staff login has no device cookie. Whoever reaches the staff listener and knows an address can keep that staff
  user waiting with wrong passwords. This is one more reason for keeping the listener off the internet (section 8.4).
- The person who creates a staff account in the Admin API sees its first password (section 5.5 says what follows).

**Rules for operators: accounts of staff.** The commands run where the deployment is, with the credential of
`bdrouter_staff` (`STAFF_DATABASE_URL`) and no other secret. Only `rotate-totp-keys` needs more: `DATABASE_URL` and the
TOTP keys of both surfaces (section 10.5).

| Situation | What to do |
|---|---|
| First account | `bdrouter staff create`. The password is on standard output, once. The user enrols the second factor at the first login |
| Password lost or known to others | `bdrouter staff reset-password`. It ends all sessions. The second factor stays |
| **Authenticator lost**, or the factor is locked (lost recovery codes alone need no operator: the user makes new ones while logged in) | Check who is asking, face to face or by a call to a known number, never by a message alone. Then `bdrouter staff reset-totp`. It removes the factor and the recovery codes, ends all sessions **and sets a new password**, so that a known password alone cannot enrol a new factor. Hand the password over in person or by another channel than the request |
| Only owner locked out | The same command. Access to the deployment is therefore as strong as the `owner` role; section 16.2 applies when it is lost |

The commands write audit rows with the actor `system`: the rows say what was done, not who typed it. They raise **no
alert**. Keep a record of who ran them, and look for `staff_user.password_reset` and `staff_user.totp_reset` in the
daily review. After a reset a wait for wrong codes can still last up to one hour, because its counter is in Valkey.

### 4.3 API keys

**Format.** A key is shown exactly once, at creation, in this form (placeholders, not a real key):

```text
bdr_live_<key_prefix>_<secret><checksum>
```

| Part | Requirement |
|---|---|
| `bdr_live_` | Fixed, recognisable prefix so that secret scanners can match the pattern. There is no `test` environment in v1. |
| `<key_prefix>` | 12 characters, unique, not secret. It is the public lookup identifier and the only part that may appear in logs and in the console. |
| `<secret>` | 256 bits from a cryptographically secure generator. |
| `<checksum>` | 6 characters computed over the rest of the key, so a mistyped or random string is rejected before any cache or database lookup. |

A BDRouter key must never begin with `sk-bf-`, the prefix Bifrost uses for its own virtual keys (BF-30,
Verified (tag)). The character set of the prefix, secret and checksum must not contain the underscore that
separates the parts.

**Encoding.** Phase 1 chose it and Phase 3 kept it (`apps/core/internal/apikeys`): the prefix is 12 random characters
from `A`–`Z` and `2`–`7`; the secret is 32 random bytes in base 62 (digits `0-9a-zA-Z`), padded to 43 characters; the
checksum is the CRC-32 (IEEE) of everything before it, 6 characters in base 62. `secret_hash` covers the 43 secret
characters. No customer has a key, so the encoding can still change.

**Phase 3 status.** The whole path below is built, with the cache, the limiter before it and the separate answers of
step 5. An organization can have 100 active keys. The gate is tested in `internal/apikeys` with PostgreSQL and Valkey
(`TestRefusedKeysLookTheSame`, `TestAForgedCacheEntryIsReadAgain`, `TestARefusalOfTheAccountEndsSoon`,
`TestWithoutValkey`, `TestPepperRotation`), and the revocation through the whole of Core in `cmd/bdrouter`
(`TestARevokedKeyStopsAtOnce`, `TestARevokedKeyStopsWithinTheLifetimeOfTheCache`).

**Storage.** The database stores `key_prefix`, `secret_hash` (HMAC-SHA-256 of the secret under a server-side
pepper), `pepper_version` and `last4`. The plaintext secret is never stored: not in the table, not in an
idempotency record (a replayed creation or rotation request returns 409 `idempotency_replay` with the key's
id), not in audit rows and not in logs. The pepper is a secret held by Core processes only (section 10); it
is not in the database, so a database dump alone cannot be used to verify or forge keys.

**Verification path.** The order matters: cheap rejections come first, and nothing touches a data store
until the request has passed them.

```mermaid
sequenceDiagram
  participant C as Customer client
  participant E as core-edge
  participant V as Valkey
  participant P as PostgreSQL
  C->>E: Request with Bearer key
  E->>E: Per-IP limiter, then format and checksum check
  E->>V: Get sealed entry by key_prefix
  alt Valid sealed entry
    V-->>E: Entry, MAC verified and age checked by Core
  else Miss, bad MAC or too old
    E->>P: Look up api_keys by key_prefix
    P-->>E: Row with secret_hash and status
    E->>V: Store sealed entry with TTL
  end
  E->>E: Constant-time HMAC compare, then policy checks
  E-->>C: Continue, or 401, 402 or 403
```

1. A pre-authentication limiter per client IP bounds the rate of unauthenticated attempts: 600 failed ones per minute,
   counted in each process. Only a request without a valid key counts. A key that this process has accepted before
   still passes from an address that is refused; a valid key that the process has not seen yet gets 429 with the rest.
2. The key format and checksum are checked in memory. Garbage is rejected with no I/O.
3. The key is looked up by `key_prefix` in the sealed authentication cache; on a miss, in PostgreSQL.
4. Core recomputes the HMAC of the presented secret and compares it with `secret_hash` in constant time. For an
   unknown prefix it does the same work with a dummy hash.
5. Policy checks: key status, expiry, scope, IP allow-list (`allowed_ips`), organization status (suspended,
   or blocked for a non-positive available balance). Outcomes: 401 `invalid_api_key` for a revoked or
   expired key; 403 `permission_denied` for a missing scope or an address outside `allowed_ips`; 403
   `account_suspended` for a suspended organization; 402 `insufficient_balance` for an organization blocked
   for a non-positive available balance ([API_SPECIFICATION.md](./API_SPECIFICATION.md), section 3.9.3).
   The balance block is a derived flag kept in the sealed cache entry; it can only refuse early, never
   admit, and the reserve statement stays the authority. The balance block applies only while the wallet is
   `active`. The sealed entry also carries the wallet status; for a frozen or closed wallet the outcome at
   this step is 403 `wallet_inactive`, whatever the balance. Like the balance flag, the cached status can
   only refuse early, never admit.
6. An unknown prefix and a wrong secret return the same 401 `invalid_api_key` response, so the endpoint is
   not an oracle for valid prefixes. Bursts of failures are recorded as `key_auth_failed_burst` in
   `security_events`.

**Cache sealing (ADR-18).** Valkey is not trusted for identity. A cache entry therefore carries a message
authentication code computed by Core with a key that exists only in Core's processes (the auth-cache MAC
key), bound to the `key_prefix` it belongs to.

- An entry whose MAC does not verify is treated as a miss and re-read from PostgreSQL.
- The sealed payload carries its own issue time. Core rejects any entry older than the maximum age (30
  seconds) regardless of the lifetime Valkey reports, so a copied entry cannot be replayed after a
  revocation for longer than that.
- A cached refusal because of the organization or its wallet is believed for 2 seconds only. A customer who has just
  received balance, or was reactivated, does not wait 30 seconds.
- An unknown prefix is not cached. A forged entry raises the alert `cache_forged`.
- The entry holds what is needed to authenticate and authorise without a database read (key id,
  organization id, secret hash, status, expiry, scopes, limits, organization status, the balance-block flag
  and the wallet status). It never holds the plaintext key.
- Someone with write access to Valkey can therefore cause cache misses, but cannot authenticate as another
  tenant, revive a revoked key beyond the maximum age, or change a key's organization.

The MAC covers the version of the format, the `key_prefix`, the issue time and the payload.

**Revocation and rotation**

- Revoking a key sets its status and deletes the cache entry. If the delete is lost (Valkey unreachable),
  the key stops working when the entry reaches its maximum age. The worst-case revocation latency is
  therefore the cache maximum age, 30 seconds, and this figure is documented to customers. The same bound covers the
  rare case that a request reads the row just before the revocation and caches it just after. A delete that is lost
  raises the alert `not_invalidated`. A suspension of the organization deletes no entry: it takes effect within the
  same 30 seconds.
- Rotating a key (`POST /orgs/{org_id}/api-keys/{key_id}/rotate`) issues a new secret, shown once. The
  response is never stored for idempotent replay (section 9.4). It makes a new key
  record with a new prefix and revokes the old key at once; there is no overlap. This is a working default, awaiting
  the owner ([API_SPECIFICATION.md](./API_SPECIFICATION.md), API-Q9; section 20.2, item 14). A customer who wants an
  overlap creates a second key, changes over and revokes the first.
- Keys can expire (`expires_at`) and can be restricted by scope (`inference`, `models.read`), model
  (`allowed_models`), source address (`allowed_ips`) and rate (`rpm_limit`, `tpm_limit`).
- The owner gets an email about a new or rotated key. It has the name and the public prefix, never the secret.
- A key belongs to the organization. **Disabling a user does not stop the keys.** Whoever wants to stop the spending
  suspends the organization (section 13.4).

**Pepper rotation.** An HMAC cannot be recomputed without the plaintext secret, so rotating the pepper is a
dual-verify window rather than a batch job:

1. A new pepper version is deployed next to the old one. New keys are hashed with the new version.
2. During the window, a key stored under the old version is verified with the old pepper and, on success,
   re-hashed under the new version (the plaintext is available at that moment).
3. At the end of the window, keys still stored under the old version are expired and their owners notified;
   the old pepper is removed.
4. If the pepper is believed compromised, the window is shortened to the minimum the owner accepts.

**Phase 3 status.** Steps 1 and 2 are built. Step 3 is work by hand: no command lists, expires or announces the keys
that are left.

**Rules for operators: pepper rotation.** `N` is the new version.

1. Give `core-edge` and `core-api` the new `API_KEY_PEPPER`, `API_KEY_PEPPER_VERSION=N` and the old value as
   `API_KEY_PEPPER_PREVIOUS`. Replace all processes of both kinds together. A process knows the versions `N` and `N-1`
   only, so one that still runs with the old configuration answers 401 to every key that a new process has created or
   re-hashed.
2. For the same reason never go back to the lower version. To undo the change, go forward to a version `N+1` whose
   current value is the pepper that you want, and only after step 4: a key that is still at `N-1` is lost then.
3. Wait. Only a key that is used moves to version `N`.
4. Before you remove `API_KEY_PEPPER_PREVIOUS`, look for what is left:
   `SELECT org_id, key_prefix, last_used_at FROM api_keys WHERE status = 'active' AND pepper_version < N;`
   After the removal these keys get 401, and the customer sees no reason. Tell the owners first and revoke the keys.
5. Do not begin another rotation before this one is finished, for the same reason.

**Handling rules**

- Only `key_prefix` is ever logged. The `Authorization` header is redacted at the reverse proxy and in
  Core's logger; keys must not appear in panics, traces or error reports.
- Because the format is machine-recognisable, registering it with code-hosting secret-scanning programmes
  is a launch task, together with a documented path for "this key was found in public" (revoke, notify the
  organization owner, record a security event). Neither exists yet.

---

## 5. Authorization

### 5.1 Tenant isolation rules

Organizations own everything billable: wallets, API keys, usage and, later, BYOK credentials. The isolation
rules are:

1. **The organization comes from the principal, not from the request.** On the inference API the
   organization is the one that owns the authenticated key. On the management API the `{org_id}` in the path
   is checked against `organization_members` for the session's user on every request.
2. **Every query on tenant data is scoped by `org_id`.** Data-access functions take the organization as a
   required argument; there is no "get by id" for tenant-owned objects without it. An object id that exists
   but belongs to another organization must be indistinguishable, to the caller, from one that does not
   exist.
3. **Server-controlled fields are never bound from input.** Fields such as `org_id`, `status`, `created_by`,
   balances and limits are set by Core; request bodies are decoded into explicit input types, never directly
   into stored records (no mass assignment).
4. **Idempotency records are scoped** by principal, organization, method and route, so one tenant's
   `Idempotency-Key` can never return another tenant's result.
5. **Caches are keyed by tenant-specific identifiers** and, where they carry identity, sealed (section 4.3).
6. **The gateway provides no tenant isolation.** Bifrost sees one shared profile, not customers (ADR-06).
   Its ownership scoping for stateful objects is per virtual key (BF-34, Verified (main)), which in this
   design means "shared by all customers". For that reason v1 exposes no files, batches, stored responses,
   asynchronous jobs, realtime sessions or passthrough routes.
7. **Attribution sent to the gateway is opaque.** Core sends only opaque identifiers (organization id and
   request id) as log metadata; never an email address or a name. Platform-initiated calls carry a purpose
   marker instead (section 6.5).
8. **Isolation is tested.** Every management endpoint has a negative test that calls it with a valid session
   for a different organization. Phase 3 status: the router checks the membership for every path with an organization,
   and `TestNoOrganizationPathServesAnotherUser` (`apps/core/internal/management`) takes the paths from the route
   table, so a new endpoint cannot be forgotten.

In v1 only personal organizations exist, each with one member whose role is `owner`. The membership table
exists so that team organizations and further roles (admin, developer, billing, viewer) can be added later;
when they are, a role-by-endpoint permission matrix must be added to this document and to
[API_SPECIFICATION.md](./API_SPECIFICATION.md) before the feature ships.

### 5.2 API key permissions

An API key can do less than its organization's owner, never more.

| Restriction | Column | Effect |
|---|---|---|
| Scope | `scopes` | `inference` allows inference calls; `models.read` allows listing models. |
| Models | `allowed_models` | When set, only these model slugs may be used; others return 403 `model_not_allowed`. |
| Source address | `allowed_ips` | When set, requests from other addresses are refused. |
| Rate | `rpm_limit`, `tpm_limit` | Per-key limits below the organization's limits. |
| Lifetime | `expires_at`, status | Expired or revoked keys are refused. |

An API key cannot manage keys, read the wallet or change settings; those need a customer session. Per-key
spend limits are not part of v1 (section 6.8 explains the residual risk).

### 5.3 Customer session permissions

A customer session may act only on organizations of which the user is a member. Actions that reveal or
create a secret (creating or rotating an API key, enrolling TOTP, regenerating recovery codes) and actions
that weaken the account (removing TOTP, changing the password) need more than the session.

**Phase 3 status.** These actions ask for the password again: creating or rotating a key, a change that lets a key do
more, enrolling or removing TOTP, new recovery codes and a new password. For keys, for the removal of TOTP and for new
recovery codes, a user with a second factor also gives a code when the last one is older than 10 minutes. A new password
needs the old one only. For keys a recovery code is not accepted. Revoking a key and a change that
only takes something away need the session alone, so that a customer can act fast. A user can make 60 changes per
minute; deletions do not count.

Two things follow for a stolen session: it can read, change the settings of the organization and revoke keys, but it
cannot issue a key without the password.
And **a password reset does not revoke API keys** of a verified account. The email about the reset lists the active
keys, so that the owner can revoke those that are not theirs.

### 5.4 Staff permission matrix

Staff roles are fixed in v1. "request" means the role may create an approval request; "approve" means it may
decide one created by someone else.

| Capability | owner | finance | support | catalog | readonly |
|---|---|---|---|---|---|
| Staff users and roles | write | — | — | — | — |
| System settings, drain mode | write | — | — | — | read |
| Catalog, routes, probes | write | read | read | write | read |
| Prices and FX (request) / (approve) | both | both | read | request only | read |
| Orgs: view / suspend / limits | all | view | all | view | view |
| Wallets and ledger (view) | yes | yes | yes | — | yes |
| Manual top-up verify, adjustments, refunds (request / approve) | both | both | request only | — | — |
| Requests and usage search | yes | yes | yes | yes | yes |
| Reconciliation runs and items | write | write | read | read | read |
| Audit log | read | read | — | — | read |

The approver must differ from the requester except in single-operator mode (section 5.5). The matrix is
enforced in the admin API handlers and tested per role; a refused action is recorded as `permission_denied`
in `security_events`.

**Phase 3 status.** The endpoints for staff, organizations, users, limits, wallets and ledger (view), requests,
approvals and the audit log exist, and each checks its permission before the handler runs. A test compares the
permissions with the contract (`TestTheMatrixIsEnforcedCellByCell`). Users follow the row for organizations: all roles
view them, `owner` and `support` disable them.

**Phase 4 status.** The endpoints for the catalog, routes and probes, prices and exchange rates, settings, drain mode and
the health of the gateway exist too. Top-ups and reconciliation have none yet, so those rows are requirements. How the
rows were read:

- A probe is requested by `owner` and `catalog`. All roles see the health of the gateway.
- `finance` and `owner` decide about prices and rates, and withdraw a planned version. `catalog` can request a price, not
  approve one, and withdraws its own request.
- Only `owner` changes a setting. `owner` and `finance` can approve the raise of a guard (section 5.5); otherwise a
  company with one owner could never raise one.
- `support` still has no `finance` rights: it decides about limits only.

One person of the role `catalog` or `owner` can say that a provider model keeps its output cap and reports its usage. The
request needs a reason, is refused with 409 when the row changed since it was read, and leaves an audit row. That CT-17
ran before is a rule for people: Core cannot see it.

### 5.5 Maker-checker and single-operator mode

"Maker-checker" means that one staff user requests a sensitive change and a different staff user approves
it. In BDRouter the pending change is a row in `approval_requests`, not a convention in code.

| Approval kind | What it gates |
|---|---|
| `manual_topup` | Crediting a wallet for a manual top-up entered by staff without a customer claim (the review of a customer's own claim is described in the rules below) |
| `wallet_adjustment` | A manual correction of a wallet balance; also staff-initiated `writeoff`, `reversal` and `chargeback` postings, with the ledger type named in the payload |
| `goodwill_credit` | Granting credit, non-refundable unless the approval payload explicitly marks it refundable |
| `refund` | Returning money to a customer |
| `price_change` | A new provider-cost or customer price version |
| `fx_change` | A new exchange-rate version |
| `org_limit_change` | Changing an organization's rate or concurrency limits |
| `setting_change` | Raising a setting that bounds what one person may do alone: `price_guard_rail_bps` or `single_operator_daily_cap_micros` |

```mermaid
stateDiagram-v2
  [*] --> pending
  pending --> approved: decided by a second staff user
  pending --> rejected: decided by a second staff user
  pending --> cancelled: withdrawn before a decision
  pending --> expired: no decision in time
  approved --> [*]
  rejected --> [*]
  cancelled --> [*]
  expired --> [*]
```

Rules:

- The request stores the exact change (`payload`), the amount where there is one, and a mandatory reason.
- The database refuses a decision by the requester. Illustrative constraint:

  ```sql
  -- ILLUSTRATIVE: the approver must be a different staff user unless single-operator mode applies
  CHECK (decided_by IS NULL OR decided_by <> requested_by OR single_operator)
  ```

- For a customer-filed top-up claim, one staff user with the finance capability checks the claim against
  the bank or mobile-money statement and that single decision posts the credit. The customer is the maker
  and that one staff user is the checker; the statement, not the claim, is the evidence. The review
  creates no `approval_requests` row; it is recorded on the intent (`reviewed_by_staff_id`, `reviewed_at`,
  `verified_amount_micros`, `verified_at`, `rejected_reason`) and in the audit log, and it appears in the
  daily review list. A claim whose verified amount differs from the claimed amount is rejected. A top-up
  entered by staff without a customer claim is an approval request of kind `manual_topup`.
- Invariant I9: every ledger transaction of type `adjustment`, `goodwill_credit`, `refund`, `writeoff`,
  `reversal` or `chargeback`, and every staff-entered `topup`, references an approved `approval_requests`
  row; a `topup` that follows a customer-filed claim is covered by invariant I6 instead (every verified,
  succeeded payment intent has exactly one `topup` ledger transaction, and the reverse). Reconciliation job
  R1 checks I9 continuously and daily, so a posting that bypassed the approval path is detected even if
  handler code was wrong.
- Every price and FX version requires an approved approval request. As an additional guard rail, a change
  beyond the configured percentage (a `system_settings` value) can never be approved under the
  single-operator exception; it needs a second, different staff user.

**Single-operator mode.** A new business may have only one staff member. `single_operator = true` on an
approval is allowed only while exactly one active staff user exists, and only under a per-day amount cap
(`system_settings.single_operator_daily_cap_micros`). It never applies to a price or FX change beyond the
guard-rail percentage. Both limits are `system_settings` values. Since Phase 4 two people are needed to **raise** either
of them (kind `setting_change`), and one person alone never is enough, whatever the mode; otherwise the one operator
could widen a limit and then approve their own request. The `owner` role lowers them with immediate effect. This is a
working default, awaiting the owner (OD-17; section 20.2, item 19). Every change is audited, is listed in the daily
review and raises an alert (section 14.3). Every single-operator approval appears in a daily review list, together
with the reviews of customer top-up claims. This is a temporary exception with weaker protection against insider error
and misuse; when it ends is an owner decision (OD-17). The risk is recorded as SR-13 in section 17.

**Phase 3 status.** The mechanism is built (`apps/core/internal/approvals`). Four kinds use it: `org_limit_change`, and
since Phase 4 `price_change`, `fx_change` and `setting_change`. No request with an amount can be made yet. These rules
are in force:

| Rule | Detail |
|---|---|
| The requester never approves or rejects | Withdrawing one's own request is possible |
| Approving alone | Only while exactly one staff user is active, and not before one week after another one was disabled in the Admin API. The approval is marked `single_operator` |
| Cap when alone | `single_operator_daily_cap_micros` per currency and day (UTC). It is 0 as delivered, so nothing with an amount can be approved alone. A change of a limit, a price or a rate has no amount, so the cap does not bound it. For prices and rates the guard rail does |
| New accounts do not count as a second person | An approval is refused while the requester or the approver is an account that was created, enabled, disabled or given a role in the Admin API within the last week. Such an account can still request, reject and cancel, because nothing changes by it. Accounts made on the command line take part at once |
| Expiry | An undecided request expires after 168 hours (`approval_lifetime_hours`) |
| The change must still fit | If the limits, the price, the rate or the setting changed after the request was made, the approval is refused with 409 and the request stays pending |
| The guard rail | Nobody approves their own request when the price or the rate changes by more than `price_guard_rail_bps` (5 %), and in the further cases below |
| Decided is decided | A trigger refuses every change of a decided request, and every change of what was requested, for every role |

**Phase 4 status: prices, rates and settings** (`apps/core/internal/pricebook`, `apps/core/internal/control`).

- *A second person is always needed* for the first version of a price or rate, a change of the way a price is made, an
  amount that appears, disappears, becomes zero or was zero, a version that replaces a planned one, and a list price or
  rate at which a route, active or not, would sell below cost, or further below it than before, now or by a plan. When a
  plan is put off, the time in between counts too. Small steps do not add up: the change is
  measured from the last version that two people approved ([BILLING_DESIGN.md](./BILLING_DESIGN.md) section 3.6).
- *One person can record a higher provider price*, also when a model then sells below cost, because it is a fact and
  not a decision. It raises the alert `below_cost`, and a stopped route that would sell below cost at this price does not
  start until two people approve the list price again.
- *One person can withdraw a planned version* (`owner` or `finance`), except in its last minute. It is audited and
  raises the alert `plan_withdrawn`, and `below_cost` as well when a route then loses. Withdrawals wait for each other, so
  two at the same moment cannot both miss a loss (`TestTwoWithdrawalsAtOnce`).
- *The guard rail is measured for each price alone.* A change of the provider price, of the mark-up and of the rate at
  the same time can move what a customer pays by up to 15.8 % (1.05 three times).
- *One person can raise* `fx_max_age` and the level of the spend alarm. Each raises the alert `money_guard_changed`.
  Whether they belong under two people as well is open (section 20.2, item 19).

The tests are `TestTheGuardRailOfOnePerson`, `TestSmallStepsDoNotAddUp`, `TestWhatAlwaysNeedsASecondPerson`,
`TestBelowCost` and `TestOnePersonWithdrawsAPlan` (`pricebook`), and `TestARaiseNeedsTwoPeople` and
`TestAnApprovalOfAnOldValueIsNotApplied` (`control`).

What these rules do not prevent, stated plainly:

- **One person can still be both.** An `owner` who creates a second account, knows its first password and waits a week
  can approve with it. Every creation, enabling and change of a role is in the audit log and raises the alert
  `access_changed`; somebody has to look at it.
- Whoever has access to the deployment can create a second account on the command line, and it counts at once, without
  an alert.
- An `owner` who disables everybody else can approve alone after a week.
- The database does not count people. Whoever controls a staff process, or has the password of `bdrouter_staff`, can
  decide a request in the name of any staff user, insert the version of a price for it, and raise a guard with no request
  at all. A customer process can do none of this (section 9.1). **That two people are needed is a rule of Core, not of
  the database.**
- The daily review is a page of the staff console. It has the approvals of a single operator
  (`GET /admin/v1/approvals?single_operator=true`), the requests to raise a guard, and the settings that one person
  changed (audit action `system_setting.updated`). Nobody is reminded to read it, and it does not name approvals between
  two accounts of one person. It does not show new or changed staff accounts either. The review by hand is therefore
  also about the audit actions `staff_user.created` and `staff_user.updated`.

The tests are next to the code. They include decisions at the same time (`TestOneOfManyDecisionsCounts`,
`TestTheCapHoldsForDecisionsAtTheSameTime`, `TestTwoOwnersCannotDisableEachOther`).

### 5.6 Staff access to tenant data

Staff can view organizations, wallets, ledger entries, requests and usage according to the matrix. They
cannot see prompt or completion content, because none is stored (ADR-25), and cannot obtain a customer's API
key or session.

**Phase 3 status.** Staff reads are in the audit log: the view of an organization, its limits, a user, a wallet, its
ledger and a request, and the search for users and organizations. The row and the answer belong together: without the
row nothing is shown (`TestWithoutItsAuditRowNothingIsShown`). For a search the names of the filters are recorded and
not their values, because a value can be an email address. A list of wallets or requests is recorded when a filter
names an organization, an API key or an attempt; **a list without such a filter is not recorded**, although it shows
rows of several organizations. Neither is the reading of the audit log, of approvals or of staff accounts.

---

## 6. Inference path security

The inference API is the highest-risk surface: it is public, it spends money on every call, and behind it
sits a gateway whose behaviour can be changed by headers and body fields. The full request lifecycle
(ingress, authenticate, rate limit, validate and route, price and bound, reserve, dispatch, relay, settle)
is specified in [ARCHITECTURE.md](./ARCHITECTURE.md); the public contract is in
[API_SPECIFICATION.md](./API_SPECIFICATION.md). This section states the security properties of that path.

### 6.1 Order of defences

| Step | Defence | Rejects with |
|---|---|---|
| Ingress | TLS at the reverse proxy; body size limit; pre-auth per-IP limiter; key checksum; drain-mode check | 413, 429, 401, 503 |
| Authenticate | Section 4.3 | 401, 403 (including `wallet_inactive` for a frozen or closed wallet); 402 `insufficient_balance` for an organization with an active wallet whose available balance is zero or negative |
| Rate limit and concurrency | Per-key and per-organization requests per minute, tokens per minute on estimated tokens, concurrent-request leases | 429 |
| Validate and route | Positive allow-list (6.2); model slug resolved by Core to exactly one active route | 400, 403, 404, 503 `model_unavailable` |
| Price and bound | Price and FX versions must exist and be fresh; one effective output cap; upper-bound hold computed | 503 `pricing_unavailable` |
| Reserve | One conditional `UPDATE` on the wallet in PostgreSQL is the only admission gate; after a zero-row result Core reads the wallet status | 402 `insufficient_balance`, or 403 `wallet_inactive` for a frozen or closed wallet |
| Dispatch | Request rebuilt from scratch; Core-generated ids; one upstream call | 502, 503, 504 |
| Relay | Response decoded and re-encoded; Core-authored errors | — |
| Settle | Single compare-and-set on the reservation row (ADR-17) | — |

Requests rejected before a hold exists (400, 401, 402, 403, 404, 413, 429, and 503 for drain mode,
unavailable pricing or an unavailable model) store nothing per request; they are to be counted in
`request_rejections_hourly`, and security-relevant ones recorded in `security_events`. Phase 4 status: every step above
exists. A rate older than `fx_max_age` (168 hours after it began) gives 503 `pricing_unavailable` before a hold.
`security_events` gets one row for a burst of refused keys (section 14.2); `request_rejections_hourly` does not exist
yet, so a single refusal leaves only metrics. The per-IP limiter, the key checks and the limits on requests come before
the body is read; the limit on tokens comes after pricing and before the hold.

### 6.2 Positive allow-list for the request body (ADR-13)

Core never copies the customer's JSON to the gateway. It decodes the body into its own typed request,
validates every field, and serialises a new upstream body from that typed value. The governing rule is:
**a field is accepted only if its effect on cost is represented in the price book and in the reservation
formula.** Anything a provider bills on another dimension is either rejected here or the model is not
listed.

Chat completions in v1 (the authoritative table is in [API_SPECIFICATION.md](./API_SPECIFICATION.md)):

| Handling | Parameters | Security reason |
|---|---|---|
| Forwarded, when the conditions below the table are met | `model`, `messages` (text parts; image parts only as `data:` URIs and only for vision-capable models), `stream`, `temperature`, `top_p`, `stop`, `seed`, `frequency_penalty`, `presence_penalty`, `logit_bias`, `response_format` (`json_object` or `json_schema`, when the model is capable), `tools` (type `function` only), `tool_choice`, `parallel_tool_calls`, `reasoning_effort` (when capable) | Cost is covered by input and output token prices |
| Normalised by Core | `max_tokens` / `max_completion_tokens` → one effective cap, sent upstream as `max_completion_tokens`; `stream_options.include_usage` → recorded; it controls only whether Core emits the usage chunk to the client (the gateway always collects usage) | The customer cannot remove the cap or switch off usage collection |
| Rejected with 400 `unsupported_parameter` | `n` > 1, `service_tier`, `store`, `audio`, `modalities` other than `["text"]`, non-function tools, `web_search_options`, `prediction`, `prompt_cache_retention`, `fallbacks`, `logprobs`, `top_logprobs`, http(s) content URLs, any unknown field | Each multiplies cost, adds an unpriced fee, stores content at the provider, or steers the gateway |
| Dropped silently | `user`, `safety_identifier`, `metadata` | Customer-chosen identifiers are not passed to providers under the platform's account |

For embeddings, `input` is a string or an array of strings (token-array input is rejected), with configured
maxima for item count and bytes.

**Phase 2 status.** The allow-list exists for chat with text parts, with and without streaming. Unknown members,
repeated members and members in another letter case get 400.

**Phase 4 status.** Tools, response formats, images and reasoning effort are open under two conditions: the model of the
route has the capability in the catalog, and a contract test has shown on the wire that the pinned gateway passes the
form on unchanged. Without either the answer is 400 `unsupported_parameter`, before a price is read or a hold is
placed. The list of the forms, each with its test, is `apps/core/internal/catalog/shapes.go`; a form that is not in it
is closed (`TestAShapeIsClosedUntilATestOpensIt`, `TestParametersReachTheGateway`,
`TestUnsupportedParametersLeaveNoTrace`).

- *CT-29 (failed)* found that the gateway changes some forms without a report. They are closed for every model: a forced
  `tool_choice`, and `reasoning_effort` with `none`, `minimal`, `xhigh` or `max`. The dispositions are proposals.
- The gateway decides by the **name** of the model whether it removes `temperature` and `top_p` or a forced choice.
  Whoever sets the capability `sampling` must therefore know the name (CT-20, CT-29). Nothing compares the catalog
  with the gateway in this point.
- `logprobs` and `top_logprobs` stay closed.
- A `$ref` in a schema must begin with `#`, so the provider has nothing to fetch.
- The names of functions and their arguments are content of the customer. Core stores neither. The gateway keeps the
  names in its log (section 12.1).

`fallbacks` deserves a note: it is a body field through which a caller can tell Bifrost to try other
providers (BF-55, Verified (main; identifier present at tag)). Core rejects it from customers and never
sends it (ADR-14). Core always sends an explicit `provider/model`, because a bare model name on a virtual
key triggers weighted provider selection and automatically populated fallbacks inside Bifrost (BF-33,
Verified (main; identifier present at tag)), which would make the serving provider, and therefore the cost,
unpredictable.

### 6.3 One choice, one cap (ADR-08)

- `n` is always 1. A request for several choices multiplies output cost without multiplying the hold.
- Core computes one effective output cap (the smallest of the customer's value, the model's maximum and the
  platform cap; a default cap when the customer sets none) and sends exactly one field upstream,
  `max_completion_tokens`. The hold is computed from that cap, so the worst-case output cost is reserved
  before dispatch. The applied cap is returned to the customer in `x-bdrouter-max-output-tokens`.
- A model may be listed only if its cap has been shown to be honoured by the real provider
  (`provider_models.cap_verified`, set by a person after contract test CT-17, a smoke test against the real provider).
  Since Phase 4 the database starts no route and no model without it, and takes the mark back when the model may do more
  than before (section 9.2).
- Bifrost contains a compatibility plugin that is on by default when its flags are omitted and that may
  convert a chat request to another API, drop parameters that a vendor datasheet marks unsupported —
  including `max_completion_tokens` — and rewrite parameter values (BF-63, Verified (tag)). BDRouter sets
  every flag of that plugin to false (section 7.7). As a second line of defence, the adapter treats any
  response in which the gateway reports a dropped parameter or a converted request type as a gateway fault:
  the request is not charged, an alert is raised and the route is disabled. Contract test CT-20 checks that
  the cap reaches the upstream unchanged.

**Observed by CT-20 (failed).** A cap of 16 or more arrives unchanged. A smaller one arrives as 16, without a report,
although every flag is false. A hold computed from the smaller value would not cover the answer. Core therefore
raises a smaller cap to 16 before it computes the hold, the response header and the upstream request. Whether a
smaller value is raised or refused is a proposal that awaits the owner (P1-01 in
[DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md) section 12.3).

The second line of defence has a limit: when the provider answers with an error, the gateway does not report a
dropped parameter, and it never reports a cap that its value-converting flag lowered. The flags must stay false.

**Phase 4 status: what happens when the cap does not hold.** Three processes can find it: `core-edge` in an answer,
`core-worker` when it settles, and `core-worker` in a probe or drift check. Either the gateway reports that it dropped
the cap, or the provider reports more output than was allowed. The function `withdraw_output_cap()` then takes back
`cap_verified`, stops every route of the provider model, makes their check results `failed` and writes the audit row
`provider_model.cap_withdrawn`, in one step. No passed probe undoes this: a person has to verify the cap again, a
probe has to pass, and a person activates the route (`TestAnOutputCapIsWithdrawn`, `TestWithdrawCap`,
`TestTheWayBackAfterAWithdrawnCap`). If the function cannot be called, the alert `route_not_disabled` says so.

### 6.4 Content URLs and server-side request forgery

Bifrost can fetch customer-supplied content URLs (for example image URLs) from its own network position for
providers that need the data inline (BF-66, Verified (main; identifier present at tag)). If customers could
supply such URLs, they could make the platform's gateway issue requests to hosts of their choosing, pull
large documents that the byte-based input estimate does not account for, and consume gateway memory and
bandwidth that is not billed.

v1 rule: **Core rejects every `http://` and `https://` URL inside message content.** Images are accepted
only as `data:` URIs, only for models with the vision capability, and their size feeds the input estimate
through a worst-case per-image token figure. Since Phase 4 this is built: a model without the number `image_input_tokens`
in the catalog takes no image. Nobody has checked such a number against a real provider. Any protection that may exist
inside Bifrost's own fetch code is not relied on. If remote URLs are offered later, Core must fetch them itself
through a dedicated egress path with its own allow and deny rules, size cap and billing, and pass bytes to the
gateway.

Defence in depth: Bifrost's outbound network access is restricted to the configured provider hosts and the
datasheet mirror (section 8.3), so even an unexpected fetch cannot reach arbitrary destinations.

### 6.5 No header forwarding

Bifrost changes behaviour based on caller-supplied headers: the virtual-key header `x-bf-vk`, the
direct-key switch `x-bf-direct-key`, key selection (`x-bf-api-key`, `x-bf-api-key-id`), extra upstream
headers (`x-bf-eh-*`), log dimensions and metadata (`x-bf-dim-*`, `x-bf-lh-*`), cache controls
(`x-bf-cache-*`), session controls (`x-bf-session-*`), raw-payload echo (`x-bf-send-back-raw-*`), content
logging (`x-bf-disable-content-logging`), asynchronous execution (`x-bf-async-*`), `x-request-id`, and trace
context headers (BF-55, Verified (main; identifier present at tag)). A virtual key is also accepted from
several standard authentication headers, and on the inference path the last qualifying header wins (BF-30,
Verified (tag)).

Core therefore forwards **no** customer header. The complete set of headers Core sends to Bifrost on an
inference call is:

| Header | Value | Source |
|---|---|---|
| `content-type` | `application/json` | Core |
| `x-bf-vk` | The profile credential for `managed-default` | Core's configuration |
| `x-request-id` | `attempt_id`, a UUIDv7 generated by Core for this upstream call (ADR-12) | Core |
| `x-bf-lh-org`, `x-bf-lh-request` | Opaque organization id and request id, for the gateway's log metadata; sent on customer requests only (a platform-initiated call has neither) | Core |
| `x-bf-lh-purpose` | `probe`, `canary` or `drift-check`; sent only on platform-initiated calls, never on a customer request | Core |
| `traceparent` | A trace context generated by Core | Core |

Platform-initiated calls (route probes, the per-profile canary, drift checks) have no request row and no
usage record; they carry `content-type`, `x-bf-vk`, a fresh `x-request-id`, `traceparent` and
`x-bf-lh-purpose`, and no organization or request metadata; the marker lets reconciliation R3b exclude
their log rows (BF-55, Verified (main; identifier present at tag); observed in the log row by
CT-22).

A customer-supplied `x-request-id` never reaches Bifrost. This matters because Bifrost uses the caller's
`x-request-id` as the primary key of its log row and silently drops duplicates (BF-44, Verified (tag)); a
customer who could choose it could collide with, or suppress, the evidence row of another request. Contract
test CT-11 checks that the gateway's control headers behave as read, so that this allow-list is both
necessary and sufficient.

**Observed by CT-11 (passed), CT-10 (failed) and CT-20.** The headers of the table are sufficient, and the other
headers have the effects that make the list necessary.

- The list above was not complete. `x-bf-compat: true` switches the compatibility plugin on for one request and
  removes the output cap, even with every flag false. `x-bf-passthrough-extra-params` sends unknown body fields to
  the provider. Only an allow-list protects against a header that nobody has found yet.
- A duplicate request id is worse than read: when the two calls overlap, the one that ends last can overwrite the
  tokens of the finished row of the other, and nothing counts it. The predefined consequence applies: uniqueness is
  enforced in Core only, and an `attempt_id` is never used twice.

### 6.6 Response re-encoding and Core-authored errors (ADR-04, ADR-13)

Gateway bytes are never forwarded. For a non-streaming response Core decodes the body into typed structures
and re-encodes an OpenAI-shaped response containing only the fields defined in the inference API
specification. For a stream, Core parses the server-sent events properly (comment lines such as the
gateway's heartbeat, BF-42, Verified (tag), are dropped), decodes each chunk, and re-encodes it. Response
headers are built from scratch.

What this keeps away from customers:

| Never emitted | Why |
|---|---|
| The gateway's `extra_fields` object (routing information, served key name, latency, cache debug data, error type, billed usage) | Reveals providers, key names and internal routing (BF-43, Verified (tag) for placement, error-type vocabulary and the billed-usage field) |
| `usage.cost` | A cost figure appears only when an upstream reported one, and the shared OpenAI-compatible handler copies it from any upstream (BF-40, BF-48; both Verified (main; identifier present at tag)); it is not BDRouter's price |
| `x-bifrost-*` response headers and provider response headers | Reveal the gateway and the platform's provider account details (the request-id echo header is BF-44, Verified (tag); the routing-information headers are BF-47, Verified (main); contract test CT-23 enumerates the full set) |
| Gateway and provider error messages | May contain provider names, key identifiers, account limits, internal host names or fragments of the request |

Error handling rules:

- Every customer-visible error message is written by Core from the fault domain, HTTP status and error
  code. The envelope and code vocabulary are in [API_SPECIFICATION.md](./API_SPECIFICATION.md).
- Credential or quota errors on a platform key are platform faults: the customer receives a 503 and an
  alert is raised; the upstream message is never relayed. With Bifrost's default of zero retries, an
  exhausted platform key surfaces as the raw upstream 401/402/403 (BF-47; the `max_retries` default is
  Verified (tag), the surfacing of the upstream status Verified (main); contract test CT-12 checks what the
  caller sees with retries enabled), which is exactly what must not reach a customer.
- A gateway policy refusal (budget, rate limit, access denied, model or provider blocked) is never the
  customer's fault in this design, because customers do not hold gateway credentials. It maps to 503 and to
  an alert of class "gateway guard tripped" or "gateway misconfiguration".
- On a mid-stream failure Core emits one Core-authored error event and closes the stream without the
  `[DONE]` terminator.
- Upstream error bodies are not written to logs (section 14.4).

Contract test CT-23 enumerates every `x-bifrost-*` header and every place `extra_fields` appears, to prove
that re-encoding drops them all.

**Observed by CT-23 (passed), CT-06 and CT-12 (failed).**

- The headers and fields are enumerated. The provider's own headers pass through the gateway, and the provider's
  `x-request-id` replaces the one that Core sent. A reported `usage.cost` always passes, also with
  `ignore_provider_cost`.
- With the template, a refused platform key surfaces as 502 `provider_credentials_exhausted`. The raw 401, 402 or 403
  with the provider's text still occurs with `max_retries` 0, or when several keys are refused. Both are treated as
  a platform fault.
- The gateway does not name the fault domain of an error that it passes on from a provider. Core derives it from the
  status and the fields that are present. This mapping is built, and it is a proposal until the owner approves it
  (P1-08).

**Phase 1 status.** Tests run recorded answers of the pinned image through the whole of Core and find only documented
fields and headers. They cover non-streaming chat, tool calls, provider errors and refusals. Embeddings are open until
Core offers them.

**Phase 2 status.** Streams are re-encoded too. `TestStreaming` in `tests/e2e/relay_test.go` rebuilds every event of a
stream from the documented fields and compares it byte for byte, for complete streams, for errors after the first
chunk and for streams that fall silent. An error before the first chunk is an ordinary answer; there the test checks
the status, the error code and the headers. It uses the pinned gateway and the mock provider, not a real one.

### 6.7 Limits

| Limit | Where enforced | Notes |
|---|---|---|
| Request body size | Reverse proxy and Core; Bifrost's `client.max_request_body_size_mb` set to match | 413 `request_too_large`. Phase 1 value: 10 MiB in Core and in Bifrost |
| Number of messages and content parts | Core, while it reads the body | Exists: 2,048 messages, as many content parts in all messages together, and 64 names in one JSON object. Working defaults, awaiting the owner (P1-09) |
| Header size, header read time, body read time | Core's HTTP server: 32 KiB, 10 s and 60 s | Exists. Protects against slow-request attacks |
| Slow consumer of a stream | Core: 30 s for each piece of up to 64 KiB, and at most 4 MiB waiting for the customer | Exists. A reader that stops reading is treated as a customer disconnect (ADR-16). Core reads from the gateway at its own pace, so a slow reader cannot stretch a call into Core's time limit and avoid the charge |
| Memory of slow streams, parallel streams of one customer | Core: the concurrency limit of the organization | Bounded per organization, **not per process.** One slow stream can take about 8 MiB (4 waiting and 4 being written), and an organization has at most 20 streams. Many organizations together have no common limit (section 20.2, item 25) |
| Size of a gateway response read by Core | Core: 8 MiB for an answer, and for one event of a stream | Exists; far above the size of an ordinary answer within the platform cap of 32,768 tokens |
| Unauthenticated attempts per IP | Core, in process, before any cache or database lookup | Exists: 600 failures per minute and process (section 4.3). Cheap by design; together with the key checksum it rejects garbage with no I/O |
| Requests per minute per key and per organization | Core, Valkey atomic scripts | Exists: 300 per organization, and what the owner sets on a key. 429 with `retry-after` |
| Tokens per minute | Core, on estimated tokens | Exists: 1,000,000 per organization, counted as the estimate of the input plus the output cap. 429 |
| Concurrent requests per organization | Core, Valkey leases of 60 s, refreshed every 20 s by the owning request | Exists: 20. A crashed process cannot leak slots forever |
| Changes in the management API | Core, in process | Exists: 60 per user and minute, deletions free |
| Attempts at logins, codes and emails | Core, Valkey | Exists (section 4.1) |
| Output tokens | Section 6.3 | Hard cap |
| Request duration and stream idle time | Bifrost first, Core as a backstop | See the hierarchy below |
| Reservation lifetime | PostgreSQL clock | Longer than any request can live |

Timeout hierarchy: Bifrost's provider request timeout × (retries + 1) plus back-off is shorter than Core's
maximum request duration, which is shorter than the reservation expiry; Bifrost's stream idle timeout is
shorter than Core's. Bifrost's request timeout does not bound the total duration of a stream (BF-65,
Verified (tag)), which is why Core keeps its own maximum duration. The ordering makes Bifrost time out
first; for a stream that Bifrost ends on its own deadline or idle timeout, Bifrost reports the billed usage
inline while the caller is still connected; a non-streaming timeout records no usage and is released, not
charged (BF-46, Verified (tag)). Contract tests CT-09 and CT-26 check the behaviour and the ordering.

**Observed by CT-09, CT-12 and CT-26 (failed).** With the template, Bifrost's limits of 120 s per call and 60 s idle
fire before Core's 300 s. Three points differ from the reading:

- A stream that ends on the request deadline carries no usage; this happens only before the provider sends its
  headers. The predefined consequence applies: Core's backstop is the only path, and the cost is absorbed.
- A stream that ends on the idle timeout carries the usage, but no status. Core reads the usage from every error event.
- A refused key is replaced by another key in addition to the retries. The number of calls can reach the retries plus
  the number of keys, and the formula above has to use that sum. One key per provider is proposed at first (P1-06).

**Phase 2 status.** Core ends a call after `max_request_duration` (300 s, a system setting) and a stream that is silent
for 90 s after its first event. Rule 8 of the configuration lint computes the longest time that Bifrost can take, with
the retries and the keys, and refuses a template that is too slow, or whose idle timeout is not below Core's. It does not
see the time that a request waits in the gateway's queue.

**Phase 4 status.** The Admin API accepts 270 to 300 s for `max_request_duration`, and rule 8 calculates with the 270 s,
because the lint cannot see the database.

When Valkey is unavailable, Core falls back to a conservative in-process limiter. Money safety never depends
on Valkey: the wallet hold is taken in PostgreSQL.

**Phase 3 status.** The limits are built (`apps/core/internal/ratelimit`), and all their numbers are working defaults,
awaiting the owner. `TestTwoProcessesShareTheLimits`, `TestTheSlotOfACrashedProcessComesBack` and
`TestLimitsWithoutValkey` run against a real Valkey. No load test has been made. The limits are not exact:

- Without Valkey each process allows half of a limit and knows nothing of the others. With several `core-edge`
  processes the sum can exceed the limit.
- While Valkey goes away or comes back, up to one and a half times the concurrency limit can run for a short time.
- Valkey may remove a counter when its memory is full. The limit then begins anew.

### 6.8 Cost-amplification and abuse controls

A gateway that bills per request is attacked by making the platform pay more than the customer does. The
table lists the known patterns and the control for each. The billing mechanics are specified in
[BILLING_DESIGN.md](./BILLING_DESIGN.md).

| Attack pattern | Control |
|---|---|
| Ask for several choices, a priority tier, built-in tools, audio output or another unpriced feature | Rejected by the allow-list (6.2) |
| Remove or inflate the output limit | Single Core-computed cap (6.3); `cap_verified` gate; compatibility plugin off |
| Send input whose token count is far above its byte size (non-Latin text, images, tool schemas) | The input estimate is an upper bound, not a typical value, with worst-case rates and a safety margin |
| Reference a large remote document by URL | http(s) content URLs rejected (6.4) |
| Disconnect before the answer arrives so nothing is billed | Disconnects are drained by default: Core keeps the upstream call open and settles on exact usage (ADR-16). Cancelling is an explicit per-model opt-in allowed only where the provider's cancel billing is verified. Which policy applies is owner decision OD-02. |
| Use a model whose provider returns no usage | A model is listed only when `usage_reliability` is `verified`; a success with zero usage goes to deferred settlement and the model is flagged for delisting |
| Run many concurrent maximum-cap requests on a small balance | Each request holds its worst case in the wallet before dispatch; the conditional `UPDATE` admits only what the balance covers |
| Drive the wallet negative through an estimator shortfall and abandon the account | Upper-bound estimate plus safety margin; overage metric and alert; the organization is blocked from new requests while its available balance is zero or negative; no free credit in v1 |
| Trigger gateway retries that are billed upstream several times | `max_retries` is 1, and one key per provider at first, because each further key allows a further call (6.7); Core makes one gateway call per customer request (ADR-12); absorbed cost is recorded and reconciled |
| Farm free credit with throw-away accounts | No automatic sign-up or promotional credit in v1 (OD-06) |
| Exhaust a platform provider key for everyone | Per-organization rate and concurrency limits; per-provider spend-rate alarm (below) |
| Send an image, tool schemas or a long reasoning task whose tokens the estimate misses | The estimate counts schemas and calls by their bytes and each image with the number of the catalog; reasoning tokens are output and stay below the cap |

**Phase 4 status: the spend-rate alarm** (`apps/core/internal/gatewaywatch/spend.go`). Every minute the worker adds up
what each provider cost in the last hour and compares it with `provider_spend_alarm_usd_micros` (20 USD per provider
and hour). The sum has three parts: what the usage records hold, charged or absorbed; the worst case of requests whose
cost nobody knows yet; and the calls that Core made for itself, from the marked records of the gateway.

- **The alarm only alerts. It stops nothing**, and nobody receives the alert until monitoring exists (section 14.4).
- Without the gateway's records the third part is missing. The alarm says so (`spend_evidence_unavailable`) and judges
  the rest.
- It believes Core. A customer process that somebody has taken over can write usage records with a cost that is too low.
  A provider key that is used outside BDRouter does not appear at all. For both only the invoice of the provider helps
  (R4, not built).

The tests are `TestTheSpendAlarm`, `TestCostThatWaitsForSettlement`, `TestReleasedRequestsStayInTheAlarm` and
`TestTheSpendAlarmWithoutTheGateway`.

Residual risk in v1: per-key spend limits do not exist yet. A stolen key can therefore spend up to its
organization's available balance, and by holding funds in many concurrent requests it can temporarily starve
the organization's other keys. The mitigations available in v1 are per-key rate limits, the organization's
concurrency limit, model and IP allow-lists on the key, fast revocation, and low-balance notices. Per-key
spend limits are planned for a later phase and must be enforced inside the reserve and settle transactions
in PostgreSQL, never in Valkey.

---

## 7. Bifrost hardening and isolation

### 7.1 Why Bifrost is never public

ADR-02 keeps Bifrost on a private network with Core in front of it. The decision follows from these facts
about Bifrost OSS:

| Fact | Label | Consequence for BDRouter |
|---|---|---|
| One HTTP listener serves inference, the `/api` management API, the dashboard, metrics and health. No flag disables the dashboard, there is no separate admin port, and the listener has no TLS (BF-50). | Verified (main; identifier present at tag) | Publishing the inference port publishes the admin API and the dashboard. |
| Administration is protected by a single admin username and password. If Bifrost runs without a configuration store there is no admin authentication at all (BF-53). | Verified (tag) | There is one all-powerful credential and no finer control. |
| Role-based access control, admin API keys, single sign-on, audit logs and vault secret back ends exist only in the Enterprise module (BF-10). | Enterprise-only (the boundary itself is Verified (main; identifier present at tag)) | BDRouter cannot delegate limited access to the gateway; it must wrap it. |
| Caller-supplied headers and the `fallbacks` body field change routing, key selection, logging and caching (BF-55). | Verified (main; identifier present at tag) | A customer talking to Bifrost directly could steer it. |
| Budgets are USD floating-point caps checked against usage that is recorded after the response; there is no hold, and concurrent requests overshoot (BF-32). | Verified (main; identifier present at tag) | The gateway cannot protect a prepaid balance. |
| Bifrost does not return its computed cost to the caller (BF-40). | Verified (main; identifier present at tag) | Billing must be computed by Core. |
| Configuration, virtual keys and counters live in process memory, loaded at start; nothing synchronises between processes (BF-20). | Verified (main) | The gateway is a single replica in v1 (ADR-20). |
| Bifrost's documentation calls multi-node OSS on PostgreSQL unsupported (BF-20). | Docs-only | Same. |
| Virtual-key values are stored reversibly and are returned in plaintext by the admin API unless redaction is requested (BF-30). | Verified (tag) | The admin API is a credential-disclosure path. |

The alternatives were rejected for security as well as maintenance reasons. Making Bifrost the public
entry with a custom plugin calling Core would need a self-built gateway binary, because the stock image
cannot load custom plugins (BF-57, Verified (main; identifier present at tag)), and would still share one
listener with the admin API. Embedding the Bifrost Go SDK in Core would tie Core to Bifrost's internals.

### 7.2 Hardening profile (summary)

The complete profile, key by key, is in [ARCHITECTURE.md](./ARCHITECTURE.md). All keys were read in the
v2.9.2 schema or source, and each is covered by a contract test before the design relies on it. The
security-relevant settings are:

| Area | Setting | Purpose |
|---|---|---|
| Exposure | Port not published; reachable only from `core-edge` and `core-worker`; single replica | TB-3 isolation |
| Image | Pinned to v2.9.2 by digest and mirrored to a registry BDRouter controls | Supply chain (7.11) |
| Authority | `source_of_truth: "config.json"`; every relied-on section present in the file | Out-of-band edits are reverted at each start (7.4) |
| Allow-list semantics | `version: 2` set explicitly | Empty allow-lists deny everything; with `version: 1` an empty list would mean "allow all" (configuration schema, Verified (tag)). The deny-by-default profile of 7.5 depends on it |
| Stores | Configuration store and log store in PostgreSQL database `bifrost`, role `bifrost`; explicit `client.log_retention_days` | Always runs with a configuration store, so admin authentication exists |
| Admin authentication | `governance.auth_config` with username and password from environment references and `is_enabled: true`; setup token from the environment | 7.3 |
| Encryption at rest | `BIFROST_ENCRYPTION_KEY` set before first start | 7.9 |
| Inference authentication | `client.enforce_auth_on_inference: true` | No anonymous inference, even inside the private network |
| Direct keys | `client.allow_direct_keys: false` | A caller cannot bring a key and bypass the profile |
| Content | `client.disable_content_logging: true`; `allow_per_request_content_storage_override: false`; `allow_per_request_raw_override: false` | ADR-25: no content at rest |
| Metadata placement | `client.extra_fields_placement: "body"` | Keeps billed-usage evidence, which the header placement drops (BF-43, Verified (tag)) |
| Browser access | `client.allowed_origins` without a wildcard | The dashboard and API are not callable from arbitrary web origins. Bifrost always accepts `localhost` origins too, whatever the list says (Verified (tag)) |
| Body size | `client.max_request_body_size_mb` equal to Core's limit | 6.7 |
| Compatibility plugin | `client.compat` block present with every flag false | 7.7 |
| Passthrough | `"passthrough": {"allowed_routes": []}` on every built-in provider | 7.8 |
| Provider storage | `openai_config.disable_store: true` where the provider honours it | Content is not stored at the provider by default |
| Custom upstreams | `ignore_provider_cost: true` | An upstream cannot dictate cost figures |
| Custom upstream names | Must not contain `bedrock`, `cohere`, `together`, `vertex_ai`, `runwayml`, `fireworks_ai` or `github_copilot` | Avoids another provider's catalogue prices being applied to the evidence cost (the substring rule in Bifrost's pricing lookup is Verified (main)) |
| Retries | `network_config.max_retries: 1`; explicit request and stream-idle timeouts | Bounded upstream calls (6.7) |
| Disconnect handling | Every provider's `on_client_disconnect` left at `cancel`; `client.usage_estimation_tokenizers` decided explicitly | Core decides drain or cancel by keeping or closing its own connection (ADR-16); the setting and the estimator are BF-46, Verified (tag) |
| Virtual keys | Static profiles with stable id and name, value from the environment, deny-by-default provider configurations | 7.5 |
| Datasheets | `framework.pricing.pricing_url` and `framework.pricing.model_parameters_url` pinned to BDRouter-held copies | 7.6 |
| Unused features | No semantic cache; MCP, relays and every other unused section declared as empty; `feature_flags.flags.warp.enabled: false`; `framework.pricing.mcp_library_sync_interval: 0` | Smaller attack surface, fewer outbound calls (7.10) |
| Logging plugin | Enabled | It is the source of settlement evidence |
| Telemetry plugin | Disabled | An impossible token count of a provider ends the process while it is on (7.12). The gateway then has no `/metrics` (section 14.4) |
| Full queue | `client.drop_excess_requests: true`, a queue and a concurrency of 1,000 | A full gateway answers at once instead of keeping requests waiting. Working values; no load has been measured |
| Budgets and rate limits | Not used for customers | ADR-05 |

A configuration lint in CI checks the template against this profile and fails the build when, for example,
a provider lacks the empty passthrough block. The top level of the file rejects unknown keys (configuration
schema, Verified (tag)), so the lint also fails on a key placed in the wrong block.

**Observed in Phase 1.** The schema only describes the file; the gateway does not check the file against it. A
file with an unknown top-level key, or with `log_retention_days` at the top level, started and reported
healthy without a warning, and the validation function in the source at the tag has no caller outside tests.
The lint is therefore the only protection against a misplaced or misspelled setting.

**Phase 1 status.** The lint exists (`make bifrost-lint`, also run in CI) and passes on the template. It has eight
rules, listed in [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md) work package 1.5. Rule 7 covers
the file properties of the profile that rules 1 to 6 do not name; without it a file with content logging switched on
would pass. Since Phase 2 it also requires that the telemetry plugin is off. Rule 8 checks the timeouts (section
6.7). The lint refuses every key that is not in the reviewed profile, at any level and in any other spelling, so
other plugins, exporters and object storage fail, and so does a literal credential in any form that Bifrost reads.
Its limit: it does not judge the value of a listed key that no rule names, for example another `base_url`. A change
to such a value needs a careful review.

**Observed by CT-22.** `POST /v1/async/chat/completions` works although nothing is configured for asynchronous jobs: it
answers 202 and stores the answer in Bifrost's database. No setting that closes it is known. Core never calls it;
the path-filtering proxy of section 8.2 would close it for everybody else on the network.

### 7.3 The admin credential

The Bifrost admin credential is the most dangerous secret in the system after the provider keys themselves.
With it, a caller can read virtual-key values in plaintext (BF-30, Verified (tag)), create providers at run
time (BF-52, Verified (main)), and re-price or bulk-delete the log rows BDRouter uses as evidence (BF-45,
Verified (tag) for the routes). In short, it equals full control of the data plane and of all platform
provider keys.

Rules:

- It is configured under `governance.auth_config` with `is_enabled: true`. The top-level `auth_config` key
  is deprecated, and without `is_enabled: true` authentication is treated as disabled (BF-69, Verified
  (tag)). The configuration lint enforces both points.
- Bifrost always runs with a configuration store, because without one there is no admin authentication
  (BF-53, Verified (tag)). For the same reason the vendor-documented file-only multi-node mode is not usable
  (ADR-20).
- Only `core-worker` holds the credential. `core-edge`, `core-api` and `core-admin` do not. Phase 2 status:
  `bdrouter edge` refuses to start when it is given the credential, and `bdrouter worker` refuses to start without it.
  A test of the repository checks that Compose gives it to `bifrost`, `core` and `core-worker` only. The `core` container
  of the development environment runs `serve`, which holds everything.
- The worker logs in once with `POST /api/session/login` and reuses the session cookie, logging in again on
  a 401. HTTP Basic is not used on hot paths because it runs a bcrypt comparison on every request (BF-69,
  Verified (tag)).
- Core only reads through the admin API: single log rows, log rows by time window, the dropped-log counter, health
  and, since Phase 4, the configuration, the number of skills and the prompt folders for the drift check (the log
  routes are BF-45 and the dropped-log counter route is BF-67; both Verified (tag) for the routes). Core never writes
  to `/api`. The one exception is an optional, one-time provisioning call by operators to switch off the announcements
  feed (7.10).
- The dashboard is not used. Operators change the gateway through the configuration file and a restart
  (ADR-29).

**Observed by CT-25 (passed).** The session cookie works on the log routes. It is `HttpOnly` and valid for 30 days,
so it is a secret of the same weight as the credential. While the gateway's database is down, a valid session gets
401 and a login fails. The worker must therefore not log in again in a tight loop, and a 401 alone is no sign of
tampering.

**Phase 2 status.** The worker reads three things: one log row by its id, the dropped-log counter and the health
endpoint. It keeps one session, logs in again at most once per call, and after a failed login waits 1 second, doubling
up to 1 minute. Tests against the pinned image cover the reading and an outage of the gateway's database.

**Phase 4 status.** It reads three more things for the watch over the gateway: the log rows of platform calls by time
window, `GET /api/config` with the skills and prompt folders, and the counter for `GET /admin/v1/gateway/health`. Of the
configuration only the names of settings that differ leave the adapter, never a value. They go to `gateway_observations`,
where `core-admin` reads them.

Accepted risk: Bifrost OSS has no read-only admin role (finer-grained admin access is Enterprise-only,
BF-10), so the worker holds a full-control credential in order to read logs. Reading Bifrost's log tables
with a read-only SQL role would give less privilege, but it is excluded by ADR-03 and ADR-19: Core must not
depend on Bifrost's internal schema. The compensating controls are the worker having no public listener,
the configuration file reverting any change at the next start, the drift check, and the
path-filtering proxy (section 8.2) that limits the worker to the few read routes it needs. The drift check exists since
Phase 4. **The proxy does not exist yet.** Until then only Core's own code limits what the worker does with the
credential.

### 7.4 Configuration authority and drift

Bifrost's top-level key `source_of_truth` decides who wins between the configuration file and the database
store. The default, `split`, merges file sections into the store and keeps database-only rows and edits made
through the dashboard or API; the value `config.json` makes every section present in the file authoritative
at each start, reverting out-of-band edits and pruning removed providers, keys and virtual keys (BF-64,
Verified (tag)).

BDRouter sets `source_of_truth: "config.json"` and keeps every relied-on section (client, providers,
virtual keys, admin authentication, feature flags) in the file. Under the default mode a change made with
the admin credential — a wider virtual key, an extra provider, authentication switched off — would survive
every restart, and removing a leaked virtual key from the file would not remove it from the gateway.

Between restarts, a change made through the admin API would still be live, because Bifrost keeps its
configuration in process memory and refreshes it after a write it handles itself (BF-20, Verified (main)).
Two controls cover that window:

- `core-worker` runs a drift check that verifies every active route stays routable and raises an alert when
  the gateway no longer matches what Core expects.
- Reconciliation job R3b pages through Bifrost's log rows and flags any row that matches no Core request
  and does not carry the platform marker `x-bf-lh-purpose` (`probe`, `canary`, `drift-check`): that is
  traffic which reached the gateway without passing Core. Marked rows are not ignored: they are counted,
  their cost is summed per provider as platform expense and included in the per-provider spend-rate alarm,
  so a caller that forged the marker with a leaked profile credential would still show up as abnormal
  platform spend.

Contract test CT-21 verifies the reverting and pruning behaviour on the pinned image. If it fails, ADR-06
and ADR-29 are re-evaluated before anything depends on them.

**Observed by CT-21 (failed).** In the sections that the file contains, edits are reverted and added entries are
pruned. The template therefore declares every unused section as empty; without that, an entry added to a missing
section survived every restart. A restart does **not** repair these:

| Changed through `/api` | After a restart | Recovery |
|---|---|---|
| The value of a virtual key | The value set through the API stays valid, and the value in the file is refused once the cooldown ends | Declare a value that was never used before |
| The datasheet URLs | The changed URLs stay | One start with another value in the same section, for example another synchronisation interval, then a start with the reviewed file |
| Skills and prompt folders | They stay | Delete them through `/api`; BDRouter uses neither |

The predefined consequence is the re-evaluation of ADR-06 and ADR-29. The proposal is to keep both, with extra rules
instead of a provisioning through the management API: nobody uses the API route that rotates a key, the drift check
also compares the datasheet URLs, the skills and the prompt folders, and the canary runs periodically. The owner decides
(P1-04 in [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md) section 12.3).

**Phase 4 status: the drift check is built** (`apps/core/internal/gatewaywatch/drift.go`). Every 15 minutes the worker
makes one small call for each active route, because only a call uses the key, the provider and the model together, and
compares the configuration that the gateway reports.

| What it sees | What it does |
|---|---|
| A route that the gateway refuses, or that answers without usage or from another place | The result is stored on the route and the alert `route_failed` is raised. **The route stays active**, so that a short fault of a provider needs nobody to bring it back. It cannot be started again before a probe passes |
| A cap that does not hold | Stops the routes of the provider model (section 6.3) |
| Another value of `pricing_url`, `model_parameters_url`, `enforce_auth_on_inference`, `allow_direct_keys`, `disable_content_logging` or `hidden_request_types`; any skill or prompt folder | The alert `gateway_configuration_changed` with the names, not the values |
| A gateway that does not answer | An alert. It says nothing about the routes, and they keep their results |

A probe and a check of the same route can overlap. A result does not replace one that was stored after its own call
began (`TestAnOldCheckDoesNotReplaceANewerProbe`, `TestAnOldProbeDoesNotReplaceANewerCheck`). Only the finding that a cap
does not hold always counts.

Its limits: it sees no other setting, for example an added provider, a wider virtual key, another `base_url`, a
compatibility flag, or a stored prompt outside a folder. A restart with the reviewed file reverts the first four, not
the prompt. Between two checks a change goes unnoticed. In drain mode the alerts about the gateway are silent, because its restart is expected.
The tests are `TestTheConfigurationOfTheGateway`, `TestARouteThatTheGatewayLost` and `TestDrainModeIsQuiet`, and for
the pinned image `TestAdapter` in `tests/adapter`. R3b does not exist yet; until then the cost of marked rows is part
of the spend-rate alarm, and unmarked rows without a request go unnoticed.

### 7.5 Silent virtual-key failure and the canary

In BDRouter a Bifrost virtual key is a routing and credential profile, not a customer identity (ADR-06). v1
has one, `managed-default`, declared statically in the configuration file with its value taken from an
environment reference and with deny-by-default provider configurations that list exactly the allowed
providers, models and key ids (BF-33, Verified (main; identifier present at tag)).

The failure modes are silent. A configured value that does not start with `sk-bf-` is replaced by a
generated one, and an unresolved environment reference causes the key to be skipped; in both cases only a
warning is logged and Bifrost still starts and reports healthy (BF-30, Verified (tag)). Because a
credential is mandatory on inference (BF-31, Verified (tag)), every request from Core would then be refused
while the health endpoint stays green.

**Observed in Phase 1.** A value without the prefix behaves as read. An unresolved reference depends on the
database: with an existing database the gateway starts healthy, logs a warning and answers Core with 401; on a
first start with an empty database it exits with an error. The canary stays necessary because of the other two
cases. The development Compose file also refuses to start the gateway while any of its variables is empty.

**Observed by CT-21.** With an existing database, a value without the prefix is accepted at first and refused only when
the rotation cooldown ends, one hour in the template. One canary after a start would pass and the outage would come
later. The canary therefore has to run repeatedly.

Controls:

- Core's readiness for the data plane requires an **authenticated canary per gateway profile**: a request that
  proves the profile credential is accepted. It runs after every Bifrost start and repeatedly after that. It must
  be authenticated with the profile credential and need no real provider account. The canary carries
  `x-bf-lh-purpose: canary` and creates no request row and no usage record (section 6.5). Liveness alone is not
  readiness.
- **Phase 1 status.** The canary is a chat request for a model that the profile does not allow. Only the refusal
  `policy_model_blocked` passes: Bifrost gives it after it has accepted the key and found the provider on it.
  `/v1/models` cannot serve as a canary, because it answers 200 without a credential (CT-02). The canary runs when
  something asks Core for `/readyz`, at most every 15 s. A deployment must therefore poll `/readyz`. Since Phase 4 the
  worker also runs it every minute with its own copy of the credential, stores the result and raises `canary_failed`.
- **Phase 1 status.** Core refuses to start when its profile credential lacks the prefix `sk-bf-`. This covers Core's
  copy only. If only Bifrost's copy is wrong, the canary finds it.
- **Changing the value of the variable is a hard cut-over.** The reading was that the previous value stays valid for
  `client.vk_rotation_cooldown` (BF-30, Verified (tag)). *Observed by CT-21:* Bifrost stores the reference and not
  the value, sees no rotation, and refuses the old value at once. An overlap exists when the file refers to a
  *second* variable while the first one stays set. The procedure is in section 10.5.
- The profile credential is a shared bearer for the platform keys behind the profile, with no Core billing
  attached. It is held only by the Core processes that call the gateway's inference routes (section 10.3)
  and is never sent anywhere except Bifrost.

Contract tests CT-03 and CT-21 cover the static key, the deny-by-default configuration and the two silent
failure modes.

### 7.6 Datasheet pinning

Bifrost downloads a pricing datasheet and a model-parameters datasheet from a vendor URL on a schedule. On a
first start with an empty database, both must be reachable or the start fails. Their content is not merely
advisory: it drives the compatibility plugin's parameter handling and the cancel-billing behaviour, so a
vendor-side change could alter what Bifrost sends upstream within the synchronisation interval, without any
BDRouter deployment (BF-60, BF-72; both Verified (main; identifier present at tag)).

BDRouter pins both URLs to versioned copies it holds itself (`deploy/bifrost/` in the repository, served
from inside the private network). Updating a copy is a reviewed change gated by the contract tests. The
gateway's outbound access to the vendor host is then unnecessary and is blocked. Contract test CT-01 checks
that pinned copies are accepted and what happens when a URL is unreachable on first start; if pinning does
not work as read, a datasheet mirror becomes mandatory infrastructure.

**Observed by CT-01 (passed).** The pinned files work, and no mirror is needed. A first start with an empty database
fails if one of the two is missing; a later start without them is healthy.

**Phase 1 status.** The copies are served as files: `deploy/bifrost/datasheets/` is mounted read-only and the
template uses `file:///app/datasheets/` URLs, which rule 7 of the lint requires. No HTTP server takes part.

- The committed copies are the vendor's sample of five models, taken from the release tag, with checksums. It is
  enough to start the gateway and to serve the mock upstream. **The full datasheets must be obtained, reviewed
  and pinned before any real model is configured.**
- Observed in Phase 1: the gateway started from these files on a network without internet access. A changed file
  only adds and updates rows; a model removed from a file keeps its rows in database `bifrost`.

### 7.7 Compatibility plugin off

As described in section 6.3, the compatibility plugin can drop the output cap, convert a chat request to a
different API and rewrite parameter values, and it is active by default when its flags are omitted (BF-63,
Verified (tag)). Each of those behaviours would break a guarantee: the cost bound (ADR-08), the "no content
stored" rule if a converted request type is stored by the provider, and the positive allow-list.

The profile therefore contains the `client.compat` block with every flag set to false: `convert_text_to_chat`,
`convert_chat_to_responses`, `should_drop_params`, `should_convert_params`, `azure_deepseek`,
`force_reasoning_only_models_to_responses` and `convert_decision_to_responses`. The configuration lint
fails if the block or any flag is missing, and the adapter rejects any response that reports a drop or a
conversion. Contract test CT-20 covers it.

**Observed by CT-20 (failed).** Two changes happen outside the plugin, with every flag false and without a report: caps
below 16 are raised (section 6.3), and for a reasoning model of the built-in OpenAI provider `temperature`, `top_p`,
`logprobs` and `top_logprobs` are removed. The second does not raise the cost, but the customer does not get what was
asked for. The proposal is a mark in the catalog and a 400 `unsupported_parameter` (P1-08). Phase 4 built it
as a working default: the capability `sampling`, set by a person, and no `logprobs` at all.

### 7.8 Passthrough closed

Bifrost can forward provider-native routes ("passthrough"). If a built-in provider's `passthrough` block is
omitted, every passthrough route is forwarded; an empty `allowed_routes` list forwards none; custom
providers forward none by default (BF-71, Verified (tag)). An omitted block on a single provider would
therefore reopen provider-native file, batch and similar routes on a platform key.

Every built-in provider in the profile declares `"passthrough": {"allowed_routes": []}`, and the
configuration lint fails if one does not. Contract test CT-14 verifies the lock-down; if it cannot be
locked, a path-filtering proxy in front of Bifrost (section 8.2) becomes mandatory.

**Observed by CT-14 (failed).** The empty block closes every `*_passthrough` route that was tested (OpenAI, Anthropic,
Gemini, ElevenLabs, Runware and the custom provider) **except `/chatgpt_passthrough`**. By the source, a route with a
fixed target address is exempt from the block. As soon as a built-in provider `openai` is declared, this route picks
the stored OpenAI key and connects to `chatgpt.com`, whatever `base_url` says. The test network has no way out, so
the connection failed; that the key would be sent was read in the source, not seen. The routes of Azure, Bedrock and
SageMaker, and Vertex behind the Gemini prefix, were not tested.

**The predefined consequence applies: the path-filtering proxy is mandatory** (section 8.2). The template is not
affected today, because without that provider the route is refused. The proposed deadline is therefore the first
built-in provider, together with an egress limit to the configured provider hosts (P1-03).

The same run showed that an empty passthrough block does not close other provider-native routes: the file routes
under `/openai/v1`, `/v1` and `/anthropic/v1`, and the native chat route under `/openai`, were forwarded with the
platform key. The proxy needs a list of allowed routes, not a list of forbidden ones.

**Observed in Phase 1.** With a built-in provider whose block was omitted, the gateway forwarded a
provider-native request with the platform key. A custom provider's `allowed_requests` is not a complete filter
either: with chat allowed and the Responses API not allowed, `POST /v1/responses` succeeded, because the
gateway converts it to a chat request. Core's own allow-list stays the control for what customers can call.

**Phase 1 status.** The lint requires the empty block on every provider, custom ones included. The template
declares no built-in provider, because the schema requires at least one key for each and no provider account
exists.

### 7.9 The at-rest encryption key

Bifrost's database holds provider key material and virtual-key values. Encryption of those values
(AES-256-GCM) is opt-in through `BIFROST_ENCRYPTION_KEY`; without it they are stored in plaintext, and the
key cannot be changed later without wiping the database (BF-54, Verified (main); contract test CT-28 checks
that the relevant columns are not plaintext when the key is set).

Rules:

- The key is set before the first start and is treated as **non-rotatable**. Observed in Phase 1: without it the
  gateway starts, reports healthy, stores the values in plaintext and logs no warning. The deployment must
  therefore refuse to start the gateway when the variable is empty, as the development Compose file does.
- It is stored in the secret store and backed up separately from the database backups. A backup of database
  `bifrost` together with the key discloses every platform provider key.
- If CT-28 fails, database `bifrost` is treated as a secret store in its own right: access is restricted
  further and encryption is applied at the storage layer. *Observed by CT-28 (passed):* no table holds a provider
  key, the admin password or a virtual key in plaintext when the key is set, and Bifrost exits when it is started
  with another key on the same database. The table of virtual keys also holds an unsalted SHA-256 of each value, so
  the values must be long and random.
- The procedure for a suspected compromise is in section 10.5.

### 7.10 Unused features and outbound calls

- Semantic cache, MCP gateway, asynchronous jobs and relays are not configured. The feature flag
  `feature_flags.flags.warp.enabled` is set to false (BF-70, Verified (tag)).
- `framework.pricing.mcp_library_sync_interval: 0` disables that synchronisation (BF-72, Verified (main;
  identifier present at tag)).
- The announcements feed has no configuration-file switch in v2.9.2; it can be disabled only through
  `PUT /api/rss/settings`, and it is fetched only when the dashboard requests it (BF-70, Verified (tag)).
  Mitigation: the dashboard is not used and the egress allow-list blocks the feed host. Operators may make
  the one-time call to disable it during provisioning.
- No additional telemetry export is configured on Bifrost in v1. Enabling one (for example the
  OpenTelemetry plugin, which exists in OSS per BF-11, Verified (main; identifier present at tag)) needs a
  privacy review first, because how it treats request content has not been verified (Unverified).
- Provider-level Bifrost budgets are optional, approximate (BF-32, Verified (main; identifier present at
  tag)) and ineffective for custom providers, which get no catalog pricing (BF-48, Verified (main;
  identifier present at tag)). The primary guard against runaway provider spend is on Core's side: a
  per-provider spend-rate alarm computed from Core's usage records as total provider cost,
  `provider_cost_usd + coalesce(absorbed_cost_usd, 0)` ([BILLING_DESIGN.md](./BILLING_DESIGN.md),
  section 15.4). The cost of platform-initiated calls is added to it as platform expense (section 7.4). It exists since
  Phase 4 and only alerts (section 6.8).

### 7.11 Supply chain of the gateway image

| Fact | Label |
|---|---|
| The latest stable gateway release is v2.9.2 (BF-01). | Verified (tag) |
| The image runs as user id 1000, listens on port 8080, binds all interfaces inside the container, declares a data volume at `/app/data` and has a health check (BF-04). | Verified (main) |
| Registry contents, the image digest and whether the v2.9.2 artefacts are signed. Signing was found only in the `main` branch's release pipeline (BF-04). Phase 1 recorded the digest and found no signature; see the rules below. | Unverified |
| The release cadence is fast: eight releases between 2026-11-06 and 2026-12-18 (BF-05). | Docs-only |
| Only the latest minor version receives fixes (BF-05). | Verified (main) |
| The unreleased v3.0.0 on `main` changes interfaces and defaults, including passthrough defaults (BF-05). | Verified (main) |

Rules (ADR-26):

- The image is pinned by version **and digest**. The digest was recorded in `deploy/bifrost/VERSION` on
  2026-12-24, when the image was first pulled:
  `sha256:1d0a243bf1d1c3e52c4673e0b8a0fca937774c3172e46023d1b5865cde76352e`. The Compose file refers to the image
  by this digest, and a unit test compares the two files.
- The pinned image is mirrored into a registry BDRouter controls, so that a removed or replaced upstream
  tag cannot change what runs. The mirrored image is scanned for known vulnerabilities. **Phase 1 status: no
  mirror exists.** The proposed location, `ghcr.io/<repository owner>/bdrouter-bifrost` as a private package,
  awaits the owner's confirmation; nothing has been pushed, and the image is pulled from `docker.io` by digest.
- If a signature exists for the pinned release it is verified at mirroring time. The check on 2026-12-24 found
  none on `docker.io` or `ghcr.io` (what was checked is in `deploy/bifrost/README.md`), so nothing was verified
  cryptographically and the digest pin is the only integrity control.
- Because the image binds all interfaces, isolation depends on the network (section 8), not on the bind
  address.
- Container hardening (no added capabilities, no privilege escalation, resource limits, a read-only root
  file system with only `/app/data` writable) is recommended and is to be tried in Phase 1; whether Bifrost
  runs correctly under each restriction has not been tested. Observed in Phase 1: the gateway starts, restarts
  and serves a chat request with a read-only root, all capabilities dropped, no privilege escalation, and only
  `/app/data` and `/tmp` writable. The development Compose file uses these settings. Resource limits are untested.
- Upgrades are deliberate and gated by the full contract suite. A pinned gateway stops receiving fixes as
  soon as a newer minor version exists, so release notes and security advisories of the upstream project
  are watched, and a security-relevant release triggers an upgrade through the contract suite rather than a
  blind bump. v3.0.0 is treated as a migration project, not an upgrade.

### 7.12 Single replica, drain mode and the BYOK instance

- **Single replica.** Bifrost is a single point of failure for inference in v1 (ADR-20). Core degrades
  cleanly: new requests receive 503 and their holds are released. This is an availability risk, not an
  integrity risk.
- **One answer could end the process.** *Observed by CT-13 in Phase 1 (failed):* a non-streamed answer in which the
  provider reports a negative prompt or completion count ends the whole gateway, with every request in flight, and
  the log rows of the last seconds are lost. No customer can send such a count; a faulty or compromised upstream
  can. The defect is in the telemetry plugin that is on by default; with the plugin off, the process keeps running.
  *Phase 2 status:* the template disables the plugin (P1-05, working default, awaiting the owner), and the lint
  requires that. CT-13 checks that the process survives such an answer, and that it still ends with the plugin on;
  `make dev-check` repeats the first check in the development environment. The defect has not been reported to the
  Bifrost project. The development Compose file restarts the process after any crash. *Proposed:* every deployment
  has a restart policy with an alert (P1-07); the alert does not exist. Core itself never charges impossible counts.
- **Stopping.** *Observed by CT-13:* on a stop signal the gateway finishes the requests in flight and writes their
  log rows. A platform that kills it earlier than the longest request takes loses both.
- **Drain mode.** Changing gateway configuration needs a restart (ADR-29). The restart is done under
  `system_settings.inference_drain`: the edge returns 503 with `retry-after` to new requests, waits for
  in-flight requests, the operator restarts Bifrost, the canaries and probes pass, and drain ends. Only the
  `owner` role can switch drain mode. **Phase 4 status: built.** The statement that places a hold reads the switch
  itself, so no request that is admitted after it slips through; `GET /admin/v1/gateway/health` says how many are still
  running. Drain mode never ends by itself. Switching it raises an alert. `TestDrainRehearsal` in
  `tests/e2e/catalog_test.go` restarts the pinned gateway with a changed configuration while a request runs, with the
  mock provider.
- **BYOK later, on a separate instance (ADR-23).** When direct keys are allowed, a direct key alone
  satisfies inference authentication with no virtual-key restrictions, and a header value starting with
  `sk-bf-` is never treated as a direct key but is consumed as a virtual key instead (BF-56, BF-68; both
  Verified (tag)). Enabling direct keys on the instance that holds platform keys would therefore create
  paths around the profile. BYOK traffic will use a second instance, `bifrost-byok`, with its own database,
  **zero platform keys** and `allow_direct_keys: true`; the managed instance keeps the setting false
  permanently. Further BYOK requirements are in sections 10 and 11.

### 7.13 Security-relevant contract tests

These contract tests gate security controls. All run against the pinned image with a mock upstream unless
stated; the full list is in [ARCHITECTURE.md](./ARCHITECTURE.md). Consequences marked with an asterisk are
proposed by this document; the others are the predefined dispositions recorded in
[DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md).

| Test | What it proves | If it fails |
|---|---|---|
| CT-01 | Start-up with pinned datasheet copies | A datasheet mirror becomes mandatory infrastructure |
| CT-02 | Inference without a credential is refused; `/api` without the admin credential is refused | The hardening profile is revised before any use * |
| CT-03, CT-21 | Static profile key, deny-by-default, configuration authority, silent failure modes, rotation cooldown | ADR-06 and ADR-29 are re-evaluated |
| CT-11, CT-23 | Control headers and fields behave as read; every gateway header and metadata field is enumerated | The allow-list and re-encoding are extended before any launch |
| CT-14 | Passthrough can be closed | A path-filtering proxy in front of Bifrost becomes mandatory |
| CT-20 | The output cap reaches the upstream unchanged with all compatibility flags false | The affected provider is excluded |
| CT-22 | With content logging disabled, log rows hold tokens, cost, status and metadata but no content | "No content at rest in the gateway" (ADR-25) cannot be claimed until resolved *. Separately, if the cancel estimate is absent, cancel is never enabled and drain is the only disconnect policy |
| CT-24 | An explicit `provider/model` with no fallbacks causes exactly one provider attempt | ADR-14 is re-evaluated * |
| CT-25 | Session-cookie login works for the log routes | The worker's access pattern is redesigned * |
| CT-29, CT-30 (Phase 4) | Each form of a chat request reaches the provider as Core wrote it, and tool calls come back whole, also in a stream | The form stays closed for customers * |
| CT-28 | Stored provider keys and virtual-key values are not plaintext when the encryption key is set | Database `bifrost` is treated as a secret store |
| CT-16 (Phase 8) | BYOK on the separate instance; a `sk-bf-` value is not a direct key; the key value never appears in logs or errors | BYOK does not ship * |
| CT-17 (per launch model, real provider) | Usage and cap behaviour of the real provider | The model is not listed |

**Results of Phase 1** (2026-12-24, on a developer machine and in CI). Of the tests in this table,
CT-01, CT-02, CT-03, CT-11, CT-23, CT-24, CT-25 and CT-28 passed. CT-14, CT-20, CT-21 and CT-22 **failed**, each with a
disposition; CT-16 and CT-17 belong to later phases. CT-13 also failed, and it matters for availability (section 7.12);
since Phase 2 the template switches the cause off, and CT-13 has no recorded failure any more.

| Failed test | Effect on the controls | Section |
|---|---|---|
| CT-14 | The predefined consequence applies: the path-filtering proxy is mandatory, before the first built-in provider | 7.8, 8.2 |
| CT-20 | The cap holds from 16 upward. The predefined exclusion of the provider does not fit, because every provider with the same converter would be excluded; another consequence is proposed | 6.3, 7.7 |
| CT-21 | A profile key cannot be rotated as planned, and a restart does not repair everything; extra rules are proposed | 7.4, 7.5, 10.5 |
| CT-22 | Two fragments are stored, so ADR-25 cannot be claimed without exceptions; the review by the owner is due | 12.1 |

*Observed by CT-02:* `/`, `/health`, `/api/version`, the route that tells whether admin login is active, and an empty
`/v1/models` answer without any credential. The gateway thus identifies itself and its version to anyone who
reaches the port, which is one more reason for the isolation of section 8. The outcomes of all 25 tests are in
[DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md) section 7.5.

**Results of Phase 4.** CT-30 passed. **CT-29 failed** with nine deviations: a forced tool choice and four words of
`reasoning_effort`, with and without streaming, are changed without a report. Core keeps all of these forms closed
(section 6.2). The dispositions await the owner. They propose to keep the four words closed, and to open the forced
choice as long as no model with an affected name gets the capability. Such changes depend on the name of a model: a new
model with a name that the gateway knows needs these tests again.

---

## 8. Network architecture

No server or hosting environment exists. This section defines the network **intent** that any deployment
must satisfy, shows how the development Docker Compose environment expresses it, and lists what has to be
decided together with the hosting target (OD-11).

### 8.1 Segments

The development environment uses five networks. A split production deployment should keep the same
separation, whatever technology provides it.

| Segment | Purpose | Members in development | Members when Core runs as separate processes |
|---|---|---|---|
| `app-net` | Traffic from the reverse proxy to the applications | `core`, `web`, `admin`, `mailpit` | Reverse proxy, `core-edge`, `core-api`, `web`. `core-admin` and the `admin` console sit behind the separate staff listener, not behind the public proxy |
| `gw-net` | Core to gateway | `core`, `bifrost`, `mock-upstream` | `core-edge`, `core-worker`, `bifrost` |
| `db-net` | Core to PostgreSQL | `core`, `postgres`, one-shot `postgres-init`, `migrate`, `seed` and `staff` | `core-edge`, `core-api`, `core-admin`, `core-worker`, `postgres` |
| `gw-db-net` | Gateway to PostgreSQL | `bifrost`, `postgres` | `bifrost`, `postgres` |
| `cache-net` | Access to Valkey | `core`, `valkey` | `core-edge`, `core-api`, `core-admin`, `valkey` |

In development a single `core` container runs `bdrouter serve` and therefore sits on every network except
`gw-db-net`; that is acceptable for development only. The Compose profile `split` starts the four processes apart from
each other, with the members of the last column. It has no reverse proxy, so `core-admin` is on `app-net` there.

```mermaid
flowchart LR
  PROXY["reverse proxy"] -->|"app-net"| EDGE["core-edge"]
  PROXY -->|"app-net"| API["core-api"]
  PROXY -->|"app-net"| WEB["web"]
  STAFFACCESS["VPN or IP allow-list"] -->|"admin listener"| ADMIN["core-admin"]
  EDGE -->|"gw-net"| BIFROST["bifrost"]
  WORKER["core-worker"] -->|"gw-net"| BIFROST
  EDGE -->|"db-net"| PG[("postgres")]
  API -->|"db-net"| PG
  ADMIN -->|"db-net"| PG
  WORKER -->|"db-net"| PG
  BIFROST -->|"gw-db-net"| PG
  EDGE -->|"cache-net"| VALKEY[("valkey")]
  API -->|"cache-net"| VALKEY
  ADMIN -->|"cache-net"| VALKEY
  BIFROST -->|"restricted egress"| PROVIDERS["AI provider hosts"]
```

Invariants:

1. **Bifrost's port is never published**, in any environment. Bifrost is reachable only on `gw-net`, only
   from `core-edge` and `core-worker`.
2. **No component other than Core talks to Bifrost.**
3. The frontends (`web`, `admin`) never reach `db-net`, `gw-db-net`, `cache-net` or `gw-net`. They are static
   applications; they talk only to Core's APIs.
4. `core-api` and `core-admin` hold no gateway credential and have no route to `gw-net`. Keeping the
   internet-facing management API and the staff API off the gateway network means a flaw in either cannot
   be turned into gateway access. Route probes requested through the admin API are queued and executed by
   `core-worker`.
5. PostgreSQL and Valkey are not reachable from outside their segments. Bifrost shares the PostgreSQL
   server with Core (ADR-19). It has a network of its own to that server, but only database and role separate
   it from Core's data (section 9.1).

**Phase 2 status.** The development Compose file has the five networks. All except `app-net` have no
internet access and use Docker's isolated mode, because otherwise a Linux host reaches the gateway by its
container address although no port is published; this needs Docker Engine 28 or newer. `make dev-check` tests
the isolation on a throwaway stack, and so does a CI job (section 15.3).

**Why the gateway has a database network of its own.** Bifrost listens on every interface of its container
(section 7.11). On a shared `db-net`, `core-api` and `core-admin` would have a route to the gateway, against
invariants 1 and 4. Since Phase 2 Bifrost and PostgreSQL meet on `gw-db-net`, and `make dev-check` tests that a service
on `db-net` alone cannot reach the gateway, by name or by address. Since Phase 3 it also starts the split processes and
tests that `core-api` and `core-admin` cannot reach the gateway, that `core-worker` cannot find Valkey, and that each
secret is only where the table of section 10.3 has it. This is the development layout; no deployment
exists, and every deployment has to keep the separation (section 20.2, item 20).

### 8.2 The Core–Bifrost link

- Bifrost's listener has no TLS (BF-50, Verified (main; identifier present at tag)), so the profile
  credential, the admin session and customer content travel over plain HTTP between Core and Bifrost.
  Deployment invariant: Core and Bifrost run on the same host on a private network, or the link between
  hosts is encrypted (an encrypted overlay network or a mutually authenticated TLS proxy pair). Which
  option applies is decided with the hosting target (OD-11).
- A path-filtering proxy in front of Bifrost allows only the routes Core uses and returns 404 for everything else.
  **It does not exist yet.** CT-14 makes it mandatory (section 7.8):

  | Caller | Allowed routes |
  |---|---|
  | `core-edge` | `POST /v1/chat/completions`, `POST /v1/embeddings`, `GET /health`. The per-profile canary uses the chat route |
  | `core-worker` | `POST /api/session/login`, `GET /api/logs/{id}`, `GET /api/logs`, `GET /api/logs/dropped`, `GET /health`, plus the inference routes for probes and drift checks |

  This hides the dashboard, the rest of the admin API, metrics and every unused inference family from anything on
  `gw-net`. It was planned as optional, to become mandatory if CT-14 showed that passthrough cannot be closed by
  configuration, which is the case. The list has no prefix rules: `/v1/files`, `/v1/responses`, `/v1/async/...`,
  every `/openai/...`, `/anthropic/...` and `*_passthrough` route stay closed. The proxy must also be the only way to
  Bifrost: no other service may share a network with it, except PostgreSQL (section 8.1). Until the proxy exists,
  `core-edge` and `core-worker` can reach every route of the gateway.
  The drift check of section 7.4 needs `GET /api/config`, `GET /api/skills` and `GET /api/prompt-repo/folders` in
  addition, so these belong on the list for `core-worker`.

### 8.3 Egress rules

Outbound access is denied by default and opened per component.

| Component | Allowed outbound destinations | Explicitly not allowed |
|---|---|---|
| `bifrost` | The API hosts of the configured AI providers; the internal datasheet mirror, only if one is ever needed (the datasheets are mounted as files, section 7.6); PostgreSQL | The vendor datasheet host, the announcements feed host, and every other destination |
| `core-edge` | `bifrost`, PostgreSQL, Valkey | Any internet destination |
| `core-api` | PostgreSQL, Valkey, the mail server; later the selected payment gateway's API | `bifrost` |
| `core-admin` | PostgreSQL, Valkey | `bifrost` (see 8.1), any internet destination |
| `core-worker` | `bifrost`, PostgreSQL, the place outside for the audit chain head (section 14.1); later the payment gateway, if polling runs here | Everything else, Valkey included |
| `web`, `admin` | None | Everything |

Only `core-api` sends mail. In development its destination is the mail catcher; the real provider is open (OD-12).
The mail client has neither TLS nor a login yet, so it must not be pointed at a server outside the private network.
These rules are not enforced in development: `app-net` has access to the internet.

The gateway's egress allow-list is a security control twice over. It bounds what a server-side fetch could
reach (section 6.4). It also limits the damage of a provider entry created or altered through the admin
API (providers with their own base URL can be created at run time, BF-52, Verified (main)): platform keys
cannot be sent to a host outside the list. The list of provider hosts follows from the launch providers
(OD-07).

### 8.4 Admin listener exposure

`bdrouter admin` serves the admin API and is paired with the staff console on a separate listener. The
public reverse proxy does not route to it by default; staff reach it through a VPN or an IP allow-list
(ADR-30). Its address is configuration (`ADMIN_BASE_URL`). If the owner later decides to expose it on the
internet, that decision needs its own review: at minimum a separate origin from the customer console, strict
same-site cookies and a phishing-resistant second factor.

The internal endpoints `/healthz`, `/readyz` and `/metrics` are never routed publicly on any listener.

### 8.5 TLS termination and client addresses

- A reverse proxy terminates TLS in front of `core-edge` and `core-api`. No product is chosen. Requirements:
  TLS 1.2 as the minimum and TLS 1.3 preferred, modern cipher suites, and HTTP Strict Transport Security
  once a real domain exists.
- Core trusts client-address headers only from configured proxy addresses (`TRUSTED_PROXIES`). Outside development
  `edge`, `api` and `admin` refuse to start without that list, because both IP allow-lists on keys and per-IP limits
  depend on it. The value `none` says that there is no proxy. With a wrong list every customer can share one address,
  and one of them can use up the attempts of all.
- The reverse proxy must not log the `Authorization` header, cookies or request bodies.
- Payment webhooks (later) need a public HTTPS origin; none exists today.
- All hostnames and origins are configuration (`PUBLIC_INFERENCE_BASE_URL`, `CONSOLE_BASE_URL`,
  `MANAGEMENT_API_BASE_URL`, `ADMIN_BASE_URL`); nothing is hard-coded. Outside development the two console origins
  must be `https`.

### 8.6 Development environment

Only development publishes ports: the inference, management and admin ports of the `core` container, the
frontend development servers, the mail catcher's interface and, optionally, a local PostgreSQL port.
Bifrost publishes none. Published development ports should bind to the loopback interface so that a
developer machine on a shared network does not expose them. Development credentials are placeholders
(section 10.4) and must never be reused elsewhere.

**Phase 1 status.** Every published port is bound to `127.0.0.1`. PostgreSQL, Valkey and the mock upstream publish
none either; the database is reached with `docker compose exec`. The internal listener with health and metrics
is not published.

### 8.7 To be decided with the hosting target

Firewall or security-group technology, the reverse proxy product, the VPN or allow-list mechanism for staff,
the secret store, encryption of internal links, DDoS protection, and the region (which also affects data
residency, section 12.5) all depend on OD-11 and are deliberately left open.

---

## 9. Data stores

Table and column definitions are in [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md). This section states the
access-control and integrity requirements.

### 9.1 PostgreSQL roles and privileges (ADR-19)

One PostgreSQL server (version 16 or newer) holds two databases with separate roles and no cross grants.

| Role | Database | Used by | Privileges | Must not have |
|---|---|---|---|---|
| `bdrouter_owner` | `bdrouter` | `bdrouter migrate`; in development also the seed | Owns all objects; runs forward-only migrations | Use by any long-running process |
| `bdrouter_app` | `bdrouter` | `core-edge`, `core-api`; `bdrouter staff rotate-totp-keys` for the secrets of customers | Data of customers, holds and charges; reads limits, the catalog, prices, rates and settings; opens one kind of finding; may execute `withdraw_output_cap()` | DDL; reading the audit log, usage records, findings or mail that waits; writing checkpoints or runs; any right on `staff_users`, `staff_sessions`, `staff_recovery_codes`; writing approvals, limits, catalog, prices or rates; posting anything but a `usage_capture`; `UPDATE`, `DELETE` or `TRUNCATE` on `ledger_transactions`, `ledger_entries`, `audit_logs`, `security_events`; ownership of any object |
| `bdrouter_worker` | `bdrouter` | `core-worker` | What `bdrouter_app` may do, by membership, and what only the background jobs need: checkpoints, runs, findings, the queue of mail, reading the audit log and usage records, clean-up, probes and observations of the gateway, and the functions of [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md) section 2.4 | DDL; the staff tables; approvals, limits, catalog, prices, rates or settings, except through those functions; writing an audit row itself; `SET ROLE`; ownership of any object |
| `bdrouter_staff` | `bdrouter` | `core-admin`; the `bdrouter staff` commands | Accounts and sessions of staff, approvals, limits, the status of organizations and users, the catalog, new versions of prices and rates, the values of settings; reads wallets, ledger and requests | DDL; any hash or encrypted secret of a customer; writing a balance, a hold, the ledger or the result of a probe; changing a version other than its end; the maintenance functions; ownership of any object |
| `bdrouter_ro` | `bdrouter` | Reporting and support read-only tools | `SELECT` | Any write; reading secret-bearing columns (section 9.4) |
| `bifrost` | `bifrost` | The `bifrost` container | Owns database `bifrost`; Bifrost runs its own migrations there | Any right on database `bdrouter` |

Requirements:

- Because none of `bdrouter_app`, `bdrouter_worker` and `bdrouter_staff` owns the tables, a compromised Core process
  cannot disable triggers, re-grant itself privileges or truncate history. None can become another role.
- PostgreSQL grants `CONNECT` on a new database to every role by default. "No cross grants" therefore
  includes revoking that default on both databases and restricting host-based authentication so that role
  `bifrost` can connect only to database `bifrost`.
- Core never reads or writes Bifrost's tables. Evidence is fetched through Bifrost's HTTP log API (ADR-03).
  Bifrost creates un-prefixed tables with no schema option, which is why it has a database of its own
  (BF-54: the table naming and the missing schema option are Verified (main); only the store configuration
  shape is Verified (tag)).
- Each role has its own password. Connections use TLS whenever PostgreSQL is not on the same host as its
  client.
- The database clock (`now()`) is the authority for every expiry and effective-date decision, so a host
  with a wrong clock cannot extend a reservation or pre-date a price.

Illustrative statement of the privilege intent (not a migration):

```sql
-- ILLUSTRATIVE
REVOKE CONNECT ON DATABASE bdrouter FROM PUBLIC;
GRANT  CONNECT ON DATABASE bdrouter TO bdrouter_app, bdrouter_worker, bdrouter_staff, bdrouter_ro;

GRANT SELECT ON ledger_transactions, ledger_entries TO bdrouter_app, bdrouter_staff;
GRANT INSERT ON ledger_entries TO bdrouter_app; -- and on six columns of ledger_transactions
-- both roles add rows to audit_logs and security_events, and only bdrouter_staff writes staff_users
-- no UPDATE, DELETE or TRUNCATE on the ledger, audit_logs and security_events, and no DDL, for either role
```

**Phase 1 status.** `deploy/compose/postgres/init.sql` creates the roles and both databases and revokes the default
`CONNECT` right. Since P3-16 a new table gives nothing to the roles of running processes by default; each
migration grants what each role needs, so a forgotten grant fails visibly. On `wallets` `bdrouter_app` may read,
insert, and change only the balance, the reserved amount, the non-refundable amount and the update time; it cannot
move a wallet to another organization, change its status or delete it. Since Phase 2 the same holds for
`wallet_reservations` and `inference_requests`: the role changes only the columns of their state, so a hold or a
request keeps its organization, wallet, amount and price, and it deletes neither. It reads `system_settings` and
cannot change them. A later function
that needs more, such as freezing a wallet, needs a migration that grants it. The host-based rules (`pg_hba.conf`)
list every allowed pair of role and database and refuse the rest. Connections in development are not encrypted.

**Phase 3 status.** Migrations `0012` to `0016` add the accounts, the approvals, the audit chain and the security
events, again with rights per column. Both running roles can add an audit row, but they cannot choose its position, time
or hashes, and they cannot see the end of the chain (`audit_chain`). A key keeps its organization, creator and prefix,
and neither role can delete a key, a user, a staff user or an approval.

**A role of its own for staff (P3-16).** Migration `0017` separates the two identity domains of section 4.2 in the
database too. Before it, SQL in a customer process could set the password hash of a staff user.

| Rule | How it is enforced |
|---|---|
| A customer process has no way to staff rights | `bdrouter_app` has no right on the three staff tables. It has no right on `approval_requests` either (since Phase 4; the worker reads three columns). It cannot write limits, the catalog, prices, rates or settings, nor the status of an organization or a user |
| Staff processes do not act for customers | `bdrouter_staff` sees no password hash, TOTP secret or hash of a key, token or code of a customer, and it writes no balance, hold or ledger row. It can end a customer's session, and undo that, but not see or set the token |
| What the jobs and the edge still do on tables that they cannot write | Functions with the rights of the owner and a fixed `search_path`: `expire_approval_requests()`, `delete_expired_staff_sessions()`, `delete_expired_idempotency_keys()`, next to `delete_expired_security_events()`; since Phase 4 also `withdraw_output_cap()`, `finish_route_probe()` and `record_route_check()`. The worker may call them all, `bdrouter_app` only `withdraw_output_cap()`. None can approve anything or enable a route |
| Who may claim to be whom | A trigger on `audit_logs` and `security_events`: `bdrouter_app` writes rows of the actor `user`, `bdrouter_staff` those of `staff` and `system`. One exception: `bdrouter_app` may write the `system` row about the rotation of the customers' TOTP keys |
| Stored answers | Row-level security on `idempotency_keys`: each API sees and writes its own rows only |
| One credential for each process | `admin` and `bdrouter staff` read `STAFF_DATABASE_URL`; `edge` and `api` read `DATABASE_URL`; `worker` reads `WORKER_DATABASE_URL`; each refuses the others. Two exceptions need more than one: `rotate-totp-keys`, and `serve` in development. The address must name the right role, or the process does not start |
| The server has to agree | Every new connection asks for `current_user`. With another role a command fails, a process is not ready, and the log names both roles |
| No superuser in disguise | Outside development an address may not have the parameters `options`, `role`, `session_authorization` or `user` |

`TestPrivileges` compares every right of the four roles that are not the owner, and every function and policy, with a
list. `TestTheRoleOfCustomersIsNoWayToTheRightsOfStaff` and `TestTheRoleOfStaffDoesNotActForCustomers` try the attacks
(all in `apps/core/migrations/privileges_integration_test.go`). `TestEachAddressHasItsRole` (`platform/config`) and
`TestNoProcessWorksWithTheRoleOfAnotherOne` (`cmd/bdrouter`) cover the credentials, and `make dev-check` the running
containers. On an existing server the administrator runs `init.sql` before the migration; without the new role migration
`0017` stops with a message and changes nothing.

**Phase 4 status: a role of its own for the worker** (`bdrouter_worker`, `init.sql` and migration `0018`). Before it,
whoever could run SQL in `core-edge` or `core-api` could change a balance and also write the checkpoints, runs and
findings that keep reconciliation silent.

| Rule | How it is enforced |
|---|---|
| A customer process cannot hide a change from the jobs | `bdrouter_app` has no right on checkpoints, runs and exported heads, and does not read findings, usage records, the audit log or the outbox |
| Its findings stop no finding of the worker | It can open one kind only, `usage_above_cap` about a request. The database stores who opened a finding (`opened_by`), and nobody can write that column. The same finding of another role is a finding of its own |
| The worker writes no history in the name of others | The trigger on `audit_logs` and `security_events` refuses it every row. Only the functions of the owner write the rows of the jobs |
| The worker gets no more by its membership | It inherits the rights of `bdrouter_app` and can neither become that role nor pass the membership on. It may post a `usage_capture` only, like `bdrouter_app`, and credits no wallet |
| Staff activate only what is fit | Triggers, for every role (section 9.2). `bdrouter_staff` can ask for a probe and cannot write its result |

The tests are `TestTheRoleOfCustomersCannotHideWhatTheJobsFind` and `TestAFindingOfTheEdgeStopsNoFindingOfTheWorker` in
`apps/core/migrations/catalog_integration_test.go`, and `TestTheEdgeCannotHideABalance` in
`apps/core/internal/reconciliation`.

**What is left for somebody who can run SQL as `bdrouter_app`**, in `core-edge` or `core-api` or with its password:

- **Change a balance without a ledger entry.** The role updates `wallets.balance_micros`, because every charge needs it.
  Reconciliation R1 reports it at its next run (`wallet_balance_mismatch`). It is found, not prevented, and the money
  may be spent by then. This is SR-32 in section 17.
- Charge a wallet for a request that never ran, or write a usage record with a cost that is too low. The spend alarm
  believes it.
- Read and change all accounts of customers, their sessions and keys, and write audit rows in the name of any customer,
  with any name of an action. A real `provider_model.cap_withdrawn` has the actor type `system`, a forged one `user`.
- Take models out of service with `withdraw_output_cap`. The audit row says that the database role `bdrouter_app` did it.
- Write rows that reconciliation reports as wrong. After 1,000 findings a check stops, so false ones can keep a real
  one out, and the summary of the run names that check.

Two smaller gaps hold for every running role, and rights on tables do not close them:

- A role can change its own password and its own lasting settings, for example make every session read-only. `init.sql`
  sets the password again and removes the settings (`ALTER ROLE ... RESET ALL`), but only when it runs.
- A role can hold the end of the audit chain, or a row that others need. Whoever waits gives up after 3 seconds, so
  audited work fails with 503 until an administrator ends that session. Two places are protected better: requests of
  probes and withdrawals of planned versions wait for a row of `system_settings` that only `bdrouter_staff` can lock, not
  for an advisory lock, which every role could take (`TestNoOtherRoleHoldsUpTheProbes`); and a change of staff gives up in the same way
  (`TestStaffDoNotWaitForeverForTheEdge`). The login of staff has no such limit.

Each role now has a limit of connections, so one login cannot use up the server: 5 for `bdrouter_owner`, 40 for
`bdrouter_app`, 20 each for `bdrouter_worker` and `bdrouter_staff`, 5 for `bdrouter_ro` and 105 for `bifrost`.

An existing environment needs `BDROUTER_WORKER_PASSWORD` and `WORKER_DATABASE_URL` in its `.env`, and `init.sql`
before the migration. After `0018` every active route is stopped until it is probed.

### 9.2 Append-only tables and integrity constraints

| Table | Protection |
|---|---|
| `ledger_transactions`, `ledger_entries` | No `UPDATE`/`DELETE` grant for the running roles and a trigger that blocks both; `bdrouter_app` and `bdrouter_worker` post only the type `usage_capture` and cannot credit a customer wallet, and `bdrouter_staff` posts nothing; per transaction and currency the debits equal the credits (deferred constraint trigger, invariant I1); corrections are new `reversal` or `adjustment` transactions |
| `audit_logs` | Append-only; hash-chained (section 14.1); the actor must fit the role (section 9.1) |
| `security_events` | Append-only for the running roles, and none can read it; the actor must fit the role |
| Price and FX version tables | Version rows are immutable except their end, which can move while the version has not ended, and never into the past; a change inserts a new version; overlapping effective ranges are excluded by constraint; one approval makes one version |
| `wallet_reservations` | Every close is one compare-and-set on the row (ADR-17); only the winning transaction may touch the wallet and the ledger. A trigger allows only the designed changes of state, freezes a closed row and applies to the owner role too |
| `payment_intents` | One transaction reference can credit only once (partial unique index on `(provider, method, provider_reference)` over intents that are not `rejected`, `cancelled` or `expired`) |
| `approval_requests` | The requester cannot decide their own request (section 5.5). A trigger freezes what was requested, and the whole row once it is decided |
| `audit_head_exports` | Append-only; the list of heads that were copied outside (section 14.1) |
| `model_routes`, `models`, `provider_models` | Nothing starts that is not fit: provider, model and profile active, usage and cap verified, a price that two people approved with knowledge of this route, a probe that passed within the last hour. What a route rests on is withdrawn, and the route stops. A model that may do more loses its verified marks. The triggers apply to every role |
| `system_settings` | Only the ten known keys, each within its range; no key can be added or removed |

The financial invariants I1–I9 and the reconciliation jobs that verify them are specified in
[DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md) and [BILLING_DESIGN.md](./BILLING_DESIGN.md).

**Phase 1 status.** The migrations contain the ledger rows of the table (grants, append-only and balance triggers) and
the version-table row, including a trigger that refuses a version without an approved request. That trigger protects
against mistakes. Since P3-16 it also holds against a compromised customer process, because `bdrouter_app` cannot
write `approval_requests`; `bdrouter_staff` can, and since Phase 4 it also adds the versions. Entries cannot be added
to a committed transaction, the rows of `ledger_accounts` cannot be changed or deleted, and the kind and status of an
approval are checked when the posting commits (section 10.3 of [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md)).

**Phase 2 status.** Migrations `0008` to `0011` add the trigger on `wallet_reservations`, the rule that every entry of
a customer wallet carries the balance after it, and the narrower rights of section 9.1. The tests are in
`settlement_integration_test.go`, `schema_integration_test.go` and, for the rights, `privileges_integration_test.go` in
`apps/core/migrations`. The worker runs the
reconciliation jobs R1 and R2: they compare the ledger, the wallets, the holds, the requests and the usage records,
and find a posting without an approval (I9). They detect a violation; they do not prevent it.

**Phase 3 status.** Three of the gaps that Phase 2 named are closed in the database: a decided approval cannot be
changed, one approval covers one posting of each type, and an API key keeps its organization.

What the database does not prevent today: the amount and the organization of an approval are not compared with the
posting, and a top-up, a reversal or a chargeback started by staff is accepted without an approval. Since P3-16 no
running role can post these types: `bdrouter_app` and `bdrouter_worker` are refused by a trigger and by its rights on
columns (`TestOnlyStaffCreditAWallet`), and `bdrouter_staff` has no write right on the ledger. That they
post nothing but `usage_capture` is a working default, awaiting the owner; the migration that brings payments has to
extend it. The two checks have to exist before a role gets the right to post such a type (Phase 5; open question 23 of
section 20.2). Nothing in the database compares `wallets.balance_micros` with the ledger at the time of a change
either: only reconciliation does, afterwards.

**Phase 4 status.** Migrations `0018` and `0019` add the rules for the catalog, the versions and the settings of the
table. The tests are in `apps/core/migrations/catalog_integration_test.go` and `schema_integration_test.go`. What they
do not do: the database does not know whether a price needed two people, whether a cap was really tested, or whether a
request for a price described the model correctly. Core and the people who approve answer for that.

### 9.3 Valkey (ADR-18)

Valkey holds only rate-limit and throttle counters, the sealed authentication cache and concurrency leases;
wake-up hints for the worker may follow. The rule is absolute: **Valkey is never trusted for money, identity or
amounts.**

| Requirement | Detail |
|---|---|
| Authentication | An access-control (ACL) user per Core process type, each with its own password; the default user disabled |
| Commands | Administrative and dangerous commands (flush, configuration, key scanning, debugging, replication control) denied to application users; scripting allowed because the limiters use atomic scripts |
| Key patterns | Each ACL user restricted to the key prefixes it needs |
| Reachability | Only on `cache-net`; not reachable from the frontends or from Bifrost |
| Memory policy | `maxmemory-policy volatile-lru`; every key has a time to live |
| Leases | Concurrency slots are leases with an expiry refreshed by the owning request, so a crashed process cannot leak slots |
| Hints | A wake-up hint for the settlement worker carries identifiers only, never usage or amounts; the worker re-derives everything from PostgreSQL and gateway evidence |
| Transport | TLS, or same-host private networking |

The users as built (`deploy/compose/valkey/users.acl`). Each has single commands, never a category of commands:

| User | May do | Keys |
|---|---|---|
| `core-edge` | Count and lease by script; read and write the authentication cache | `bdr:rpm:*`, `bdr:tpm:*`, `bdr:lease:*`; `bdr:auth:*` |
| `core-api` | Count attempts; **remove** entries of the authentication cache, not read or write them | `bdr:throttle:customer:*`; `bdr:auth:*` |
| `core-admin` | Count attempts | `bdr:throttle:staff:*` |
| `core-serve` | The three together, for `bdrouter serve` in development | All of the above |
| `monitor` | `PING` and `INFO` | None |

The default user is off, and `core-worker` has no user, no password and no way to Valkey.

What an attacker with full control of Valkey can and cannot do:

| Action | Result |
|---|---|
| Delete or corrupt cache entries | Cache misses; Core re-reads PostgreSQL |
| Forge or edit a cache entry | The MAC fails; treated as a miss |
| Re-insert an old valid entry for a revoked key | Rejected once older than the Core-enforced maximum age (30 seconds) |
| Reset rate-limit counters | A temporary rate-limit bypass; spending is still bounded by the PostgreSQL wallet hold. For logins and codes it gives new free attempts; the count of ten wrong codes in a row is in PostgreSQL and stays |
| Delete concurrency leases | Temporarily more concurrent requests; each still needs a hold |
| Inflate counters or leases | Denial of service for the affected keys; detected through 429 rates |
| Drop or forge wake-up hints | Slower or redundant worker wake-ups; settlement correctness is unaffected because the reservation lease in PostgreSQL drives recovery |

If Valkey is unavailable, Core uses a conservative in-process limiter and reads keys from PostgreSQL.

**Phase 3 status.** The development container has a memory limit and the policy `volatile-lru`, is reachable on
`cache-net` only and has the users above. The server gets the hashes of their passwords, not the passwords.
`TestTheValkeyUsersHaveTheLeastRights` (`apps/core/cmd/bdrouter`) runs the commands of each user, allowed and refused,
against a real server with this file, and `make dev-check` tests the running container. Outside development Core
refuses a Valkey address without a user and a password. It does **not** insist on TLS: the scheme `valkeys://` is
possible, and whether it is needed follows from the hosting decision (OD-11).

### 9.4 Sensitive data at rest

| Data | Stored as | Never stored |
|---|---|---|
| Customer and staff passwords | argon2id hash | Plaintext |
| Session tokens, email tokens, recovery codes | Hash (`token_hash`, `code_hash`) | Plaintext |
| API key secrets | HMAC-SHA-256 with a versioned pepper (`secret_hash`, `pepper_version`), plus `last4` for display | Plaintext |
| TOTP secrets | Ciphertext (`secret_encrypted`, `totp_secret_encrypted`) | Plaintext |
| Gateway profile credentials | Not in Core's database; `gateway_profiles.credential_ref` holds the name of the secret, never its value | The value |
| Platform provider keys | Not in Core at all; Bifrost's environment and database | — |
| BYOK credentials (later) | Envelope-encrypted ciphertext, wrapped data key, key version, keyed fingerprint, `last4` | Plaintext |
| Prompts and completions | Not stored (ADR-25) | Any content |
| Payment webhook payloads | Minimised JSON | Card or mobile-wallet credentials |

Rules for JSON and replay columns:

- `jsonb` columns never hold secrets, tokens, prompts or raw payment credentials.
- `idempotency_keys.response_body` is stored only for endpoints on an explicit non-secret allow-list.
  Endpoints whose response contains a secret (API key creation and rotation, TOTP enrolment, recovery-code
  generation, later BYOK credential creation) never store the response; a replay returns 409
  `idempotency_replay` with the resource id.
- `audit_logs.before` and `audit_logs.after` are redacted through one central list (hashes, ciphertext,
  wrapped keys, tokens, credential values) before they are written. As built, Core refuses the row, and with it the
  change, when a field name sounds like a secret. The two numbers `max_output_tokens` and `image_input_tokens` of a
  model are the only exceptions, by their exact names. It does not look at values: the name that a customer gives a
  key can say anything.
- `outbox_events.payload` carries identifiers only.
- Gateway evidence snapshots kept by reconciliation hold tokens, served route, cost and status only, never
  error text or content.

Recommended: `bdrouter_ro` reads tenant and financial data through views or column-level grants that exclude
`password_hash`, `secret_hash`, `token_hash`, `code_hash`, `secret_encrypted`, `totp_secret_encrypted` and,
later, BYOK ciphertext and wrapped keys. A read-only support tool has no need for them. The Phase 1 migrations
do this with column-level grants, and so do those of Phase 3 for every table with such a column. `make dev-check`
looks for these column names in the whole schema. `bdrouter_staff` cannot read these columns of customers either
(section 9.1). `bdrouter_ro` still reads the audit log and the security events, which
hold IP addresses.

---

## 10. Secrets management

### 10.1 Rules

1. **No secret in the repository.** Not in code, configuration templates, Compose files, test fixtures,
   documentation or commit history. The repository is public.
2. **No secret in an image.** Secrets are injected at run time.
3. **Each process receives only the secrets it needs** (10.3). Core should refuse to start when it is given
   a secret that its subcommand has no use for, so that a copied environment file is noticed. Phase 3 status: it does.
   `edge`, `api`, `admin` and `worker` each refuse to start with a secret of another process, also with an old value
   in a `_PREVIOUS` variable, and all of them refuse `MIGRATE_DATABASE_URL`. `edge`, `api` and `worker` refuse
   `STAFF_DATABASE_URL`; `edge`, `api`, `admin` and the `bdrouter staff` commands refuse `WORKER_DATABASE_URL`;
   `worker` refuses `DATABASE_URL`; `admin` and the `bdrouter staff` commands refuse `DATABASE_URL`, except
   `rotate-totp-keys`, which needs both. `worker` also refuses a `VALKEY_URL`, which holds a password
   (`TestEveryProcessHasItsOwnSecrets`, `TestAPartRefusesTheSecretsOfTheOthers`, `TestEachAddressHasItsRole`).
4. **Gateway secrets are environment references.** The Bifrost configuration file contains `env.VAR`
   references only (BF-54, Verified (tag)); vault secret back ends in Bifrost are Enterprise-only (BF-10).
5. **Secrets are not logged**, not placed in audit rows, not echoed by the operator command line, and not
   returned by any API after creation.
6. **Every secret has an owner role, a rotation procedure and a known blast radius** (10.2).
7. **Production and development secrets are disjoint.** Development values carry the `dev-only-` prefix; a
   non-development start must refuse any value with that prefix. Core does so since Phase 2. The secrets that only
   PostgreSQL and the gateway receive are not checked yet (section 10.4).
8. The production secret store (a managed secret service, encrypted files with restricted permissions, or
   another mechanism) is not chosen; it depends on OD-11.

### 10.2 Secrets inventory

"Later" marks secrets that do not exist until a later phase. Rotation procedures are in section 10.5.

| Secret | Used by | Stored where | Rotation | Blast radius if disclosed |
|---|---|---|---|---|
| API-key pepper (versioned) | `core-edge` (verify), `core-api` (create and rotate keys) | Secret store; process environment | Dual-verify window (section 4.3) | Alone, nothing (guessing a 256-bit secret stays infeasible). With database write access, an attacker can mint valid keys for any organization. |
| Session key, customer | `core-api` | Secret store; process environment | Replace; there is no dual-key window. **More than sessions ends**, see section 10.5 | Together with database write access, forged sessions; alone, nothing |
| Session key, staff | `core-admin` | Secret store; process environment | Replace, as above | As above, for staff |
| CSRF key (one per surface) | `core-api`, `core-admin` | Secret store; process environment | Replace; open pages fetch a new token | CSRF tokens can be forged; still requires the victim's browser session |
| Auth-cache MAC key | `core-edge` | Secret store; process environment | Replace at any time; old entries become cache misses | Together with Valkey write access, forged cache entries: impersonation of any tenant's key for up to the entry maximum age per forged entry |
| TOTP encryption key (customer; staff) | `core-api`; `core-admin` | Secret store; process environment | Versioned; a one-off operator-run rotation command (`bdrouter staff` command line, given both key versions for that run only) re-encrypts every row | With a database copy, every TOTP secret: the second factor is defeated |
| PostgreSQL password, `bdrouter_app` | `core-edge`, `core-api`; `bdrouter staff rotate-totp-keys` for its run | Secret store; process environment | Change in PostgreSQL, redeploy | Data of all customers, and **balances**; reconciliation reports the change at its next run (section 9.1). Models can be taken out of service. No staff account, approval, limit or price; no history rewrite, no DDL |
| PostgreSQL password, `bdrouter_worker` (since Phase 4) | `core-worker` | Secret store; process environment | Change in PostgreSQL, redeploy | What `bdrouter_app` can do, **with a way to hide it from reconciliation**; the audit log and the findings can be read; a route can be called fit that is not. No staff account, approval, limit or price; no audit row, no history rewrite, no DDL |
| PostgreSQL password, `bdrouter_staff` | `core-admin`; `bdrouter staff` | Secret store; process environment | Change in PostgreSQL, redeploy | Staff accounts, approvals in any staff name, limits, suspensions, **the catalog, prices, rates and settings**, the names and addresses of customers. No customer secret, no write to money, no history rewrite, no DDL |
| PostgreSQL password, `bdrouter_owner` | `bdrouter migrate`; in development also the seed | Secret store; supplied only for the migration run | Change after staff changes and periodically | Full control of database `bdrouter`, including history |
| PostgreSQL password, `bdrouter_ro` | Reporting and support tools | Secret store | Change, redeploy the tools | Read of tenant and financial data |
| PostgreSQL password, `bifrost` | `bifrost` | Secret store; `bifrost` environment | Change, restart Bifrost under drain | Bifrost's database: stored provider keys and profile credentials (ciphertext if the encryption key is set), evidence logs |
| PostgreSQL superuser password | Initial provisioning (`postgres-init`) | Secret store; not given to any application | After provisioning and after staff changes | Everything in both databases |
| Valkey ACL passwords (one per process type) | `core-edge`, `core-api`, `core-admin`, each its own | Secret store; process environment | Add the new password, deploy, remove the old | Availability and the integrity of limits and throttles only (section 9.3) |
| Bifrost admin credential (username and password) | `core-worker`; `bifrost` | Secret store; both environments | Change the environment values, restart Bifrost under drain, update the worker | Full control of the data plane; disclosure of profile credentials; tampering with evidence (section 7.3) |
| Bifrost setup token | `bifrost` | Secret store; `bifrost` environment | Change, restart under drain | Access to `/api` whenever admin authentication is not active: with a configuration store but no admin authentication, the setup token is what locks `/api` (BF-53, Verified (tag)) |
| `BIFROST_ENCRYPTION_KEY` | `bifrost` | Secret store; `bifrost` environment; backed up separately from database backups | **Non-rotatable**; compromise procedure in 10.5 | With a copy of database `bifrost`, every platform provider key and profile credential |
| Profile credential values (`managed-default`; later `byok`) | `core-edge`, `core-worker`; `bifrost` (section 10.3) | Secret store; those environments. Core's database stores only the secret's name (`credential_ref`) | Hard cut-over under drain, or an overlap through a second variable (section 10.5) | Unbilled use of platform provider keys by anything that can reach Bifrost |
| Platform provider keys | `bifrost` only | Secret store; `bifrost` environment; database `bifrost` | New key at the provider, update the environment, restart under drain, revoke the old key at the provider | Direct spend on the platform's provider account, outside BDRouter; possible account suspension |
| Payment gateway credentials (later) | `core-api`, and the process that runs the polling job | Secret store | Per the gateway's procedure | Forged checkout or refund calls; depends on the gateway (OD-04) |
| Mail provider credentials (later) | `core-api`, the only process that sends mail | Secret store | Per the provider's procedure | Sending mail as BDRouter: phishing of customers; reading reset links in transit at the provider |
| BYOK key-encryption key (later, versioned) | `core-edge` (decrypt per request), `core-api` (encrypt at registration) | Secret store or key-management service | Versioned (`kek_version`); a one-off operator-run rotation command, given both key versions for that run only, re-wraps every data key | With a database copy, every customer's provider key |
| Backup encryption key | Backup and restore tooling | Outside the host and outside the backups | New key for new backups; old key kept until old backups expire | Makes a stolen backup readable |
| CI secrets (registry credentials; provider keys for the real-provider smoke test) | CI jobs in protected environments only | The CI platform's secret store | Per issuer; smoke-test keys are dedicated and low-limit | Image mirror tampering; limited provider spend |

The inventory covers every secret the design names. The TOTP encryption key and the backup encryption key
follow from the schema and from the requirement that backups are encrypted; they are listed here so that
they have an owner.

### 10.3 Secrets per process

| Secret | `core-edge` | `core-api` | `core-admin` | `core-worker` | `migrate` | `bifrost` |
|---|---|---|---|---|---|---|
| `bdrouter_app` password | yes | yes | — | — | — | — |
| `bdrouter_worker` password | — | — | — | yes | — | — |
| `bdrouter_staff` password | — | — | yes | — | — | — |
| `bdrouter_owner` password | — | — | — | — | yes | — |
| `bifrost` database password | — | — | — | — | — | yes |
| Own Valkey ACL password | yes | yes | yes | — | — | — |
| API-key pepper | yes | yes | — | — | — | — |
| Auth-cache MAC key | yes | — | — | — | — | — |
| Session key and CSRF key, customer | — | yes | — | — | — | — |
| Session key and CSRF key, staff | — | — | yes | — | — | — |
| TOTP encryption key | — | customer | staff | — | — | — |
| Profile credential | yes (inference, canary) | — | — | yes (probes, drift checks, canary) | — | yes |
| Bifrost admin credential | — | — | — | yes | — | yes |
| Bifrost setup token, encryption key | — | — | — | — | — | yes |
| Platform provider keys | — | — | — | — | — | yes |
| Payment gateway credentials (later) | — | yes | — | if polling runs here | — | — |
| BYOK key-encryption key (later) | yes | yes | — | — | — | — |

Notes:

- `core-edge` holds the profile credential for inference requests and for the authenticated canary per
  profile behind its readiness check ([ARCHITECTURE.md](./ARCHITECTURE.md), section 12.3). `core-worker`
  holds it since Phase 4, for route probes (including those requested through the admin API, which are
  queued for it, section 8.1), drift checks and a canary of its own. `core-api` and `core-admin` hold no gateway
  credential and refuse one.
- Phase 3 status: the four processes exist with the split of the table. `make dev-check` starts them apart and
  searches the environment of every container for the value of every secret.
- In `bdrouter serve` mode one process holds every Core secret except the migration credential. Its staff part still
  works with the role `bdrouter_staff`, and its jobs with `bdrouter_worker`, each through a pool of its own. That mode
  removes the per-process separation described here, so `serve` refuses to start outside development.
- `core-api` sends all email. Mail provider credentials (later) go to it alone.
- The `bdrouter staff` commands get the credential of `bdrouter_staff` only. `rotate-totp-keys` needs the credential of
  `bdrouter_app` and the TOTP keys of customers and staff in addition, for that run.
- Rotation commands receive the old and new key versions only for the duration of the run; `core-worker`
  never holds the TOTP or BYOK keys.

### 10.4 Rules for `.env.example` and development values

- `.env.example` is the only environment file in the repository. Real `.env` files are ignored by version
  control from the first commit of Phase 1.
- It contains only placeholder values with the prefix `dev-only-`. Nothing in it may look like a real key,
  and no value may be reused outside a developer machine. One value has a different prefix: the profile
  credential is `sk-bf-dev-only-managed-default`, because the gateway silently replaces a value that does not
  start with `sk-bf-` (section 7.5).
- Core and the deployment scripts refuse a non-development start when any secret begins with `dev-only-` or equals a
  known example value. **Phase 2 status: Core does this.** Every subcommand that reads a secret refuses to start when
  the value contains `dev-only-`, unless `BDROUTER_ENVIRONMENT` is `development`. A missing or any other value counts
  as non-development. The text is found anywhere in the value: in `sk-bf-dev-only-`, in the password inside
  `DATABASE_URL`, `WORKER_DATABASE_URL`, `STAFF_DATABASE_URL` and `MIGRATE_DATABASE_URL`, and also when it is
  percent-encoded. A test checks that the guard recognises every secret of `.env.example`.
- **Still missing:** the secrets of the PostgreSQL roles and of the gateway, which Core never sees. A deployment script
  has to check them; no such script and no deployment exists. This is required before the first staging deployment.
- The opposite guard exists as well: the development seed refuses an `API_KEY_PEPPER` *without* the prefix, so that it
  cannot write fake credit into another environment by accident.
- The rendered Bifrost configuration (with resolved values) is never committed; only the template with
  `env.` references is.

Fragment of the file (the values are placeholders):

```text
# Development placeholders only, never valid outside a developer machine
API_KEY_PEPPER=dev-only-api-key-pepper
BIFROST_ENCRYPTION_KEY=dev-only-bifrost-encryption-key
BIFROST_VK_MANAGED_DEFAULT=sk-bf-dev-only-managed-default
```

These are the variable names of the secrets that exist so far. Compose passes each service only the
variables listed for it.

| Secret (section 10.2) | Variable | Given to |
|---|---|---|
| API-key pepper | `API_KEY_PEPPER` (at least 16 bytes), `API_KEY_PEPPER_VERSION`, `API_KEY_PEPPER_PREVIOUS` | `core`, `core-edge`, `core-api`, `seed` |
| Auth-cache MAC key | `AUTH_CACHE_MAC_KEY` (at least 32 bytes) | `core`, `core-edge` |
| Session and CSRF keys, customer | `CUSTOMER_SESSION_KEY`, `CUSTOMER_CSRF_KEY` (at least 32 bytes, not equal) | `core`, `core-api` |
| Session and CSRF keys, staff | `STAFF_SESSION_KEY`, `STAFF_CSRF_KEY` (the same rules) | `core`, `core-admin` |
| TOTP encryption keys | `CUSTOMER_TOTP_KEY`, `STAFF_TOTP_KEY` (at least 32 bytes), each with `_VERSION` and `_PREVIOUS` | `core`; `core-api` and `core-admin`, each its own |
| Valkey ACL passwords | `VALKEY_EDGE_PASSWORD`, `VALKEY_API_PASSWORD`, `VALKEY_ADMIN_PASSWORD`, `VALKEY_SERVE_PASSWORD`, `VALKEY_MONITOR_PASSWORD`; for Core inside `VALKEY_URL` | `valkey`; the URL to the process of that name |
| PostgreSQL password, `bdrouter_app` | `BDROUTER_APP_PASSWORD`, and inside `DATABASE_URL` | `postgres-init`; the URL to `core`, `core-edge` and `core-api` |
| PostgreSQL password, `bdrouter_worker` | `BDROUTER_WORKER_PASSWORD`, and inside `WORKER_DATABASE_URL` | `postgres-init`; the URL to `core` and `core-worker` |
| PostgreSQL password, `bdrouter_staff` | `BDROUTER_STAFF_PASSWORD`, and inside `STAFF_DATABASE_URL` | `postgres-init`; the URL to `core`, `core-admin` and `staff` |
| PostgreSQL password, `bdrouter_owner` | `BDROUTER_OWNER_PASSWORD`, and inside `MIGRATE_DATABASE_URL` | `postgres-init`; the URL to `migrate` and `seed` |
| PostgreSQL password, `bdrouter_ro` | `BDROUTER_RO_PASSWORD` | `postgres-init` |
| PostgreSQL password, `bifrost` | `BIFROST_DB_PASSWORD` | `postgres-init`, `bifrost` |
| PostgreSQL superuser password | `POSTGRES_PASSWORD` | `postgres`, `postgres-init` |
| Bifrost admin credential | `BIFROST_ADMIN_USERNAME`, `BIFROST_ADMIN_PASSWORD` for the gateway, `GATEWAY_ADMIN_USERNAME`, `GATEWAY_ADMIN_PASSWORD` for Core; the same values | `bifrost`; `core`, `core-worker` |
| Bifrost setup token | `BIFROST_SETUP_TOKEN` | `bifrost` |
| Bifrost encryption key | `BIFROST_ENCRYPTION_KEY` | `bifrost` |
| Profile credential `managed-default` | `BIFROST_VK_MANAGED_DEFAULT` for the gateway, `GATEWAY_PROFILE_KEY_MANAGED_DEFAULT` for Core; the same value | `bifrost`; `core`, `core-edge`, `core-worker` |
| Platform provider key | `MOCK_UPSTREAM_API_KEY`, for the mock upstream only; it accepts any value | `bifrost` |

An `.env` that was made before Phase 4 needs two more lines, `BDROUTER_WORKER_PASSWORD` and `WORKER_DATABASE_URL`.
Compose stops with a message that says so.

`BDROUTER_ENVIRONMENT` is not a secret. Compose sets it to `development` for `core`, its four split processes, `migrate`,
`staff` and `seed`.

A `_VERSION` is 1 to 255 and starts at 1. When a `_PREVIOUS` value is set, the version must be at least 2 and the two
values must differ. The session, CSRF and cache keys have no `_PREVIOUS`.

### 10.5 Rotation and compromise procedures

Routine rotation and emergency rotation use the same steps; an emergency only shortens the overlap. Every
rotation is recorded by the person who performs it. Core itself writes an audit row only for the rotation of the TOTP
keys; the other changes are made outside Core.

| Secret | Procedure |
|---|---|
| API-key pepper | Section 4.3, "Rules for operators: pepper rotation". The processes are replaced together, and the keys that are left are found by hand |
| Session keys | Deploy the new key. Verifying under two keys is not built. See "Changing a session key" below: also the **recovery codes** and open email links of that surface stop working |
| CSRF keys | Deploy the new key; clients obtain a new token on the next page load |
| Auth-cache MAC key | Deploy the new key; entries sealed under the old key fail verification and are re-read from PostgreSQL |
| TOTP encryption key | See "Changing a TOTP key" below. The ciphertext carries its key version |
| PostgreSQL passwords | Change the role's password, redeploy its clients; for `bifrost`, restart Bifrost under drain mode |
| Valkey ACL passwords | Add the new password to the ACL user, redeploy the process, remove the old password |
| Bifrost admin credential, setup token | Change the environment values, restart Bifrost under drain mode (the configuration file is authoritative, BF-64, Verified (tag), so the new values apply at start), update `core-worker` with the new admin credential (the setup token is held by `bifrost` only) |
| Profile credential | See "Changing a profile credential" below. A new value in the same variable takes effect at once and has **no** overlap (observed by CT-21) |
| Platform provider key | Create a new key at the provider, update the environment, restart Bifrost under drain mode, run canaries and probes, then revoke the old key at the provider |
| Backup encryption key | Use the new key for new backups; keep the old key, protected, until the backups made with it have expired |
| BYOK key-encryption key (later) | Introduce a new `kek_version`; a one-off operator-run rotation command, given both key versions for that run only, re-wraps every data key; retire the old version |

**Changing a profile credential.** The steps rest on what CT-21 observed. They have not been exercised as a runbook,
also not in Phase 4, whose rehearsal of drain mode changed the configuration and not the credential. They are part of
proposal P1-04. The new value is random, starts with `sk-bf-` and was never used before.

*Standard way, with a short interruption* (also for a compromise, because the old value stops at once):

1. Switch on drain mode and wait until `GET /admin/v1/gateway/health` says that nothing is in flight.
2. Set the new value in the environment of Bifrost **and** of every Core process that holds it: `core-edge` and
   `core-worker`.
3. Restart Bifrost, then Core.
4. Wait until the canary passes, then end drain mode.

*With an overlap,* when an interruption is not acceptable:

1. Put the new value into a second variable of Bifrost. Keep the first one set.
2. Let the configuration file refer to the second variable and restart Bifrost. Both values now work until
   `client.vk_rotation_cooldown` ends.
3. Within that time, switch `core-edge` and `core-worker` to the new value and check the canary.
4. After the cooldown, check the canary again. Only then remove the first variable.

*Rules:*

- Never rotate a virtual key through the management API or the dashboard. The file does not win over that value.
  If it has happened, set a value that was never used before; the earlier file value is refused.
- Do not go back to an earlier variable that is no longer set. In the test, Bifrost then did not start.
- One passing canary right after the change is not enough, because a value without the prefix fails only when the
  cooldown ends. Core checks the prefix of its own copy at the start.

**Changing a session key.** `CUSTOMER_SESSION_KEY` and `STAFF_SESSION_KEY` key more than sessions: every hash of a
token or code of that surface is derived from them. After the change, all at once:

- every session ends, and open links for verification and reset no longer work;
- **every recovery code is useless.** Core does not say so to anybody, and the count of codes still looks right;
- known browsers are forgotten, and waits for wrong passwords begin anew.

So tell the users before a planned change, and ask everybody with a second factor to make new recovery codes after it.
For staff, check that each person still has the authenticator; whoever has not needs `bdrouter staff reset-totp`. The
CSRF key has none of these effects.

**Changing a TOTP key.** The same for customers (`core-api`) and staff (`core-admin`):

1. Give the process the new key, the version plus one, and the old key as `_PREVIOUS`. Replace **all** processes of
   that surface. A process with the old configuration cannot open what a new one has sealed.
2. Then run `bdrouter staff rotate-totp-keys` with both keys of both surfaces and both database addresses,
   `STAFF_DATABASE_URL` and `DATABASE_URL`: the role of staff does not see the secrets of customers. It can be repeated.
   It reports secrets that neither key opens, and writes audit rows for each surface.
3. Remove `_PREVIOUS` only after a run without such a report. A user whose secret no key opens needs a reset of the
   second factor, which exists for staff only (section 4.1).

The Compose service `staff` has neither these keys nor `DATABASE_URL`; in development they are given to the run by hand.

**The non-rotatable Bifrost encryption key.** Bifrost's at-rest key cannot be changed without wiping its
database (BF-54, Verified (main)). Because the gateway's configuration is file-authoritative (BF-64,
Verified (tag)), database `bifrost` holds nothing that cannot be rebuilt except the evidence logs. The
compromise procedure is therefore:

1. Switch on drain mode and let in-flight requests and deferred settlements finish.
2. Assume every secret in the database is disclosed: rotate all platform provider keys at the providers,
   the profile credentials and the admin credential.
3. Record the evidence gap: reconciliation windows that can no longer be checked against gateway logs are
   marked `evidence_incomplete`.
4. Drop and recreate database `bifrost`, set a new encryption key, start Bifrost from the configuration
   file.
5. Run canaries and probes; end drain mode; run reconciliation.

This procedure has not been exercised. It is part of the restore drill in Phase 9. Of the contract tests it depends
on, CT-01 and CT-28 passed. CT-21 failed, but not in a point that the procedure uses: on an empty database the gateway
takes the values from the file.

---

## 11. Cryptography requirements

These are requirements for the implementation phases. Library choices are made at implementation time; no
custom cryptographic primitive is written.

| Purpose | Requirement | Notes |
|---|---|---|
| Password hashing | argon2id | As built: 46 MiB, 1 pass, 1 lane (working default, awaiting the owner). Stored in the hash string, raised over time with re-hash at login |
| API key secret hashing | HMAC-SHA-256 keyed with a versioned server pepper | Fast by design (the secret has 256 bits of entropy); `pepper_version` stored per key |
| API key comparison | Constant-time comparison of the computed and stored HMAC | Unknown prefix and wrong secret take comparable time |
| API key checksum | A short non-secret checksum | An integrity aid against typos and garbage, not a security boundary |
| Session, email and CSRF tokens | At least 256 bits from the operating system's secure random generator; stored only as a keyed hash (HMAC-SHA-256). A CSRF token is not stored: it is an HMAC of the session token | As built: one key per purpose, derived with HKDF from the session key or the CSRF key of the surface |
| Recovery codes | Generated from the secure random generator with enough entropy that throttled guessing is infeasible; stored hashed; single-use | As built: ten codes of 80 bits. The hash depends on the session key (section 10.5) |
| TOTP secrets | Encrypted at rest with an authenticated cipher (AES-256-GCM) under a dedicated key; the ciphertext is bound to its user or staff id as additional authenticated data | The key is not in the database. As built: a secret of 160 bits, SHA-1, 30 seconds, 6 digits, because authenticator apps support these; the version of the key is in front of the ciphertext |
| Authentication cache seal | HMAC-SHA-256 over version, `key_prefix`, issue time and payload | Section 4.3 |
| Audit log chain | A SHA-256 hash chain: each row's `row_hash` covers the row's canonical content and `prev_hash` | Section 14.1 |
| BYOK credentials (later) | Envelope encryption: a random data key per credential encrypts the provider key with AES-256-GCM; the data key is wrapped by a versioned key-encryption key. Additional authenticated data = organization id, provider id, credential id and key version | Binding the ciphertext to its tenant means a row copied or re-pointed to another organization does not decrypt |
| BYOK duplicate detection (later) | A keyed fingerprint (HMAC) of the provider key | Detects the same key registered twice without storing it |
| Nonces | Unique per encryption under a given key; random 96-bit nonces from the secure generator with a fresh data key per credential. For TOTP secrets: random nonces under one key, which is safe for far more secrets than BDRouter will have | Never reuse a nonce with the same key |
| Transport | TLS 1.2 minimum, TLS 1.3 preferred, on every public listener; TLS or same-host private networking on internal links | Section 8 |
| Identifiers | UUIDv7 for ids | Time-ordered and guessable in part; an id is never a credential |
| Numbers | Money in integer micro-units; no binary floating point in any price or balance computation | [BILLING_DESIGN.md](./BILLING_DESIGN.md) |

Additional BYOK requirements for the later phase (ADR-23): a credential starting with `sk-bf-` is rejected
at registration and again at dispatch; BYOK is offered only for built-in, API-key providers (a custom
provider's base URL would receive the customer's key); the adapter verifies on every BYOK response that the
key that served the request was the direct key, and otherwise treats the response as a gateway fault with
an alert and no charge; error messages for an invalid customer key are Core-authored and never echo the
provider's response. Whether the key-encryption key should be split so that the internet-facing management
API can encrypt but not decrypt is an option to evaluate in Phase 8.

---

## 12. Privacy and data protection

### 12.1 No content persistence (ADR-25)

BDRouter does not persist prompt or response content. Content exists in memory in Core and in Bifrost only
for the duration of a request. Only metadata and token counts are stored.

| Place | How content is kept out |
|---|---|
| Core's database | No column holds content; `jsonb` columns never hold prompts; per-request rows hold identifiers, counts, timings and status |
| Core's logs and traces | Identifiers and counts only; request and response bodies are never logged; upstream error bodies are not logged |
| Idempotency records | Inference requests are not stored for replay in v1 |
| Bifrost's log store | Content logging disabled globally; per-request overrides that could re-enable content storage or raw payload echo are switched off (section 7.2) |
| AI providers | Outside BDRouter's control: the provider receives the prompt and returns the completion (12.4). Provider-side storage is disabled where the provider honours the setting |

Limits of this claim, stated plainly:

- **Two fragments of content are stored in Bifrost's log although content logging is disabled.** *Observed by CT-22
  (failed).* The rest holds: no table and no container log contained a prompt, an answer or tool arguments. The
  exceptions, both in the table `logs`, are:
  - the text of a provider's error, up to 2,048 bytes (the limit was read in the source). A provider may quote a part
    of the request in it;
  - the names of the functions that a model called. The customer chooses these names. Since Phase 4 customers can send
    tools, so this is no longer only a possibility.

  No setting that prevents this was found. The rule for CT-22 is to stop and review. "No content at rest in the
  gateway" (ADR-25) therefore **cannot be claimed without these exceptions**. The proposal is to accept them, name them
  in ADR-25 and in the privacy statement, keep the retention short and treat database `bifrost` and its backups as a
  store that can hold fragments of content. The owner decides (P1-02 in
  [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md) section 12.3, related to OD-14); the point must be settled before
  real customer data reaches the gateway.
- Token counts, model names, timings and sizes are stored. They are metadata, but they do describe a
  customer's activity and are treated as confidential between tenants.
- Without content, BDRouter cannot examine what a customer sent when investigating abuse or answering a
  provider's abuse notice. Section 13.4 describes how abuse is handled with metadata only; whether to add
  any content-based control later is an open question (section 20.2).

### 12.2 Personal data held

| Data | Where | Why it is held |
|---|---|---|
| Email address, display name | `users` | Account identity, login, notices |
| Password hash, TOTP secret (encrypted), recovery-code hashes | `users`, `user_mfa_factors`, `user_recovery_codes` | Authentication |
| IP address and user agent | `sessions`, `audit_logs`, `security_events`; reverse-proxy logs | Session security, investigation of misuse |
| A cookie that names a browser of the user (section 4.1) | The user's browser; the database holds nothing | Strangers cannot block a login |
| Organization name, country, billing email | `organizations`, `org_notification_settings` | Billing and notices |
| Payer reference, bank or mobile-money transaction reference | `payment_intents`, `payment_events` | Verifying payments |
| Staff email, IP address, user agent | `staff_users`, `staff_sessions`, `audit_logs` | Staff authentication and accountability |
| Opaque organization and request identifiers | Bifrost's log rows | Linking gateway evidence to Core requests; no names or email addresses are sent |

Per-request records (`inference_requests`, `usage_records`) hold no client IP address in the current
design. That is good for data minimisation but leaves little to work with when a stolen key is
investigated; whether to store a truncated address for a short period is an open question (section 20.2).

### 12.3 Data inventory and retention

The retention periods below are **PROPOSED defaults** to give the owner something concrete to decide on.
None is a legal conclusion; the periods for financial records in particular need the accountant's and
lawyer's input (OD-05, OD-14). The owner confirms or changes every row (OD-14).

| Data | Store | Proposed retention | Deletion method |
|---|---|---|---|
| Prompts and completions | Not stored | None | Not applicable |
| User account (email, display name, password hash) | `users` | Life of the account | Pseudonymised at account deletion (12.6) |
| TOTP secrets, recovery codes | `user_mfa_factors`, `user_recovery_codes` | Until removed or account deletion | Row deletion |
| Account that was never verified | `users` | Not decided. **Such accounts are never deleted today** | None (section 20.2, item 29) |
| Sessions | `sessions`, `staff_sessions` | 30 days after expiry or revocation, whichever came first | Scheduled deletion |
| Email tokens | `email_tokens` | 7 days after expiry, used or not | Scheduled deletion |
| Idempotency records | `idempotency_keys` | 24 hours (`expires_at`) | Scheduled deletion |
| Security events (include IP addresses) | `security_events` | 90 days | Scheduled deletion through the maintenance function of [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md) section 2.4, which holds the period; no running role has a delete right on this table |
| Audit log (includes IP addresses and user agents) | `audit_logs` | To be set with legal input; not shorter than the ledger | Not deleted row by row: the hash chain makes rows immutable (see note) |
| Ledger, wallet, reservations, approvals | Ledger and wallet tables | To be set with legal and accounting input | Not deleted during the retention period |
| Payment intents and refunds | `payment_intents`, `refunds` | Same as the ledger | — |
| Payment webhook payloads (later) | `payment_events.payload` | Minimised on receipt; payload cleared 12 months after processing | Scheduled update by a maintenance job |
| Per-request records | `inference_requests` (monthly partitions) | 13 months | Partition drop |
| Usage records | `usage_records` (monthly partitions) | Same as the ledger, because each charged row backs a ledger transaction | Partition drop after the retention period |
| Usage rollups | `usage_rollups_hourly`, `usage_rollups_daily` | Hourly 3 months, daily same as usage records | Scheduled deletion; rebuildable |
| Gateway evidence logs, including the fragments named in section 12.1 | Database `bifrost` | 30 days via `client.log_retention_days`; must exceed the deferred-settlement grace period and the reconciliation look-back window | Bifrost's own retention setting (the key was read in the v2.9.2 schema; not executed) |
| Application logs | Log storage (to be decided) | 30 days | Expiry |
| Reverse-proxy access logs (IP addresses) | Log storage (to be decided) | 30 days | Expiry |
| Valkey contents | Valkey | Seconds to minutes (every key has a time to live) | Expiry |
| Backups | Backup storage (to be decided) | 35 days rolling | Expiry; deleted data persists in backups until they expire |

Note on the audit log: because each row's hash covers its content, a row cannot be edited later to remove
an IP address without breaking the chain. As built, a row holds the ids of the people and organizations, the IP address
and the user agent of the caller, the fields that changed, and the reason that a staff user typed. It holds no email
address that is not part of the change, and of a search only the names of the filters. A name that a customer chose for
an organization or a key can be in it. Whether this set is acceptable for as long as the log is kept is part of OD-14;
it has to be settled before the first real customer.

**Phase 3 status.** The worker deletes sessions, email tokens, idempotency records and security events after the periods
of the table, and it ends API keys and approval requests that are due. A step that fails raises an alert. The other rows
of the table have no job yet. Phase 4 adds `route_probes`, which names the staff user who asked for a probe; nothing
deletes its rows, and a period has to be set with OD-14.

### 12.4 Sub-processors and third parties

| Party | What it receives | Status |
|---|---|---|
| AI providers | Customer prompts and attached data; they return completions. Each provider applies its own retention and usage policies. Customer-chosen identifiers (`user`, `safety_identifier`, `metadata`) are not passed on. | Providers not chosen (OD-07); their terms on resale and regions need review (OD-13) |
| Hosting provider | All stored data and traffic, as infrastructure | Not chosen (OD-11) |
| Mail provider | Recipient addresses and message content, including reset links | Not chosen (OD-12) |
| Payment gateway | Payer and payment details for top-ups | Not chosen (OD-04) |
| Container registry and CI platform | Source code and images; no customer data | Part of Phase 1 |

The fact that AI providers receive customer prompts must be disclosed to customers in the privacy policy and
terms. The customer-facing list of providers follows from the launch catalog.

### 12.5 Legal review needed

Nothing in this document asserts what any law requires. Before launch the owner needs qualified advice on,
at least: data protection and data residency rules that apply to a service operated from Bangladesh and to
its customers; cross-border transfer of customer content to AI providers; e-commerce and consumer rules for
prepaid balances; payment, banking and foreign-exchange rules; tax treatment and the retention period of
financial records; identity verification ("know your customer") obligations, if any; and the terms the
platform must offer (privacy policy, acceptable-use policy, terms of service). These are tracked as OD-05,
OD-13 and OD-14.

### 12.6 Account deletion

The ledger, usage records and audit log are immutable and are keyed by organization, not by person. v1 has
no self-service endpoint for account deletion or for changing the email address; both are later. An
account-deletion request is carried out by staff with the procedure below, which is available from Phase 5,
before any private beta:

1. Revoke all sessions and API keys; delete email tokens, TOTP factors and recovery codes. (No function does this yet.
   No running role can change `users.email`, so step 2 also needs a migration or the owner role.)
2. Replace the user's email address and display name with a non-identifying placeholder and set
   `users.status` to `deleted`.
3. Close the organization (`organizations.status = closed`) once its wallet is settled according to the
   refund policy (OD-06).
4. Keep ledger, usage, payment and audit rows for the retention period, linked to the organization id.

Whether this satisfies the applicable rules is part of the legal review (OD-14).

---

## 13. Abuse and fraud controls

### 13.1 Preventive controls

| Control | Purpose |
|---|---|
| Email verification at sign-up (enforcement is a system setting; on by default) | Raises the cost of throw-away accounts |
| No automatic sign-up or promotional credit in v1 (OD-06) | Removes the incentive to farm accounts; goodwill credit is granted only through an approved request and is non-refundable unless the approval payload explicitly marks it refundable |
| Prepaid wallet with a hold before every request | An account can spend only what it has paid |
| Rate, token and concurrency limits per key and per organization (`org_limits`) | Bounds the damage of a stolen key or an abusive tenant |
| Positive allow-list and single output cap (section 6) | Prevents cost amplification |
| Block on non-positive available balance | An overdrawn organization cannot keep spending |
| Manual top-up claim limits | Claims are rate-limited per organization |
| Sign-up, login and reset throttling | Limits automated account creation and guessing |
| Acceptable-use policy | Gives the right to suspend; to be written with legal input |
| Per-provider spend-rate alarm (built in Phase 4) | Detects runaway spend that passes through Core. It only alerts, and it does not see a key that is used elsewhere (section 6.8) |

Thresholds and heuristics used for abuse detection are operational settings (`system_settings`) and are not
published in the repository.

### 13.2 Signals worth watching

Bursts of failed key authentications; many accounts from one address; a new organization that immediately
runs at its limits; repeated 402 responses followed by small top-up claims; repeated customer disconnects
on long requests; charges above the hold (overage); many manual top-up claims with rejected references;
sudden change in a key's source addresses or model mix; zero-usage successes concentrated on one model.

### 13.3 Payment fraud controls

Billing rules are specified in [BILLING_DESIGN.md](./BILLING_DESIGN.md). The security-relevant points are:

**Manual top-up (the launch path).**

- A claim carries the method, amount, payer reference and the bank or mobile-money transaction reference.
- A staff user with the finance capability checks the claim against the actual statement before approving.
  A customer's screenshot is not evidence.
- One transaction reference can credit only once, enforced by a partial unique index; a rejected claim does
  not block its reference, and a claim whose verified amount differs from the claimed amount is rejected.
- A staff-entered top-up without a customer claim needs an approval of kind `manual_topup`; the review of a
  customer claim is one finance decision, recorded on the intent with `reviewed_by_staff_id` and in the
  audit log (section 5.5).
- Rejections carry a reason, and repeated rejected claims are a fraud signal.

**Payment gateway (later; no gateway is chosen, OD-04).**

- Payment status is derived only from server-side verification with the gateway: amount, currency and
  merchant reference must match the intent.
- A browser return may trigger a server-side confirmation but never a credit by itself.
- Webhooks are stored and de-duplicated on `(provider, dedupe_key)` before processing; the key is the
  provider's event id, or a hash of the canonical payload when the gateway supplies none.
- A webhook with an invalid or missing signature never credits a wallet. The webhook endpoint has a body
  size limit and a rate limit so that it cannot be used to flood storage or to make Core hammer the
  gateway's verification API.
- A success that arrives after the intent expired locally still credits the wallet when server-side
  verification confirms amount, currency and merchant reference. Any mismatch goes to `needs_review` for a
  human decision and credits nothing automatically.
- Refunds are tied to one payment intent, bounded by what was paid and by the refundable balance, and need
  approval. Refund policy is an owner decision (OD-06).
- Nothing is assumed about any specific gateway's callback format, signature scheme or dispute process.

### 13.4 Abuse-response procedure

BDRouter holds no content, so the procedure works on metadata and on the customer's cooperation.

| Step | Action | Mechanism |
|---|---|---|
| 1. Detect | A signal from 13.2, an alert from 14.3, a provider's abuse notice, or a third-party report | — |
| 2. Triage | Identify the organization and keys from the request ids, time window and model | `inference_requests`, `usage_records`, `security_events` |
| 3. Contain | Suspend the organization or revoke individual keys; effective within the cache maximum age of 30 seconds. Disabling a **user** ends the logins only; the API keys go on. Freeze the wallet where fraud is suspected; new requests are then refused with 403 `wallet_inactive`, whatever the balance (section 4.3) | `organizations.status = suspended`; key status `revoked`; `wallets.status = frozen` |
| 4. Preserve | Keep the relevant metadata: request records, usage, security events, audit entries, payment records. Exempt them from scheduled deletion while the case is open | Case reference recorded in the audit log |
| 5. Inform | Notify the organization owner with the reason, unless doing so would defeat the investigation. Answer the provider where a notice was received | Mail port (ADR-32) |
| 6. Decide | Reinstate, restrict (lower limits, model allow-list) or close the account. Any refund of remaining balance follows the refund policy and the approval path | `org_limit_change` or `refund` approval |
| 7. Record | Every step is a staff action in the audit log | `audit_logs` |
| 8. Review | If a platform provider key was affected, rotate it; consider whether a control in 13.1 needs tightening | Section 10.5 |

Who may suspend: the `owner` and `support` staff roles (section 5.4). Suspension is deliberately not gated
by a second approver, because containment must be fast; changing an organization's limits is (approval
kind `org_limit_change`).

**Phase 3 status.** In step 3, suspending an organization and disabling a user exist in the Admin API. Staff cannot
revoke a single key of a customer: the customer does that, or staff suspends the whole organization. Freezing a wallet
does not exist, and no running role has the right to do it. No email tells the owner about a suspension. Exempting
rows from the scheduled deletion (step 4) is not built, so security events of a case must be copied before their
period ends (section 12.3).

### 13.5 Provider terms

BDRouter resells access to third-party AI providers on the platform's own accounts. Each provider's terms on
resale, on acceptable use and on supported regions, and how those accounts are funded, are unresolved
(OD-13). An abusive tenant puts the platform's provider account at risk for all tenants; the controls above
reduce that risk but cannot remove it. Using separate provider keys for different risk tiers (for example
new accounts on a separate key) is a later option to evaluate once real provider accounts exist.

---

## 14. Audit and detection

### 14.1 Audit log and hash chain

`audit_logs` records who did what to which object: actor type (`user`, `staff` or `system`), actor id,
organization, action, target, IP address, user agent, and redacted `before` and `after` values.

| Property | Requirement |
|---|---|
| Coverage | Every write through the admin API; every approval request and decision; staff user and role changes; system-setting changes including drain mode; customer security actions (API key creation, rotation and revocation; password and TOTP changes; session revocation); secret rotations performed by operators |
| Append-only | No `UPDATE`, `DELETE` or `TRUNCATE` for the running roles (section 9.1) |
| Ordering | A monotonically increasing `seq` |
| Hash chain | Each row stores `prev_hash` (the previous row's hash) and `row_hash` (a hash over the row's canonical content and `prev_hash`). Changing or removing any earlier row breaks every later hash |
| External anchor | The chain head (latest `seq` and `row_hash`) is exported periodically to a location outside the database and outside the control of the database's administrators. Without this, someone with full database control could rewrite the whole chain consistently |
| Verification | A scheduled job recomputes the chain and compares it with the exported heads; a mismatch is a paging alert |
| Redaction | Secrets never enter `before` or `after` (section 9.4) |

**Phase 3 status.** All of this is built (migration `0014`, `apps/core/internal/audit`); the place of the export is for
development only.

- *Coverage.* Every write through the Admin API; approval requests, decisions and expiries; staff reads of customer
  data (section 5.6); the operator commands; the security actions of customers (registration, verification, password,
  second factor, sessions, API keys, settings of the organization); the rotation of the TOTP keys. Since Phase 4 also
  every change of the catalog, a requested probe, a withdrawn version, a changed setting, and an output cap that the
  database withdrew (`provider_model.cap_withdrawn`, actor `system`, with the routes that stopped and the database
  role that found it). Not covered: a change made with SQL, the result of a probe or drift check, an active route that
  stops because staff disabled its provider, model or profile (the row about that change is there), and rotations of
  other secrets. Wrong attempts are in `security_events`. A successful login of a customer is in neither: the session
  row shows it.
- *One transaction.* The row is written with the change or not at all. The database gives it the position, the time and
  the hashes. `UPDATE`, `DELETE` and `TRUNCATE` are refused for everybody by a trigger, which only the owner of the
  schema can remove. An id that exists is an error and is never skipped, because a skipped row would break the chain
  (`TestARowThatIsLeftOutBreaksNoAuditChain`).
- *One writer at a time.* Writers wait for each other on one row (`audit_chain`). Whoever waits longer than 3 seconds
  gives up, and the change with it: the caller gets 503. Since Phase 4 every change of staff waits at most as long for
  each of its other locks too. A stuck transaction therefore stops audited work and does not take every connection. No
  load has been measured.
- *Verification.* The worker computes the hashes itself, not in the database. It reads the whole log at the start and
  once a day, and the new rows every 15 minutes, and compares them with every exported head.
- *Export.* Every 5 minutes, after a verification, the head goes to a file (`AUDIT_HEAD_FILE`) and then into
  `audit_head_exports`. Whoever runs Core can rewrite that file, so it proves nothing against them. Write-once
  storage, or a mailbox that the owner controls, is chosen with the hosting target (OD-11).

The tests alter, remove, insert and cut rows as the owner of the schema and expect the finding
(`TestVerifyFindsWhatWasAltered`, `TestASecondRowWithTheSamePlaceIsFound`), and they take the file away
(`apps/core/internal/audit/chain_integration_test.go`).

**What the chain cannot show: the exposure of one export interval.** Rows that no exported head covers yet have no proof
outside. Whoever controls the database can remove or replace the newest ones and leave a chain that is intact. With the
defaults this is up to 5 minutes, and longer when the worker does not run or the export fails. A shorter interval makes
the window smaller; only an export with every row would close it. A row that is false when it is written is not found
either. Since P3-16 the type of the actor has to fit the role (section 9.1), but not the person: `bdrouter_app` can add
rows in the name of any customer, `bdrouter_staff` in the name of any staff user or of the system. `bdrouter_worker`
can add none.

**Rules for operators: alerts about the audit log.** Each is a log line with `audit alert` and a count in
`bdrouter_audit_alerts_total`. It comes back in every round until the cause is gone.

| Event | Meaning | What to do |
|---|---|---|
| `chain_broken`, `chain_gap`, `head_mismatch` | A row was changed, inserted or removed, or the database was restored from an older backup | Treat it as an attack until the opposite is shown. Keep the database, the file of heads and the logs as they are. Compare the row at `seq` with a backup. Change the credentials of the owner role and of the superuser. The export of new heads stops meanwhile |
| `head_store_incomplete` | The file of heads was lost, cut or changed; or somebody with `bdrouter_worker` added a false row to `audit_head_exports` | Do not begin with an empty file: then nothing proves the older rows. Restore the file from its own copy. Without a copy, compare the log with a backup and write down that the proof begins anew |
| `export_stale` | Rows older than three intervals have no head outside | See whether the worker runs and can write to the place. The window above grows until this is solved |
| `export_failed`, `verify_failed` | The round itself failed, for example because the database or the file could not be read | See the error in the log line |

- Keep a second copy of the file of heads, at another place than the database and its backups.
- The absence of alerts proves something only while the worker runs. Watch the worker as well.
- There is no command that verifies on demand. A restart of `core-worker` verifies the whole log.
- **How to go on after a real break, or after a restore from a backup, is not designed.** The finding stays, and so does
  the stop of the export. This is open question 28 of section 20.2.

### 14.2 Security events

`security_events` holds high-volume security signals that are not business changes: `login_failed`,
`mfa_failed`, `key_auth_failed_burst`, `session_revoked`, `staff_login`, `permission_denied`, and further
kinds as they are defined. It gives investigators a queryable trail for requests that were rejected before
anything else was stored, and it feeds the alerts below. Events carry actor, organization where known, IP
address and a small detail object without secrets.

**Phase 3 status.** The table exists with these six kinds. Refused keys do not fill it: 20 failures from one network
within a minute make one `key_auth_failed_burst`, counted in each process. An event that cannot be stored is an alert
and does not change the answer. No API shows the events; they are read with `bdrouter_ro`, and no running role can
read them.

### 14.3 Alerts worth paging for

"Page" means a person is interrupted now. "Ticket" means it is handled in working hours. "Review" means it
appears in a daily list.

| Signal | What it may mean | Urgency |
|---|---|---|
| Authenticated canary fails for a gateway profile | The profile credential is not accepted: silent virtual-key failure, wrong rotation or tampering | Page |
| Alert class "gateway misconfiguration" (gateway refuses access, model or provider) | Gateway configuration no longer matches Core's catalog | Page |
| Alert class "gateway guard tripped" (gateway budget or rate limit) | An unexpected gateway-side limit; possible runaway traffic | Page |
| Gateway reports a dropped cap parameter or a converted request type | The cost bound is not holding; every route of the provider model is stopped automatically | Page |
| Gateway log rows with no matching Core request and no platform marker (R3b) | Traffic reached Bifrost without passing Core: leaked profile credential or network exposure | Page |
| The gateway process ended or restarted without an operator | A crash, for example after an impossible answer of a provider (section 7.12); evidence of the last seconds is lost and the dropped-log counter does not show it | Page |
| Drift check fails | Gateway configuration changed out of band, or a route stopped being routable | Page |
| Ledger invariant violated (I1–I3, I7, I9) | A bug or tampering in the money path | Page |
| Audit chain verification fails | Audit history altered | Page |
| Audit head not exported in time, or the copy outside incomplete | The proof of the newest rows is missing (section 14.1) | Page |
| Per-provider spend rate above threshold (`provider_spend_rate`); the calls of Core itself cannot be priced or counted (`platform_call_unpriced`, `spend_evidence_unavailable`) | Abuse, a leaked provider key, or a pricing error | Page |
| Provider rejects a platform key (credential or quota) | Key revoked, exhausted or suspended | Page |
| Staff login anomalies: repeated `mfa_failed`, login from an unexpected address | Attempted staff account takeover | Page |
| A staff account created, enabled or given another role (`access_changed`) | A second account of one person, or a takeover | Ticket. The daily review does not show it (section 5.5) |
| A forged entry in the authentication cache (`cache_forged`) | Somebody writes to Valkey | Page |
| Secret-scanning hit in the repository | A credential is public | Page |
| Price or FX version missing or stale (requests fail closed with 503) | Availability incident; also protects against charging at a wrong rate | Page |
| BYOK response served by a key other than the direct key (later) | Customer traffic ran on the wrong credential | Page |
| Charges above the hold (overage) rising; organizations with negative balance | Estimator shortfall or deliberate exploitation | Ticket, page on a spike |
| `key_auth_failed_burst` across many prefixes | Key guessing or enumeration | Ticket, page on scale |
| Dropped-log counter rising | Gateway evidence is being lost; reconciliation windows become `evidence_incomplete` | Ticket |
| Success with zero usage for a model | The provider is not reporting usage; the model is flagged for delisting | Ticket |
| `permission_denied` bursts for a staff user | Probing of the admin API | Ticket |
| Single-operator approvals | Dual control was bypassed by design | Review |
| Changes to the guard-rail percentage, `single_operator_daily_cap_micros`, `fx_max_age` or the level of the spend alarm (`money_guard_changed`) | A guard of money is another than yesterday; lowering the first two, and every change of the others, needs one person (section 5.5) | Ticket, and listed in the daily review |
| Drain mode switched on or off (`drain_on`, `drain_off`) | The inference API refuses every request. Without a planned restart: a mistake or a takeover | Page |
| A model sells below cost, or a planned version was withdrawn (`below_cost`, `plan_withdrawn`) | A provider became dearer, or one person changed what was agreed | Ticket |
| Reviews of customer top-up claims (one staff decision each) | Credit created on a single staff decision | Review (daily list) |
| Rejected manual top-up claims per organization | Possible payment fraud | Review |

The monitoring and paging tooling is not chosen; it depends on OD-11.

### 14.4 Logging hygiene

- Logs are structured. Values that come from a customer (model slug, key name, user agent, payer reference,
  header values) are written as encoded fields, never concatenated into a message, are length-limited, and
  have control characters escaped. This prevents forged log lines.
- Never logged: the `Authorization` header, API key secrets (only `key_prefix`), cookies, session and CSRF
  tokens, passwords, TOTP codes and secrets, recovery codes, prompt or completion content, provider keys,
  profile credentials, the Bifrost admin credential, upstream error bodies.
- Every log line of a request carries `request_id`; lines about an upstream call also carry `attempt_id`.
  The customer sees `request_id` in the `x-request-id` response header and can quote it to support.
- Panic and error reports pass through the same redaction as logs. No third-party error-tracking service
  receives request data unless it has been reviewed as a sub-processor.
- Metrics carry no per-customer labels that would expose one tenant's activity to another reader of a
  shared dashboard.

**Phase 1 status.** Core's logger writes JSON, withholds values stored under sensitive names, masks credential
shapes in text, limits string length and does not print arbitrary structures. It cannot recognise prompt text
that is written into a message or under an unlisted name, so handlers must still not log content. Names such as
`tokens` and `auth` are not on the list, and neither is a value that is logged without a name. Secrets from the
configuration have a type of their own that never prints its value.

The alerts of section 14.3 that Core can raise today are a log line and a counter in the metrics. Nothing evaluates
them until monitoring is chosen (OD-11).

**Phase 2 status.** More alerts exist in that form. Reconciliation raises one for a violation of the ledger, for a hold
or request that does not close, and for a dropped-log counter that has grown. The request path and the worker raise one
for a charge above the hold, output above the cap, missing or impossible usage, a time limit of Core that ended a call,
and holds that expired.

**Phase 3 status.** New alerts in the same form: the audit chain (section 14.1), staff accounts (`access_changed`,
`codes_failed`, `codes_locked`), five wrong second factors of one staff user within 10 minutes (`staff_mfa_failures`),
a security event that was not stored, a forged cache entry or an outage of Valkey, a revocation that did not reach the
cache, an email that was not sent, and a clean-up step that failed. A login of staff from an unexpected address raises
none, and neither do the operator commands. **Nobody is told about any alert:** a person has to look at the logs or the
metrics until monitoring exists (OD-11).

**Phase 4 status.** Three counters more, each with a log line, and a gauge:

| Metric | Events |
|---|---|
| `bdrouter_gateway_alerts_total` | `gateway_not_alive`, `canary_failed`, `route_failed`, `gateway_configuration_changed`, `spend_evidence_unavailable`, `route_stopped` (its output cap did not hold), `provider_spend_rate`, `platform_call_unpriced`, `check_failed`, `route_not_disabled` |
| `bdrouter_pricing_alerts_total` | `below_cost`, `plan_withdrawn` |
| `bdrouter_settings_alerts_total` | `money_guard_changed`, `drain_on`, `drain_off` |
| `bdrouter_provider_spend_usd` | The cost of each provider in the last hour, by part: `recorded`, `unsettled`, `platform` |

An alert of the watch over the gateway comes once an hour while its cause lasts. The first five of the list are silent in
drain mode. The drift check and the spend-rate alarm of section 14.3 exist with this; R3b does not. No alert comes
before an exchange rate is too old. The rule stays: nobody is told until monitoring exists.

**The gateway itself has no monitoring source.** Its `/metrics` went away with the telemetry plugin (section 7.12).
Core shows only whether the canary passes and how its own calls end; a restart, the memory and the queue of the gateway
need another source, for example the container runtime (section 20.2, item 26).

---

## 15. Supply chain and public-repository rules

The repository is public (whether it stays public, and under which licence, is OD-10). Everything committed
is readable by anyone, permanently.

### 15.1 What must never be committed

- Environment files other than `.env.example`; rendered gateway configuration with resolved values.
- Any credential, token, key or password, including "temporary" and "test" ones for real services.
- Database dumps, log extracts, captured provider responses, or any customer data.
- Real hostnames, IP addresses, network diagrams of a real deployment, or runbooks containing access
  details.
- Fraud thresholds and abuse heuristics (these live in `system_settings`).

A secret that reaches the public repository is treated as compromised and rotated. Removing it from history
does not undo the disclosure.

### 15.2 Repository controls (first tasks of Phase 1)

| Control | Requirement |
|---|---|
| Ignore rules | A `.gitignore` covering environment files, rendered configuration, local data and build output, from the first Phase 1 commit |
| Secret scanning | A scanner (gitleaks) runs in CI on every push and pull request and as a pre-commit hook; the code host's own secret scanning and push protection are enabled |
| Branch protection | The default branch requires pull requests, passing checks and review; no force pushes |
| Code owners | A `CODEOWNERS` file requires review by designated owners for `deploy/`, `.github/`, migrations, and the billing and authentication packages |
| Policy file | A vulnerability-reporting policy at the repository root (section 16.3) |
| Licence | None exists today; choosing one is OD-10 |

**Phase 1 status.** The files of this table exist, except a licence. The repository settings do not; only the
owner can change them. Their state was read on 2026-12-24.

| Control | Exists | Needs the owner on GitHub |
|---|---|---|
| Secret scanning | CI workflow, `make secret-scan`, pre-commit hook | Enable secret scanning and push protection; both are disabled |
| Branch protection | — | Protect `main`: pull request, passing checks and code-owner review required, no force push. `main` is unprotected |
| Code owners | `.github/CODEOWNERS` | No effect until branch protection requires code-owner review |
| Policy file | `SECURITY.md` at the root | Enable private vulnerability reporting; it is disabled, and the policy depends on it |

*Scope of the secret scan.*

- It is a workflow of its own, `.github/workflows/secret-scan.yml`, because it runs on every push to any branch
  and on every pull request, while the other jobs run on pull requests and `main` only.
- It runs gitleaks v8.30.1 over the full history of all refs, with the default rules and three rules of its own:
  BDRouter API keys, gateway virtual keys and passwords in connection URLs. Merge commits are compared with their
  first parent, because by default a secret added while resolving a merge conflict is not seen. The exceptions that
  BDRouter adds are narrow: `dev-only-` placeholders, example words such as "password", and URLs that contain no
  password.
- It reads file changes. It does not read commit messages, issues or pull-request text, and gitleaks' default
  rules skip some files, among them lockfiles, `go.sum` and images.
- A comment `gitleaks:allow` has no effect, and a file `.gitleaksignore` stops the scan, so nobody can exempt a line
  quietly.
- It still misses some forms: a password in a URL that is shorter than 8 characters or contains quotes, angle
  brackets or spaces; a token used as the user name of a URL without a password; `user:password@host` without a
  scheme; a lowercase password in a query parameter; and a secret that is made to look like a placeholder.
- It detects a secret after the push, when it is already public. The hook runs before a commit, but only in
  clones where somebody ran `make hooks`. Push protection closes that gap, which is why the owner's action above
  matters.
- Every run, in CI too, first plants random secrets in a throwaway repository and fails if the scan misses one, also
  when a later commit removes it.

### 15.3 CI rules

- GitHub Actions are pinned by full commit SHA, not by tag.
- The default workflow token is read-only; jobs request additional permissions explicitly.
- **No secret is available to workflows triggered by pull requests from forks.** Workflow triggers that run
  with repository secrets in the context of untrusted code are not used for building or testing
  contributed code.
- Jobs that need secrets (the real-provider smoke test CT-17, and image mirroring once the mirror needs a
  credential) run only from protected branches or protected environments with manual approval. In Phase 1
  the pipeline needs no secret: the mirror location must not require a new external account or credential,
  as required by [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md) work packages 1.5 and 1.11.
- The real-provider smoke test uses dedicated, low-limit provider keys and stores no response bodies.
- The contract tests for Phase 1 need no secret at all: they run against the pinned gateway image and a
  mock upstream.

**Phase 1 status.** Both workflows pin every action by commit SHA, declare a read-only token, do not keep the
checkout credential and use no secret. On 2026-12-24 the secret scan and `ci.yml` passed on GitHub
for the first pull request. On `main`, `ci.yml` passed on 2026-12-25 for the state after Phase 3 (run 51767722659). The
pull request of Phase 4 shows its result for this phase.

### 15.4 Dependencies and images

| Control | Requirement |
|---|---|
| Lockfiles | Go module checksums and the frontend lockfile are committed; CI installs with the lockfile frozen |
| Install scripts | Package install scripts are disabled in the frontend workspace unless individually approved |
| Vulnerability scanning | Go and frontend dependencies and all container images are scanned in CI |
| Updates | Automated update pull requests with a cool-down period before adoption, reviewed like any change |
| Software bill of materials | Generated for each Core and frontend image |
| Base images | Pinned by digest; minimal; Core runs as a non-root user |
| New dependencies | Added only when needed and reviewed; Phase 0 installs none |

**Phase 1 status**

| Control | Exists | Still planned |
|---|---|---|
| Lockfiles | `go.sum` and `pnpm-lock.yaml`; the frontend installs with a frozen lockfile | — |
| Install scripts | pnpm runs none, and the installation fails if a dependency has one (`strictDepBuilds`) | — |
| Vulnerability scanning | `make vuln-check` in CI: govulncheck for both Go modules, `pnpm audit` from severity high | Container images, from the Phase 2 staging milestone |
| Cool-down | Frontend packages only: a version younger than 7 days is not resolved (`minimumReleaseAge` in `pnpm-workspace.yaml`). The number is a choice made in Phase 1, open to change | Go modules, actions and images have no automatic cool-down |
| Update pull requests | — | Not configured, and no phase is assigned (section 20.2, item 22) |
| Software bill of materials | — | From the Phase 2 staging milestone |
| Base images | Pinned by digest; the Core image is minimal and runs as a non-root user | — |

### 15.5 Bifrost pin and upgrade policy

- The gateway image is pinned to v2.9.2 **by digest** (recorded in `deploy/bifrost/VERSION`), mirrored into a
  registry BDRouter controls, and scanned. The mirror and the scan do not exist yet; the mirror location is a
  proposal that awaits the owner's confirmation (section 7.11).
- Whether the v2.9.2 image is signed is **Unverified**; signing was found only in the `main` branch's
  release pipeline. If a signature is published, it is verified at mirroring time. Phase 1 looked for one and
  found none (section 7.11).
- The pinned copies of the pricing and model-parameters datasheets are versioned in `deploy/bifrost/` and
  change only by reviewed pull request (section 7.6).
- An upgrade is a deliberate change: new digest, contract suite green or each failure dispositioned, and a
  restart under drain mode. The fast upstream release cadence and the breaking changes on `main` (section
  7.11) mean every upgrade is assumed to change behaviour until the tests say otherwise.
- Using the Bifrost name in marketing is a separate, non-technical question (OD-16).

---

## 16. Operational security

### 16.1 Backups and restore

No backup infrastructure exists; the hosting target is undecided (OD-11). Requirements:

- One PostgreSQL server holds both databases (ADR-19), so a full server backup contains password hashes,
  encrypted TOTP secrets, personal data, the ledger, and Bifrost's stored provider keys and profile
  credentials. A backup is therefore among the most sensitive assets (section 2.2).
- Backups are encrypted. The backup encryption key is stored outside the host and outside the backups.
- The keys that protect data inside the backup (`BIFROST_ENCRYPTION_KEY`, the TOTP encryption key, later
  the BYOK key-encryption key) are never stored in the same place as the backup. A restore drill includes
  showing that a backup alone does not yield provider keys or TOTP secrets.
- `BIFROST_ENCRYPTION_KEY` has its own protected backup: losing it makes database `bifrost` unusable, and
  it cannot be replaced without rebuilding that database (section 10.5).
- Point-in-time recovery is required for database `bdrouter` because it is the financial source of truth.
  Database `bifrost` is rebuildable from the configuration file apart from evidence logs.
- Valkey is not backed up; it holds nothing that must survive.

After any restore of database `bdrouter`:

1. Keep drain mode on until checks pass.
2. Flush Valkey so that no cache entry or counter predates the restore.
3. Run ledger-integrity and settlement-completeness reconciliation (R1, R2) and verify the audit chain
   against the exported heads; a restore to an earlier point will show a shorter chain than the last
   exported head, which quantifies what was lost. The audit job then reports `head_mismatch` in every round and exports
   nothing; how to go on is not designed (section 14.1).
4. Resolve reservations that were in flight at the restore point through the normal path: the worker
   recovers holds with a lapsed lease from gateway evidence, and the sweeper expires those that pass
   `expires_at` with no terminal evidence.
5. Compare payment intents with gateway or bank records for the lost window.

A backup and restore drill is an exit criterion of Phase 9.

### 16.2 Incident response outline

Roles for a small team: an incident lead who decides, a scribe who keeps the timeline, and a communicator
who informs customers and providers. One person may hold several roles; the owner assigns them.

Phases: detect → triage and classify → contain → eradicate → recover → review. Every incident ends with a
written review and, where needed, a change to this document or to a control.

| Scenario | First containment steps |
|---|---|
| Customer API key leaked | Revoke the key; record a security event; notify the organization owner; review usage since the suspected leak. Whether usage by a leaked key is refunded is a policy decision |
| Platform provider key leaked or misused | Rotate at the provider and in the gateway under drain mode; review provider usage against Core's records |
| Profile credential leaked | Rotate it; check for gateway log rows without Core requests (R3b); review network exposure |
| Bifrost admin credential leaked | Rotate it and restart under drain mode (the configuration file reverts out-of-band changes, BF-64, Verified (tag)); treat profile credentials as disclosed and rotate them; rotate provider keys if anything suggests they were reachable; review evidence integrity for the window |
| `BIFROST_ENCRYPTION_KEY` or a `bifrost` database copy leaked | Procedure in section 10.5 |
| Copy of database `bdrouter` leaked | Revoke all sessions; rotate the API-key pepper on the emergency schedule; rotate the TOTP encryption key and consider re-enrolment; notify affected users as legal advice requires |
| Staff account compromised | Disable the staff user, which ends the sessions, or use `bdrouter staff reset-totp`; look for accounts that it created or changed (`access_changed`, `staff_user.created`); review the audit log and every approval the account requested or decided; verify the audit chain; correct fraudulent postings with reversal transactions |
| Valkey compromised | Rotate ACL passwords and the auth-cache MAC key; flush; review rate-limit anomalies |
| Password of `bdrouter_app` leaked, or foreign SQL run in `core-edge` or `core-api` | Change the password, end the open connections of the role and run `init.sql`, which removes settings that were stored on it. Treat all accounts, sessions and API keys of customers as compromised. Look at the findings of R1 for changed balances, and compare the ledger and the usage records with a backup and with the gateway's log. Staff accounts are not reachable with this role |
| Password of `bdrouter_worker` leaked, or foreign SQL run in `core-worker` | As above, and **do not trust a silent reconciliation** (section 9.1): compare every wallet with the sum of its ledger entries by hand. Probe every active route again. `core-worker` also holds the profile credential and the admin credential of the gateway: treat both as leaked |
| Password of `bdrouter_staff` leaked, or foreign SQL run in `core-admin` | Change the password, end the open connections of the role and remove settings that were stored on it. Treat every staff account as compromised: compare accounts, approvals, limits, suspensions, the catalog, prices, rates and settings with a backup, then `bdrouter staff reset-totp` for each |
| Secret committed to the public repository | Rotate immediately; then clean up; review how scanning missed it |
| Provider abuse notice | Section 13.4 |
| Suspected tampering with the ledger or audit log | Freeze staff write access; verify the chain against exported heads; run R1; restore from backup only as a last resort |

Runbooks with concrete commands are written in Phase 9 and are **not** stored in the public repository when
they contain access details.

### 16.3 Vulnerability disclosure policy file

A policy file named `SECURITY.md` at the repository root (the location the code host recognises) is created
in Phase 1. It is distinct from this architecture document. It states:

- how to report a vulnerability privately, and that public issues must not be used for reports;
- what a report should contain;
- how reports are acknowledged and handled, without promising timelines the team cannot keep;
- which versions and deployments are in scope;
- that no bug bounty is offered unless the owner decides otherwise.

No BDRouter domain or mailbox exists (OD-12), so the reporting channel cannot be an email address yet. The
code host's private vulnerability reporting feature is the recommended initial channel because it needs
neither. Any "safe harbour" wording for researchers needs legal review before publication.

**Phase 1 status.** The file exists and names private vulnerability reporting as the only channel. The feature is
disabled in the repository settings and needs the owner's action (section 15.2). Until then the file asks
reporters to open an issue that requests a private channel and leaves out every technical detail.

---

## 17. Security risk register

Likelihood and impact are an initial qualitative assessment (Low, Medium, High) for a system that does not
exist yet; they are to be reviewed when each phase delivers the controls. "Owner role" names a function,
not a person: the owner assigns people, and in a small team one person may hold several functions.

| Id | Risk | Likelihood | Impact | Control | Detection | Owner role |
|---|---|---|---|---|---|---|
| SR-01 | **Leaked API key.** A customer's key is published or stolen and used by someone else. | High | Medium (bounded by the organization's balance) | 256-bit secret shown once; keyed hash at rest; scanner-matchable format; revocation within 30 s; per-key rate limits, model and IP allow-lists; expiry; only the prefix is logged. Built except the registration with secret scanners. Disabling a user does not stop the keys (section 4.3) | Usage anomalies per key; secret-scanning reports; customer report | Engineering lead; support for response |
| SR-02 | **Credential stuffing** against the console login. | High | Medium | argon2id; throttling per account and network; optional TOTP; uniform responses. The breached-password check is not built | `login_failed` and `mfa_failed` events; rate alerts | Engineering lead |
| SR-03 | **Session theft** (cross-site scripting, malware, shared device). | Medium | Medium for customers, High for staff | HttpOnly + Secure cookies; hashed opaque tokens; rotation; idle and absolute limits; session list and revoke; keys need the password again; staff sessions short and behind a restricted listener. The content security policy and the other browser headers are not built; they wait for OD-11 | New-address logins; `session_revoked`; staff login anomalies | Engineering lead |
| SR-04 | **Cross-site request forgery** on management or admin APIs. | Medium | Medium to High | Session-bound CSRF token in a header; same-site cookies; origin check; no cookies on the inference API; admin on a separate listener | Rejected-origin counters | Engineering lead |
| SR-05 | **Tenant data leak** through a query that lacks the organization scope. | Medium | High | Organization derived from the principal; mandatory `org_id` in data access; no mass assignment; scoped idempotency keys; negative tests per endpoint | Isolation tests in CI for every endpoint of the route table; code review by code owners; customer report | Engineering lead |
| SR-06 | **Server-side request forgery** through content URLs fetched by the gateway. | Medium | Medium | http(s) content URLs rejected; `data:` URIs only; gateway egress restricted to provider hosts | Rejected-parameter counters; egress-denied logs | Engineering lead; operations |
| SR-07 | **Smuggling of gateway controls** through request headers or body fields (virtual key, direct key, fallbacks, cache or logging controls). | Medium | High | Upstream request built from scratch; no customer header forwarded; positive body allow-list; unknown fields rejected; Core-generated request ids; contract tests CT-11 and CT-23 (both passed) | Contract suite on every gateway upgrade; alert classes "gateway misconfiguration" and "gateway guard tripped" | Engineering lead |
| SR-08 | **Bifrost exposure.** The gateway's port becomes reachable from outside Core. | Low to Medium (a single deployment mistake is enough) | High | Port never published; dedicated network segment; path-filtering proxy (mandatory after CT-14, not built); a database network of its own, so that no other database client reaches it; inference authentication enforced on the gateway; deployment review | Gateway log rows without a Core request (R3b); external port scan of the deployment | Operations lead |
| SR-09 | **Bifrost admin credential leak.** | Low | High | Held only by `core-worker`; session login; configuration file authoritative so changes revert at restart; drift check of the settings named in section 7.4; dashboard unused; rotation procedure. The edge refuses the credential; the path-filtering proxy does not exist yet | Drift check; R3b; unexpected admin sessions; evidence anomalies | Operations lead |
| SR-10 | **Provider key leak** from the gateway's environment, database or a backup. | Low | High | Keys only in Bifrost's environment and database; at-rest encryption key set and stored apart; encrypted backups; egress allow-list; rotation procedure | Per-provider spend-rate alarm; provider invoice reconciliation (R4); provider notices | Operations lead |
| SR-11 | **Compromised gateway image or datasheet.** | Low | High | Image pinned by digest, mirrored and scanned; datasheets pinned to reviewed copies; vendor hosts blocked at egress; upgrades gated by contract tests. Image signing status is Unverified; no signature was found in Phase 1, and the mirror and the scan do not exist yet | Image scan results; contract suite; drift check; behaviour alerts (dropped cap, conversion) | Engineering lead |
| SR-12 | **Valkey poisoning** (forged cache entry, replayed entry, reset counters). | Low | Medium (High without the seal) | Sealed cache with Core-held MAC key and Core-enforced maximum age; no amounts or identity trusted from Valkey; ACL per process; isolated segment. All built; TLS to Valkey is not enforced | Alert `cache_forged`; rate-limit anomalies | Engineering lead |
| SR-13 | **Insider misuse**: a staff member credits a wallet, changes a price or rate, or lifts a limit improperly. Greater while single-operator mode is in use. | Medium | High | Fixed roles; maker-checker through `approval_requests`; database constraint on the decider; invariant I9; daily cap and daily review in single-operator mode; raising the guard-rail percentage or the daily cap needs two people, and every change is audited and alerted; append-only ledger; no impersonation. **Left:** one person with two accounts can approve alone after a week, at once with an account from the command line; one person can raise `fx_max_age` and the level of the spend alarm, and can mark a cap as verified without a test; that two people decide is a rule of Core and not of the database (section 5.5) | Hash-chained audit log; R1 check of I9; daily review of credit-creating postings | Platform owner; finance lead |
| SR-14 | **Secrets in the public repository.** | Medium | High | Ignore rules; secret scanning in CI and pre-commit; push protection; `dev-only-` placeholders; Core refuses to start with development values outside development (section 10.4); environment references only in gateway configuration | Scanner alerts; periodic history scan | Engineering lead |
| SR-15 | **CI compromise through fork pull requests.** | Medium | High | No secrets for fork-triggered workflows; read-only default token; actions pinned by commit SHA; protected environments with approval; code owners on workflow files | Review of workflow changes; audit of CI runs that accessed secrets | Engineering lead |
| SR-16 | **Dependency compromise** (malicious or vulnerable package or base image). | Medium | High | Lockfiles with frozen installs; install scripts disabled; vulnerability scanning; update cool-down; minimal pinned base images; bill of materials | Scanner alerts; advisories | Engineering lead |
| SR-17 | **Denial of service and cost amplification.** Floods, slow requests, concurrent maximum-cap requests, disconnect tricks, unpriced features. | High | Medium to High | Pre-auth limiter and checksum; size and time limits; rate, token and concurrency limits; allow-list; single cap; upper-bound hold; drain on disconnect; block on non-positive balance; no free credit; per-provider spend alarm. The spend alarm exists and stops nothing. The limits exist, are not exact and have not been under a load test; slow streams of many organizations have no common bound (section 6.7). Upstream DDoS protection is undecided (OD-11) | 429 and rejection counters; overage metric; spend-rate alarm; latency and saturation metrics | Engineering lead; operations lead |
| SR-18 | **Log injection and content leakage in logs.** | Medium | Medium | Structured logging with encoded fields; redaction list; bodies and upstream errors never logged; content logging disabled in the gateway. CT-22 failed: provider error texts and function names are stored in the gateway's log (section 12.1) | Periodic log sampling for secrets and content; scanner on log pipelines | Engineering lead |
| SR-19 | **Webhook forgery or replay; forged browser return; false manual claim.** | Medium (once a gateway exists) | High | Server-side verification before any credit; de-duplication; `needs_review`; unique transaction reference; staff verification of manual top-up claims against the statement; body and rate limits on the webhook route | Payment reconciliation (R5); daily review; invariant I6 | Finance lead; engineering lead |
| SR-20 | **BYOK key disclosure** (later): a customer's provider key leaks from storage, logs, errors or cross-tenant use. | Low to Medium | High | Separate gateway instance with no platform keys; envelope encryption bound to the tenant; `sk-bf-` prefix rejected; served-key verification; Core-authored errors; key value never logged; contract test CT-16 | Served-key mismatch alert; duplicate-fingerprint signal; log sampling | Engineering lead |
| SR-21 | **Staff account takeover.** | Low to Medium | High | Mandatory TOTP; short sessions; admin listener not publicly routed; no self-service reset; maker-checker limits the damage of one account; factor locked after 50 wrong codes. Whoever has access to the deployment, or the password of `bdrouter_staff`, can reset every account, without an alert. See also SR-30 | `staff_login` anomalies; `mfa_failed`; audit review | Platform owner |
| SR-22 | **Database copy or backup theft.** | Low | High | Hashes and ciphertext at rest; pepper and encryption keys outside the database; encrypted backups with the key held elsewhere; restricted read-only role. No backup exists yet | Access logs of backup storage; restore-drill findings | Operations lead |
| SR-23 | **Silent gateway misconfiguration**: profile key skipped or regenerated, compatibility plugin left on, passthrough open on one provider, configuration drift. | Medium | High | Configuration lint in CI; repeated authenticated canary per profile; prefix check in Core; file-authoritative configuration with the exceptions of section 7.4; adapter rejects reported drops and conversions; drift check (built in Phase 4; its limits are in section 7.4) | Canary and drift alerts; contract suite; R3b | Engineering lead; operations lead |
| SR-24 | **Abusive tenant causes a provider to suspend the platform's account.** | Medium | High | Acceptable-use policy; limits; prepaid only; abuse-response procedure; fast suspension. BDRouter holds no content, so detection relies on metadata and notices | Abuse signals (13.2); provider notices | Platform owner; support |
| SR-25 | **Unverified gateway behaviour.** Controls rest on source reading of a fast-moving project; non-OpenAI-wire providers are unverified. | Medium | High | Contract tests gate every relied-on behaviour and every upgrade; a form of a request stays closed until a test opens it (section 6.2); real-provider smoke test per launch model; version and digest pin; anti-corruption layer limits the blast radius | Contract suite; reconciliation against gateway evidence (R3) | Engineering lead |
| SR-26 | **Unreviewed legal and privacy obligations.** | Medium | High | Nothing asserted; legal review before launch; proposed retention schedule; sub-processor disclosure | Owner decision tracking (OD-05, OD-13, OD-14) | Platform owner |
| SR-27 | **Account-recovery social engineering** (lost second factor, support reset). | Medium | Medium | Recovery codes; reset does not remove the second factor; a written, audited support procedure before TOTP is offered. The procedure and a function for it do not exist; the one for staff is in section 4.2 | Audit of support resets | Support lead |
| SR-28 | **Plaintext link between Core and the gateway** is observed or altered. | Low | High | Same host or encrypted link as a deployment invariant; segment isolation | Deployment review; network policy tests | Operations lead |
| SR-29 | **One provider answer stops the gateway for every customer.** A negative token count in a non-streamed answer ended the Bifrost process while its telemetry plugin was on (CT-13, section 7.12). | Low | High | The plugin is off in the template, and the lint requires that; automatic restart (exists in development); Core never charges impossible counts | Alert on a restart of the gateway; errors of requests in flight; readiness of Core | Engineering lead; operations lead |
| SR-30 | **A flaw in a customer process gives staff access.** Until migration `0017` all Core processes shared one database role, which could write the accounts, sessions and approvals of staff. | Low | High | Closed in the database with the role `bdrouter_staff` (P3-16, section 9.1). **Left:** the custody of its password, which only `core-admin` and the operator commands have | `TestPrivileges` refuses a right that is not in its list; at run time only a login of staff at an odd time | Engineering lead |
| SR-31 | **The newest audit rows are removed or replaced** by somebody who controls the database, before their head is exported; or the exported heads are changed, because they are in a file next to Core. | Low | Medium | Export every 5 minutes; alerts when it is late or the file is incomplete. **Left:** the exposure of one export interval, and a place outside the control of the operator, which waits for OD-11 (section 14.1) | `head_mismatch`, `export_stale`, `head_store_incomplete`; nothing for rows that were never exported | Platform owner; operations lead |
| SR-32 | **A flaw in a customer process changes a balance.** `edge` and `api` share the role `bdrouter_app`, which can write a balance without a ledger entry, because every charge needs that right (section 9.1). Until migration `0018` it could also hide the change from reconciliation. | Low (needs foreign SQL in one of these processes, or their database password) | High | Parameterised SQL and the custody of the password. The role cannot post a credit. The worker has a role of its own (`bdrouter_worker`), so the check is out of reach. **Left:** the change itself is not prevented, and a wrong usage record misleads the spend alarm | R1 reports `wallet_balance_mismatch` at its next run; `TestTheEdgeCannotHideABalance` | Engineering lead |
| SR-33 | **A mark in the catalog is wrong.** Somebody says that a real model keeps its cap, reports its usage or takes `temperature` without having tested it, or enters too small a number for the tokens of an image. The hold is then no upper bound, or the customer does not get what was asked for. | Medium (CT-17 has never run) | Medium to High | A reason and an audit row; the mark falls when the model may do more; the first answer above the cap stops the model (section 6.3). **Left:** one person is enough, and Core cannot see whether a test ran | `usage_above_cap`; overage metric; spend-rate alarm | Platform owner; engineering lead |

---

## 18. Financial risks

Financial risks (double spend, double settlement, lost or unbilled requests, estimator shortfall, wrong
prices or exchange rates, payment fraud, rounding drift) are owned by
[BILLING_DESIGN.md](./BILLING_DESIGN.md), which carries the full register with a preventive control and a
detection method for each. In brief: every billable request reserves its worst-case cost with a single
conditional update in PostgreSQL before it is dispatched; every close is one compare-and-set on the
reservation row, so a request is captured at most once; the ledger is double-entry and append-only; and
reconciliation jobs R1 to R6 detect what the constraints cannot prevent.

The security controls in this document carry several of those financial controls:

| Financial risk | Security control that supports it | Section |
|---|---|---|
| Insider adjustment or unapproved credit | Maker-checker, fixed roles, audit hash chain, invariant I9 | 5.5, 14.1 |
| Wrong price or FX rate | Approval for price and FX changes, with a guard rail for one person alone; fail closed when no valid version exists or the rate is too old | 5.5 |
| Output cap not honoured | Single cap field, compatibility plugin off, `cap_verified`; the first answer above the cap stops the model | 6.3, 7.7 |
| Runaway cost at a provider | Spend-rate alarm; it stops nothing | 6.8 |
| Unbilled dispatch (traffic that bypassed Core) | Gateway isolation; R3b | 7, 8 |
| Forged or replayed payment callback; manual top-up fraud | Server-side verification, de-duplication, unique reference, staff verification of claims | 13.3 |
| Evidence loss or tampering | Admin credential custody; dropped-log counter; `evidence_incomplete` marking | 7.3, 14.3 |
| Balance driven negative | Upper-bound hold; block on non-positive balance; no free credit | 6.8 |
| History rewritten | Role separation, append-only grants, triggers, exported chain head | 9.1, 9.2, 14.1 |

---

## 19. Security work per roadmap phase

The phases and their order are defined in [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md). This checklist
lists the security work that belongs to each. Phase 0 delivers this document only.

**Phase 1 — Foundation, verification and a walking skeleton**

*Phase 1 is built, not closed.* A ticked line exists in the repository; the owner has not reviewed it yet.

- [ ] `.gitignore`, root vulnerability-policy file, `CODEOWNERS`, branch protection (the files exist; branch
      protection and private vulnerability reporting need the owner, section 15.2)
- [ ] Secret scanning in CI and as a pre-commit hook; push protection enabled (the scan and the hook exist;
      push protection needs the owner)
- [x] CI: actions pinned by commit SHA; read-only default token; no secrets for fork pull requests
- [x] `.env.example` with `dev-only-` placeholders only (one value starts with `sk-bf-dev-only-`, section 10.4)
- [ ] Bifrost image pulled, digest recorded and mirrored; signing status checked and recorded (image
      scanning starts with the Phase 2 staging milestone). All done except the mirror, whose proposed location
      awaits the owner's confirmation
- [x] Gateway configuration template implementing the hardening profile; configuration lint in CI
      (limits in section 7.2)
- [x] Pinned datasheet copies in `deploy/bifrost/` (the vendor's sample, section 7.6)
- [x] Development Compose with the four network segments; Bifrost port not published
- [x] Database provisioning with separate roles, no cross grants, default connect right revoked (four roles in Phase 1;
      `bdrouter_staff` since P3-16)
- [ ] Security-relevant contract tests: CT-01, CT-02, CT-03, CT-11, CT-14, CT-20 to CT-25, CT-28 (all have run;
      CT-14, CT-20, CT-21 and CT-22 failed, and the owner has not approved the proposed consequences, section 7.13)
- [x] Walking skeleton builds the upstream request from scratch and re-encodes the response (non-streaming chat)
- [x] `ci.yml` has run on GitHub and is green (for the pull request, and on `main` for the state after Phase 3)
- [x] Phase 1 report records every contract-test result that changes a control in this document
      ([PHASE1_REPORT.md](./PHASE1_REPORT.md) sections 2 and 3; the owner's review is open)

**Phase 2 — Money core hardening** (first staging deployment needs OD-11)

- [x] Append-only grants and triggers on ledger tables; the running roles own nothing (built in Phase 1, together
      with the column-level rights on `wallets`)
- [x] Reservation compare-and-set and the interleaving property test (`apps/core/internal/settlement`)
- [x] Streaming relay with a strict event parser, Core-authored error events and write deadlines (section 6.6)
- [x] Timeout hierarchy configured and tested against the gateway with the mock provider (section 6.7)
- [x] Drain-on-disconnect behaviour tested (OD-02 is a working default, awaiting the owner)
- [x] Core refuses development secrets outside development (section 10.4)
- [x] Development network layout in which `db-net` gives no route to Bifrost (section 8.1)
- [x] Only the worker needs the gateway's admin credential, and `edge` refuses it (section 7.3)
- [x] Telemetry plugin of the gateway off in the template (working default, awaiting the owner; section 7.12)
- [ ] **Before the staging deployment:** a deployment script that checks the secrets of PostgreSQL and the gateway for
      development values (section 10.4), and the same network separation in the deployment (section 8.1)
- [ ] **Before the staging deployment:** restart policy for the gateway with an alert, stop timeouts that let requests
      finish, a poll of `/readyz`, and a monitoring source for the gateway (sections 7.12 and 14.4). The development
      Compose file has the restart policy and the stop timeouts
- [ ] Staging: TLS at the proxy, trusted-proxy list, admin listener not publicly routed, per-process
      secrets, encrypted link or same-host rule for Core and Bifrost, encrypted backups; container image
      scanning and a software bill of materials from this milestone

**Phase 3 — Identity and access**

*Phase 3 is built, not closed.* A ticked line exists in the repository with tests; the owner has not reviewed it, and
all numbers are working defaults.

- [x] argon2id, session handling, cookies, CSRF token and origin check (section 4.1)
- [x] Optional TOTP, recovery codes, replay protection
- [ ] Written recovery procedure for customers who lost the second factor, and the function for it (section 4.1)
- [x] Throttling and enumeration-resistance tests
- [ ] Check against known-breached passwords (section 4.1)
- [x] API keys: format, checksum, pepper, sealed cache with maximum age, revocation latency test (section 4.3)
- [x] Rate, token and concurrency limits; lease expiry; Valkey ACL users (sections 6.7 and 9.3)
- [ ] A bound on the memory of slow streams for the whole process (section 6.7); only the number per organization is
      bounded
- [x] Staff: command-line bootstrap, mandatory TOTP, role matrix tests, separate listener and cookie (section 4.2)
- [x] `approval_requests` with the decider constraint; single-operator cap (section 5.5)
- [x] Daily review list as a filter of the approvals. Since Phase 4 the staff console has a page for it that also shows
  changes of settings
- [x] Audit log hash chain, head export to a development location, verification job; `security_events` (section 14)
- [ ] External place for the head (OD-11), and a way to go on after a break of the chain
- [x] Approval rules in the database: decided requests are frozen, and one approval covers one posting of a type
- [ ] Comparison of amount and organization with the posting (open question 23 of section 20.2; Phase 5)
- [x] Tenant-isolation negative tests for every management endpoint
- [x] Idempotency scoping and the secret-response rule
- [x] Protection of logs and audit rows against secrets: two lists of names. The logger withholds the value (section
      14.4), and the audit log refuses the row (section 9.4)
- [x] A database role of its own for the staff processes (P3-16, migration `0017`, section 9.1)
- [ ] **Before a console is reachable by others:** content security policy and the other browser headers (OD-11)
- [ ] **Before a real mail provider:** TLS and a login in the mail client (OD-12)

**Phase 4 — Catalog and pricing**

*Phase 4 is built, not closed.* A ticked line exists in the repository with tests; the owner has not reviewed it, and all
numbers are working defaults. What concerns the gateway was tested with the mock provider only.

- [x] A database role of its own for the worker (section 9.1, SR-32)
- [x] `init.sql` removes settings that a role stored on itself, and each role has a connection limit (section 9.1)
- [x] Rights of all roles stated for each new table and function, and the list of `TestPrivileges` extended
- [x] Route activation gate in the database: probe, verified usage, verified cap, a price that was approved for the route
- [x] Price and FX changes through approval with guard rails (a guard-rail breach is never approvable in
      single-operator mode); fail closed without a valid version or with a rate that is too old
- [x] Raising the guard-rail percentage or the daily cap needs two people (open question 19 of section 20.2, a working
      default)
- [x] Changes that one person made to a setting shown on the page of the daily review, from the audit log (section 5.5)
- [x] Drift check, including what a restart does not repair (section 7.4), and drain mode, restricted to the
      `owner` role
- [x] Spend-rate alarm (section 6.8). It only alerts
- [x] Every form of a chat request closed until a contract test opens it (section 6.2)
- [ ] Rehearsed change of the profile credential (section 10.5)
- [ ] **Before the first built-in provider is declared:** the path-filtering proxy, and egress limited to the provider
      hosts (sections 7.8 and 8.2)
- [x] Public catalog API exposes list prices only, never provider cost or internal routing (`TestPublicCatalog`). It
  has no limit per address of its own; it answers from memory

**Phase 5 — Top-ups, console, analytics** (private beta possible here)

- [ ] Manual top-up: unique reference, claim rate limits, staff review of claims (one finance decision
      recorded on the intent with `reviewed_by_staff_id` and in the audit log; daily review list), approval
      kind `manual_topup` for staff-entered top-ups, rejection reasons
- [ ] Staff-run account-deletion procedure (section 12.6) written and rehearsed before any private beta; no
      self-service email change or account deletion in v1
- [ ] Console: content security policy, security headers, no secrets in browser storage, dependency review
- [ ] Before any real customer: real-provider smoke test per model in a protected environment; privacy policy,
      terms and acceptable-use policy reviewed (OD-14), including the fragments of section 12.1; retention schedule
      decided; sub-processor disclosure; alerting for the "page" rows of section 14.3; abuse-response contacts

**Phase 6 — Reconciliation and admin console**

- [ ] Gateway-evidence reconciliation including rows with no matching Core request and no platform marker
      (R3b) wired to paging
- [ ] Refunds and goodwill credits only through approvals; credit-creation daily report
- [ ] Audit log and security events viewable by the permitted roles only

**Phase 7 — Payment gateway** (blocked on OD-04)

- [ ] Threat-model review of the selected gateway's callback, signature and dispute mechanisms
- [ ] Server-side verification, de-duplication, `needs_review`, body and rate limits on the webhook route
- [ ] Gateway credentials only in the processes that need them; egress allow-list updated
- [ ] Payment reconciliation (R5)

**Phase 8 — BYOK** (if the owner decides to offer it, OD-08)

- [ ] Second gateway instance with its own database, zero platform keys, separate credentials
- [ ] Envelope encryption with tenant-bound additional authenticated data; key custody decision
- [ ] `sk-bf-` rejection at registration and dispatch; served-key verification; contract test CT-16
- [ ] Rate-limited key validation; Core-authored errors; no key material in logs

**Phase 9 — Hardening and launch readiness**

- [ ] Load test including limiter behaviour and log-drop behaviour (CT-15)
- [ ] Independent security review or penetration test of the three API surfaces
- [ ] Provider invoice reconciliation (R4), the independent check behind SR-10
- [ ] Backup and restore drill, including proof of key separation and a rebuild of database `bifrost`
- [ ] Runbooks and an incident exercise
- [ ] Production deployment plan reviewed against sections 8 and 10
- [ ] API key pattern registered with secret-scanning programmes
- [ ] Risk register re-assessed

---

## 20. Open questions and owner decisions

### 20.1 Owner decisions relevant to security

The complete list of owner decisions is in [PRD.md](./PRD.md). The table shows why each one matters here and what
this document recommends. None is resolved by this document; **the owner decides**. Phase 1 added proposals that
await the owner; they have the ids P1-01 to P1-09 in [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md) section
12.3. The working defaults of Phase 3 have the ids P3-01 to P3-17 in
[PHASE3_REPORT.md](./PHASE3_REPORT.md) section 7; those of Phase 4 are in [PHASE4_REPORT.md](./PHASE4_REPORT.md).

| Id | Decision | Why it matters for security | Recommendation |
|---|---|---|---|
| OD-02 | Disconnect policy: drain or cancel per model | Cancel re-opens a way to consume output without paying for it unless the provider's cancel billing is verified | Drain by default; cancel only as a verified per-model opt-in |
| OD-03 | Charging policy | Rows that charge nothing after a dispatch are potential abuse paths | Confirm each row with the abuse patterns of section 6.8 in mind |
| OD-04 | Payment gateway(s) | Determines webhook security, credential custody and fraud handling; nothing about any gateway is assumed | Start with manual top-up; threat-model the gateway once selected |
| OD-05 | Tax treatment and invoicing | Drives how long financial records and related personal data must be kept | Take accounting and legal advice |
| OD-06 | Refund policy, promotional credit, credit expiry | Free credit invites account farming; refunds are a cash-out path | No automatic free credit in v1; refunds only through approval; a goodwill credit or credit-direction adjustment is non-refundable unless its approval payload explicitly marks it refundable |
| OD-07 | Launch providers and models | Defines the gateway's egress allow-list, the sub-processor list and which contract tests apply | Start with few providers; each needs the real-provider smoke test |
| OD-08 | Whether to offer BYOK | Adds the most sensitive customer secret to the platform | Only with the separate-instance design of ADR-23 |
| OD-10 | Repository licence; whether the code stays public | A public repository needs every rule in section 15 from the first commit | Decide before or during Phase 1, because the repository is already public and code published without a licence is "all rights reserved" by default. It does not block Phase 1 work; the `LICENSE` file is added as soon as the owner decides. The rules of section 15 apply from the first commit either way |
| OD-11 | Hosting target, region, deployment model | Determines network controls, TLS, secret store, backup storage, link encryption, DDoS protection, data residency | Choose before the first staging deployment. Since Phase 3 the browser headers of the consoles and the place of the exported audit head wait for it too |
| OD-12 | Email provider and sender domain | Account recovery and the vulnerability-reporting contact depend on it | Build against the mail port with the development adapter and choose a provider before real customers sign up. The mail client needs TLS and a login first; until a mailbox exists, use the code host's private vulnerability reporting |
| OD-13 | Provider procurement and terms on resale | An acceptable-use breach by one tenant can suspend the platform's account | Review each provider's terms before listing its models |
| OD-14 | Data-retention periods, privacy policy, identity-verification requirements | Section 12.3 contains proposals only. The clean-up job already works with them. The audit log keeps IP addresses for good, and the device cookie is a lasting identifier | Confirm with legal advice before any real customer |
| OD-15 | Target scale | Sizes rate limits, connection limits and the load test | Provide before Phase 9 |
| OD-17 | Staffing for maker-checker | Single-operator mode weakens the main insider control. The cap of 0 and the waiting time of one week are working defaults | End single-operator mode as soon as a second staff member exists. Give each person one account |

### 20.2 Open design questions raised by this document

These are not owner decisions; they are points the design leaves open and that the named phase must close.
A row marked "Settled" records a point that has since been decided and names the section that states it.

| # | Question | Proposal | Close in |
|---|---|---|---|
| 1 | Built with working defaults that await the owner: customer sessions idle 14 days, absolute 30 days; staff sessions idle 30 minutes, absolute 12 hours. The number of sessions of one user has no limit. | Confirm the values, and decide a limit for the number | Owner's review of Phase 3 |
| 2 | Settled: `last_used_step` remembers the last accepted time step, for customers and staff. | — | Section 4.1 |
| 3 | Settled: one key per surface, and the version of the key is in the ciphertext. | — | Sections 10.5 and 11 |
| 4 | Recovery when a **customer** has lost both authenticator and recovery codes. Neither a procedure nor a function exists. | Written support procedure with identity checks, audited; and a function for `owner` or the command line | Before TOTP is offered to real customers |
| 5 | Settled: a staff password or second factor is reset on the operator command line only, audited; no public email flow and no reset in the Admin API. Working default, awaiting the owner. | An alert for these commands is missing | Section 4.2 |
| 6 | Settled: the function `delete_expired_security_events()` belongs to the owner role, deletes only rows past their period, and is the only way for a running role. | — | Sections 9.1 and 12.3 |
| 7 | Personal data inside hash-chained audit rows cannot be redacted later. The set of fields is built as section 12.3 says; it includes IP address and user agent. | Confirm the set together with the retention of the log (OD-14) | Before the first real customer |
| 8 | Staff reads of customer data are audited (section 5.6). Open: lists of wallets and requests that no filter ties to an organization leave no row. | Record these lists too, or limit them | Owner's review of Phase 3 |
| 9 | Per-request records hold no client address, which limits stolen-key investigations. Phase 3 did not change this. | Consider a truncated address with short retention, subject to OD-14 | With OD-14 |
| 10 | Abuse handling without content: whether to add optional pre-dispatch moderation, or separate provider keys per risk tier. | Evaluate once providers are chosen; any content-based control must be reconciled with ADR-25 | Phase 5 |
| 11 | The production location of the exported audit chain head (the export and its verification job exist from Phase 3, with a development location). | Write-once storage or an owner-controlled mailbox | With OD-11 |
| 12 | Secret store, reverse proxy, staff access mechanism, monitoring and paging tools. | Choose with the hosting target | With OD-11 |
| 13 | Settled: the encoding of section 4.3, chosen in Phase 1 and kept in Phase 3. | — | Section 4.3 |
| 14 | Settled as a working default, awaiting the owner: a rotated API key has no overlap (API-Q9). | — | Section 4.3 |
| 15 | Phishing-resistant second factor for staff. | Add WebAuthn after v1 | Later |
| 16 | Splitting the BYOK key-encryption key so the management API can encrypt but not decrypt. | Evaluate asymmetric wrapping or a key-management service | Phase 8 |
| 17 | Container hardening of the gateway image under each restriction. | Try in Phase 1 and record what works. The file-system, capability and privilege restrictions work (section 7.11); resource limits are untested | Phase 2, before the staging deployment |
| 18 | Settled: the review of a customer's top-up claim is one staff decision with no approval request, recorded on the payment intent (`reviewed_by_staff_id`, `reviewed_at`, `verified_amount_micros`, `verified_at`, `rejected_reason`) and in the audit log and shown in the daily review list; I9 does not cover it, I6 does. | — | Section 5.5 |
| 19 | Who may change the settings that guard money. Built as a working default, awaiting the owner: raising the guard-rail percentage or `single_operator_daily_cap_micros` needs two people (kind `setting_change`); lowering them, and every change of `fx_max_age` and of the level of the spend alarm, needs one. Every change is audited and raises an alert (section 5.5). | Confirm the rule. Open: whether raising `fx_max_age` and the level of the spend alarm needs two people too, and whether the database should enforce the rule | Owner's review of Phase 4 (OD-17) |
| 20 | Bifrost must not share the database network of `core-api` and `core-admin`, which could otherwise reach its port (section 8.1). | Built in the development layout: a separate network `gw-db-net`. The hosting target needs the same or an equivalent restriction | The first staging deployment (Phase 2) |
| 21 | How a process learns that it does not run in development, so that it can refuse `dev-only-` secrets (section 10.4). | Built in Core: `BDROUTER_ENVIRONMENT`, treated as non-development when it is missing. Open: the check of the PostgreSQL and gateway secrets by a deployment script | The first staging deployment (Phase 2) |
| 22 | Who proposes dependency updates, and which cool-down applies to Go modules, actions and images (section 15.4). | Automated update pull requests with one cool-down for all ecosystems | Not assigned to a phase; proposed for Phase 2 |
| 23 | The database accepts some money-related changes that only Core's code would prevent (section 9.2): posting without comparing the amount and organization of the approval, and some postings without an approval. Closed in Phase 3: changing a decided approval, using it twice for one type of posting, and changing the organization of a key. | The comparison in the posting trigger | Before the first staff function that posts (Phase 5), in [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md) |
| 24 | Bifrost's route for asynchronous chat cannot be closed by configuration, as far as known, and it stores answers (section 7.2). | Covered by the list of allowed routes of the path-filtering proxy | With the proxy (P1-03) |
| 25 | An organization can have 20 streams at the same time, each of which can take about 8 MiB of Core's memory when nobody reads it (section 6.7). Many organizations together have no common limit. | A limit on the waiting bytes of the whole process; measure before choosing numbers | Before real customers have keys |
| 26 | What monitors the gateway, whose own metrics went away with the telemetry plugin (section 14.4). | Restarts, memory and readiness from the container runtime, and Core's own counters for its calls | With the monitoring tools, before the first staging deployment (OD-11) |
| 27 | Settled: `bdrouter_staff` is the role of `core-admin` and the `bdrouter staff` commands (P3-16), `bdrouter_worker` that of `core-worker` (Phase 4). Open: `bdrouter_app` can still write a balance without a ledger entry (sections 9.1 and 17, SR-32). | Move the change of a balance into a function that also posts the entry, or accept that reconciliation finds it | Before real money is in the system |
| 28 | What an operator does to go on after a break of the audit chain, or after a restore to an earlier point (section 14.1). | A documented new beginning: an audited mark with the old head, the reason and the person | Before the first deployment with real data |
| 29 | Accounts whose address was never verified stay in the database for good (section 12.3). | Delete them after a period | With OD-14 |
| 30 | Somebody at a shared address who sends wrong attempts without end makes new logins from there wait up to 15 minutes. The staff login has no device cookie. | Let attempts with a valid device cookie skip the count of the network; add the cookie for staff before the listener is reachable by others | Owner's review of Phase 3 |
| 31 | At the end of a pepper rotation nothing lists, ends or announces the API keys that are left (section 4.3). The same is true for recovery codes after a change of a session key (section 10.5). | An operator command for both; a hash key for recovery codes that does not depend on the session key | Before the first rotation with real customers |
| 32 | Settled: `withdraw_output_cap()` takes a model out of service and writes the audit row itself. It took the place of `disable_model_route()`. | — | Sections 6.3 and 14.1 |
| 33 | Whether one person may say that the cap and the usage of a provider model are verified (section 5.4, SR-33). | One person with a reason, as built; two people once real providers are used | Before the first real model |
| 34 | The spend-rate alarm stops nothing (section 6.8). | Keep it so until real traffic has shown how often it is wrong, then decide about an automatic stop | After the first real traffic |
| 35 | Whether the forms that CT-29 found changed stay closed for every model (section 6.2). | The four words of `reasoning_effort`: yes, until a real model needs one. The forced tool choice: open it as the disposition proposes, with a check of the name by hand | Owner's review of Phase 4 |
| 36 | The public catalog has no limit per address (section 19). It answers from memory and reads the database at most once at a time. | A limit at the reverse proxy | With OD-11 |

### 20.3 Assumptions

None of the following exists today, and nothing in this document depends on it existing: a domain, a
server, a hosting account, a payment gateway or merchant account, AI provider accounts, an email provider,
a public HTTPS origin, a licence. All statements about Bifrost come from reading its source code at the stated
versions; only the notes marked "Observed" come from running it. No statement in this document is
legal advice.
