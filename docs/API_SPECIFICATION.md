# BDRouter — API Specification

| Field | Value |
|---|---|
| Status | Draft for owner review |
| Phase | 0 (architecture planning); updated in Phases 1, 2, 3 and 4 |
| Date | 2026-12-20; notes of Phases 1, 2 and 3 added 2026-12-24; the database role of staff (P3-16) and notes of Phase 4 added 2026-12-25 |
| Related | [PRD](./PRD.md) · [ARCHITECTURE](./ARCHITECTURE.md) · [DATABASE_SCHEMA](./DATABASE_SCHEMA.md) · [BILLING_DESIGN](./BILLING_DESIGN.md) · [SECURITY](./SECURITY.md) · [DEVELOPMENT_ROADMAP](./DEVELOPMENT_ROADMAP.md) |

## Purpose and scope

This document specifies, at design level, every HTTP interface that BDRouter will expose: the
OpenAI-compatible **Inference API** used by customer applications, the **Management API** used by the customer
console, the **Admin API** used by staff, the inbound payment webhooks (a later phase) and the internal
operational endpoints. It is the home of all endpoint contracts: paths, parameters, response shapes, error
formats, headers, idempotency rules and compatibility notes.

It is a design, not an implementation. The machine-readable OpenAPI 3.1 files are the source of truth (section 8).
They fix shared conventions and error formats, and each endpoint is added to them together with its handler.
Section 1.5 says which endpoints exist. Paragraphs marked **Phase 1**, **Phase 2**, **Phase 3** or **Phase 4** say
what the code does today; the choices they describe await the owner's review. Every number chosen in Phases 3 and 4
is a working default, awaiting the owner. Nothing is deployed. The gateway has only been tried against a mock
provider, never against a real one (CT-17 is open). No production domain, server, hosting environment, email provider
or payment gateway exists, so every base URL is a placeholder such as `{INFERENCE_BASE_URL}`. All JSON examples are
minimal and illustrative; every price, exchange rate and volume in an example is ILLUSTRATIVE and is not a real
BDRouter price or rate.

Topics owned by other documents are summarised here in two or three sentences and linked: the request lifecycle
and the decisions behind it ([ARCHITECTURE.md](./ARCHITECTURE.md)), tables and columns
([DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md)), holds, charging and ledger postings
([BILLING_DESIGN.md](./BILLING_DESIGN.md)), authentication hardening and threat controls
([SECURITY.md](./SECURITY.md)), phase ordering ([DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md)) and the full
list of owner decisions ([PRD.md](./PRD.md)).

### How to read the identifiers

| Identifier | Meaning | Home document |
|---|---|---|
| ADR-xx | A numbered architecture decision, for example ADR-17 (the reservation row is the single settlement gate). | ARCHITECTURE.md |
| BF-xx | A numbered fact about Bifrost, the open-source AI gateway BDRouter runs privately, established by reading its source code. | ARCHITECTURE.md |
| CT-xx | A numbered contract test that must pass against the pinned Bifrost image before implementation relies on a BF fact. | ARCHITECTURE.md |
| OD-xx | A numbered decision that only the owner can take. This document never resolves one by assumption. | PRD.md |
| I1 to I9 | Data invariants checked by constraint or by reconciliation. | DATABASE_SCHEMA.md |
| R1 to R6 | Reconciliation jobs. | BILLING_DESIGN.md |
| API-Qn | An open question that is local to this document (section 9). | this document |

Every statement about what Bifrost does carries a verification label: **Verified (tag)** (read in the source of
release tag v2.9.2), **Verified (main; identifier present at tag)** (read on the main branch and the identifier
was found at the tag), **Verified (main)** (read on main only), **Docs-only**, **Unverified**,
**Enterprise-only** or **Not supported**. "Verified" always means "read in source", never "executed": nothing
was built or run in Phase 0. The contract tests are what turn a reading into a tested fact. They ran on
2026-12-24 against the image `maximhq/bifrost:v2.9.2`, digest
`sha256:1d0a243bf1d1c3e52c4673e0b8a0fca937774c3172e46023d1b5865cde76352e`, with a mock in place of a provider. A
fact keeps its label and gains a note with the test (CT-xx) that confirmed or contradicted it. A test with one
deviation counts as a fail; its disposition is a proposal to the owner unless the roadmap had fixed it in advance.

### Terms used throughout

| Term | Meaning |
|---|---|
| Core | BDRouter Core, the Go backend. One binary, `bdrouter`, with the subcommands `edge` (public inference ingress), `api` (customer Management API and payment webhooks), `admin` (staff Admin API on its own listener), `worker`, `migrate`, `staff` and `serve` (ADR-21). `serve` runs the first four in one process and starts only in development. |
| The gateway | Bifrost OSS, first pinned at release v2.9.2 (ADR-26). It is a private data plane that only Core can reach; it is never exposed to customers (ADR-02). |
| First release | The same as "v1" in the sibling documents: the scope of Phases 1 to 6, hardened in Phase 9 ([DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md)). The path segments `/v1`, `/api/v1` and `/admin/v1` are API versions and are a separate notion (section 8). |
| Later | Designed for, so that the shape is agreed, but not part of the first release. |
| Organization | The owner of everything billable: wallet, API keys and usage (ADR-28). The first release ships personal organizations only, one per user, created at sign-up. |
| Micros | Integer millionths of a currency unit. 1 BDT = 1,000,000 micros (ADR-10). |
| TOTP | Time-based one-time password, the code from an authenticator app used as a second factor. |
| CSRF | Cross-site request forgery; state-changing console requests carry a CSRF token header (section 4.1). |
| MFS | Mobile financial service, a mobile-money transfer. |
| KYC | Know your customer: identity verification of customers, if the owner decides it is required (OD-14). |

## Table of contents

1. [Overview](#1-overview)
2. [Common conventions](#2-common-conventions)
3. [Inference API](#3-inference-api)
4. [Management API](#4-management-api)
5. [Admin API](#5-admin-api)
6. [Inbound webhooks (payment gateway, Later)](#6-inbound-webhooks-payment-gateway-later)
7. [Internal endpoints](#7-internal-endpoints)
8. [API lifecycle](#8-api-lifecycle)
9. [Open questions and owner decisions](#9-open-questions-and-owner-decisions)

---

## 1. Overview

### 1.1 Three surfaces, three contracts

BDRouter exposes three API surfaces with deliberately different contracts (ADR-27). They are served by
different subcommands of the same binary and can be deployed and firewalled separately.

| Surface | Path prefix | Served by | Called by | Authentication | Error format | Base URL placeholder |
|---|---|---|---|---|---|---|
| Inference API | `/v1` | `bdrouter edge` | Customer applications and OpenAI-compatible SDKs | `Authorization: Bearer <BDRouter API key>` | OpenAI error object | `{INFERENCE_BASE_URL}` |
| Management API | `/api/v1` | `bdrouter api` | The customer console (`apps/web`) running in a browser; the public catalog endpoints are also called by anonymous visitors | Customer session cookie plus CSRF header; catalog endpoints need none | RFC 9457 `application/problem+json` | `{MANAGEMENT_API_BASE_URL}` |
| Admin API | `/admin/v1` | `bdrouter admin` | The staff console (`apps/admin`) | Staff session cookie plus mandatory TOTP, fixed roles | RFC 9457 `application/problem+json` | `{ADMIN_BASE_URL}` |

Two further groups of endpoints exist beside the three surfaces:

| Group | Path | Served by | Status |
|---|---|---|---|
| Inbound payment webhooks | `/webhooks/payments/{provider}` | `bdrouter api` | Later (section 6); no payment gateway is chosen (OD-04) |
| Internal operational endpoints | `/healthz`, `/readyz`, `/metrics` | every long-running process | First release; never publicly routed (section 7) |

### 1.2 Base URLs are configuration

All hostnames and origins are configuration (ADR-30). No domain is assumed anywhere.

| Configuration name | Placeholder used in this document | Meaning |
|---|---|---|
| `PUBLIC_INFERENCE_BASE_URL` | `{INFERENCE_BASE_URL}` | Origin of the Inference API. OpenAI SDKs are pointed at `{INFERENCE_BASE_URL}/v1`. |
| `MANAGEMENT_API_BASE_URL` | `{MANAGEMENT_API_BASE_URL}` | Origin of the Management API. |
| `CONSOLE_BASE_URL` | `{CONSOLE_BASE_URL}` | Origin of the customer console and public catalog pages. |
| `ADMIN_BASE_URL` | `{ADMIN_BASE_URL}` | Origin of the staff console and the Admin API. |

The recommended default (ADR-30) is: console and Management API on one origin, path-routed, with
`SameSite=Lax` cookies and no cross-origin resource sharing; staff console and Admin API on a separate listener
that the public reverse proxy does not route by default (reachable through a VPN or an IP allow-list); distinct
cookie names for customers and staff. The reverse proxy product and the hosting target are not chosen (OD-11).

**Phase 3** reads two of these names. `CONSOLE_BASE_URL` and `ADMIN_BASE_URL` are the origins from which a browser
may send a state-changing request to the Management API and to the Admin API (section 4.1). `CONSOLE_BASE_URL` is
also the start of the links in emails. Outside development both must begin with `https://`, or Core does not start.
In development the server of the staff console forwards `/admin/v1`, so that console and API share an origin there
too. No code reads `PUBLIC_INFERENCE_BASE_URL` yet. `MANAGEMENT_API_BASE_URL` is a setting of the customer console and
not of Core.

### 1.3 Who calls what

```mermaid
flowchart LR
  SDK["Customer application or OpenAI SDK"] -->|"Bearer API key"| EDGE["bdrouter edge - Inference API /v1"]
  WEB["Customer console apps/web"] -->|"session cookie and CSRF header"| API["bdrouter api - Management API /api/v1"]
  ANON["Anonymous visitor"] -->|"no authentication, catalog only"| API
  STAFF["Staff console apps/admin"] -->|"staff session and TOTP"| ADM["bdrouter admin - Admin API /admin/v1"]
  PAY["Payment gateway - Later, none chosen"] -.->|"webhook"| API
  EDGE -->|"private HTTP, Core-authored requests only"| GW["Bifrost OSS gateway - never public"]
  GW --> PROV["AI providers"]
```

Core is in the inference path and the gateway is never exposed publicly (ADR-02). Core builds every upstream
request from scratch and re-encodes every response, so no gateway header, body field, stream frame or error
text ever reaches a customer (ADR-04, ADR-13). The consequence for this specification is that the public
contract is entirely Core's: it can be OpenAI-compatible where that helps customers and stricter where money or
safety requires it.

### 1.4 Versioning in one paragraph

Each surface carries its major version in the path (`/v1`, `/api/v1`, `/admin/v1`). Additive changes do not
change the version; breaking changes need a new major version. The rules are in section 8.

### 1.5 Scope of the first release at a glance

| Surface | First release | Later | Not offered |
|---|---|---|---|
| Inference API | `POST /v1/chat/completions` (streaming and non-streaming), `POST /v1/embeddings`, `GET /v1/models`, `GET /v1/models/{model...}` | `/v1/responses`, `/v1/completions`, images, audio, an Anthropic-compatible `/v1/messages`, inference `Idempotency-Key` | files, batches, stored responses, realtime, asynchronous jobs, passthrough to provider-native routes |
| Management API | auth, profile, personal organizations, notification settings, API keys, wallet and transactions, manual top-up claims, usage, request history, public catalog | organization creation, members, invitations, bring-your-own-key (BYOK) credentials and provider settings, self-service email change and account deletion | — |
| Admin API | staff auth, staff users, catalog (providers, provider models, models, routes and probe), prices, FX rates, organizations, users, wallets, approvals, payments and manual top-up review, refunds, request and usage search, reconciliation, audit log, system settings and drain mode, gateway health | BYOK administration, payment gateway operations | customer impersonation (ADR-31) |

**What is built after Phase 4.** Every other endpoint of this document is a design.

| Surface | Endpoints that exist | Specified here, not built |
|---|---|---|
| Inference API | `POST /v1/chat/completions`: text and, as far as the model can, tools, images, structured output and reasoning effort (section 3.3); `GET /v1/models` and `GET /v1/models/{model...}` (section 3.8) | Embeddings (section 3.8.1) |
| Management API | Sections 4.4 (auth), 4.5 (profile, organizations, notification settings), 4.6 (API keys) and 4.10 (public catalog) | Wallet, top-ups, usage and requests (sections 4.7 to 4.9) |
| Admin API | Sections 5.4 (auth), 5.5 (staff), 5.6 to 5.10 (catalog, routes with probes, prices and rates), 5.11 (organizations), 5.12 (users), 5.13 (wallets, read only), 5.14 (approvals; four kinds can be requested), 5.16 (requests, without `GET /usage`), 5.18 (audit log), 5.19 (system settings) and 5.20 (gateway health) | Payments, refunds and reconciliation (sections 5.15 and 5.17), `GET /usage` |

The staff console (`apps/admin`) has screens for the endpoints of the Admin API. The customer console (`apps/web`) has
none yet, so the Management API is used by tests only.

---

## 2. Common conventions

These conventions apply to all three surfaces unless a section says otherwise.

### 2.1 Transport and media types

- Clients reach BDRouter over HTTPS, terminated by a reverse proxy in front of Core. The proxy product is not
  chosen.
- Request and response bodies are JSON encoded as UTF-8 (`content-type: application/json`). Streaming inference
  responses use `text/event-stream`. Management and Admin errors use `application/problem+json`.
- Header names are case-insensitive and are written in lower case in this document.
- Field names are `snake_case`. Enumerated values are lower-case strings and are the same values that the
  database stores (see [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md)).
- Request bodies are validated against a positive allow-list. On the Inference API an unknown field is rejected
  with 400 `unsupported_parameter` (ADR-13). On the Management and Admin APIs an unknown field, a value of the wrong
  type and a wrong query parameter are answered with 422 `validation_failed`; a body that is not a JSON object is
  answered with 400 `malformed_request`. BDRouter never ignores a request field silently, except the three documented
  fields in section 3.3.
- A body of the Management or Admin API may have at most 64 KiB (413 `request_too_large`). The limit of the Inference
  API is in section 3.11.

### 2.2 Identifiers

| Identifier | Format | Where it appears |
|---|---|---|
| Resource id | UUID version 7 generated by Core, canonical lower-case string. UUIDv7 values sort by creation time. In a path of the Management or Admin API a value that is no UUID is answered like an unknown id, with 404. | `id` fields and path parameters such as `{org_id}` and `{key_id}` |
| `request_id` | UUIDv7 assigned by Core to every HTTP request at ingress. For inference requests it is also the primary key of the stored request record. | Response header `x-request-id`; `GET /orgs/{org_id}/requests/{id}` |
| `attempt_id` | UUIDv7 generated by Core for each upstream call and sent to the gateway (ADR-12). The first release makes exactly one upstream call per customer request. | Admin request detail only; never shown to customers |
| Model slug | The public model identifier, a string that contains a slash, in the style `openai/gpt-4o` (illustrative; launch models are OD-07). | `model` field of inference requests; `id` in `GET /v1/models`; `{slug...}` path parameters |
| `key_prefix` | A 12-character public lookup identifier of an API key. It is not secret and may be logged and displayed. | API key objects; inside the key string (section 3.1) |
| `merchant_reference` | Unique reference generated by Core for each payment intent. | Top-up objects |

A client-supplied `x-request-id` header is not used: Core always assigns its own `request_id`, and
customer-supplied ids never reach the gateway (ADR-12). The reason is BF-44 (the gateway uses a caller-supplied
`x-request-id` as the primary key of its log row and silently drops duplicates; Verified (tag)), which would let
one customer corrupt the evidence trail of another.

Because model slugs contain a slash, the two endpoints that take a slug in the path use catch-all routing:
`GET /v1/models/{model...}` and `GET /catalog/models/{slug...}` match the remainder of the path including
slashes. The percent-encoded form (`%2F`) is also accepted. The reverse proxy must therefore pass encoded
slashes through unchanged; this is a deployment requirement to verify once a proxy is chosen.

### 2.3 Timestamps

- Management and Admin APIs: RFC 3339 strings in UTC with a `Z` suffix, for example
  `"2026-12-20T09:30:00Z"`.
- Inference API: the OpenAI-compatible field `created` is an integer count of Unix seconds.
- Time-range filters use `from` (inclusive) and `to` (exclusive).
- The PostgreSQL clock is the authority for every expiry and effective-date decision (ADR-19); clients must not
  assume their own clock matches.

### 2.4 Money, prices and rates

BDRouter never uses binary floating point for money (ADR-10). JSON follows the same rule.

| Kind of value | JSON representation | Example (ILLUSTRATIVE) |
|---|---|---|
| Wallet and ledger amounts | An integer field ending in `_micros` plus a sibling `currency` field holding a three-letter currency code. 1 currency unit = 1,000,000 micros. | `"balance_micros": 250000000, "currency": "BDT"` means 250 BDT |
| Model prices and provider costs | A decimal string in USD per 1,000,000 tokens, field names ending in `_usd_per_mtok`; per-request fees in `per_request_usd`. | `"input_usd_per_mtok": "2.5"` |
| Exchange rates | A decimal string, quote currency per one unit of base currency. | `"mid_rate": "125"` (BDT per USD) |
| Token counts | Integers. | `"input_tokens": 1000` |

Rules:

- Amounts are integers, never decimals and never strings. A balance can be negative (a settlement overage, a
  late capture or a chargeback can make it so), so amounts are signed.
- A decimal string has at most 10 digits before and at most 10 after the point. More digits in a request are refused
  with 422 `validation_failed` and never rounded. Answers leave out trailing zeros.
- Values stay far inside the range that JSON parsers handle exactly (2^53 micros is about 9 billion currency
  units).
- The wallet currency is recommended to be BDT, and the schema is currency-agnostic (ADR-11); the choice is an
  owner decision (OD-01). Clients must always read the `currency` field and must not assume BDT.
- Customer charges are computed once per request and rounded up to the next micro
  ([BILLING_DESIGN.md](./BILLING_DESIGN.md)). The API only reports the result; it never asks a client to
  compute money.

### 2.5 Request ids

Every response on every surface carries `x-request-id`. Customers quote it to support; staff search by it in the
Admin API. On the Management and Admin APIs the same value is repeated in the `request_id` member of error
bodies.

### 2.6 Pagination

List endpoints on the Management and Admin APIs use cursor pagination.

| Element | Rule |
|---|---|
| Request | `?limit=<n>&cursor=<opaque>`; both optional |
| Response | `{"data": [...], "next_cursor": "<opaque>" }`; `next_cursor` is `null` on the last page |
| Order | Newest first unless an endpoint states otherwise; the order is stable because ids are UUIDv7 |
| Cursor | Opaque to clients; valid only with the same filters; clients must not construct or parse it |
| Page size | Default 50, maximum 200 (the `limit` parameter in `management.yaml` and `admin.yaml`) |
| Wrong `limit` or `cursor` | 422 `validation_failed` |
| Totals | No total count is returned |

The Inference API does not paginate: `GET /v1/models` returns the complete list. `GET /catalog/providers` and
`GET /admin/v1/system-settings` take no `limit` and no `cursor`; they answer with one page, whose `next_cursor` is
always `null`.

### 2.7 Idempotency

Different operations are made safe against repetition by different keys. The complete map is owned by
[BILLING_DESIGN.md](./BILLING_DESIGN.md); the part that is visible in the API is below.

| Operation | What makes it idempotent | Visible to clients as |
|---|---|---|
| Management and Admin requests that create something (table below) | The `Idempotency-Key` request header, recorded in the `idempotency_keys` table together with a keyed hash of the request body | Header on the request; replay behaviour below |
| Inference settlement | `request_id` (reservation compare-and-set, `usage_records` primary key and ledger key `usage:<request_id>`; ADR-17) | Nothing; a request is charged at most once |
| Top-up credit | Payment intent id plus the unique transaction reference (ledger key `topup:<intent_id>`) | A second claim with the same transaction reference is refused while an earlier claim that is not rejected, cancelled or expired holds it |
| Approval decisions | The approval id | A second decision on a decided approval is refused with 409 `approval_not_pending` |
| Inbound webhooks (Later) | `(provider, dedupe_key)` | Nothing; duplicates are acknowledged and ignored |

**`Idempotency-Key` rules (Management and Admin APIs).**

1. The key is an opaque client-generated string of 1 to 255 visible ASCII characters (a UUID is recommended). The
   header is optional: without it the request simply runs. The key is scoped to the principal, the organization, the
   method and the path with its ids, so the same key on a different path is a different key. Requests without a
   session (`POST /auth/register`) share one principal, so a key that somebody else used with another body is refused.
2. First use: the request is processed; the record moves from `in_progress` to `completed` in the transaction of the
   effect. A request that is refused gives the key free again, so a corrected request can use it.
3. Repeat with the same key and the same request body, after completion: the original outcome is returned
   without repeating the side effect. For endpoints on the explicit non-secret allow-list the stored response
   status and body are replayed.
4. **Secret-bearing endpoints never store their response.** An endpoint whose response contains a secret (API key
   creation and rotation, TOTP enrolment, recovery-code generation, creation of a staff user with its first
   password, and later BYOK credential creation) stores only the type and id of the resource it created. A replay
   returns 409 `idempotency_replay` with `resource_type`, `resource_id` and without the secret. A client that lost
   the secret revokes the resource and creates a new one. This keeps plaintext keys and TOTP seeds out of the
   database.
5. Repeat with the same key and a different request body: 409 `idempotency_key_reused`, whatever became of the first
   request. Repeat with the same body while the first request is still in progress: 409 `idempotency_in_progress`.
   Nothing is executed in either case. A claim whose process died is taken over by a repetition after one minute.
6. A key is remembered for 24 hours (a constant of the code; working default). After that it may be reused.
7. Which endpoints replay a stored body is declared per operation in the OpenAPI files
   (`x-bdrouter-idempotency`: `stored-response` or `resource-only`). The allow-list contains only responses that hold
   no secret.
8. `GET`, `PATCH`, `PUT` and `DELETE` requests do not use the header: reads are safe, and the writes are
   defined so that repeating them yields the same state. The two exceptions are
   `PUT /admin/v1/orgs/{org_id}/limits`, because it creates an approval request, and
   `PUT /admin/v1/system-settings/{key}`, because it can create one.

The operations that take the header today. Any other operation ignores it:

| Surface | Operation | A repetition gets |
|---|---|---|
| Management | `POST /auth/register` | The stored response |
| Management | `POST /auth/mfa/totp/enroll`, `POST /auth/mfa/recovery-codes` | 409 `idempotency_replay`, `resource_type` `totp_factor` |
| Management | `POST /orgs/{org_id}/api-keys`, `POST /orgs/{org_id}/api-keys/{key_id}/rotate` | 409 `idempotency_replay`, `resource_type` `api_key`; after a rotation the id is that of the new key |
| Admin | `POST /auth/mfa/totp/enroll`, `POST /auth/mfa/recovery-codes`, `POST /staff` | 409 `idempotency_replay`, `resource_type` `staff_user` |
| Admin | `PUT /orgs/{org_id}/limits` | The stored response: the approval as it was created |
| Admin | `POST /providers`, `POST /provider-models`, `POST /models`, `POST /routes` | The stored response: the object as it was created |
| Admin | `POST /provider-prices`, `POST /model-prices`, `POST /fx-rates` | The stored response: the approval as it was created |
| Admin | `POST /provider-prices/{id}/withdraw`, `POST /model-prices/{id}/withdraw`, `POST /fx-rates/{id}/withdraw` | The stored response: the withdrawn version |
| Admin | `PUT /system-settings/{key}` | The stored response: the setting (200) or the approval (202) |

`POST /routes/{id}/probe` does not take the header: while a probe of the route is open, a repetition gets the same
answer and starts nothing (section 5.9).

Tests: `apps/core/internal/idempotency/integration_test.go`, `TestARepetitionNeverShowsASecret` in
`apps/core/cmd/bdrouter/access_integration_test.go` and `TestARepetitionShowsNoSecret` in
`apps/core/internal/admin/integration_test.go`.

**The Inference API has no idempotency key in the first release.** BDRouter does not deduplicate client retries
of inference calls: a retried request is a new request with its own hold and its own charge. Inference
`Idempotency-Key` is Later. Section 3.12 explains what this means for SDK users.

### 2.8 Error formats

| Surface | Body | Media type |
|---|---|---|
| Inference API | `{"error": {"message", "type", "code", "param"}}` (section 3.9) | `application/json` |
| Management API | RFC 9457 problem details with BDRouter extension members (section 4.2) | `application/problem+json` |
| Admin API | Same as the Management API (section 5.1) | `application/problem+json` |

On every surface error messages are authored by Core. Text produced by the gateway or by an AI provider is never
relayed verbatim (ADR-13), because it can contain platform account details, key fragments or internal names.

### 2.9 Authentication at a glance

| Surface | Credential | Not accepted |
|---|---|---|
| Inference API | BDRouter API key as a Bearer token (section 3.1) | Session cookies |
| Management API | Customer session cookie, plus a CSRF header on state-changing requests (section 4.1) | API keys. The scope vocabulary of API keys (`inference`, `models.read`) contains no management scope. |
| Admin API | Staff session cookie with a completed TOTP step, plus a CSRF header on state-changing requests (section 5.1) | Customer sessions and API keys. Staff identity is separate from customer identity (ADR-31). |

The controls behind these credentials (hashing, throttling, cookie attributes, session rotation, secret
handling) are owned by [SECURITY.md](./SECURITY.md).

---

## 3. Inference API

The Inference API is OpenAI-compatible: an application that already uses an OpenAI SDK for chat completions or
embeddings changes its base URL to `{INFERENCE_BASE_URL}/v1` and its API key to a BDRouter key. Compatibility is
deliberate but not total; section 3.12 lists every difference.

Behind each billable call Core runs the lifecycle that [ARCHITECTURE.md](./ARCHITECTURE.md) owns: authenticate,
rate-limit, validate against the allow-list, resolve the model to its single active route, compute a price and
an output cap, place a hold on the wallet, dispatch one upstream call through the gateway, relay the re-encoded
response, and settle the actual charge (ADR-08: reserve, dispatch, settle). This section describes only what a
client can observe.

### 3.1 Authentication and key format

Every request carries a BDRouter API key:

```
authorization: Bearer bdr_live_<key_prefix>_<secret><checksum>
```

| Part | Description |
|---|---|
| `bdr_live_` | Fixed prefix. There is no `test` environment in the first release. |
| `<key_prefix>` | 12 random characters from `A`–`Z` and `2`–`7`; the public lookup id of the key. |
| `<secret>` | 256 bits of randomness (32 random bytes), encoded as 43 characters in base 62. |
| `<checksum>` | 6 characters: the CRC-32 (IEEE) of everything before it, `bdr_live_` included, in base 62. A malformed key is rejected before any lookup, and secret scanners can match the pattern. It is not a security measure. |

This encoding was chosen in Phase 1 (`apps/core/internal/apikeys`). Base 62 uses the digits `0`–`9`, `a`–`z`,
`A`–`Z` in that order, padded on the left with `0` to the fixed length. A key is therefore always 71 characters
long, and no part after `bdr_live_` contains an underscore. Clients should treat a key as an opaque string. The keys
that customers create since Phase 3 have this form unchanged (`TestGeneratedKeysHaveTheDocumentedForm`).

Rules:

- The full key is shown exactly once, when it is created or rotated in the Management API (section 4.6). Core
  stores only a keyed hash of the secret, together with the key prefix and the last four characters, which are
  part of the checksum and not of the secret.
- A BDRouter key never starts with `sk-bf-`. That prefix belongs to the gateway's own virtual keys (BF-30,
  Verified (tag)), which are internal routing profiles and are never issued to customers (ADR-06).
- Scopes: `inference` is required for `POST /v1/chat/completions` and `POST /v1/embeddings`; `models.read` is
  required for `GET /v1/models` and `GET /v1/models/{model...}`. Neither implies the other (API-Q2). A key that is
  created without `scopes` gets both.
- Checks performed on every request, in this order; the first refusal is the answer:
  1. the client address, if it sent too many requests without a valid key (429, section 3.11);
  2. the key: well-formed (checksum), known, secret matches, status `active`, not expired; otherwise 401
     `invalid_api_key`, with the same answer for each of these cases;
  3. the scope, and the client IP inside the key's `allowed_ips` when that list is set; otherwise 403
     `permission_denied`;
  4. the organization status; otherwise 403 `account_suspended`;
  5. for the scope `inference` only: the wallet status; otherwise 403 `wallet_inactive`, whatever the balance
     (section 3.9.3);
  6. for the scope `inference` only: an available balance that is zero or negative: 402 `insufficient_balance`. The
     message says that nothing is available and names no amount, because the state may come from the cache.

  All of this happens before the body is read. The model endpoints of section 3.8 need no money, so an empty or frozen
  wallet does not stop them. For chat completions one check comes before all of these: drain mode (section 3.9.3). The
  model list of the key (`allowed_models`) is checked once the
  body is known. The refusals of steps 4 to 6 can only refuse early, never admit; the reserve statement stays the
  authority.
- **Revocation latency.** Authentication results are cached for at most 30 seconds (ADR-18) and the cache is
  invalidated on revocation. A revoked key therefore stops working at once in the normal case and within 30
  seconds in the worst case. This bound is part of the public contract.
- **What the cache does (Phase 3).** Core keeps a sealed entry per key in Valkey and believes it for 30 seconds, or
  for 2 seconds when the entry refuses because of the organization or the wallet, so that a reactivated
  organization or a credited wallet works again soon. Unknown keys and wrong secrets are never cached. An edit, a
  rotation and a revocation of a key delete the entry at once. The suspension of an organization, the freeze of a
  wallet and an approved change of limits delete nothing; they reach the Inference API when the entry ends. The
  expiry date is compared on every request. Without Valkey, Core asks PostgreSQL on every request, and all of this
  holds at once. Tests: `TestARevokedKeyStopsAtOnce` and `TestARevokedKeyStopsWithinTheLifetimeOfTheCache` in
  `apps/core/cmd/bdrouter/access_integration_test.go`, `apps/core/internal/apikeys/service_integration_test.go`,
  and `TestStaffSuspendsAnOrganization` and `TestWithoutValkey` in `tests/e2e/access_test.go`.
- Only the `authorization` header is read. No other customer header changes behaviour, and no customer header is
  forwarded upstream (ADR-13).
- The Inference API is designed for server-to-server use. Whether browsers may call it cross-origin is open
  (API-Q1); an API key must never be embedded in browser or mobile application code.

### 3.2 Endpoints

| Method and path | Purpose | Billable | Scope |
|---|---|---|---|
| `POST /v1/chat/completions` | Chat completion, streaming or non-streaming | Yes | `inference` |
| `POST /v1/embeddings` | Text embeddings | Yes | `inference` |
| `GET /v1/models` | List the models this key may use | No | `models.read` |
| `GET /v1/models/{model...}` | Retrieve one model by slug | No | `models.read` |

All are built except `POST /v1/embeddings`, which answers 404 `not_found`.

### 3.3 `POST /v1/chat/completions`: parameter handling

Core validates the body against a positive allow-list and builds the upstream body from its own typed
representation; the customer's JSON is never copied through (ADR-13). The governing rule is that a field is
accepted only when its cost effect is represented in the price book and in the hold: anything a provider bills
on another dimension is either excluded by this allow-list or the model is not listed.

| Handling | Parameters |
|---|---|
| **Forwarded** | `model`, `messages` (text parts; image parts only as `data:` URIs and only when the model has the vision capability), `stream`, `temperature`, `top_p`, `stop`, `seed`, `frequency_penalty`, `presence_penalty`, `logit_bias`, `response_format` (`json_object` or `json_schema`, when the model is capable), `tools` (type `function` only), `tool_choice`, `parallel_tool_calls`, `reasoning_effort` (when the model is capable) |
| **Normalised by Core** | `max_tokens` and `max_completion_tokens` become one effective output cap that is sent upstream as `max_completion_tokens` (section 3.4). `stream_options.include_usage` is recorded and controls whether Core emits the usage chunk to the client; the gateway always collects usage (section 3.6). |
| **Rejected with 400 `unsupported_parameter`** | `n` greater than 1, `service_tier`, `store`, `audio`, `modalities` other than `["text"]`, non-function tools, `web_search_options`, `prediction`, `prompt_cache_retention`, `fallbacks`, `logprobs`, `top_logprobs`, http(s) content URLs, and any unknown field |
| **Dropped silently** | `user`, `safety_identifier`, `metadata` |

Notes on the table:

- **`model`** is a BDRouter model slug (section 2.2). Core resolves it to the single active route of that model
  and always sends an explicit provider and model upstream, with no fallback list (ADR-14). The first release
  has exactly one active route per model.
- **Capabilities.** Each provider model declares its capabilities in the catalog (section 5.7). A request that uses a
  capability the model lacks is rejected with 400 `unsupported_parameter`, with `param` naming the field. The
  capabilities of Phase 4 are below.
- **`n`** must be absent or 1. More than one choice would multiply output beyond the hold.
- **Image content.** Only `data:` URIs are accepted, and only for vision-capable models. An `http://` or
  `https://` content URL is rejected because the gateway can fetch customer-supplied URLs from its own network
  position (BF-66, Verified (main; identifier present at tag)), which would be a server-side request forgery
  surface and would make request cost independent of request size. The size of inline images counts towards the
  request body limit, and each image is priced into the hold at a worst-case token count
  that staff set for the model (`image_input_tokens`).
- **`fallbacks`** is a gateway body field that makes the gateway try other providers (BF-47, BF-55; presence of
  the field Verified (main; identifier present at tag)). It is rejected so that a customer cannot steer routing.
- **`service_tier`, `web_search_options`, `audio`, `prediction`, `prompt_cache_retention`, non-function tools**
  change what the provider bills in ways the five price dimensions of the first release (input, output, cached
  read, cached write, per request) cannot express.
- **`store`** would create provider-side stored state, which BDRouter does not offer (ADR-06).
- **`user`, `safety_identifier`, `metadata`** are accepted so that existing client code keeps working, but they
  are not sent to the provider and not stored. `metadata` still has to respect the limit of names per object (section
  3.11). They are the only fields that are ignored rather than rejected.
- **`stream_options`** accepts only the member `include_usage`.
- **Unknown fields** at any level of the body that Core models are rejected. This includes provider-specific
  extras that some SDKs let callers add to the body.
- **Reasoning models.** Observed on the pinned image (CT-20): for a reasoning model that the gateway knows by name
  (seen for `o3`), it removes `temperature`, `top_p`, `logprobs` and `top_logprobs` without a report. A customer would
  not learn that the setting had no effect. Since Phase 4 the catalog marks this: without the capability `sampling`,
  Core refuses `temperature` and `top_p` with 400 `unsupported_parameter`. It refuses `logprobs` and `top_logprobs` for
  every model (API-Q28). Core cannot check by itself that staff leave the capability away for such a model.

**What the code accepts.** Phase 2 began with text, and Phase 4 added the rest. `inference.yaml` describes it in full:

| Handling | Today |
|---|---|
| Forwarded for every model | `model`, `messages` with the roles `system`, `developer`, `user` and `assistant` and with a string or text parts as content, a `refusal` in an assistant message, `frequency_penalty`, `presence_penalty`, `seed`, `stop` (at most 4 sequences), `logit_bias` (at most 64 ids of tokens in digits, each with a whole number from -100 to 100) |
| Forwarded when the model has the capability (next table) | `temperature`, `top_p`, `tools`, `tool_choice`, `parallel_tool_calls`, messages with `tool_calls` and with the role `tool`, `response_format`, image parts, `reasoning_effort` |
| Normalised | `max_tokens`, `max_completion_tokens` |
| Handled by Core | `stream`, and `stream_options.include_usage` together with `stream` = true (section 3.6) |
| Accepted with one value | `n` = 1, `modalities` = `["text"]` (not forwarded) |
| Dropped silently | `user`, `safety_identifier`, `metadata` |
| Rejected with 400 `unsupported_parameter` | Everything else, including any other member of `stream_options`, `logprobs` and `top_logprobs` |

An optional field that is null counts as absent. A field that appears twice, a name in another letter case, invalid
UTF-8 and text after the JSON value are refused as well. `stream_options` without `"stream": true` is refused with 400
`invalid_request`.

**Phase 4** accepts a form of request on two conditions: the model of the active route has the capability, and a
contract test has shown on the wire that the pinned gateway delivers the form unchanged. The list of these forms is
`apps/core/internal/catalog/shapes.go`. Whatever fails one of the conditions is refused with 400
`unsupported_parameter`, before a price is read and before a hold is placed.

| Capability of the model | What it allows | Closed for every model today |
|---|---|---|
| `streaming` | `"stream": true` | - |
| `sampling` | `temperature`, `top_p` | - |
| `tools` | `tools`, `tool_choice` with `none` or `auto`, `parallel_tool_calls`, `tool_calls` of an assistant message, messages with the role `tool` | - |
| `forced_tool_choice` | `tool_choice` with `required` or with a named function | Both. The gateway drops the demand for some model names without a report (CT-29). |
| `json_object`, `json_schema` | `response_format` with this type. The type `text` counts as no format and needs no capability. | - |
| `vision` | Image parts in user messages | - |
| `reasoning_efforts` (a list of words) | `reasoning_effort` with a word of the list | `none`, `minimal`, `xhigh`, `max`. The gateway replaces them by another word for some models (CT-29). Open are `low`, `medium` and `high`. |
| `prompt_caching` | Nothing in a request; it is only shown in the catalog | - |

- **Tools.** Only the type `function`. Function names have 1 to 64 letters, digits, `_` or `-` and differ from each
  other. `tool_choice` and `parallel_tool_calls` need `tools`. The `tool_call_id` of a tool message must name a call of
  an earlier assistant message. Anything else is 400 `invalid_request`.
- **Parameters of a function.** The root of the schema may have `type`, `properties`, `required`,
  `additionalProperties`, `description`, `title`, `$defs` and `definitions`; `$schema` and `$id` are accepted and
  dropped; any other member is 400 `unsupported_parameter`, and so is a number that a 64-bit float cannot hold exactly.
  The names in `properties` keep their order. Any other order can change, and a number can be written in a shorter form
  with the same value.
- **The schema of `response_format`** is forwarded as written. A `$ref`, there and in the parameters of a function, must
  begin with `#`; the provider must have nothing to fetch.
- **Images** are `data:` URIs of the types PNG, JPEG, WebP and GIF in base64, with `detail` `auto`, `low` or `high`.
- **An answer can be sent back** as an assistant message of the next request. The exception is a tool call whose id is
  empty, longer than 64 characters or not printable ASCII, or whose name is no function name: Core passes such a call on,
  but refuses it in a request with 400 `invalid_request`. No real provider has been checked for this.
- The limits of these fields are in section 3.11.
- Tests: `TestParametersReachTheGateway` and `TestUnsupportedParametersLeaveNoTrace` in
  `apps/core/internal/inference/parameters_integration_test.go`, and CT-20, CT-29 and CT-30 against the pinned gateway
  with the mock provider. CT-29 fails for the closed forms, with proposed dispositions that await the owner.

**Phase 3** bounds the lists of a body while it is read: messages and content parts, stop sequences, and names per
object. More of them than section 3.11 allows is 400 `invalid_request`, with `param` naming `messages` or `stop`, and
without `param` for the names. The tools, tool calls and images of Phase 4 are bounded in the same way.

### 3.4 Output cap and `x-bdrouter-max-output-tokens`

Every chat request runs under one hard output cap, because the hold placed on the wallet is computed from it
(ADR-08).

| Rule | Detail |
|---|---|
| Inputs | `max_tokens` and `max_completion_tokens` are both accepted. If both are present the smaller value applies. |
| Effective cap | The minimum of: the customer's value (if any), the model's maximum output tokens, and the platform-wide cap (the system setting `platform_output_cap`, section 5.19). |
| No customer value | The model's `default_output_cap` is used in place of the customer value. The initial recommendation is 4,096 tokens; it is set per model by staff. |
| What is sent upstream | Exactly one field, `max_completion_tokens`, carrying the effective cap. |
| What the client is told | The response header `x-bdrouter-max-output-tokens: <effective cap>` on every chat completion response for which a cap was computed. |
| Clamping | A customer value above the model or platform maximum is lowered to that maximum without an error; the header shows the result. |
| Minimum | A cap below 16 is raised to 16 without an error; the header shows the result, and the hold is computed from it. **Provisional: the owner decides** whether to keep this or to refuse such a value with 400 (API-Q26). |
| No automatic lowering for affordability | Core never reduces the cap to fit the wallet. If the hold for the effective cap is not affordable, the request fails with 402 `insufficient_balance`, and the message states the required and the available amount. |
| Reasoning tokens | Counted as output tokens and billed at the output rate (BF-41, Verified (main; identifier present at tag)). |

Why this matters to clients: a client that sets no limit gets the model's default cap, not the model's maximum,
and a long answer can end with `finish_reason: "length"`. Clients that need long outputs set `max_tokens` or
`max_completion_tokens` explicitly; clients with small balances set a small value so that the hold is small.

The cap is enforceable only if it reaches the provider unchanged. The gateway's compatibility plugin can drop or
rewrite parameters, including `max_completion_tokens` (BF-63, Verified (tag) by reading), so the gateway is
deployed with every compatibility flag off, Core treats a reported drop or conversion as a gateway fault, and a
model can be listed only after its cap has been verified against the real provider (contract tests CT-20 and
CT-17). Details are in [ARCHITECTURE.md](./ARCHITECTURE.md).

**Phase 4:** when an answer shows that the cap does not hold, Core withdraws the verification of the provider model
and stops all its routes. That is the case when the gateway reports that it dropped or converted the cap, and when the
provider itself counted more output tokens than the cap allowed. The way back is a new verification by staff (section
5.7) and a new probe (section 5.9).

CT-20 failed on the pinned image: the gateway sends 16 for any cap below 16, with every flag off and without a
report. All tested values from 16 upwards arrived unchanged. That is the reason for the minimum. A client that asks
for fewer than 16 tokens can therefore receive, and pay for, up to 16.

### 3.5 Request and response example (non-streaming)

Request (illustrative; the model slug is an example, not a commitment to a launch model):

```http
POST /v1/chat/completions HTTP/1.1
host: {INFERENCE_BASE_URL}
authorization: Bearer bdr_live_<key_prefix>_<secret><checksum>
content-type: application/json

{
  "model": "openai/gpt-4o",
  "messages": [
    {"role": "user", "content": "Say hello in Bangla."}
  ],
  "max_tokens": 256
}
```

Response (illustrative):

```http
HTTP/1.1 200 OK
content-type: application/json
x-request-id: <request_id>
x-bdrouter-max-output-tokens: 256
x-ratelimit-limit-requests: <n>
x-ratelimit-remaining-requests: <n>
x-ratelimit-reset-requests: <seconds>s
x-ratelimit-limit-tokens: <n>
x-ratelimit-remaining-tokens: <n>
x-ratelimit-reset-tokens: <seconds>s

{
  "id": "chatcmpl-<request_id>",
  "object": "chat.completion",
  "created": 1797724800,
  "model": "openai/gpt-4o",
  "choices": [
    {
      "index": 0,
      "message": {"role": "assistant", "content": "<assistant text>"},
      "finish_reason": "stop"
    }
  ],
  "usage": {
    "prompt_tokens": 12,
    "completion_tokens": 9,
    "total_tokens": 21
  }
}
```

Response body rules:

| Field | Rule |
|---|---|
| `id` | Generated by Core: `chatcmpl-` followed by the value of `x-request-id`. It is not the provider's id. |
| `model` | Always the public model slug the client asked for, never the provider's internal model id. |
| `choices` | One element (`n` is 1). `message` may contain `content`, `tool_calls` and a refusal, as the model produced them. `finish_reason` is passed through, including `length`, `tool_calls` and `content_filter`; it is `null` when the provider gave none. |
| `usage` | OpenAI-shaped: `prompt_tokens`, `completion_tokens`, `total_tokens`, and the detail objects `prompt_tokens_details.cached_tokens` and `completion_tokens_details.reasoning_tokens` when the provider reports them. `prompt_tokens` is gross: it includes tokens read from and written to the provider's prompt cache (BF-41, Verified (main; identifier present at tag)). `completion_tokens` includes reasoning tokens. The whole object is absent when the usage is unknown or unusable: not reported, zero, marked as an estimate, or with an impossible count. The request can still be charged later (API-Q5). |
| Not present | No cost field, no `usage.cost`, no gateway `extra_fields`, no provider-specific blocks, no `service_tier`. The gateway does not return its computed cost to callers in any case (BF-40, Verified (main; identifier present at tag)), and BDRouter prices every request itself (ADR-07). |

The inline `usage` object is informative. The authoritative record of what was counted and charged is the
request record in the Management API (`GET /orgs/{org_id}/requests/{id}`, section 4.9), looked up with the
`x-request-id` value. Whether cache-write tokens are exposed inline as an additional detail field is open
(API-Q3).

### 3.6 Streaming

A request with `"stream": true` is answered with `content-type: text/event-stream`. Core parses the gateway's stream
with a specification-compliant parser, decodes each chunk into its own typed representation and re-encodes it. Gateway
bytes are never forwarded (ADR-04). **Phase 2** built this for text and **Phase 4** added tool calls; the table and
the notes below describe it. The tests are `apps/core/internal/inference/stream_integration_test.go` against a
scripted gateway, `TestStreamedToolCalls` in `apps/core/internal/inference`, and `TestStreaming` in
`tests/e2e/relay_test.go` against the pinned gateway and the mock provider. No real provider has been tried.

```mermaid
sequenceDiagram
  participant C as Client
  participant E as bdrouter edge
  participant G as Gateway
  C->>E: POST chat completions with stream true
  E->>E: authenticate, limit, validate, price, place hold
  E->>G: one upstream call with one output cap
  G-->>E: content chunks and heartbeat comments
  E-->>C: re-encoded content chunks only
  G-->>E: final chunk carrying usage
  E-->>C: usage chunk, only if the client asked for it
  E-->>C: DONE terminator
  E->>E: settle the charge and release the rest of the hold
```

| Aspect | Behaviour |
|---|---|
| Framing | Core emits only `data:` lines, each followed by a blank line. It emits no `event:`, `id:` or `retry:` fields and no comments. |
| Chunk shape | Each event is an OpenAI-shaped `chat.completion.chunk` object: `id`, `object`, `created`, `model` (the public slug), and `choices` with one element holding `index`, `delta` and `finish_reason`. `delta` holds `role` in the first chunk only, the text in `content` or `refusal`, and pieces of tool calls in `tool_calls`. Each piece has the `index` of its call; the first piece of a call also has its `id`, `type` and function name, and the arguments come in parts. `id` and `created` are the same in every chunk of one response. The finish reason has a chunk of its own with an empty `delta`; its value is the one that the gateway reports. |
| Heartbeat comments | Not forwarded. The gateway's native streams carry a `: heartbeat` comment line about once per second (BF-42, Verified (tag)); Core's parser drops comment lines. Whether Core emits keep-alive comments of its own is open (API-Q4). |
| Usage chunk | The gateway always collects usage: for OpenAI-wire providers it forces usage reporting upstream and emits one final synthetic chunk carrying `usage` (BF-42, Verified (tag)); for other provider families this behaviour is Unverified and is covered per launch model by CT-17. Observed by CT-05: the gateway does this whatever `include_usage` says, and sends exactly one such chunk, directly before `[DONE]`; when the provider reported no usage, its `total_tokens` is 0. That chunk also carries the finish reason. Core captures the usage for billing and relays the finish reason without it. If the client sent `stream_options.include_usage: true`, Core then emits one more chunk with `"choices": []` and the `usage` object; otherwise the client gets no usage. When the usage is unknown, the chunk is left out even if the client asked for it (API-Q5). |
| Terminator | A normally completed stream ends with `data: [DONE]`. If the usage has arrived and only the end marker of the gateway is missing, the stream counts as complete: it ends with `[DONE]` and is charged. |
| Mid-stream failure | After the first event, Core emits exactly one event `data: {"error": {...}}` using the error object of section 3.9, authored by Core, and closes the connection without `[DONE]`. The HTTP status was already 200 at that point. |
| Failure before the response starts | Returned as an ordinary JSON error with its HTTP status (section 3.9), not as a stream. Core sends status 200 and the headers only together with the first event, so this covers everything up to the first output of the model. A provider that sends its headers and then nothing gives 502 `upstream_error`. |
| Headers | `x-request-id`, `x-bdrouter-max-output-tokens`, `cache-control: no-store` and the rate-limit headers (section 3.10) are sent with the response headers. |

Illustrative stream, for a client that asked for usage:

```
data: {"id":"chatcmpl-<request_id>","object":"chat.completion.chunk","created":1797724800,"model":"openai/gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"<text>"},"finish_reason":null}]}

data: {"id":"chatcmpl-<request_id>","object":"chat.completion.chunk","created":1797724800,"model":"openai/gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}

data: {"id":"chatcmpl-<request_id>","object":"chat.completion.chunk","created":1797724800,"model":"openai/gpt-4o","choices":[],"usage":{"prompt_tokens":12,"completion_tokens":9,"total_tokens":21}}

data: [DONE]
```

Illustrative mid-stream failure (the stream then closes; there is no `[DONE]`):

```
data: {"error":{"message":"The model could not answer the request.","type":"upstream_error","code":"upstream_error","param":null}}
```

Client guidance:

- A stream that ends without `[DONE]` is incomplete, whether or not an error event was received.
- A client must tolerate a final chunk whose `choices` array is empty.
- Whether a failed stream is charged depends on the cause and is defined by the charging policy in
  [BILLING_DESIGN.md](./BILLING_DESIGN.md) (recommended defaults, to be confirmed by the owner, OD-03). In short:
  a stream truncated by the provider is not charged in the first release; a stream ended by a gateway timeout
  for which the gateway reports billed usage is charged for that usage, and the usage record is flagged when
  that usage is an estimate. In CT-09 only the idle timeout reported billed usage. The error event of the gateway
  then has no status; Core recognises it by its other fields.
- A stream that completes normally but whose provider reported no usage is settled after the response has ended,
  from gateway evidence or a flagged estimate. Only models whose usage reporting has been verified can be listed,
  so this is an exceptional path. The stream then ends with `[DONE]` and without a usage chunk (API-Q5).

### 3.7 Client disconnects and client retries

**Closing the connection does not stop billing.** BDRouter's working default is to drain (ADR-16, awaiting the
owner, OD-02): when the client goes away, Core keeps the upstream call open until it completes, so that the charge
is based on exact, provider-reported usage instead of an estimate.

| Situation | What Core does | What is charged |
|---|---|---|
| Non-streaming request; client disconnects at any time | Always drains: the upstream call runs to completion, bounded by the output cap and the maximum request duration | The exact usage of the completed call |
| Streaming request; client disconnects before the first output chunk | Always drains | The exact usage of the completed call |
| Streaming request; client disconnects after the first chunk; model policy `drain` (the default) | Keeps reading the upstream stream to its end | The exact usage of the completed call, including output the client did not receive, bounded by the output cap |
| Streaming request; client disconnects after the first chunk; model policy `cancel` (an explicit per-model opt-in) | Closes the upstream call | Gateway evidence if available, otherwise Core's own estimate; never more than the hold as reduced at the moment of cancellation; the usage record is flagged as estimated |

Further points:

- **Phase 2** always drains. The policy `cancel` is not built.
- **Phase 3:** a drained request keeps its slot of the concurrency limit (section 3.11) until the upstream call has
  ended. A client that breaks off and sends the request again uses two slots. In the normal case the slot is free
  before the client sees the end of the answer, so the next request can follow at once.
- **A client that does not read is treated as one that has left.** Core reads from the gateway at its own pace and
  keeps what the client has not taken. It gives the client up when the client needs more than 30 seconds to take a
  piece of 64 KiB, when more than 4 MiB waits, or one minute after the maximum request duration. The call is then
  drained and charged as after any other disconnect. These are working values; no real client has been measured.
- `cancel` can be enabled for a model only when the provider's billing behaviour on cancellation has been
  verified as partial or none; while it is unknown, the model drains. The gateway itself detects a caller
  disconnect and by default cancels the upstream call (BF-46, Verified (tag)); Core, as the gateway's only
  caller, decides the outcome by keeping or closing its own connection.
- The request record shows the outcome `client_cancelled` in every one of these cases, if the call itself succeeds.
- The trade-off (drain bills output that was not delivered, exactly and within the cap; cancel bills an
  estimate) is an owner decision, OD-02 (disconnect policy: drain as the recommended default versus cancel per
  model). The complete rules, including the hierarchy of usage sources (ADR-15), are in
  [BILLING_DESIGN.md](./BILLING_DESIGN.md).
- Practical advice for customers: set an explicit output limit. The cap bounds what a disconnected request can
  cost.

**Client retries are new requests.** The first release has no inference idempotency key (section 2.7). If a
client times out locally and sends the request again while the first one is still being drained, both requests
are executed and both are charged. SDKs that retry automatically on timeouts, 429 and 5xx responses should be
configured with this in mind (section 3.12).

### 3.8 Embeddings and model listing

The two model endpoints exist since Phase 4. `POST /v1/embeddings` is not built.

#### 3.8.1 `POST /v1/embeddings`

| Parameter | Handling |
|---|---|
| `model` | Required. The slug of a model whose modality is `embedding`. |
| `input` | Required. A string or an array of strings. Token-array input (arrays of integers) is rejected with a 400 error. |
| `encoding_format` | `float` or `base64`. |
| `dimensions` | Accepted when the model supports it; otherwise 400 `unsupported_parameter`. |
| `user` | Treated as in chat completions: accepted and not forwarded. To be confirmed in the OpenAPI file (API-Q6). |
| Any other field | 400 `unsupported_parameter`. |

Behaviour:

- The maximum number of input items and the maximum total bytes per request are configuration (section 3.11).
- There is no output cap and no `x-bdrouter-max-output-tokens` header. The hold is computed from the estimated
  input only.
- The request is never streamed, so a client disconnect is always drained (section 3.7).
- The gateway's embeddings route exists (BF-51, Verified (main; identifier present at tag)); the exact usage
  shape and error envelope it returns are the subject of contract test CT-18. The usage has `prompt_tokens` and
  `total_tokens`, and the request reaches the provider unchanged. The test failed on one point: an error of the
  provider does not name its fault domain, so Core derives it (section 3.9.3).

Illustrative response:

```json
{
  "object": "list",
  "data": [
    {"object": "embedding", "index": 0, "embedding": [0.0123, -0.0456]}
  ],
  "model": "<embedding model slug>",
  "usage": {"prompt_tokens": 8, "total_tokens": 8}
}
```

#### 3.8.2 `GET /v1/models`

Returns the models this key may use, from Core's own catalog. The gateway's model list is never consulted.

```json
{
  "object": "list",
  "data": [
    {"id": "openai/gpt-4o", "object": "model", "created": 1797724800, "owned_by": "<label>"}
  ]
}
```

| Aspect | Rule |
|---|---|
| Content | Public chat models with status `active` and an active route, ordered by slug, filtered by the key's `allowed_models` list when that list is set. A `deprecated` model is not listed, although chat still serves it (API-Q19). A model without a price in force stays listed; chat answers 503 `pricing_unavailable` for it. |
| Money and limits | No wallet and no balance is looked at. The call counts as one request of the minute and carries the request headers of section 3.10, not those for tokens. It takes no slot of the concurrency limit. |
| Refusals | 401 `invalid_api_key`; 403 `permission_denied` without the scope `models.read`; 403 `account_suspended`; 429; 503 `service_unavailable` when the catalog cannot be read. Drain mode does not stop these endpoints. |
| Age | Each process keeps the list for 10 seconds, and for up to 60 seconds more while the database cannot be read (working defaults). A change can appear that much later. |
| `id` | The model slug |
| `created` | Unix seconds; when the model was created in the catalog |
| `owned_by` | The slug of the provider in the catalog |
| Pagination | None; the full list is returned |
| Richer data | Prices, capabilities and context sizes are not part of this OpenAI-shaped response. They are published by the public catalog endpoints of the Management API (section 4.10). |

#### 3.8.3 `GET /v1/models/{model...}`

Returns one model object in the shape above. The path parameter is the slug and may contain a slash, written
either literally or as `%2F` (section 2.2). A slug that the list of this key does not show is answered with 404
`model_not_found`, whatever the reason, so that the endpoint reveals nothing beyond what the list shows.

Tests: `apps/core/internal/inference/models_integration_test.go`.

### 3.9 Errors

#### 3.9.1 Error object

```json
{
  "error": {
    "message": "Insufficient balance: this request needs a hold of 5.769750 BDT and 2.100000 BDT is available.",
    "type": "insufficient_balance",
    "code": "insufficient_balance",
    "param": null
  }
}
```

(The amounts are ILLUSTRATIVE.) Every error response carries `x-request-id`. `message` is written by Core for
humans and may change; clients branch on the HTTP status and on `code`. `param` names the offending request
field when there is one, otherwise it is `null`.

The message is for humans and is the only place an amount is rendered as a decimal. Whether a 402 also carries
machine-readable amounts (proposal: the response headers `x-bdrouter-required-micros`,
`x-bdrouter-available-micros` and `x-bdrouter-currency`, which would be added to the table of section 3.10) is
open and fixed in the OpenAPI file (API-Q25). Today there is the message only.

#### 3.9.2 Error table

| HTTP | `type` | `code` | Retryable |
|---|---|---|---|
| 400 | `invalid_request_error` | `invalid_request`, `unsupported_parameter`, `context_length_exceeded`, `content_filter` | No |
| 401 | `authentication_error` | `invalid_api_key` | No |
| 402 | `insufficient_balance` | `insufficient_balance` | No (top up first) |
| 403 | `permission_error` | `permission_denied`, `account_suspended`, `model_not_allowed`, `wallet_inactive` | No |
| 404 | `not_found_error` | `model_not_found`, `not_found` | No |
| 413 | `invalid_request_error` | `request_too_large` | No |
| 429 | `rate_limit_error` | `rate_limit_exceeded`, `concurrency_limit_exceeded` | Yes, after `retry-after` |
| 500 | `api_error` | `internal_error` | Yes |
| 502 | `upstream_error` | `upstream_error` | Yes |
| 503 | `api_error` | `service_unavailable`, `pricing_unavailable`, `model_unavailable` | Yes, after `retry-after` |
| 504 | `upstream_error` | `upstream_timeout` | Yes |

**402 is a deliberate deviation from OpenAI.** OpenAI answers an exhausted account with 429
`insufficient_quota`. BDRouter answers 402 `insufficient_balance` so that SDKs which retry 429 automatically do
not loop on a condition that only a top-up can fix.

#### 3.9.3 When each error occurs

| Situation | Response | Stored as a request record |
|---|---|---|
| Drain mode is on (planned gateway restart, section 5.19), for chat completions only | 503 `service_unavailable` with `retry-after: 30`, normally before the key is looked at. The reserve statement decides it finally, so a request that passed the first check can still be refused there; it leaves no trace either. | No |
| Key malformed, unknown, wrong secret, revoked or expired | 401 `invalid_api_key` | No |
| Key lacks the required scope, or the client IP is outside the key's allow-list | 403 `permission_denied` | No |
| Organization suspended or closed | 403 `account_suspended` | No |
| Model is not in the key's `allowed_models` | 403 `model_not_allowed` with `param: "model"`; the same answer for a slug that does not exist, so a restricted key learns nothing about the catalog | No |
| Model slug unknown, for a key without `allowed_models` | 404 `model_not_found` with `param: "model"` | No |
| The path, or the method on that path, is not an endpoint of this API; answered without authentication | 404 `not_found` | No |
| Model exists but cannot be served now (no active route) | 503 `model_unavailable` | No |
| Model is in the catalog but not offered: a draft, disabled or private | 404 `model_not_found`, like an unknown slug (API-Q12) | No |
| Body is not valid JSON, a required field is missing, or a value is out of range | 400 `invalid_request` | No |
| A rejected or unknown parameter, a capability the model lacks, or a form that is closed for every model (section 3.3) | 400 `unsupported_parameter` with `param` | No |
| Too many messages, content parts, stop sequences, tools, tool calls, images or names in an object (section 3.11) | 400 `invalid_request` | No |
| Body larger than the limit | 413 `request_too_large`. A declared `content-length` above the limit is refused before the key is looked at. | No |
| Too many requests without a valid key from one address | 429 `rate_limit_exceeded` with `retry-after`, before the key is looked at | No |
| Requests or tokens per minute, of the key or of the organization | 429 `rate_limit_exceeded` with `retry-after` | No |
| Per-organization concurrent request limit | 429 `concurrency_limit_exceeded` with `retry-after` | No |
| No valid price or exchange rate, or the exchange rate is older than the system setting `fx_max_age` | 503 `pricing_unavailable` | No |
| The system settings cannot be read, and the last values are older than 30 seconds | 503 `service_unavailable`; a hold cannot be computed without them | No |
| The hold is not affordable, or the organization is blocked because its available balance is zero or negative, and the wallet is active | 402 `insufficient_balance` | No |
| The wallet is frozen or closed, whatever its balance | 403 `wallet_inactive`; refused before a hold is placed; not retryable. The admission update returns zero rows both for a shortage and for an inactive wallet; after a zero-row result Core reads the wallet status and answers 402 `insufficient_balance` for an active wallet and 403 `wallet_inactive` otherwise. Wallet status takes precedence over the balance block, so a frozen or closed wallet with a zero or negative balance is answered with 403, not 402. The cached entry (section 3.1) can only refuse early, never admit. A wallet that was just frozen may therefore still be answered 402 for up to 2 seconds, or pass on to the reserve statement, which refuses it. | No |
| The gateway cannot be reached, or drops the request because its queue is full | 503 `service_unavailable`; hold released | Yes |
| The gateway answers with a fault of its own | 502 `upstream_error`; hold released | Yes |
| The answer of the gateway is lost or unreadable after the request was sent, so nobody knows what happened | 502 `upstream_error`, or the error event after the first chunk; the hold stays until the case is settled from gateway evidence ([BILLING_DESIGN.md](./BILLING_DESIGN.md) section 6.8) | Yes |
| The gateway did not enforce the output cap (it reports a dropped parameter or a converted request) | 502 `upstream_error`, or the error event after the first chunk; hold released; the verification of the cap is withdrawn, all routes of the provider model stop (section 3.4), and staff are alerted | Yes |
| The gateway refuses by its own policy, or the platform's provider credential or quota fails | 503 `service_unavailable`; hold released; staff alerted. These are platform faults and are never relayed verbatim. | Yes |
| The provider rejects the request as invalid, too long, or filtered | 400 `invalid_request`, `context_length_exceeded` (with `param: "messages"`) or `content_filter`; hold released | Yes |
| The provider rate-limits or fails with no usage | 429 `rate_limit_exceeded` or 502 `upstream_error`; hold released. A 404 of the provider is 502 too: the customer's slug exists, so the fault is in the route. | Yes |
| The provider breaks a stream after the first chunk | Mid-stream error event `upstream_error`; hold released, not charged (working default, OD-03) | Yes |
| The gateway's idle timeout ends a stream | Mid-stream error event `upstream_timeout`; the usage the gateway reports as billed (BF-43, Verified (tag) for the field; observed by CT-09) is charged, flagged if estimated | Yes |
| The gateway's request timeout ends a stream before the provider sent its response headers | 504 `upstream_timeout`, because nothing was sent yet; no usage is reported (CT-09); hold released, not charged | Yes |
| The provider sends the headers of a stream and then nothing | 502 `upstream_error`: the gateway answers 500 without a type and without usage (CT-09), so Core cannot tell it from another fault of the gateway; hold released, not charged | Yes |
| The gateway's timeout fires on a non-streaming request | 504 `upstream_timeout`; the gateway records no usage (BF-46, Verified (tag)); hold released, not charged | Yes |
| Core's own backstop fires: the maximum request duration, or a stream silent for 90 seconds after its first event | 504 `upstream_timeout`, or the error event after the first chunk; charged later only if gateway evidence carries provider-reported usage; never charged from an estimate; otherwise the hold is released and nothing is charged | Yes |
| Core has to stop before the call is over | 503 `service_unavailable`, or the error event after the first chunk; the hold is settled as after the backstop | Yes |
| Unexpected failure inside Core | 500 `internal_error` | Depends on where it failed |

Requests rejected before a hold is placed (the rows marked "No") are not stored individually. The design counts them
per hour, organization, key and error code, and shows those counts at the usage endpoint (section 4.9). They are not
counted yet; there are only the metrics of the process.

**Order of the checks (Phases 3 and 4).** Drain mode; client address; key, scope, organization and wallet (section
3.1); requests per minute and the concurrency limit; then the body is read and checked; the model list of the key; the
model and its route; the capabilities that the request needs; the output cap; the price and the rate; tokens per
minute; the hold, which also decides about drain mode finally. A 429 for requests or concurrency can therefore come
before a 400, and a request that is refused later still counts as one request.

**Message rule.** Customer-visible messages are composed by Core from the fault domain, the status and the code.
The gateway classifies its errors by fault domain (caller, policy, provider, gateway; BF-43, Verified (tag) for
the vocabulary), and Core's adapter maps that classification onto the table above. Observed on the pinned image
(CT-06 and CT-18, both a fail with a proposed disposition): the gateway names the domain only for its own policy
refusals and for a refused platform credential. For every other error the adapter derives it from the gateway's
error type, from the flag that marks a gateway error, and from the status. Provider and gateway text is
kept in restricted logs and is not shown to customers.

**Charging and errors.** The principle, owned by [BILLING_DESIGN.md](./BILLING_DESIGN.md): BDRouter charges for
provider-reported or evidenced usage of a request that the platform dispatched correctly, and never charges for
platform, gateway or policy faults. A content-filter outcome that the provider reports together with usage (a
200 response whose `finish_reason` is `content_filter`) is charged for that usage. An estimate is charged in
three cases only: a termination the customer initiated (section 3.7), a successful response for which no usage
was reported (section 3.6), and a stream ended by a gateway timeout whose reported billed usage is marked
estimated. After a Core backstop timeout or a Core crash, a request is charged only from provider-reported
usage found in gateway evidence; otherwise the hold is released or expires and BDRouter absorbs the cost. Each
row of the charging policy is to be confirmed by the owner (OD-03).

### 3.10 Response headers and rate-limit headers

| Header | On which responses | Meaning |
|---|---|---|
| `x-request-id` | All | Core's `request_id` |
| `cache-control: no-store`, `x-content-type-options: nosniff` | All JSON answers and all streams | Standard protection of private answers |
| `x-bdrouter-max-output-tokens` | Chat completions for which a cap was computed, error answers included | The effective output cap (section 3.4) |
| `x-ratelimit-limit-requests`, `x-ratelimit-remaining-requests`, `x-ratelimit-reset-requests` | Every answer, errors included, to a request whose key was accepted (section 3.1); not on a refusal of the key, the organization or the wallet | Request-rate limit, remaining requests in the current window, and the time until the window begins anew |
| `x-ratelimit-limit-tokens`, `x-ratelimit-remaining-tokens`, `x-ratelimit-reset-tokens` | The same answers, once the tokens of the request were counted | The same for the token-rate limit |
| `retry-after` | 429 and 503 | Seconds to wait before retrying. For a rate limit of Core: until the window begins anew. For the concurrency limit, for a 503 and for a 429 of the provider: 5. In drain mode: 30 (working default). Core does not pass on a value of the provider. |

Notes:

- Rate limits exist per key and per organization (section 3.11). When both apply, the headers describe the one with
  less left. A `reset` value is a whole number of seconds with its unit, rounded up, for example `12s` (API-Q7).
- A window lasts 60 seconds and begins with its first request. A request that the request limit or the concurrency limit
  refuses is counted against none of the limits. One that the token limit refuses adds no tokens, but it was counted as
  a request before (section 3.9.3).
- The token-rate limit counts Core's pre-dispatch estimate of the input plus the output cap, not the tokens finally
  used. A request whose estimate is larger than the whole limit is always refused; a smaller `max_tokens` helps.
- No gateway or provider header is ever passed through: `x-bifrost-*` headers (for example the gateway's echo
  of the request id; BF-44, Verified (tag)), provider rate-limit headers and provider request ids stop at Core
  (ADR-13).
- The limits are enforced with counters in Valkey, which all processes share. If Valkey is unavailable, each process
  counts by itself and allows half of each limit, at least 1; the headers then show the halved limit. Money safety
  never depends on Valkey (ADR-18).
- Tests: `apps/core/internal/ratelimit`, `apps/core/internal/inference/limits_integration_test.go`, and
  `TestLimitsOfAnOrganization` and `TestWithoutValkey` in `tests/e2e/access_test.go`.

### 3.11 Limits

Phase 0 fixes which limits exist and where they are configured. The target scale is an owner decision (OD-15), so
every number below is a working default, awaiting the owner. The two system settings below are rows of
`system_settings` since Phase 2; the rate limits, the concurrency limit and the limits of messages and names exist
since Phase 3.

| Limit | Where it is set | When exceeded |
|---|---|---|
| Request body size | Core configuration (`MAX_REQUEST_BODY_BYTES`; default 10 MiB, that is 10,485,760 bytes; one value for all three surfaces, of which the Management and Admin API use at most 64 KiB); the gateway's own body limit is set to match | 413 `request_too_large` |
| Requests without a valid key, per client address and minute | Core configuration (`IP_AUTH_FAILURES_PER_MINUTE`; 600), counted by each process. IPv6 addresses count by their /64, and by their /48 with four times the number. | 429 `rate_limit_exceeded` for every request from that address until the window ends, except those with a key that this process has accepted before |
| Requests per minute and tokens per minute, per key | The key's `rpm_limit` and `tpm_limit` (optional; without them only the organization's limits apply) | 429 `rate_limit_exceeded` |
| Requests per minute and tokens per minute, per organization | Organization limits, set by staff with an approval (section 5.11); without them `DEFAULT_ORG_REQUESTS_PER_MINUTE` (300) and `DEFAULT_ORG_TOKENS_PER_MINUTE` (1,000,000) | 429 `rate_limit_exceeded` |
| Concurrent requests per organization | Organization limits, set by staff with an approval; without them `DEFAULT_ORG_CONCURRENT_REQUESTS` (20). A slot that a crashed process held is free again within a minute. | 429 `concurrency_limit_exceeded` |
| Output tokens per request | The effective cap of section 3.4; the default cap is initially recommended at 4,096 | Output stops at the cap (`finish_reason: "length"`) |
| Platform-wide output cap | System setting `platform_output_cap`; 32,768 | Customer value clamped |
| Messages per request, and content parts in all messages together | Core configuration (`MAX_MESSAGES_PER_REQUEST`; 2,048 for each of the two), checked while the body is read (API-Q27) | 400 `invalid_request` with `param: "messages"` |
| Stop sequences | Constant of the code: 4 | 400 `invalid_request` with `param: "stop"` |
| Names in one JSON object | Constant of the code: 64, for every object of the body at any depth, `metadata` and unknown fields included. A longer object costs memory out of proportion to its size. | 400 `invalid_request` |
| Choices per request | Fixed at 1 | 400 `unsupported_parameter` |
| Inline images | Constant of the code: 16 in all messages. Only `data:` URIs; their size counts towards the body. | 400 `invalid_request` with `param: "messages"`, or 413 |
| Tools, and tool calls of one assistant message | Constants of the code: 128 each | 400 `invalid_request` with `param` `tools` or `messages` |
| Function names, ids of tool calls, descriptions of functions and schemas | Constants of the code: 1 to 64 characters, 1 to 64 characters, 4,096 characters | 400 `invalid_request` |
| Depth of a JSON schema | Constant of the code: 32 levels | 400 `invalid_request` |
| Embedding inputs | Maximum items and maximum bytes are Core configuration | 400 or 413 |
| Request duration | System setting `max_request_duration`; 5 minutes, which is also the largest value. The Admin API accepts 270 to 300 seconds, so that a call of the gateway with its retry (at most 242 seconds in the template) ends first. It covers the whole call, the wait for the first output of a stream included. The gateway's own request timeout is configured to fire first | 504 `upstream_timeout`, or the error event of a stream |
| Stream idle time | 60 seconds in the gateway's template, 90 seconds in Core from the first event on, so that the gateway's timeout fires first; `make bifrost-lint` checks the order | Mid-stream error event |
| A client that does not read a stream | Constants of the code: 30 seconds for a piece of 64 KiB, and 4 MiB waiting (section 3.7) | Treated as a disconnect |
| Parallel streams of one customer | The concurrency limit above. A stream whose client does not read can take about 8 MiB of Core's memory ([SECURITY.md](./SECURITY.md) section 20.2, item 25). | — |
| Spend per key | Not in the first release (Later) | — |

For orientation, the gateway's defaults, which BDRouter overrides with explicit values, are a provider request
timeout of 300 seconds and a stream idle timeout of 120 seconds; the request timeout does not bound the total
duration of a stream (BF-65, Verified (tag)).

### 3.12 Compatibility notes for OpenAI SDK users

What works unchanged: pointing an OpenAI SDK at `{INFERENCE_BASE_URL}/v1` with a BDRouter key and calling chat
completions (streaming or not), embeddings, and model list and retrieve. Embeddings are not built yet (section 3.2).

What differs:

| Topic | OpenAI behaviour clients may expect | BDRouter behaviour |
|---|---|---|
| Model names | Bare model ids | Slugs that contain a slash, in the style `openai/gpt-4o` |
| Empty balance | 429 `insufficient_quota` | 402 `insufficient_balance`; not retryable |
| Output limit not set | The model's own maximum applies | The model's `default_output_cap` applies (initially recommended at 4,096); the applied cap is in `x-bdrouter-max-output-tokens` |
| Output limit above the model maximum | — | Clamped without error; see the header |
| Output limit below 16 | — | Raised to 16 without error; see the header (provisional, API-Q26) |
| `max_tokens` and `max_completion_tokens` | Either, depending on the model | Both accepted; the smaller applies |
| `n` | Several choices possible | Must be absent or 1 |
| Size of a request | — | Bounded numbers of messages, content parts, stop sequences, tools, tool calls, images and names per object, `metadata` included (section 3.11) |
| Image input | `https` URLs or `data:` URIs | `data:` URIs only |
| `tool_choice` with `required` or a named function | Supported | Rejected with 400 `unsupported_parameter` today (section 3.3) |
| `reasoning_effort` | More words on some models | `low`, `medium` and `high`, as far as the model has them |
| `logprobs`, `top_logprobs` | Supported on some models | Rejected with 400 `unsupported_parameter` |
| Root of the parameters of a function | Any JSON schema | A closed list of members (section 3.3) |
| `service_tier`, `store`, `audio`, non-text `modalities`, built-in tools, `web_search_options`, `prediction`, `prompt_cache_retention` | Supported on some models | Rejected with 400 `unsupported_parameter` |
| `user`, `safety_identifier`, `metadata` | Sent to and used by the provider | Accepted, not forwarded, not stored |
| Extra body fields | — | Rejected with 400 `unsupported_parameter` |
| Response `id` and `model` | Provider values | Core-generated id; the public slug |
| `system_fingerprint`, `service_tier` in responses | May be present | Not emitted in the first release |
| Cost in the response | Not present | Not present either; charges are read from the Management API by request id |
| Streaming keep-alive | — | Gateway heartbeat comments are not forwarded |
| Streaming errors | — | One `data: {"error": ...}` event, then the stream closes without `[DONE]` |
| Request id | Provider's `x-request-id` | BDRouter's own `x-request-id`; a client-supplied value is ignored |
| Idempotency | — | None for inference in the first release; a retry is a new, separately charged request |
| Closing the connection | — | Does not stop billing (section 3.7) |
| Automatic SDK retries | Retried transparently | Each retry is a new request. 429 and 503 carry `retry-after`. Consider lowering the SDK's retry count for long non-streaming calls. |
| Provider-side stored state | Files, batches, stored responses | Not offered |

### 3.13 What is not offered and what is Later

| Feature | Status | Reason |
|---|---|---|
| `/v1/responses`, `/v1/completions` | Later | Scope of the first release |
| Image and audio endpoints | Later | Their billing dimensions are outside the first price book |
| Anthropic-compatible `/v1/messages` | Later | Scope |
| Inference `Idempotency-Key` | Later | Scope |
| Cross-provider fallback chains authored by Core | Later | ADR-14; the first release makes one upstream call on one route |
| Bring your own provider key (BYOK) | Later, and only if the owner decides to offer it (OD-08) | ADR-23. A credential problem will surface as 400 `byok_credential_error`. |
| Semantic caching | Not in the first release | ADR-24. The gateway's semantic cache needs a vector store and does not work with plain Valkey (BF-59, Verified (main; identifier present at tag)). |
| Files, batches, stored responses, realtime, asynchronous jobs | Not offered | All customers share one gateway routing profile, so the gateway provides no tenant isolation for these stateful objects (ADR-06). The gateway scopes such objects to the virtual key that created them (BF-34, Verified (main); at the release tag the scoping covers files, batches, videos, containers, container files, cached contents and live sessions). |
| Passthrough to provider-native routes | Not offered | It would bypass the allow-list and the price book. The gateway's passthrough routes are disabled in its configuration (BF-71, Verified (tag)). |
| `/v1/moderations` | Not offered | The gateway has no such route (BF-51; Not supported, read on main with the identifier checked at the tag). |

### 3.14 Gateway facts this contract relies on

The public contract above is Core's own, but several of its rules exist because of how the gateway behaves. They
are collected here with their verification labels and the results of the contract tests on the pinned image. A
failed test does not always contradict the fact; the last column says what deviated. CT-17 needs a real provider
and has not run.

| Fact | Statement | Label | Consequence in this specification | Contract test |
|---|---|---|---|---|
| BF-40 | The gateway does not return its computed cost to the caller. | Verified (main; identifier present at tag) | Core prices every request itself; no cost field in responses | CT-04 pass, CT-23 pass |
| BF-41 | Usage tokens are returned inline; `prompt_tokens` is gross; reasoning tokens are inside output. | Verified (main; identifier present at tag) | Usage rules of sections 3.4 and 3.5 | CT-04 pass, CT-17 open |
| BF-42 | For OpenAI-wire providers the gateway forces usage reporting on streams and emits a final usage chunk; streams carry heartbeat comments; chat streams end with `[DONE]`, which is suppressed after an error chunk. | Verified (tag) for OpenAI-wire providers; other provider families Unverified | Streaming rules of section 3.6 | CT-05 pass; CT-06 fail, but a failed stream did end without `[DONE]`; CT-17 open |
| BF-43 | Errors carry a fault-domain classification; gateway-ended streams can carry billed usage. | Verified (tag) | Error mapping of section 3.9 | CT-06 fail: errors of the provider name no fault domain. CT-09 fail: only the idle timeout carries billed usage, and its error event has no status |
| BF-44 | A caller-supplied `x-request-id` becomes the gateway's request id and log key; duplicates are dropped silently. | Verified (tag) | Core generates every upstream id and never uses one twice; client ids are ignored | CT-10 fail: a duplicate can overwrite the tokens of a finished log row |
| BF-46 | The gateway detects a caller disconnect and by default cancels the upstream call. | Verified (tag) | Drain-by-default rules of section 3.7 | CT-08 pass, CT-19 pass |
| BF-51 | The gateway serves chat completions and embeddings natively; it has no moderations route. | Verified (main; identifier present at tag) | Endpoint scope | CT-04 pass; CT-18 fail: same point as CT-06 |
| BF-55 | Caller-controlled headers and the body field `fallbacks` change gateway behaviour. | Verified (main; identifier present at tag) | No customer header is forwarded; `fallbacks` is rejected | CT-11 pass, CT-24 pass |
| BF-63 | The compatibility plugin can drop or rewrite parameters, including the output cap, and convert request types. | Verified (tag), by reading | Compatibility flags off; cap verification before listing | CT-20 fail: a cap below 16 becomes 16, and a reasoning model loses sampling parameters, both outside the plugin and without a report. CT-29 fail: a forced tool choice and some reasoning efforts are changed for some model names, also without a report. CT-30 (streamed tool calls) pass. |
| BF-65 | Default request timeout 300 s, stream idle timeout 120 s; the request timeout does not bound a stream. | Verified (tag) | Explicit timeouts; limits of section 3.11 | CT-26 fail: the timers fire in the right order; the deviations are those of CT-09 |
| BF-66 | The gateway can fetch customer-supplied content URLs server-side. | Verified (main; identifier present at tag) | `data:` URIs only | None dedicated; the rule is enforced and tested in Core |

---

## 4. Management API

Base: `{MANAGEMENT_API_BASE_URL}/api/v1`. All paths in this section are relative to that base. The Management
API is what the customer console (`apps/web`) calls. It is a browser-session API: it is not designed for
server-to-server automation in the first release and does not accept API keys (API-Q22).

**Phase 3** built sections 4.1 to 4.6. `management.yaml` describes every field of them; this document explains the
rules. **Phase 4** added section 4.10. Sections 4.7 to 4.9 are designs without code. The API runs in development only,
and emails go to the local mail catcher (OD-12). The pages of the customer console that the emails link to
(`/verify-email` and `/reset-password`) do not exist yet.

### 4.1 Session and CSRF model

| Aspect | Design |
|---|---|
| Credential | An opaque session token in a cookie. Core stores only a keyed hash of the token. |
| Session cookie | `__Host-bdrouter_session`, a constant of the code: `HttpOnly`, `Secure`, `SameSite=Lax`, `Path=/`. The staff cookie has another name (section 5.1). |
| Device cookie | `__Host-bdrouter_device`: `HttpOnly`, `Secure`, `SameSite=Lax`, ninety days. It is set by a login, by `POST /auth/verify-email` and by `POST /auth/password/reset`. It opens nothing and stays after a logout. It is bound to one address and gives this browser its own count of login attempts for that address, so a stranger who tries passwords does not delay the owner. It is a lasting identifier, so a privacy notice has to name it. The staff login has none. |
| CSRF | The header `x-csrf-token`. The token belongs to the session token. It arrives in the response header of the same name with every answer that sets the session cookie and with `GET /me`. Every `POST`, `PATCH` and `DELETE` with a session must carry it; a missing or wrong token is refused with 403 `csrf_failed`. The scheme itself is owned by [SECURITY.md](./SECURITY.md). |
| Requests from another site | A state-changing request that the browser marks as coming from another site (`Origin`, `Sec-Fetch-Site`) is refused with 403 `csrf_failed`, also without a session, for example at the login. |
| Cross-origin use | None in the recommended deployment: console and API share an origin, so no cross-origin resource sharing is configured. |
| Session lifetime | Fourteen days without a visit and thirty days in total (`CUSTOMER_SESSION_IDLE_TIMEOUT`, `CUSTOMER_SESSION_LIFETIME`; working defaults). A session can be revoked individually (section 4.4). It gets a new token after the second factor, a password change, and the confirmation or removal of a factor; the old token ends. |
| Second factor | TOTP is optional for customers. When a user has a confirmed TOTP factor, password login yields a session that is not complete: it can only call `POST /auth/login/mfa` and `POST /auth/logout`. It ends after 10 minutes, and after 10 wrong codes in a row, which also send the user an email. |
| Reauthentication | Issuing or widening an API key, and creating recovery codes or removing the factor, ask for the password again. When the user has a confirmed factor and this session gave its last code more than 10 minutes ago, they ask for a code too (422 on the field `code` without one). A recovery code is accepted for the two operations on the factor, not for keys. |
| Email verification | While the system setting `email_verification_required` is true (working default), a password login to an unverified address is refused with the ordinary 401 `invalid_credentials`. No email provider or sender domain is chosen (OD-12); in development, mail goes to a local catcher. |
| Enumeration safety | Registration, password-forgot and verification-resend answer identically whether or not the email address is known. The time is meant to tell nothing either: the last two do their work after the answer, and a registration takes at least half a second. Nobody has measured it over a network ([SECURITY.md](./SECURITY.md) section 4.1). A login gives one answer for an unknown address, a wrong password, an unverified address and a disabled user. |
| Throttling | Attempts are counted per account or address and per client network. The first ones are free; then the wait begins at one second and doubles. Working defaults: login 5 free attempts and at most 1 minute of waiting per address; password again or code 5 and at most 1 hour per user; registration and emails 3 and at most 15 minutes per address. Per network the wait is at most 15 minutes. The numbers and their reasons are owned by [SECURITY.md](./SECURITY.md) section 4.1. Throttled requests receive 429 `rate_limited` with `retry-after`. |
| Changes per minute | At most 60 `POST` and `PATCH` requests per user and minute with a complete session, counted by each process (a constant of the code; working default); then 429 `rate_limited`. A `DELETE` is never refused for this reason, so the owner of a stolen session can always end it. |

### 4.2 Errors: problem details

Errors follow RFC 9457. BDRouter adds extension members: `code` (a stable machine-readable string),
`request_id`, and, for some codes, the members named below the example.

Illustrative example:

```json
{
  "type": "urn:bdrouter:problem:validation_failed",
  "title": "The request is not valid.",
  "status": 422,
  "detail": "One field failed validation.",
  "code": "validation_failed",
  "request_id": "<request_id>",
  "errors": [
    {"field": "amount_micros", "message": "Must be a positive integer."}
  ]
}
```

The `type` value identifies the problem class and is not a link that clients should fetch. It is the URN
`urn:bdrouter:problem:<code>`, chosen in Phase 1 because no domain is assumed; it is not a web address on a
BDRouter domain unless the owner later decides so. The members `type`, `title`, `status`, `code` and `request_id` are
always there. `detail` says more about the occurrence where there is more to say. `errors` comes with
`validation_failed`, `resource_type` and `resource_id` with `idempotency_replay`, and `unmet` with
`activation_rule_not_met`: the list of the conditions that are not met (section 5.9).

The codes are the vocabulary of `management.yaml` and `admin.yaml` (API-Q21). They live in one Go package,
`apps/core/internal/platform/problem`, for both APIs. `idempotency_replay` is also used by
[BILLING_DESIGN.md](./BILLING_DESIGN.md) (idempotency map), SECURITY.md and DATABASE_SCHEMA.md.

| HTTP | `code` | Meaning |
|---|---|---|
| 400 | `malformed_request` | The body is not a JSON object in UTF-8, or it could not be read |
| 401 | `unauthenticated` | No valid session |
| 401 | `invalid_credentials` | Wrong email, password, code or token; deliberately unspecific |
| 403 | `mfa_required` | The session has not completed the second factor |
| 403 | `csrf_failed` | CSRF token missing or wrong, or a request from another site |
| 403 | `forbidden` | The principal may not perform this action. Admin API only, as long as every customer is the owner of the organization. |
| 403 | `reauthentication_required` | An edit would give an API key more rights, and the password is missing (section 4.6) |
| 403 | `self_approval_not_allowed`, `single_operator_cap_exceeded`, `guard_rail_exceeded` | Admin API only (section 5.14) |
| 404 | `not_found` | The endpoint or the resource does not exist, or the resource is not visible to the caller |
| 409 | `conflict` | The request conflicts with the current state; `detail` says how |
| 409 | `idempotency_replay` | Replay of a completed secret-bearing request; carries `resource_type` and `resource_id` |
| 409 | `idempotency_in_progress`, `idempotency_key_reused` | Section 2.7, rule 5 |
| 409 | `approval_not_pending`, `approval_precondition_failed` | Admin API only (section 5.14) |
| 409 | `activation_rule_not_met` | Admin API only: a model or a route does not start (sections 5.8 and 5.9); carries `unmet` |
| 413 | `request_too_large` | The request body is larger than the limit (section 2.1) |
| 422 | `validation_failed` | A field, a query parameter or a header failed validation; see `errors` |
| 429 | `rate_limited` | Throttled; see `retry-after` |
| 500 | `internal_error` | Unexpected failure |
| 503 | `service_unavailable` | A dependency is unavailable, or Core is too busy: too many password checks at once, a full mail queue, or an audit log or another row that somebody else kept locked for more than 3 seconds. Carries `retry-after` when a wait is known. |

An unverified address has no code of its own, because an answer that differs from a wrong password would tell a
stranger about the account. An endpoint that needs a code of its own later (such as
`duplicate_transaction_reference`, section 4.8) adds it to the files.

### 4.3 Authorization model

| Caller state | May call |
|---|---|
| Anonymous | The public catalog (section 4.10); `POST /auth/register`, `/auth/login`, `/auth/verify-email`, `/auth/verify-email/resend`, `/auth/password/forgot`, `/auth/password/reset` |
| Session awaiting the second factor | `POST /auth/login/mfa`, `POST /auth/logout` |
| Full session | Everything else under `/auth`, `GET /me`, `GET /orgs`, and the `/orgs/{org_id}/...` endpoints of organizations the user belongs to |

Every `/orgs/{org_id}/...` endpoint checks that the session's user is a member of that organization, before the
handler runs. Tests: `TestEveryOrganizationPathChecksTheMembership` and `TestNoOrganizationPathServesAnotherUser`
in `apps/core/internal/management`. In the first release the only member role is `owner` and every organization is
a personal one, so a member may do everything in the tables below. A request for an organization the user does not
belong to is answered with 404 `not_found`, so that the API does not reveal whether the organization exists.
Additional roles (admin, developer, billing, viewer) arrive with team organizations (Later), together with a role
and endpoint permission matrix.

In the endpoint tables that follow, the common errors (401 `unauthenticated`, 403 `csrf_failed`, 404
`not_found`, 422 `validation_failed`, 429 `rate_limited`) apply wherever they can occur and are not repeated;
the "Errors" column lists only the specific cases.

### 4.4 Auth endpoints

| Method and path | Purpose | Request fields | Response | Specific errors | Idempotency |
|---|---|---|---|---|---|
| `POST /auth/register` | Create a user, their personal organization and its wallet; send a verification email | `email`, `password`, `display_name` | 202 with a generic acknowledgement, identical whether or not the email was already registered | 422 for a password outside 12 to 128 characters | `Idempotency-Key`; stored response replayed |
| `POST /auth/login` | Start a session | `email`, `password` | 200: `mfa_required` (boolean) and `user`, which is `null` while the factor is missing; sets the session cookie and the device cookie | 401 `invalid_credentials`, also for an unverified address while verification is required | Not applicable (creates a session each time) |
| `POST /auth/login/mfa` | Complete login with the second factor | Exactly one of `code` (TOTP) and `recovery_code` | 200: `user`; the session is complete and gets a new token | 401 `invalid_credentials`; 409 when the login is complete already | Not applicable |
| `POST /auth/logout` | Revoke the current session | — | 204; clears the session cookie | — | A repetition finds no session (401) |
| `POST /auth/verify-email` | Confirm an email address | `token` (from the email), `password` (of the registration) | 204; sets the device cookie. It starts no session. | 401 `invalid_credentials` for an unknown, used or expired token and for a wrong password | Single use of the token; a wrong password does not use it up |
| `POST /auth/verify-email/resend` | Send a new verification email | `email` (or none when called with a session) | 202, generic | 422 without an address and without a session | Throttled |
| `POST /auth/password/forgot` | Send a password-reset email | `email` | 202, generic | — | Throttled |
| `POST /auth/password/reset` | Set a new password with a reset token | `token`, `new_password` | 204; all existing sessions of the user are revoked; sets the device cookie | 401 `invalid_credentials` for a bad token; 422 for the password | Single use of the token |
| `POST /auth/password/change` | Change the password of the signed-in user | `current_password`, `new_password` | 204; the current session gets a new token, every other session of the user is revoked, and an open reset link ends | 401 `invalid_credentials` | Not repeatable: the old password is gone |
| `POST /auth/mfa/totp/enroll` | Begin TOTP enrolment | `current_password` | 200: `secret` and `otpauth_uri`, shown once; the factor is unconfirmed and replaces an earlier unconfirmed one | 401 `invalid_credentials`; 409 when a confirmed factor already exists | **Secret-bearing**: replay returns 409 `idempotency_replay` |
| `POST /auth/mfa/totp/verify` | Confirm the enrolled factor | `code` | 204; the factor is confirmed and the session gets a new token | 401 `invalid_credentials`; 409 when no factor waits | Repeatable with a new code until it succeeds |
| `POST /auth/mfa/recovery-codes` | Generate a new set of recovery codes, invalidating the previous set | Re-authentication fields | 200: `recovery_codes`, ten of them, shown once | 401 `invalid_credentials`; 409 when no confirmed factor exists | **Secret-bearing**: replay returns 409 `idempotency_replay` |
| `DELETE /auth/mfa/totp` | Remove the TOTP factor and its recovery codes | Re-authentication fields | 204; the session gets a new token | 401 `invalid_credentials` | Repeatable: without a factor it changes nothing |
| `GET /auth/sessions` | List the user's active sessions | Pagination | `data[]`: `id`, `ip`, `user_agent`, `created_at`, `last_seen_at`, `expires_at`, `current` (boolean) | — | Read |
| `DELETE /auth/sessions/{id}` | Revoke one session | — | 204 | — | Repeatable |

Notes:

- Session tokens, password hashes, TOTP secrets (after enrolment) and recovery codes (after generation) are
  never returned by any endpoint.
- "Re-authentication fields" are `current_password` and, when section 4.1 asks for it, exactly one of `code` and
  `recovery_code`.
- The token of a verification email works for 24 hours, that of a reset email for one hour; each works once (working
  defaults). It stands in the fragment of the link, which a browser does not send to a server.
- The verification asks for the password so that the owner of a mailbox does not confirm the password of a stranger
  who registered the address. A registration that is repeated before the address was verified, and before the
  account was used, replaces the password and the name and ends the earlier links, as long as
  `email_verification_required` is true. A registration of any other known address changes nothing and sends its owner a
  notice.
- After the confirmation of a TOTP factor every other session has to give a code before its next request.
- A password reset does not remove the second factor. If the address was not verified, the reset verifies it,
  removes a second factor and revokes the API keys of the account, because nobody knows who made them. The email
  that follows names the keys that still work.
- Password change and password reset revoke every other session of the user; the rule is owned by
  [SECURITY.md](./SECURITY.md) (section 4.1).
- Sign-up by phone number or SMS is not part of the first release unless the owner decides otherwise (OD-12).
- Tests: `apps/core/internal/management/auth_http_integration_test.go`, `apps/core/internal/identity`, and
  `TestSignUp` in `tests/e2e/access_test.go`, which goes from the registration to a billed request.

### 4.5 Profile, organizations and notification settings

| Method and path | Purpose | Request fields | Response | Specific errors | Idempotency |
|---|---|---|---|---|---|
| `GET /me` | The signed-in user and their organizations | — | `user`: `id`, `email`, `email_verified_at`, `display_name`, `status`, `mfa_enabled`, `created_at`; `organizations[]`: `id`, `name`, `slug`, `type`, `role` | — | Read |
| `GET /orgs` | Organizations the user belongs to (exactly one in the first release) | Pagination | `data[]` of organization objects | — | Read |
| `GET /orgs/{org_id}` | One organization | — | `id`, `name`, `slug`, `type` (`personal`), `status` (`active`, `suspended`, `closed`), `country`, `billing_email`, `limits` (read-only: `rpm_limit`, `tpm_limit`, `max_concurrent_requests`), `created_at`, `updated_at` | — | Read |
| `PATCH /orgs/{org_id}` | Edit organization details | Any of `name`, `country`, `billing_email` | The updated organization | — | Repeatable |
| `GET /orgs/{org_id}/notification-settings` | Read notification settings | — | `low_balance_enabled`, `billing_emails[]`, `low_balance_last_sent_at` | — | Read |
| `PATCH /orgs/{org_id}/notification-settings` | Edit notification settings | Any of `low_balance_enabled`, `billing_emails[]` | The updated settings | — | Repeatable |

Notes:

- Organization limits are set by staff (section 5.11) and are shown to the customer read-only. `null` means the
  default of the platform (section 3.11), which this endpoint does not name.
- In a `PATCH`, a field that is left out keeps its value. `null` clears `country` and `billing_email` and is
  refused for every other field. `country` is a code of two capital letters. `billing_emails` holds at most 10
  addresses.
- The low-balance threshold is stored on the wallet (`low_balance_threshold_micros`). Which endpoint lets the
  customer change it is open (API-Q8); the proposal is to accept it in the notification settings.
- A low-balance notice is to be sent at most once per crossing; `low_balance_last_sent_at` is what de-duplicates it.
  Phase 3 stores the settings and sends no such notice yet.
- Later: `POST /orgs` (create a team organization), member management and invitations.

### 4.6 API keys

The API key object never contains the secret:

| Field | Meaning |
|---|---|
| `id`, `name`, `created_by`, `created_at` | Identity of the key record |
| `key_prefix`, `last4` | What the console shows so that a user can recognise a key |
| `status` | `active`, `revoked` or `expired`. A key past its `expires_at` is shown as `expired` at once. |
| `scopes[]` | Subset of `inference`, `models.read` |
| `allowed_models[]` | Model slugs this key may use, 1 to 100; `null` means all models available to the organization |
| `allowed_ips[]` | CIDR ranges the key may be used from, 1 to 100; `null` means any |
| `rpm_limit`, `tpm_limit` | Optional per-key rate limits; `null` means only the organization limits apply |
| `expires_at`, `last_used_at`, `revoked_at` | Lifecycle timestamps; `last_used_at` is updated asynchronously and may lag |

| Method and path | Purpose | Request fields | Response | Specific errors | Idempotency |
|---|---|---|---|---|---|
| `GET /orgs/{org_id}/api-keys` | List keys, including revoked ones | Pagination; optional `status` filter | `data[]` of key objects | — | Read |
| `POST /orgs/{org_id}/api-keys` | Create a key | `name`, `current_password`, `code` when section 4.1 asks for it; optional `scopes[]` (default: both), `allowed_models[]`, `allowed_ips[]`, `rpm_limit`, `tpm_limit`, `expires_at` | 201: the key object plus `key`, the full key string, **shown once** | 401 `invalid_credentials`; 409 when the organization has the largest number of active keys; 422 for unknown scopes, unknown model slugs or invalid CIDR ranges | **Secret-bearing**: replay returns 409 `idempotency_replay` with the key id and without the secret |
| `GET /orgs/{org_id}/api-keys/{key_id}` | One key | — | Key object | — | Read |
| `PATCH /orgs/{org_id}/api-keys/{key_id}` | Edit a key | Any of `name`, `scopes[]`, `allowed_models[]`, `allowed_ips[]`, `rpm_limit`, `tpm_limit`, `expires_at`; `current_password` (and `code`) when the key gets more rights | The updated key object | 403 `reauthentication_required` when it gets more rights and the password is missing; 409 when the key is revoked or expired | Repeatable |
| `DELETE /orgs/{org_id}/api-keys/{key_id}` | Revoke a key. The record is kept with status `revoked`. | — | 204 | — | Repeatable |
| `POST /orgs/{org_id}/api-keys/{key_id}/rotate` | Replace a key | `current_password`, `code` when section 4.1 asks for it | 201: the successor key object plus `key`, **shown once** | 401 `invalid_credentials`; 409 when the key is revoked or expired | **Secret-bearing**: replay returns 409 `idempotency_replay` with the id of the successor |

Notes:

- Changes to a key (revocation, limits, allow-lists) take effect within the 30-second bound of section 3.1,
  normally at once.
- An organization may have `MAX_ACTIVE_API_KEYS_PER_ORG` active keys (100; working default). Revoked and expired
  keys do not count, and a rotation works at the limit.
- An edit gives a key more rights when it adds a scope, a model or an address range, raises or removes a limit,
  removes the expiry date or moves it to a later time, or lifts a restriction. Everything else needs no password.
- Rotation creates a new record with a new id and a new `key_prefix` and the same settings. The old key is revoked
  in the same transaction; there is no overlap (API-Q9, working default).
- Creating and rotating a key send the user an email with the name and the prefix of the key.
- Per-key spend limits are Later.
- Tests: `apps/core/internal/management/keys_http_integration_test.go` and `apps/core/internal/apikeys`.

### 4.7 Wallet and transactions

Not built.

| Method and path | Purpose | Request fields | Response | Specific errors | Idempotency |
|---|---|---|---|---|---|
| `GET /orgs/{org_id}/wallet` | Current wallet state | — | `id`, `currency`, `balance_micros`, `reserved_micros`, `available_micros`, `non_refundable_micros`, `low_balance_threshold_micros`, `status` (`active`, `frozen`, `closed`), `updated_at` | — | Read |
| `GET /orgs/{org_id}/wallet/transactions` | Posted ledger transactions that changed this wallet | Pagination; optional `type`, `from`, `to` | `data[]`: `id`, `type`, `direction` (`debit` or `credit`), `amount_micros`, `currency`, `balance_after_micros`, `description`, `reference_type`, `reference_id`, `posted_at` | — | Read |

Field meanings (the model is owned by [BILLING_DESIGN.md](./BILLING_DESIGN.md)):

| Field | Meaning |
|---|---|
| `balance_micros` | The posted ledger balance. It can be negative only through a settlement overage, a late capture or a chargeback. |
| `reserved_micros` | The sum of holds for requests in flight. Holds are not ledger entries (ADR-09) and therefore never appear in the transaction list. |
| `available_micros` | `balance_micros` minus `reserved_micros`: what new requests can draw on. Refunds are limited further, to this amount minus `non_refundable_micros`. |
| `non_refundable_micros` | The part of the balance that cannot be refunded: goodwill credits and credit-direction adjustments, unless their approval marked them refundable. It is consumed first. |
| `status` | `active`, `frozen` or `closed`. While the wallet is frozen or closed, inference requests are refused with 403 `wallet_inactive`, whatever the balance (section 3.9.3). |
| Transaction `type` | One of `usage_capture`, `topup`, `refund`, `chargeback`, `adjustment`, `goodwill_credit`, `writeoff`, `reversal` (the types that can touch a customer wallet). |
| `reference_type`, `reference_id` | What the transaction relates to, for example an inference request or a top-up. |

A request whose charge is zero posts no transaction. Because holds are released without a ledger entry, the
balance moves only when a request settles, while the available amount moves as soon as a request starts. Receipt
and invoice endpoints are not designed; they depend on the tax and invoicing decision (OD-05).

### 4.8 Top-ups as manual claims

Not built.

No payment gateway is chosen or assumed (ADR-22, OD-04). The launch payment path is the **manual top-up claim**:
the customer pays outside BDRouter by bank transfer or mobile financial service (MFS), then files a claim with
the transaction reference; staff check the claim against the statement and approve or reject it. Only an
approved claim credits the wallet.

```mermaid
stateDiagram-v2
  [*] --> pending: customer files a claim
  pending --> succeeded: staff verify and approve, wallet credited
  pending --> rejected: staff reject with a reason
  succeeded --> [*]
  rejected --> [*]
```

Top-up object:

| Field | Meaning |
|---|---|
| `id`, `created_at`, `updated_at` | Identity of the payment intent |
| `provider` | `manual` for claims; a gateway code Later |
| `method` | `bank_transfer` or `mfs_manual` for claims |
| `status` | `pending`, `succeeded` or `rejected` for claims. The full set, used by gateway payments Later, is `initiated`, `pending`, `needs_review`, `succeeded`, `failed`, `cancelled`, `expired`, `rejected`. |
| `charged_micros`, `credit_micros`, `tax_micros`, `currency` | What the payer paid, what the wallet receives, and the tax part; `charged_micros = credit_micros + tax_micros`. Tax is zero unless the owner decides otherwise (OD-05). |
| `payer_reference` | The paying account or number as stated by the customer |
| `transaction_reference` | The bank or MFS transaction id as stated by the customer (stored as `payment_intents.provider_reference`; unique per `(provider, method)` among intents that are not `rejected`, `cancelled` or `expired`) |
| `merchant_reference` | Core's unique reference for this intent |
| `rejected_reason`, `reviewed_at` | Set by the staff decision |

| Method and path | Purpose | Request fields | Response | Specific errors | Idempotency |
|---|---|---|---|---|---|
| `POST /orgs/{org_id}/topups` | File a manual top-up claim | `method` (`bank_transfer` or `mfs_manual`), `amount_micros`, `currency`, `payer_reference`, `transaction_reference` | 201: the top-up object with status `pending` | 409 `duplicate_transaction_reference` when a claim that is not rejected, cancelled or expired already holds the same reference for the same method, in any organization; 422 for an amount outside the permitted range or a currency other than the wallet's; 429 when the organization's claim rate limit is reached | `Idempotency-Key`; stored response replayed. Independently, one transaction reference can credit only once. |
| `GET /orgs/{org_id}/topups` | List top-ups | Pagination; optional `status` | `data[]` of top-up objects | — | Read |
| `GET /orgs/{org_id}/topups/{id}` | One top-up | — | Top-up object | — | Read |

Notes:

- A claim is a statement by the customer, not a payment. Nothing is credited until staff approval posts the
  top-up to the ledger.
- The duplicate-reference error is deliberately the same whether the earlier claim belongs to this organization
  or to another one.
- A rejected claim does not block its transaction reference: the customer files a corrected claim with the same
  reference. A claim whose amount differs from what staff verify on the statement is rejected with a reason
  (section 5.15), and a corrected claim is the way to proceed.
- The minimum top-up amount is an owner decision (OD-04). Where the customer finds the account to pay into, and
  whether that information is served by the API, is open (API-Q10).
- A customer cannot withdraw a pending claim in the first release (API-Q11).
- Gateway checkout (Later) will extend this group and use the remaining statuses; its shape depends on the
  gateway the owner selects. A browser return from a gateway may trigger a server-side confirmation but never a
  credit by itself (section 6).

### 4.9 Usage and requests

Not built.

| Method and path | Purpose | Request fields | Response | Specific errors | Idempotency |
|---|---|---|---|---|---|
| `GET /orgs/{org_id}/usage` | Aggregated usage and rejection counts | `from`, `to`, `granularity` (`hour` or `day`), optional `group_by` and filters over `api_key_id`, `model`, `endpoint`, `billing_mode` | `data[]` of usage buckets; `rejections[]` of rejection counts | 422 for a range that is too long for the granularity | Read |
| `GET /orgs/{org_id}/requests` | Request history | Pagination; optional `from`, `to`, `api_key_id`, `model`, `status`, `outcome` | `data[]` of request objects (summary form) | — | Read |
| `GET /orgs/{org_id}/requests/{id}` | One request by its `request_id` | — | Request object | — | Read |

Usage bucket: `bucket_start`, the requested grouping dimensions, and the measures `requests`, `errors`,
`cancelled`, `input_tokens`, `output_tokens`, `cached_read_tokens`, `cached_write_tokens`, `reasoning_tokens`,
`charge_micros`, `currency`, `latency_ms_sum`, `ttfb_ms_sum`.

Rejection count: `bucket_start`, `api_key_id` (may be `null`), `error_code`, `count`. These count the requests
that were refused before a hold was placed (400, 401, 402, 403, 404, 413, 429, and 503 raised before a hold
exists: drain mode, pricing unavailable, model unavailable) and are therefore not in the request history. They
are approximate by design.

Request object:

| Field group | Fields |
|---|---|
| Identity | `id` (the `request_id`), `api_key_id`, `model` (slug), `endpoint` (`chat_completions`, `embeddings`), `stream`, `billing_mode` (`managed`; `byok` Later) |
| State | `status` (`reserved`, `in_flight`, `settling`, `settled`, `released`), `outcome` (`success`, `upstream_error`, `gateway_error`, `platform_error`, `client_cancelled`, `timeout`, `content_filtered`, `abandoned`, or `null` while running), `http_status`, `error_type`, `error_code` |
| Timing | `started_at`, `first_byte_at`, `completed_at`, `duration_ms`, `ttfb_ms` |
| Usage | `input_tokens`, `output_tokens`, `cached_read_tokens`, `cached_write_tokens`, `reasoning_tokens`, `total_tokens`, `usage_source` (`provider_reported`, `gateway_reported`, `gateway_estimated`, `core_estimate`, `none`), `estimated` (boolean) |
| Money | `output_cap`, `hold_micros`, `charge_micros`, `overage_micros`, `currency`, `list_price_usd`, `fx_rate` |

Notes:

- Usage and money fields are `null` until the request is settled. A request in status `settling` is waiting for
  usage evidence; its charge appears when settlement completes.
- A request whose hold expired without usage evidence is shown as `released` with outcome `abandoned`. If
  evidence arrives afterwards the charge is captured late and the request moves from `released` to `settled`;
  this is the only case in which a `released` request changes status.
- `input_tokens` is the gross prompt token count: it includes `cached_read_tokens` and `cached_write_tokens`,
  which are sub-counts and must not be added to it. `output_tokens` includes `reasoning_tokens`. The same holds
  for usage buckets.
- `list_price_usd` is a reporting value rounded half up to ten decimal places; the charge is not computed from
  it.
- `estimated: true` marks the rare charges that are not based on provider-reported usage (ADR-15).
- Aggregates are derived data, recomputed in the background, and can lag behind the request history by a short
  time. The request history and the wallet transactions are the records to rely on.
- Internal fields are not exposed to customers: the upstream attempt id, the gateway instance, upstream status
  and retry counts, provider cost and absorbed cost.
- No prompt or response content is stored by BDRouter (ADR-25), so no endpoint can return it.
- How long request history is retained is an owner decision (OD-14).

### 4.10 Public catalog

**Phase 4** built these endpoints. No page of the customer console uses them yet.

These endpoints need no authentication, read no cookie and are cacheable. They are the data source of the public
marketplace pages. In the first release "marketplace" means a public catalog of models with prices, operated by
BDRouter only; anything beyond that is an owner decision (OD-09).

| Method and path | Purpose | Request fields | Response |
|---|---|---|---|
| `GET /catalog/models` | List public models, newest first | Optional filters `modality`, `provider` (the slug), `family` (the whole name); pagination | `data[]` of catalog model objects |
| `GET /catalog/models/{slug...}` | One public model; the slug may contain a slash (section 2.2) | — | Catalog model object; 404 `not_found` for a model that the list does not show |
| `GET /catalog/providers` | List providers that have listed models, ordered by slug, on one page | — | `data[]`: `slug`, `display_name` |

Catalog model object:

| Field group | Fields |
|---|---|
| Identity | `slug`, `display_name`, `description`, `family`, `modality` (`chat` or `embedding`; only chat models are listed today), `status` (always `active`) |
| Provider | `provider`: `slug`, `display_name` |
| Capabilities | `capabilities`: `streaming`, `sampling`, `tools`, `forced_tool_choice`, `json_object`, `json_schema`, `vision`, `prompt_caching` and the list `reasoning_efforts`; `context_window` (can be `null`), `max_output_tokens`, `default_output_cap` |
| Price | `pricing`: `input_usd_per_mtok`, `output_usd_per_mtok`, `cached_read_usd_per_mtok`, `cached_write_usd_per_mtok`, `per_request_usd`, `effective_from`; `null` for a model that has no price in force |

Rules:

- The list has the same models as `GET /v1/models` (section 3.8.2): public chat models with status `active` and an
  active route. How a `private` model is made available to particular organizations is not defined for the first
  release; it is served to nobody (API-Q12).
- `capabilities` says what a request can use today (section 3.3). A form that is closed for every model is not shown,
  whatever staff wrote into the catalog. A name that is missing means no.
- `max_output_tokens` is the smaller of the model's maximum and the platform-wide cap, and `default_output_cap` is never
  above it.
- A model without a price stays listed with `pricing` `null`. Chat answers 503 `pricing_unavailable` for it.
- Prices are the public list prices in USD per 1,000,000 tokens. When a model is priced as cost plus a markup,
  the catalog shows the resulting list price and never the provider cost or the markup. The exchange rate, the name of
  the model at the provider, the name of the gateway and the result of a probe are not shown either.
- The amount charged in the wallet currency is the list price converted at the exchange rate in force when the
  request is made ([BILLING_DESIGN.md](./BILLING_DESIGN.md)). Whether the catalog also publishes the current rate
  or indicative prices in the wallet currency is open (API-Q13, tied to OD-01).
- Answers carry a strong `etag` and `cache-control: public, max-age=60`; a request with `if-none-match` can get 304.
  Errors carry `no-store`. A wrong filter is 422, and a catalog that cannot be read is 503 with `retry-after`.
- Core answers from memory. A change, also a price that takes effect, can appear 10 seconds later, up to 70 seconds
  later while the database cannot be read, and 60 seconds more in a cache. These are working defaults.
- The endpoints have no limit of their own per client address (API-Q29).
- Test: `TestPublicCatalog` in `apps/core/internal/management/catalog_integration_test.go`.

### 4.11 Later groups

| Group | Paths | Depends on |
|---|---|---|
| Organization creation | `POST /orgs` | Team organizations |
| Members and invitations | Under `/orgs/{org_id}`; paths not designed | Team organizations |
| BYOK credentials | `/orgs/{org_id}/byok-credentials` | OD-08 (whether to offer BYOK and its fee model) |
| Provider settings | `/orgs/{org_id}/provider-settings/{provider}` | OD-08 |
| Gateway checkout and return | Not designed | OD-04 (payment gateway) |

BYOK credential creation will be a secret-bearing endpoint in the sense of section 2.7, and a credential
starting with `sk-bf-` will be refused at registration (ADR-23; BF-68, Verified (tag): the gateway never treats
such a value as a customer key and consumes it as one of its own virtual keys instead).

---

## 5. Admin API

Base: `{ADMIN_BASE_URL}/admin/v1`. All paths in this section are relative to that base.

The Admin API's resource groups, the operations in each group, the roles, and the rules on which writes need a
second person are shared with [SECURITY.md](./SECURITY.md), [BILLING_DESIGN.md](./BILLING_DESIGN.md) and
[DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md). One literal path, `POST /routes/{id}/probe`, is also named in
[ARCHITECTURE.md](./ARCHITECTURE.md). The other paths below are this document's proposed mapping of those groups
onto REST resources and become final when the phase that implements a group adds it to `admin.yaml`. Operations
that those documents require but that have no endpoint yet are listed in section 9 (API-Q15) instead of being invented
here.

**Phase 3** built sections 5.4, 5.5, 5.11 to 5.14, 5.16 (without `GET /usage`) and 5.18. **Phase 4** built sections 5.6 to
5.10, 5.19 and 5.20. The other endpoint groups are marked "Not built". The API runs in development only. The staff
console has screens for the groups of Phase 4 as well.

The Admin API and the operator commands use a database role of their own, `bdrouter_staff`. The processes that serve
customers use `bdrouter_app`, which has no right on the tables of staff and only reads what staff decide. In turn the
Admin API can read no password hash, key hash or second factor of a customer, and it cannot change a balance or the
ledger. Since Phase 4 the `worker` has a role of its own too, `bdrouter_worker`; `edge` and `api` still share
`bdrouter_app`, which can write the balance column of a wallet. What is open there is in [SECURITY.md](./SECURITY.md),
section 9.1.

### 5.1 Listener, staff session and TOTP

| Aspect | Design |
|---|---|
| Listener | `bdrouter admin` serves the Admin API on its own listener. The public reverse proxy does not route to it by default; staff reach it through a VPN or an IP allow-list (ADR-30). |
| Identity | Staff users are separate from customer users: separate tables, separate sessions, separate keys, a separate cookie name (ADR-31). A customer session or an API key is never accepted. |
| Second factor | TOTP is mandatory. A staff session is usable only after the TOTP step. Until then it can only complete the login, set up the first factor, or log out, and it ends after 10 minutes. |
| Sessions | The cookie is `__Host-bdrouter_staff_session`: `HttpOnly`, `Secure`, `SameSite=Strict`, `Path=/`. A session ends after 30 minutes without a visit and after 12 hours (`STAFF_SESSION_IDLE_TIMEOUT`, `STAFF_SESSION_LIFETIME`; working defaults), is revocable, and its token is stored hashed. The CSRF header `x-csrf-token` and the refusal of requests from another site are as in section 4.1. The role is read from the database with every request. |
| Throttling | As in section 4.1, with counters of their own. After 10 wrong codes in a row the sessions that wait for the factor end and an alert is raised. After 50 no code is accepted until an operator has reset the password. |
| Roles | A fixed set: `owner`, `finance`, `support`, `catalog`, `readonly` (section 5.2). No custom roles in the first release. |
| First staff user | Created from the command line (`bdrouter staff create`), not through the API. `bdrouter staff reset-password` and `reset-totp` help somebody who is locked out: both print a new password and end every session, and the second one also removes the factor and the recovery codes. The API has no endpoint for either. |
| Impersonation | Not offered. Staff cannot act as a customer in the first release. |
| Audit | Every write is recorded in the append-only, hash-chained audit log with actor, target, and redacted before and after values (section 5.18). Reading customer data is recorded too (sections 5.11 to 5.13 and 5.16), except a list of wallets or requests that no filter ties to an organization; without its audit row the data is not returned. Reads of the catalog, prices, rates, settings and gateway health are not recorded, because they show no customer data. |
| Waiting for a lock | A write waits at most 3 seconds for a row that somebody else has locked, then answers 503 `service_unavailable` with `retry-after` (a constant of the code; working default). Test: `TestStaffDoNotWaitForeverForTheEdge` in `apps/core/internal/admin/locks_integration_test.go`. |
| Slow reads | A `GET` that takes longer than 15 seconds is ended with 503 `service_unavailable` (a constant of the code; working default). |
| Maker-checker | Financially sensitive writes do not take effect directly. They create an approval request that a second staff user must approve (section 5.3). The one exception is the review of a customer-filed top-up claim, where the customer is the maker and one staff user with the finance capability decides (sections 5.3 and 5.15). |
| Errors, pagination, idempotency | As the Management API: problem details (section 4.2), cursor pagination (section 2.6), `Idempotency-Key` on `POST` (section 2.7). |

### 5.2 Roles and permission matrix

The matrix is fixed for the first release. **Phase 3** has the rows for staff users, organizations, wallets (view),
requests and the audit log, and the groups "Users" and "Approvals" of the second table. **Phase 4** adds the rows for
system settings, for the catalog, routes and probes, and for prices and FX, and the group "Gateway health".
`admin.yaml` holds what is built as `x-bdrouter-permissions`; tests compare it with the code
(`TestTheMatrixIsThatOfTheContract`) and try every role on every endpoint
(`TestEveryRoleOnEveryEndpointWithRealSessions`).

| Capability | owner | finance | support | catalog | readonly |
|---|---|---|---|---|---|
| Staff users and roles | write | — | — | — | — |
| System settings, drain mode (change; two raises need an approval) | write | approve | — | — | read |
| Catalog, routes, probes | write | read | read | write | read |
| Prices and FX (request) / (approve) | both | both | read | request only | read |
| Orgs: view / suspend / limits | all | view | all | view | view |
| Wallets and ledger (view) | yes | yes | yes | — | yes |
| Manual top-up verify, adjustments, refunds (request / approve) | both | both | request only | — | — |
| Requests and usage search | yes | yes | yes | yes | yes |
| Reconciliation runs and items | write | write | read | read | read |
| Audit log | read | read | — | — | read |

An approver must be a different person from the requester, except in single-operator mode (section 5.3).

Four endpoint groups are not named in the matrix. This document maps them as follows, to be confirmed
(API-Q14). The rows for users, approvals and gateway health are built in this form:

| Group | Mapped to matrix row | Result |
|---|---|---|
| Users (view, disable) | Orgs: view / suspend / limits | View: all roles. Disable: `owner`, `support`. |
| Payments and refunds (list, view) | Wallets and ledger (view) | `owner`, `finance`, `support`, `readonly` |
| Approvals (list, view) | The row of the approval's kind | A staff user sees the approvals of the kinds they may read, request or approve: `price_change`, `fx_change` and `org_limit_change` for all roles; `setting_change` for `owner`, `finance` and `readonly`; `manual_topup`, `wallet_adjustment`, `goodwill_credit` and `refund` for `owner`, `finance` and `support`. A request of another kind is answered with 404. |
| Gateway health | Catalog, routes, probes (read) | All roles |

A request by a role that lacks the capability is refused with 403 `forbidden` and recorded as a security event.

### 5.3 Which writes create an approval request

An approval request records the exact change (`payload`), an optional amount, a mandatory reason, the requester
and, once decided, the approver. It has the statuses `pending`, `approved`, `rejected`, `cancelled` and
`expired`. The change is applied only at approval, in the same database transaction as the decision, and every
ledger transaction of type `adjustment`, `goodwill_credit`, `refund`, `writeoff`, `reversal` or `chargeback`,
and every staff-entered `topup`, references its approved request (invariant I9); a `topup` that follows a
customer-filed claim is covered by invariant I6.

**Phase 3** built the mechanism and the kind `org_limit_change`. **Phase 4** added `price_change`, `fx_change` and
`setting_change`. Requests of the other kinds can neither be made nor decided through the API: a decision on one is
refused with 403 `forbidden`.

| Write | Approval kind | Created by | May request | May approve | Effect when approved |
|---|---|---|---|---|---|
| New provider price version | `price_change` | `POST /provider-prices` | `owner`, `finance`, `catalog` | `owner`, `finance` | Inserts the new version and closes the previous one |
| New model price version | `price_change` | `POST /model-prices` | `owner`, `finance`, `catalog` | `owner`, `finance` | Same |
| New FX rate version | `fx_change` | `POST /fx-rates` | `owner`, `finance`, `catalog` | `owner`, `finance` | Inserts the new rate and closes the previous one |
| Organization limit change | `org_limit_change` | `PUT /orgs/{org_id}/limits` | `owner`, `support` | `owner`, `support` (as built; API-Q14) | Updates the organization's limits |
| Raising `price_guard_rail_bps` or `single_operator_daily_cap_micros` | `setting_change` | `PUT /system-settings/{key}` | `owner` | `owner`, `finance` | Sets the new value. Always needs two people. |
| Refund | `refund` | `POST /payments/{id}/refunds` | `owner`, `finance`, `support` | `owner`, `finance` | Posts the refund to the ledger |
| Staff-entered manual top-up (no customer claim) | `manual_topup` | Endpoint not yet placed (API-Q15) | `owner`, `finance`, `support` | `owner`, `finance` | Posts the top-up to the ledger |
| Wallet adjustment | `wallet_adjustment` | Endpoint not yet placed (API-Q15) | `owner`, `finance`, `support` | `owner`, `finance` | Posts the ledger type named in the payload (`adjustment`, or a staff-initiated `writeoff`, `reversal` or `chargeback`) with its mandatory reason. A credit-direction adjustment increases `non_refundable_micros` unless the payload explicitly marks it refundable. |
| Goodwill credit | `goodwill_credit` | Endpoint not yet placed (API-Q15) | `owner`, `finance`, `support` | `owner`, `finance` | Posts a credit that increases `non_refundable_micros` unless the payload explicitly marks it refundable. |

`payout` and `refund_payout` are bookkeeping of the payment gateway phase (reconciliation R5); their approval
path is decided then. The manual refund payout made before a gateway exists is fixed at the start of Phase 6,
before refunds are built (Q16 of [BILLING_DESIGN.md](./BILLING_DESIGN.md)).

Writes that take effect immediately (audited, no approval): staff user management (which raises an alert), catalog
edits (providers, provider models, models, routes) and probes, organization suspension, user disabling,
reconciliation item status, system settings including drain mode (except the two raises above), and the withdrawal of a
price or rate version that has not begun (section 5.10).

Further rules:

- **Review of a customer's top-up claim** is one staff decision by a staff user with the finance capability,
  that is, a role holding the approve half of the top-up capability (`owner`, `finance`); the staff verification
  is the only staff decision (section 5.15). The customer is the maker and that one staff user is the checker.
  The review creates no approval request: it is recorded on the payment intent (`reviewed_by_staff_id`,
  `reviewed_at`, `verified_amount_micros`, `verified_at`, `rejected_reason`) and in the audit log, and it
  appears in the daily review list. The resulting `topup` is covered by invariant I6, not by I9.
- **Guard rails on prices and FX.** Every provider price, model price and FX version requires an approved
  approval request; no version takes effect on the requester's own authority. A change beyond the configured
  percentage (a system setting) can never be approved under the single-operator exception: it needs a second,
  different staff user. Phase 4 built this: the setting is `price_guard_rail_bps` (500, that is 5 %; working default),
  and section 5.10 lists every reason that needs a second person. That two people are needed is a rule of Core. The
  database checks that a version has an approved request, not that two people made it.
- **Single-operator mode.** While exactly one active staff user exists, that user may approve their own requests.
  Such approvals are marked `single_operator`, are limited by a per-day amount cap (system setting
  `single_operator_daily_cap_micros`; 0 as the working default, so no amount at all), and appear in a daily review
  list. This is a temporary exception; staffing for maker-checker is an owner decision (OD-17). It never applies to
  a price or FX change beyond the guard-rail percentage, nor to a `setting_change`.
- **Settling period.** For seven days after somebody created, enabled, disabled or gave a role to an account in the
  Admin API, no approval between two people counts in which it is the requester or the approver. It can still request,
  reject and cancel. For seven days after an account was disabled there, nobody approves an own request either. Without
  this rule one owner could make or remove the second person. An account that was made on the command line is settled at
  once. The period is a constant of the code; working default.
- **Expiry.** A pending request ends after `approval_lifetime_hours` (system setting; 168 hours, working default).
  From then on it cannot be decided; a job of the worker gives it the status `expired`.
- A write that creates an approval request answers 202 with the approval object in status `pending`. It accepts
  `Idempotency-Key`, and its response contains no secret, so a replay returns the stored response.

### 5.4 Auth

| Method and path | Purpose | Request fields | Response | Roles |
|---|---|---|---|---|
| `POST /auth/login` | First step of staff login | `email`, `password` | 200: `mfa_required: true` and `totp_confirmed`; sets the staff session cookie in a state that only allows the TOTP step. With `totp_confirmed: false` that step is to set up the factor. | Anonymous |
| `POST /auth/mfa` | Second step | Exactly one of `code` (TOTP) and `recovery_code` | 200: the staff user; the session becomes usable and its token is rotated. 409 when the login is complete already or no factor is confirmed yet. | Session awaiting TOTP |
| `POST /auth/mfa/totp/enroll` | Begin to set up the first factor | — | 200: `secret` and `otpauth_uri`, shown once; replaces an unconfirmed secret. 409 with a confirmed factor. | Session awaiting TOTP |
| `POST /auth/mfa/totp/verify` | Confirm the factor and complete the login | `code` | 200: the staff user; the session becomes usable and its token is rotated | Session awaiting TOTP |
| `POST /auth/mfa/recovery-codes` | Replace the own recovery codes | `current_password`, and `code` or `recovery_code` when the last code of this session is older than 10 minutes | 200: `recovery_codes`, ten of them, shown once | Any |
| `POST /auth/password/change` | Change the own password | `current_password`, `new_password` | 204; the session gets a new token and every other own session is revoked | Any |
| `GET /auth/sessions` | List the own sessions | Pagination | `data[]` as in section 4.4 | Any |
| `DELETE /auth/sessions/{id}` | Revoke an own session | — | 204; 404 for a session that has ended already | Any |
| `POST /auth/logout` | Revoke the current staff session | — | 204 | Any, also before the TOTP step |
| `GET /me` | The signed-in staff user | — | `id`, `email`, `role`, `status`, `last_login_at`, and `permissions[]` of the role | Any |

Errors are deliberately unspecific (401 `invalid_credentials`) and attempts are throttled. A new staff user signs
in with the password that the owner hands over and sets up the factor within that login. A confirmed factor can be
removed only on the command line (section 5.1). Tests: `apps/core/internal/staff/login_integration_test.go`.

### 5.5 Staff users

| Method and path | Purpose | Request fields | Response | Roles |
|---|---|---|---|---|
| `GET /staff` | List staff users | Pagination; optional `role`, `status` | `data[]` of staff objects | `owner` |
| `POST /staff` | Create a staff user | `email`, `role` | 201: staff object plus `initial_password`, which Core generates and which is **shown once** (secret-bearing, section 2.7). 409 when a staff user has the address. | `owner` |
| `GET /staff/{id}` | One staff user | — | Staff object | `owner` |
| `PATCH /staff/{id}` | Change role or status | Any of `role`, `status` (`active`, `disabled`) | Updated staff object; the user's sessions are revoked | `owner` |

Staff object: `id`, `email`, `role`, `status`, `totp_confirmed` (boolean), `last_login_at`, `created_at`,
`updated_at`. Password hashes and TOTP secrets are never returned. Staff users are disabled, not deleted, so that
the audit log keeps its references. A change that would leave no active `owner` is refused with 409. Every creation
and change raises an alert (`bdrouter_staff_alerts_total`, event `access_changed`) and starts the settling period
of section 5.3. The list and the single view are not recorded in the audit log.

### 5.6 Providers

These endpoints edit Core's catalog only. They never change the gateway: providers, platform keys and routing
profiles of the gateway are declared in a configuration file that is deployed with it (ADR-29), and Core never
writes to the gateway. A provider record in Core must name a provider that the gateway configuration declares
(`gateway_provider_name`); the route probe of section 5.9 is what proves that the two agree.

The four groups of sections 5.6 to 5.9 are audited, have no `DELETE`, and take `Idempotency-Key` on creation.

| Method and path | Purpose | Request fields | Response | Roles |
|---|---|---|---|---|
| `GET /providers` | List providers | Pagination; optional `status` | `data[]` of provider objects | All |
| `POST /providers` | Create a provider record | `slug`, `display_name`, `gateway_provider_name`, `kind` (`builtin`, `custom`) | 201: provider object. 409 `conflict` when the slug or the name in the gateway is taken. | `owner`, `catalog` |
| `GET /providers/{id}` | One provider | — | Provider object | All |
| `PATCH /providers/{id}` | Edit or disable | Any of `display_name`, `status` (`active`, `disabled`) | Updated provider object with `stopped_routes`, the ids of the routes that this change stopped | `owner`, `catalog` |

Provider object: the request fields plus `id`, `status`, `created_at`, `updated_at`. The slug, the kind and the name
in the gateway never change: another name there is another provider, about which nothing is verified. Disabling a
provider stops its active routes at once; enabling it again starts none. The column `byok_supported` exists, but no
endpoint shows or sets it. No endpoint accepts, stores or returns a provider API key: platform keys live only in the
gateway's deployment secrets.

### 5.7 Provider models

A provider model is one upstream model at one provider, with the facts Core needs to bound and bill requests.

| Method and path | Purpose | Request fields | Response | Roles |
|---|---|---|---|---|
| `GET /provider-models` | List | Pagination; optional `provider_id`, `modality`, `status` | `data[]` | All |
| `POST /provider-models` | Create | `provider_id`, `upstream_model_id`, `modality` (`chat`, `embedding`), `context_window`, `max_output_tokens`, `default_output_cap`, `capabilities` | 201; status `active`, nothing verified. 409 on a duplicate, 422 for an unknown `provider_id`. | `owner`, `catalog` |
| `GET /provider-models/{id}` | One | — | Provider model object | All |
| `PATCH /provider-models/{id}` | Edit | `reason` (10 to 1,000 characters, always required), and any creation field except `provider_id` and `upstream_model_id`; also `usage_reliability` (`verified`, `unverified`), `cap_verified`, `status` (`active`, `disabled`, `deprecated`), `seen_updated_at` | Updated object with `stopped_routes`. 409 `conflict` when the object has changed since `seen_updated_at`. | `owner`, `catalog` |

Rules enforced by the API:

- `max_output_tokens` and `default_output_cap` are required for a chat model, at least 16, the second one at most the
  first. They are `null` for an embedding model.
- `capabilities` has the names of section 3.3, all optional: the booleans `streaming`, `sampling`, `tools`,
  `forced_tool_choice`, `json_object`, `json_schema`, `vision` and `prompt_caching`, the list `reasoning_efforts`, and
  `image_input_tokens` (1 to 100,000), the largest number of input tokens that one image can cost, which goes with
  `vision`. An edit gives all of them; a name that is left out is withdrawn.
- `usage_reliability` and `cap_verified` record the result of the real-provider smoke test for that model
  (contract test CT-17). They gate listing (section 5.8). Setting one of them to verified is a request of its own and
  needs `seen_updated_at`, the `updated_at` that the person has read, because a verification holds for the values that
  were read (422 without it).
- Another modality, a higher `max_output_tokens`, a new capability, a new reasoning word or a lower
  `image_input_tokens` takes both verifications back, and the routes of the provider model stop. `prompt_caching` does
  not count. The routes also stop when somebody withdraws a verification or disables the provider model. The answer names
  them in `stopped_routes`.
- Core takes back `cap_verified` by itself when an answer or a probe shows that the cap does not hold (sections 3.4 and
  5.9).
- The policy of a disconnect (`on_disconnect`, `cancel_billing`; ADR-16) is not in the API. The columns exist, and every
  model drains.
- `(provider_id, upstream_model_id)` is unique (409 on a duplicate).
- Tests: `TestStaffPutAModelIntoTheCatalog` in `apps/core/internal/admin/catalog_test.go` and
  `TestAVerificationHoldsForWhatWasRead` in `apps/core/internal/backoffice/catalog_integration_test.go`.

### 5.8 Models

A model is the public catalog entry that customers address by slug.

| Method and path | Purpose | Request fields | Response | Roles |
|---|---|---|---|---|
| `GET /models` | List, including drafts and disabled models | Pagination; optional `status`, `modality`, `visibility` | `data[]` | All |
| `POST /models` | Create in status `draft` | `slug`, `display_name`, `description`, `family`, `modality`, `visibility` (`public`, `private`) | 201; 409 `conflict` when the slug is taken | `owner`, `catalog` |
| `GET /models/{id}` | One, with its routes and current price version | — | Model object plus `routes[]`, `price` (the list price in force or `null`) and `unmet[]` | All |
| `PATCH /models/{id}` | Edit or change status | Any of `display_name`, `description`, `family`, `visibility`, `status` (`draft`, `active`, `deprecated`, `disabled`) | Updated object | `owner`, `catalog` |

The slug and the modality of a model never change, and a slug is never free again.

Activation rule: a model can be set to `active` only if it has an active route that has been probed
successfully and whose provider model has `usage_reliability = verified` and `cap_verified = true`. Otherwise
the request is refused with 409 `activation_rule_not_met`, and `unmet` lists the unmet conditions (section 5.9). The
database enforces the rule as well. Only an `active` model can become `deprecated` (409 `conflict` otherwise); a
deprecated one is still served and no longer listed. A price is no condition: a model without a valid price version or
with no valid exchange rate is not servable either: inference requests for it fail closed with 503
`pricing_unavailable`. Admin paths address models by `id`, so the slash in slugs is not an issue here.

### 5.9 Routes and probe

A route binds a model to a provider model through a gateway profile (the first release has one profile,
`managed-default`).

| Method and path | Purpose | Request fields | Response | Roles |
|---|---|---|---|---|
| `GET /routes` | List | Pagination; optional `model_id`, `provider_model_id`, `status` | `data[]` | All |
| `POST /routes` | Create in status `disabled` | `model_id`, `provider_model_id`, optional `gateway_profile_id` (default: the managed profile) | 201; 409 `conflict` when the two have different modalities, 422 for an unknown id | `owner`, `catalog` |
| `GET /routes/{id}` | One | — | Route object | All |
| `PATCH /routes/{id}` | Start or stop | `status` (`active`, `disabled`) | Updated object | `owner`, `catalog` |
| `POST /routes/{id}/probe` | Queue a minimal test request through the gateway on this route. The Admin API process does not call the gateway; the worker process executes the probe. | — | 202: the route object; the result appears in `probe` and in `last_probe_at`, `last_probe_status` and `last_probe_error` (read with `GET /routes/{id}`) once the worker has run it. 409 for an embedding model; 429 above 60 probes per hour. | `owner`, `catalog` |

Route object: `id`, `model_id`, `model_slug`, `provider_model_id`, `provider_slug`, `upstream_model_id`,
`gateway_profile_id`, `gateway_profile` (its name), `status`, `last_probe_at`, `last_probe_status`, `last_probe_error`,
`unmet[]`, `probe` (the last probe that somebody requested: `status` `queued`, `running`, `passed` or `failed`, `error`,
`requested_at`, `finished_at`; or `null`), `created_at`, `updated_at`. The three `last_probe_*` fields also show the
drift check.

Rules:

- A route cannot become `active` without a successful probe through the gateway (ADR-29) within the last hour (working
  default). Activation is refused with 409 `activation_rule_not_met` while `unmet` is not empty:

  | Word in `unmet` | Meaning |
  |---|---|
  | `provider_disabled`, `provider_model_disabled`, `profile_disabled` | Something that the route rests on is disabled |
  | `modality_differs` | The model and the provider model have different modalities |
  | `usage_not_verified`, `cap_not_verified` | Section 5.7 |
  | `route_not_probed`, `probe_failed`, `probe_outdated` | No probe, a failed last check, or one older than an hour |
  | `price_not_confirmed` | The list price was requested before the route was made, or the route would sell below cost and the list price was requested before that provider price existed. The way back is to request the list price again. |
  | `no_active_route` | For a model only (section 5.8) |

- Make the route before the price: the approval of a list price confirms it for the routes that existed when it was
  requested.
- At most one route per model is active in the first release; activating a second is refused with 409 `conflict`.
- Migration 0018 stopped every route that was active before it. Each has to be probed and started again.
- A probe request is queued and executed by the worker process, because the Admin API process holds no gateway
  credential and has no route to the gateway network ([SECURITY.md](./SECURITY.md)). While a probe of the route is
  queued or running, another request gets the same 202 and starts nothing.
- A failed probe has one word in `error`, never a text of the gateway. `cap_not_enforced` and `output_above_cap` withdraw
  `cap_verified` and stop every route of the provider model. `worker_lost` and `gateway_unreachable` say nothing about
  the route and change none of the `last_probe_*` fields. `admin.yaml` lists the other words (`ProbeError`).
- A probe is a real upstream call on the platform's account. It creates no request record and no usage record,
  and it is not charged to any customer. Core marks it in the gateway's log metadata with the header
  `x-bf-lh-purpose` (value `probe`, `canary` or `drift-check`; the `x-bf-lh-*` mechanism is BF-55, Verified
  (main; identifier present at tag), and its presence in the log row was observed by contract test CT-22), so
  reconciliation counts its cost per provider as a platform expense and includes it in the provider spend-rate
  alarm ([BILLING_DESIGN.md](./BILLING_DESIGN.md)). The drift check carries the same mark. So does the per-profile
  canary, but it never reaches a provider and costs nothing (section 5.20).
- A background drift check repeats the verification for every active route, every 15 minutes (`DRIFT_CHECK_INTERVAL`;
  working default); its result is part of gateway health (section 5.20). A failure raises an alert and does not stop the
  route, except when the output cap does not hold.
- The columns `priority` and `weight` exist for the later introduction of fallback chains. The API does not have them.
- Tests: `TestStaffPutAModelIntoTheCatalog` in `apps/core/internal/admin/catalog_test.go`, `TestTheLimitOfProbes` in
  `apps/core/internal/backoffice/catalog_integration_test.go`, and `TestProbeInTheSplitProcesses` in
  `tests/e2e/catalog_test.go`. No test has used a real provider.

### 5.10 Provider prices, model prices and FX rates

Price and rate rows are immutable versions: a change inserts a new version and closes the previous one. There is
no `PATCH` and no `DELETE`. Every creation is an approval request (section 5.3). A version whose time has not come yet
can be withdrawn.

| Method and path | Purpose | Request fields | Response | Roles |
|---|---|---|---|---|
| `GET /provider-prices` | Versions of what BDRouter pays a provider | Pagination; optional `provider_model_id`, `at` (a point in time), `approval_request_id` | `data[]` of provider price versions | Read: all |
| `POST /provider-prices` | Request a new version | `provider_model_id`, `input_usd_per_mtok`, `output_usd_per_mtok`, optional `cached_read_usd_per_mtok`, `cached_write_usd_per_mtok`, `per_request_usd`, `effective_from`; `source`, `reason` | 202: approval (`price_change`) | Request: `owner`, `finance`, `catalog` |
| `GET /model-prices` | Versions of the public list price of a model | Pagination; optional `model_id`, `at`, `approval_request_id` | `data[]` of model price versions | Read: all |
| `POST /model-prices` | Request a new version | `model_id`, `pricing_mode` (`fixed`, `cost_plus`), `markup_bps` (for `cost_plus`), the five price fields (for `fixed`), `effective_from`, `reason` | 202: approval (`price_change`) | Request: `owner`, `finance`, `catalog` |
| `GET /fx-rates` | Versions of the exchange rate | Pagination; optional `base_currency`, `quote_currency`, `at`, `approval_request_id` | `data[]` of rate versions | Read: all |
| `POST /fx-rates` | Request a new version | `base_currency`, `quote_currency`, `mid_rate`, `spread_bps`, `effective_from`, `source`, `reason` | 202: approval (`fx_change`) | Request: `owner`, `finance`, `catalog` |
| `POST /provider-prices/{id}/withdraw`, `POST /model-prices/{id}/withdraw`, `POST /fx-rates/{id}/withdraw` | Withdraw a planned version | `reason` | 200: the version with status `withdrawn`. 409 `conflict` when it is not planned or begins in less than a minute. | `owner`, `finance` |

Version objects carry `id`, the request fields except `reason`, `status` (`planned`, `in_force`, `ended`,
`withdrawn`), `effective_to` (`null` for a version without a planned end),
`approval_request_id` (never `null`: no version exists without an approved request), `created_by`. An FX
version also carries `rate` = `mid_rate × (1 + spread_bps / 10000)`, rounded half up to ten decimal places by
Core when the version is created; it is the rate customers are charged at.

Rules:

- The change is checked when it is requested (409 `conflict`) and again at approval (409
  `approval_precondition_failed`). At approval it is refused when the versions changed after the request, when the
  planned time has passed, when a planned version begins in less than a minute, or when a rate would begin more than 24
  hours after its request. Effective ranges of versions for the same key never overlap.
- `effective_from` is optional: without it the version begins with the approval. A planned time lies in the future by
  the clock of the database, no more than ninety days ahead with a price and 24 hours ahead with a rate (working
  defaults).
- A new version always replaces the planned one of the same key, if there is one. One person can withdraw a planned
  version, because the version in force then simply goes on; it raises an alert, and a second one when a route then sells
  below cost. Withdrawals wait for each other, so two at the same moment cannot both miss such a loss.
- Ranges (working defaults): at most 10,000 USD per 1,000,000 tokens and 100 USD per request; `markup_bps` 0 to 100,000;
  `mid_rate` above 0 and at most 1,000,000; `spread_bps` 0 to 5,000. `fixed` needs the input and the output price and has
  no `markup_bps`; `cost_plus` needs `markup_bps` and has no prices. A wrong value is 422. Only the pair USD to BDT is
  accepted today.
- **A second person is needed** when the change has one of these reasons: `first_version`, `pricing_mode_changed`,
  `amount_added_or_removed`, `zero_amount`, `change_above_guard_rail` and `drift_above_guard_rail` (many small steps
  count together), `withdraws_planned_version`, and `below_cost`, which a provider price does not have. A single operator
  is then refused with 403 `guard_rail_exceeded`.
- `below_cost` compares what would be sold without the change, a planned version included, with what is sold with it. A
  change that puts off a planned version is judged from the beginning of that version on, because the version in force
  goes on in between. An amount that is free for customers before and after counts as a larger loss when it costs more
  ([BILLING_DESIGN.md](./BILLING_DESIGN.md), section 3.6).
- A provider price that rises within the guard rail can be approved by a single operator even when a model then sells
  below cost, because the cost is a fact; this raises an alert.
- The approver sees a review with the change, the margin and the routes concerned (section 5.14). A price below cost is a
  warning there, not a refusal.
- Prices are never applied retroactively: every request is priced with the versions pinned when its hold was
  placed.
- If no valid price or rate exists, or the rate is older than the system setting `fx_max_age`, inference fails
  closed with 503 `pricing_unavailable`.
- The first release has exactly five price dimensions: input, output (which includes reasoning), cached read,
  cached write and per request.
- Who sets the exchange rate and the spread is an owner decision (OD-01). No rate source is assumed.
- Tests: `TestAPriceThroughTheAPI` and `TestAWrongPriceIsNamed` in `apps/core/internal/admin/prices_test.go`,
  `guard_integration_test.go` and `apply_integration_test.go` in `apps/core/internal/pricebook`, and
  `TestPricesChangeDuringAStream` in `tests/e2e/catalog_test.go`.

### 5.11 Organizations

| Method and path | Purpose | Request fields | Response | Roles |
|---|---|---|---|---|
| `GET /orgs` | Search organizations | Pagination; optional `q` (name or slug), `status` | `data[]` of organization objects | All |
| `GET /orgs/{org_id}` | One organization with its members, wallet and limits | — | Organization object (as section 4.5) plus `members[]` and `wallet`, which is `null` for a role that may not see wallets | All |
| `PUT /orgs/{org_id}/status` | Suspend or reactivate | `status` (`active`, `suspended`), `reason` | Updated organization | `owner`, `support` |
| `GET /orgs/{org_id}/limits` | Read rate and concurrency limits | — | `rpm_limit`, `tpm_limit`, `max_concurrent_requests`, `updated_by`, `updated_at` | All |
| `PUT /orgs/{org_id}/limits` | Request a change of limits | `rpm_limit`, `tpm_limit`, `max_concurrent_requests` (all three required; `null` stands for the default of the platform), `reason` | 202: approval (`org_limit_change`). Takes `Idempotency-Key`; without it a repetition creates another request. | `owner`, `support` |

Suspension takes effect on the Inference API within the 30-second bound of section 3.1 (requests then receive
403 `account_suspended`) and is audited with its reason. Approved limits need the same time. Suspension does not touch
the wallet balance. A closed organization accepts neither change (409). A search, the single view and the limits are
audited reads; the row of a search names the filters that were set, not their values. Test:
`TestStaffSuspendsAnOrganization` in `tests/e2e/access_test.go`.
Organizations cannot be created or deleted through the Admin API in the first release. An organization is
closed, and a user set to `deleted`, only by the staff-run account-deletion procedure of
[SECURITY.md](./SECURITY.md) section 12.6; no endpoint of this specification sets either status, and if the
procedure needs one it is added to the organizations and users groups (this section and section 5.12) when the
procedure is built in Phase 5.

### 5.12 Users

| Method and path | Purpose | Request fields | Response | Roles |
|---|---|---|---|---|
| `GET /users` | Search customer users | Pagination; optional `email`, `status` | `data[]` of user objects | All |
| `GET /users/{id}` | One user with their organizations | — | `id`, `email`, `email_verified_at`, `display_name`, `status` (`active`, `suspended`, `deleted`), `mfa_enabled`, `last_login_at`, `created_at`, `organizations[]` | All |
| `PUT /users/{id}/status` | Disable or re-enable a user | `status` (`active`, `suspended`), `reason` | Updated user; a disabled user's sessions are revoked | `owner`, `support` |

Email addresses and IP addresses are personal data; access to these endpoints is audited, the search included. The
filter `email` finds the exact address, without regard to letter case. A disabled user's API keys keep working,
because they belong to the organization; suspending the organization stops them. A user with the status `deleted`
cannot be changed (409). Staff cannot read or set a customer's password, cannot read TOTP secrets, and cannot sign
in as a customer.

### 5.13 Wallets

| Method and path | Purpose | Request fields | Response | Roles |
|---|---|---|---|---|
| `GET /wallets` | Find wallets | Pagination; optional `org_id`, `status`, `negative` (boolean) | `data[]` of wallet objects | `owner`, `finance`, `support`, `readonly` |
| `GET /wallets/{wallet_id}` | One wallet | — | The fields of section 4.7 plus `org_id`, the count and total of open holds, `created_at` | Same |
| `GET /wallets/{wallet_id}/ledger` | Ledger entries on this wallet's account | Pagination; optional `type`, `from`, `to` | `data[]`: entry `id`, `transaction_id`, transaction `type`, `direction`, `amount_micros`, `currency`, `wallet_balance_after_micros`, `idempotency_key`, `reference_type`, `reference_id`, `reverses_transaction_id`, `approval_request_id`, `created_by`, `posted_at` | Same |

The ledger is append-only. No endpoint edits or deletes a ledger transaction; a correction is a new reversal or
adjustment transaction that goes through approval (section 5.3). Staff-initiated write-offs, reversals and
chargebacks use approval kind `wallet_adjustment` with the ledger type named in the payload. The operations
that request an adjustment or a goodwill credit, and that freeze a wallet, are not yet placed on endpoints
(API-Q15). The single view and the ledger are audited reads; the list is audited when it is filtered by `org_id`. The
total of open holds is counted from the holds themselves and equals `reserved_micros` unless something is wrong.

### 5.14 Approvals

| Method and path | Purpose | Request fields | Response | Roles |
|---|---|---|---|---|
| `GET /approvals` | List approval requests | Pagination; optional `status`, `kind`, `requested_by`, `single_operator` | `data[]` of approval objects | Per kind (section 5.2) |
| `GET /approvals/{id}` | One approval request with its exact payload | — | Approval object; a pending `price_change` or `fx_change` also has `review` | Per kind |
| `POST /approvals/{id}/approve` | Approve and apply the change | Optional `note` | 200: approval object in status `approved` | The approve half of the kind's capability |
| `POST /approvals/{id}/reject` | Reject | `reason` | 200: approval object in status `rejected` | Same |
| `POST /approvals/{id}/cancel` | Withdraw an own request | — | 200: approval object in status `cancelled` | The request half, and only the staff user who made the request |

Approval object: `id`, `kind`, `subject_type`, `subject_id`, `payload`, `amount_micros`, `currency`, `reason`,
`status`, `requested_by`, `decided_by`, `decided_at`, `single_operator`, `created_at`. The note of an approval and
the reason of a rejection are in the audit log only. None of the three decisions takes an `Idempotency-Key`: the
approval id does that work. The answer does not name what an approval created: the version of a price or a rate is
found with the filter `approval_request_id` of the lists of section 5.10.

`review` (Phase 4) is computed with every read and never stored. It has `replaces` (the version that would end),
`change_bps`, `beyond_guard_rail` with its `reasons` (section 5.10), `obstacle` (why the change could not be applied now),
`margin_bps`, `margin_model`, `below_cost` and `other_routes`. A `margin_bps` of `null` with a `margin_model` means that
an amount is free for customers while the provider charges it.

- `margin_bps` and `below_cost` count from the beginning of the change on, or from that of the planned version that the
  change takes away when that is earlier.
- `other_routes` is always there and has routes that are not active: for a list price those of the model, for a provider
  price those of the provider model, and for a rate only those that lose, or lose more, because of the change.
- Each of them has `price_confirmed`: whether the approval of a second person confirms the list price for this route, so
  that one person can start it once the price is in force. It is `false` for a provider price and for a rate. It is also
  `false` for a list price when the route is younger than the request, or when a provider price at which the route would
  sell below cost is. Such a route keeps the reason `price_not_confirmed` (section 5.9).
- Tests: `TestReview` and `TestTheReviewNamesTheRouteThatLoses` in `apps/core/internal/pricebook`.

| Case | Response |
|---|---|
| The approver is the requester and single-operator mode does not apply; one of the two accounts is in its settling period; or another staff user was disabled less than seven days ago and the requester decides alone (section 5.3) | 403 `self_approval_not_allowed` |
| The requester rejects the own request | 403 `self_approval_not_allowed`; the requester cancels instead |
| Somebody else cancels a request | 403 `forbidden` |
| The approval is not `pending` (already decided, cancelled or expired), or is older than its lifetime | 409 `approval_not_pending`. A decision is therefore applied at most once. |
| The change can no longer be applied (for `org_limit_change`: the organization is closed, or its limits were changed after the request was made; for a price or a rate: section 5.10; for `setting_change`: the setting was changed after the request was made; later kinds: a refund now exceeds the refundable balance, a transaction reference was credited meanwhile) | 409 `approval_precondition_failed`; nothing is applied and the approval stays `pending` |
| Single-operator approval above the daily amount cap | 403 `single_operator_cap_exceeded` |
| Single-operator approval of a `price_change` or `fx_change` that needs a second person (section 5.10), or of any `setting_change` | 403 `guard_rail_exceeded`; the request stays `pending` until a second, different staff user decides it |

The daily review list of single-operator approvals is `GET /approvals?single_operator=true`. The screen of the staff
console adds `GET /approvals?kind=setting_change` and the audit rows with the action `system_setting.updated`. Reviews
of customer top-up claims are not approval requests; they are part of the same daily review and are listed from `GET
/payments` filtered to `provider=manual` and a review-time range (filter names fixed in the OpenAPI file).

Tests: `apps/core/internal/approvals/integration_test.go`, `TestLimitsNeedTwoPeople` in
`apps/core/internal/backoffice/integration_test.go` and `TestTwoPeopleChangeTheLimits` in
`apps/core/internal/admin/integration_test.go`. No kind with an amount can be requested yet, so the daily cap is
tested with test data only. The kinds of Phase 4 are tested where their sections say, and
`TestTheKindSaysWhoDecides` in `apps/core/internal/admin/approvals_test.go` checks who may decide each of them.

### 5.15 Payments, manual top-up review and refunds

Not built.

| Method and path | Purpose | Request fields | Response | Roles |
|---|---|---|---|---|
| `GET /payments` | List payment intents, including pending manual claims | Pagination; optional `org_id`, `status`, `provider`, `method`, `transaction_reference`, and a review-time range over `reviewed_at` (proposed names `reviewed_from`, `reviewed_to`; fixed in the OpenAPI file) | `data[]` of payment objects | `owner`, `finance`, `support`, `readonly` |
| `GET /payments/{id}` | One payment intent with its events and refunds | — | Payment object | Same |
| `POST /payments/{id}/review` | Decide a customer's manual top-up claim | `decision` (`approve`, `reject`), `reason`, and for approval `verified_amount_micros` | 200: payment object in status `succeeded` or `rejected`; the response records `reviewed_by_staff_id` and `reviewed_at`. 422 when `verified_amount_micros` differs from the claimed amount on approval. | `owner`, `finance` |
| `POST /payments/{id}/refunds` | Request a refund against this payment | `amount_micros`, `reason` | 202: approval (`refund`) and the refund in status `requested` | Request: `owner`, `finance`, `support` |
| `GET /refunds` | List refunds | Pagination; optional `status`, `org_id` | `data[]` of refund objects | `owner`, `finance`, `support`, `readonly` |
| `GET /refunds/{id}` | One refund | — | Refund object | Same |

Payment object: the top-up fields of section 4.8 plus `org_id`, `wallet_id`, `verified_amount_micros`,
`verified_at`, `reviewed_by_staff_id`, `gateway_fee_micros`, `refunded_micros`, `charged_back_micros`,
`ledger_transaction_id`, `requested_by_user`, `approval_request_id`. `reviewed_by_staff_id` is part of the
staff view only; the customer top-up object of section 4.8 keeps `rejected_reason` and `reviewed_at` only.
`approval_request_id` is set for a staff-entered top-up (approval kind `manual_topup`) and is `null` for a
customer-filed claim, whose review creates no approval request (section 5.3). The payment object's
`transaction_reference`, which is also the filter of `GET /payments`, is the stored
`payment_intents.provider_reference`: the column
that carries the once-only uniqueness rule per `(provider, method)`, which applies to intents that are not
`rejected`, `cancelled` or `expired`. Refund object: `id`, `payment_intent_id`, `amount_micros`, `status`
(`requested`, `approved`, `processing`, `succeeded`, `failed`, `rejected`), `provider_reference`, `reason`,
`approval_request_id`, `ledger_transaction_id`, `payout_ledger_transaction_id`, `created_at`, `updated_at`.

Rules for manual top-up review:

- The reviewer compares the claim with the bank or MFS statement outside BDRouter. No statement integration
  exists or is assumed.
- Approval sets the verified amount and time, moves the intent to `succeeded` and posts one top-up transaction
  to the ledger (idempotency key `topup:<intent_id>`). A transaction reference must be present before approval,
  and one reference per payment method can credit only once, whichever organization claims it (409 when another
  claim that is not rejected, cancelled or expired holds it).
- Rejection requires a reason, which the customer sees as `rejected_reason`.
- The decision can be taken once (409 afterwards). Approval is possible only when `verified_amount_micros`
  equals the claimed amount; a claim whose verified amount differs is rejected with a reason and the customer
  files a corrected claim. A rejected claim does not block its transaction reference.
- The review is one staff decision and creates no approval request. It is recorded on the payment intent
  (`reviewed_by_staff_id`, `reviewed_at`, `verified_amount_micros`, `verified_at`, `rejected_reason`) and in
  the audit log, and it appears in the daily review list (section 5.14).
- The matrix gives `support` the request half of this capability. It covers staff-entered top-ups, adjustments
  and refund requests. The decision on a customer claim is taken by one staff user with the finance capability
  (`owner`, `finance`); `support` has no part in it.

Rules for refunds:

- A refund is always against one payment intent. Its amount may not exceed what remains of that payment
  (`credit_micros` minus `refunded_micros` minus `charged_back_micros`) nor the wallet's refundable balance
  (balance minus holds minus the non-refundable part). The second condition is checked atomically when the
  refund is approved, so it cannot race in-flight requests.
- With manual payments the money is returned outside BDRouter. Recording that payout is not yet placed on an
  endpoint (API-Q15).
- The refund policy itself (whether, when and how refunds are granted) is an owner decision (OD-06).

### 5.16 Requests and usage search

| Method and path | Purpose | Request fields | Response | Roles |
|---|---|---|---|---|
| `GET /requests` | Search inference requests across organizations | Pagination; optional `org_id`, `api_key_id`, `model_id`, `provider_model_id`, `status`, `outcome`, `error_code`, `from`, `to`, `attempt_id` | `data[]` of request objects (staff view) | All |
| `GET /requests/{id}` | One request by `request_id` | — | Request object (staff view) | All |
| `GET /usage` (not built) | Aggregated usage across organizations | `from`, `to`, `granularity`, optional `group_by` and filters over `org_id`, `api_key_id`, `model_id`, `provider_id`, `billing_mode`, `endpoint` | `data[]` of usage buckets (staff view) | All |

A single view is an audited read. The list is audited when it is filtered by `org_id`, `api_key_id` or `attempt_id`,
because each of them names an organization.

The staff view of a request adds, to the customer view of section 4.9: `org_id`, `model_id`, `attempt_id`,
`gateway_profile_id`, `gateway_instance`, `provider_model_id`, `served_provider`, `served_model`,
`upstream_status`, `upstream_retries`, `fault_domain`, `termination_cause`, `settle_after`, `settle_attempts`,
`provider_cost_usd`, `absorbed_cost_usd`, the price version ids, `fx_rate_id`, `ledger_transaction_id` and
`estimation_detail`. The staff view of a usage bucket adds `provider_cost_usd` and `absorbed_cost_usd`. The two
cost fields are disjoint: `provider_cost_usd` is the provider cost of the charged usage (zero when nothing was
charged) and `absorbed_cost_usd` is provider cost borne without a charge; the total provider cost is their
sum. Neither view contains prompt or response content, because none is stored (ADR-25). Gateway evidence that
Core has fetched for a request (tokens, served route, the gateway's own cost figure as a cross-check) is shown
through reconciliation items, not here.

### 5.17 Reconciliation

The endpoints are not built.

Reconciliation jobs compare records that must agree and open an item for every difference. The jobs are owned by
[BILLING_DESIGN.md](./BILLING_DESIGN.md). R1 (ledger integrity) and R2 (request settlement completeness) run in the
worker since Phase 2, without an endpoint: their findings are rows, log lines and counters. R3 (Core usage against
gateway evidence, with R3b: gateway records that match no Core request) and R6 (margin) in Phase 6; R4 (provider
invoices) in Phase 9, the hardening phase of the first release; R5 (payments) with Phase 7 (payment gateway).

| Method and path | Purpose | Request fields | Response | Roles |
|---|---|---|---|---|
| `GET /reconciliation/runs` | List runs | Pagination; optional `kind`, `status`, `from`, `to` | `data[]` of run objects | All |
| `GET /reconciliation/runs/{id}` | One run with its summary | — | Run object | All |
| `POST /reconciliation/runs` | Start a run for a window | `kind`, `window_start`, `window_end` | 202: run object in status `running` | `owner`, `finance` |
| `GET /reconciliation/items` | List items | Pagination; optional `run_id`, `status`, `severity`, `subject_type`, `subject_id` | `data[]` of item objects | All |
| `GET /reconciliation/items/{id}` | One item | — | Item object | All |
| `PATCH /reconciliation/items/{id}` | Resolve or ignore an item | `status` (`resolved`, `ignored`), `note`, optional `resolution_ledger_transaction_id` | Updated item | `owner`, `finance` |

Run object: `id`, `kind` (`ledger_integrity`, `request_settlement`, `gateway_evidence`, `margin`,
`provider_invoice`, `payments`), `window_start`, `window_end`, `status` (`running`, `succeeded`, `failed`),
`summary`, `started_at`, `finished_at`. Item object: `id`, `run_id`, `code` (what was found), `subject_type`,
`subject_id`, `expected`, `observed`, `delta_micros`, `currency`, `severity` (`info`, `warning`, `critical`),
`status` (`open`, `resolved`, `ignored`), `resolution_ledger_transaction_id`, `resolved_by`, `created_at`,
`resolved_at`.

The matrix gives `owner` and `finance` write access to this group; the two write operations above are this
document's reading of that and are confirmed in the OpenAPI file. Resolving an item never changes money by
itself: a correction is a new ledger transaction created through an approval, and the item then references it.
The exceptional manual release of a hold that is stuck `held` (reservation `closed_by = staff`) posts nothing
to the ledger and is not placed on an endpoint yet (API-Q15). Missing gateway evidence is reported as
unverified, not as an error, because gateway logs are written asynchronously and can be dropped (BF-45;
Verified (tag) for the log routes, Verified (main) for the write behaviour). Observed on the pinned image: every row
was readable within 10 seconds (CT-07, pass), and a killed gateway process loses the rows of its last seconds
(CT-13).

### 5.18 Audit log

| Method and path | Purpose | Request fields | Response | Roles |
|---|---|---|---|---|
| `GET /audit-logs` | Search the audit log | Pagination; optional `actor_type` (`user`, `staff`, `system`), `actor_id`, `org_id`, `action`, `target_type`, `target_id`, `from`, `to` | `data[]`: `id`, `seq`, `actor_type`, `actor_id`, `org_id`, `action`, `target_type`, `target_id`, `ip`, `user_agent`, `before`, `after`, `prev_hash`, `row_hash`, `created_at` | `owner`, `finance`, `readonly` |

The audit log is read-only through the API. `before` and `after` are redacted and never contain secrets. Rows are
hash-chained; the hashes are exposed so that the chain can be checked against the chain head that is exported
outside the database ([SECURITY.md](./SECURITY.md)). The list is ordered by `id`, which can differ from the order
of the chain (`seq`) where two changes were made at the same moment. Since Phase 3 the worker writes the head of
the chain to a file (`AUDIT_HEAD_FILE`) every 5 minutes and checks the chain every 15 minutes (working defaults).
In development that file is on the same machine; a place outside the platform depends on the hosting (OD-11).

### 5.19 System settings and drain mode

| Method and path | Purpose | Request fields | Response | Roles |
|---|---|---|---|---|
| `GET /system-settings` | List settings, on one page | — | `data[]`: `key`, `value`, `raise_needs_approval`, `updated_by`, `updated_at` | `owner`, `readonly` |
| `GET /system-settings/{key}` | One setting | — | Setting object | `owner`, `readonly` |
| `PUT /system-settings/{key}` | Change a setting | `value`, `reason` | 200: the updated setting, in force. 202: approval (`setting_change`) when the change raises one of the two settings that need two people. 409 `conflict` when somebody else changed the value at the same moment. | `owner` |

The settings (the set is extended as needed; value shapes are in the OpenAPI file):

| Key | Effect |
|---|---|
| `inference_drain` | Drain mode, below |
| `fx_max_age` | Maximum age of the exchange rate, in hours, before inference fails closed with 503 `pricing_unavailable` |
| `reservation_safety_bps` | Safety margin added to every hold |
| `platform_output_cap` | Platform-wide ceiling of the output cap (section 3.4) |
| `max_request_duration` | Maximum duration of one inference request |
| `single_operator_daily_cap_micros` | Daily amount cap for single-operator approvals (section 5.3). A higher value needs an approval. |
| `approval_lifetime_hours` | How long an approval request can be decided (section 5.3) |
| `price_guard_rail_bps` | A price or FX change beyond this percentage can never be approved under the single-operator exception (section 5.3). A higher value needs an approval. |
| `provider_spend_alarm_usd_micros` | Spend at one provider within an hour, in micros of USD, above which staff get an alert ([BILLING_DESIGN.md](./BILLING_DESIGN.md)). It only alerts and stops nothing. |
| `email_verification_required` | Whether an unverified email blocks the customer login (section 4.1) |

Settings never hold secrets. An unknown key is 404 `not_found`; a value of the wrong shape or out of range is refused with
422. The same value again is answered with 200 and writes nothing.

**Phase 4** has all ten keys and the endpoints. The database refuses any other key and any value out of range. Only the
role of staff can change a setting; the processes that serve customers and the worker can only read. The Inference API
notices a changed value of the first four within 30 seconds and of `inference_drain` within a second. The others are read
when they are needed.

| Key | Working default, awaiting the owner | Accepted |
|---|---|---|
| `reservation_safety_bps` | 500 (5 %) | 0 to 10,000 |
| `platform_output_cap` | 32,768 tokens | 16 to 2,147,483,647 |
| `max_request_duration` | 300 seconds | 270 to 300; the database itself accepts 1 to 300 |
| `fx_max_age` | 168 hours | 1 to 720 |
| `inference_drain` | `false` | `true`, `false` |
| `email_verification_required` | `true` | `true`, `false` |
| `single_operator_daily_cap_micros` | 0 (no request with an amount) | 0 to 9,007,199,254,740,991, per currency and day (UTC) |
| `approval_lifetime_hours` | 168 | 1 to 720 |
| `price_guard_rail_bps` | 500 (5 %) | 0 to 5,000 |
| `provider_spend_alarm_usd_micros` | 20,000,000 (20 USD for each provider and hour) | 1 to 9,007,199,254,740,991 |

The guard-rail percentage and `single_operator_daily_cap_micros` are themselves settings, so a single operator could raise
them and then approve an own request. Phase 4 therefore puts a raise of these two under an approval that always needs
two people; lowering them takes effect at once. This is a working default, tied to OD-17
([SECURITY.md](./SECURITY.md) section 5.5). What remains:

- That two people are needed is a rule of Core. The database does not enforce it.
- One owner alone can still raise `fx_max_age` and `provider_spend_alarm_usd_micros`.
- Every change of these four settings and of drain mode raises an alert (`bdrouter_settings_alerts_total`, events
  `money_guard_changed`, `drain_on` and `drain_off`). Every change of any setting is audited and part of the daily review
  (section 5.14).

Tests: `TestSettingsThroughTheAPI` and `TestRaisingTheGuardRailTakesTwoPeople` in
`apps/core/internal/admin/settings_integration_test.go`.

**Drain mode.** Changing the gateway's configuration requires restarting the gateway, which runs as a single
replica in the first release (ADR-20, ADR-29). The restart is done under drain mode:

1. An `owner` sets `inference_drain` on.
2. The Inference API answers every new chat request with 503 `service_unavailable` and `retry-after: 30`. Requests
   already in flight continue, up to the maximum request duration. The model list goes on working.
3. The operator waits until `drain.quiet` of gateway health is true (section 5.20): drain mode has been on for at least 15
   seconds (working default) and no request is open. After a crash of an edge process a request can count as open for up
   to 6 minutes.
4. The operator restarts the gateway with the new configuration. BDRouter runs the gateway with its
   configuration file as the source of truth, so every section present in the file is authoritative at each
   start (BF-64, Verified (tag)).
5. Gateway health shows the canary of every gateway profile passing, with a `canary_checked_at` after the restart. Staff
   probe the routes that the change concerns.
6. The `owner` sets `inference_drain` off. Drain mode never ends by itself.

The restart requirement is an accepted operational limit of the first release. The Management and Admin APIs
are not affected by drain mode. `TestDrainRehearsal` in `tests/e2e/catalog_test.go` goes through the procedure with the
pinned gateway and the mock provider, with a stream that is running, once with waiting for quiet and once without.

### 5.20 Gateway health

| Method and path | Purpose | Response | Roles |
|---|---|---|---|
| `GET /gateway/health` | The state of the private data plane as Core sees it | See below | All |

| Response part | Content |
|---|---|
| `gateway` | `instance`, `pinned_version` (the release that Core was built for and expects; nobody asks the running gateway for it), `live` (the gateway's health endpoint answered), `reason` (`unreachable`, `unhealthy` or `null`), `checked_at` |
| `profiles[]` | Per gateway profile: `name` (for example `managed-default`), `canary_status` (`ok`, `failed`, `unknown`), `canary_checked_at`, `canary_error` (`key_refused`, `not_refused`, `unexpected_answer`). The canary is an authenticated request through the profile. It is needed because a wrongly configured profile credential fails silently at gateway start, with warnings only, while the gateway still reports healthy (BF-30, Verified (tag)). Observed in Phase 1 on the image `maximhq/bifrost:v2.9.2`, digest `sha256:1d0a243bf1d1c3e52c4673e0b8a0fca937774c3172e46023d1b5865cde76352e`: this holds for a value without the `sk-bf-` prefix, and for a missing value when the gateway already has its database; on a first start with an empty database a missing value makes the gateway exit instead. CT-21 adds that, with an existing database, a value without the prefix works until the rotation cooldown ends and is refused only then. Core therefore refuses to start with such a value and repeats the canary. The canary of Phase 1 asks for a model that the key does not allow and passes only on the refusal of that model; it reaches no provider. |
| `drift` | Result of the drift checks: `checked_at` (the oldest check of an active route), `active_routes`, `failed[]` (`route_id`, `model`, `error`, `checked_at`), and `configuration`: whether the configuration of the running gateway differs from what Core expects (`status`, `differences`, which has names only, `checked_at`) |
| `evidence` | `dropped_logs`: the gateway's counter of log rows it dropped (BF-67; the route is Verified (tag), the field contents were read on main), with `checked_at`. A rising counter means usage evidence for that window is incomplete. The counter starts at zero again when the gateway restarts (CT-25), so a lower value than before means a restart, not a recovery. |
| `drain` | The state now, not the result of a check: `on`, `since`, `open_requests`, `quiet` (section 5.19) |

The Admin API process holds no gateway credential and has no route to the gateway network. This endpoint
therefore returns the most recent results that the worker has recorded, each with its `checked_at`; it never calls the
gateway itself. A value that nobody has checked yet is `null`. The worker asks the gateway every minute
(`GATEWAY_CHECK_INTERVAL`) and checks the routes and the configuration every 15 minutes (`DRIFT_CHECK_INTERVAL`); both are
working defaults. A reader has to look at `checked_at`: an old time means that the worker does not run.

Tests: `TestTheHealthOfTheGateway` in `apps/core/internal/admin/gateway_test.go` and the tests of
`apps/core/internal/gatewaywatch`.

This endpoint is read-only. Core never changes the gateway through its API (ADR-29). The gateway's own
administration interface and dashboard, which it serves on the same listener as inference (BF-50, Verified
(main; identifier present at tag)), are not exposed through BDRouter and are not used for writes; the
gateway's administrative credential is held only by the worker process ([SECURITY.md](./SECURITY.md)). Features
that exist only in the gateway's Enterprise edition, such as clustering, role-based access control and audit
logs (BF-10, Enterprise-only), are not available in the open-source edition and nothing in this API depends on
them.

---

## 6. Inbound webhooks (payment gateway, Later)

`POST /webhooks/payments/{provider}`, served by `bdrouter api`, is reserved for payment gateway notifications.
It is **not part of the first release**. No gateway has been chosen, no merchant account exists, and no public
HTTPS origin exists to receive a callback (OD-04). Nothing is known or assumed here about any particular
gateway's message format, signature scheme, retry behaviour or settlement process; those are established when
the owner selects a gateway and its documentation and sandbox are available.

Only the principles that any adapter must satisfy are fixed now. The payment design is owned by
[BILLING_DESIGN.md](./BILLING_DESIGN.md).

| Principle | Contract |
|---|---|
| A webhook is a hint, not proof | A wallet is credited only after Core has verified the payment server-side with the gateway (amount, currency and merchant reference). A webhook, like a browser return, may trigger that verification but never a credit by itself (ADR-22). |
| Store first | The event is stored (with a minimised payload that holds no card or wallet credentials) before it is processed. |
| Deduplicate | Events are unique per `(provider, dedupe_key)`, where the key is the gateway's event id or, when the gateway supplies none, a hash of the canonical payload. A duplicate is acknowledged and not processed again. |
| Authenticate the sender | Whatever authenticity mechanism the chosen gateway offers is verified and the result recorded. An event that fails verification is stored and never acted on. |
| No session, no CSRF | The endpoint is called by the gateway, so cookies and CSRF tokens do not apply; it accepts nothing but the gateway's notification. |
| Unknown provider | A `{provider}` value with no configured adapter is answered with 404. |
| Fast, repeatable acknowledgement | The endpoint acknowledges once the event is stored; processing is asynchronous and idempotent, so gateway retries are harmless. |
| Late and mismatching results | A success that arrives after the intent expired locally still credits if verification passes; any mismatch moves the intent to `needs_review` for staff. |
| Missing webhooks | A polling job closes intents whose notification never arrives; correctness never depends on a webhook being delivered. |
| Idempotent credit | One payment intent yields at most one top-up ledger transaction (invariant I6). |

Prerequisites before this section can become a specification: a gateway chosen by the owner, merchant
onboarding completed, a public HTTPS origin, and sandbox credentials. BDRouter does not send webhooks to
customers; no outbound webhook is designed.

---

## 7. Internal endpoints

| Method and path | Purpose | Notes |
|---|---|---|
| `GET /healthz` | Liveness: the process is running and can answer | No dependency checks; used by the container runtime |
| `GET /readyz` | Readiness: the process can do its job | Checks the dependencies the process needs. The `api`, `admin` and `worker` processes check PostgreSQL only. A database credential with the role of another process also counts as not ready. `serve`, which exists for development, checks the roles of staff and of the worker on their own (`postgres_staff`, `postgres_worker`). For the inference ingress this includes the data plane: after every gateway start, readiness requires a passing authenticated canary for each gateway profile ([ARCHITECTURE.md](./ARCHITECTURE.md)). |
| `GET /metrics` | Operational metrics for scraping | Prometheus exposition format |

Rules:

- These endpoints are internal only. Core serves them on a listener of their own (`INTERNAL_LISTEN_ADDR`),
  apart from the listeners of the three APIs. They are not routed by the public reverse proxy and are not part
  of any versioned API.
- They need no customer or staff credential and therefore must never return secrets, customer data or
  configuration values. Their network exposure is a deployment control ([SECURITY.md](./SECURITY.md)).
- Readiness is about Core's own dependencies. Valkey is not one of the checks: an outage degrades rate limiting to
  a conservative in-process limiter and does not by itself endanger money (ADR-18); the exact readiness conditions
  per process are defined in [ARCHITECTURE.md](./ARCHITECTURE.md). The worker is ready when PostgreSQL answers,
  also while the gateway is away; it then settles later.
- The gateway's own health and metrics endpoints (BF-50, Verified (main; identifier present at tag)) are on its
  private listener and are never published. The metrics endpoint of the gateway is off in the template (CT-02).
  Staff see the gateway's state through `GET /gateway/health` (section 5.20).

---

## 8. API lifecycle

### 8.1 Source of truth

| Stage | Source of truth |
|---|---|
| Phase 0 | This document. It is a design. |
| From Phase 1 | Three OpenAPI 3.1 files in the repository: `apps/core/api/openapi/inference.yaml`, `management.yaml` and `admin.yaml`. Phase 1 creates their skeletons and the first endpoint; each later phase fills in the groups it implements. |
| After Phase 1 | Where this document and an OpenAPI file disagree, the OpenAPI file wins and this document is corrected. Changes to an API are made in the OpenAPI file first. |

The TypeScript client for both frontends (`packages/api-client`) is generated from `management.yaml` and
`admin.yaml`, so the consoles cannot drift from the contract. Items marked "proposal" or "fixed in the OpenAPI
file" in this document are decided when the endpoint concerned is added to its file. Each file describes only what
Core implements: `inference.yaml` has `POST /v1/chat/completions` and the two model endpoints; `management.yaml` and
`admin.yaml` have the endpoints of Phases 3 and 4 (section 1.5). They also carry extensions (`x-bdrouter-session`,
`x-bdrouter-permission`, `x-bdrouter-idempotency` and others) from which tests are derived.

### 8.2 Versioning

- The major version is part of the path: `/v1`, `/api/v1`, `/admin/v1`. The three surfaces are versioned
  independently.
- **Not breaking** (no version change): new endpoints; new optional request fields; new response fields; new
  enumeration values in responses; new error codes within an existing HTTP status and `type`; new response
  headers. Clients must ignore response fields and headers they do not know and must treat unknown enumeration
  values and error codes as their general case.
- **Breaking** (needs a new major version, served side by side for a notice period): removing or renaming an
  endpoint or field; changing a type or the meaning of a field; making an optional request field required;
  changing an HTTP status for an existing condition.
- The Inference API additionally follows the OpenAI wire format. When OpenAI adds a request parameter, BDRouter
  does not accept it automatically: it stays rejected (400 `unsupported_parameter`) until it has been assessed
  against the allow-list rule of section 3.3 and added deliberately. Moving a parameter from rejected to
  accepted is not a breaking change.
- Tightening a limit or changing a default that affects cost or output (for example a model's
  `default_output_cap`) is not a wire change but is announced like one, because it changes results for existing
  clients.
- The Admin API has one consumer, the staff console, which is deployed together with it; its compatibility
  window can be short.

### 8.3 Deprecation

- Models have their own lifecycle in the catalog (`draft`, `active`, `deprecated`, `disabled`), independent of
  API versions. A deprecated model is still served and is no longer listed, neither by `GET /v1/models`
  nor by the public catalog (API-Q19). So the catalog does not announce the deprecation; how customers learn of it is
  open (API-Q23).
- Deprecated endpoints and fields are marked in the OpenAPI files and announced to customers; the proposal is
  to signal them additionally with response headers. The length of the notice period is a product policy the
  owner sets (API-Q23); no period is assumed here.
- Changes in the pinned gateway version never change the public contract by themselves: all gateway knowledge
  sits behind Core's adapter (ADR-04), and a gateway upgrade is gated by the contract tests (ADR-26).

### 8.4 Conformance

From Phase 1 the build checks that handlers and OpenAPI files agree and that the generated client is current. Since
Phase 3 `TestTheRoutesAreThoseOfTheContract` (one for each of the two APIs) compares every route, and the rules of
sessions, organizations and permissions, with the contract. `apps/core/api/openapi/openapi_test.go` checks the files
themselves, for example that every operation that shows a secret is marked.
Compatibility of the Inference API with OpenAI client libraries is tested against the mock upstream, including
the differences listed in section 3.12. The phase plan is in
[DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md).

---

## 9. Open questions and owner decisions

### 9.1 Owner decisions that shape this API

The full list and its status are in [PRD.md](./PRD.md). This document states the recommendations of the
Phase 0 documents where there is one and resolves none of them.

| Id | Decision | Effect on this specification | Recommendation in the Phase 0 documents |
|---|---|---|---|
| OD-01 | Wallet currency, and who sets the exchange rate and spread | The `currency` of every amount; the FX endpoints of section 5.10; whether the catalog shows wallet-currency prices | BDT wallet, USD list prices, staff-managed versioned rate; needs finance and legal confirmation |
| OD-02 | Disconnect policy: drain or cancel per model | Section 3.7; the `on_disconnect` column of provider models, which no endpoint sets (section 5.7) | Drain by default; cancel only as a verified per-model opt-in |
| OD-03 | Charging policy, row by row | Which errors and partial results are charged (sections 3.6, 3.7, 3.9) | The defaults in BILLING_DESIGN.md |
| OD-04 | Payment gateway for BDT, merchant onboarding, minimum top-up amount | Section 4.8 validation; the whole of section 6; gateway checkout endpoints | Launch with manual top-up claims; choose a gateway later |
| OD-05 | VAT and tax treatment, invoices and receipts | `tax_micros`; receipt and invoice endpoints, which are not designed | None; needs an accountant or legal opinion |
| OD-06 | Refund policy, promotional or sign-up credit, credit expiry | Refund endpoints of section 5.15; goodwill credits; `non_refundable_micros` | No automatic sign-up or promotional credit in the first release; a goodwill credit or credit-direction adjustment is non-refundable unless its approval payload explicitly marks it refundable |
| OD-07 | Launch providers and models | The content of `GET /v1/models` and of the catalog; every model slug in this document is only an example | None |
| OD-08 | Whether to offer BYOK, and its fee model | The Later groups of section 4.11 | None; the shape is agreed so that it can be added |
| OD-09 | What "marketplace" means beyond a public model catalog | Section 4.10 | A public catalog operated by BDRouter only |
| OD-11 | Hosting target, region and deployment model | All base URLs; the reverse proxy requirements of sections 1.2 and 2.2 | None |
| OD-12 | Email provider and sender domain; SMS or phone sign-up | Email verification and password reset flows of section 4.4. Both are built, but Core can send only to a mail server without encryption and login, which is the local catcher. | Email only; development uses a local mail catcher |
| OD-14 | Data-retention periods and privacy policy; KYC, if any | How far back request history, usage and the audit log can be queried; whether sign-up or top-up needs more fields; the device cookie of section 4.1, which a privacy notice has to name | Proposed defaults in SECURITY.md, to be confirmed |
| OD-15 | Target scale | Numeric values of the limits in section 3.11, and of the throttles and session lifetimes in sections 4.1 and 5.1 | None. The code has working defaults. |
| OD-17 | Staffing for maker-checker | Single-operator mode and the settling period in section 5.3 | Single-operator mode is treated as a temporary exception |

### 9.2 Open questions local to this document

These are gaps or choices in the endpoint contracts. None blocks Phase 1. "Implemented" says what the code does,
not that the owner has agreed. Each is settled when the relevant
OpenAPI group is written, and those marked "owner" need the owner's view. A row that begins with "Settled"
records a decision that is already part of this design; its id is kept so that references to it resolve.

| Id | Question | Proposal | Decided by |
|---|---|---|---|
| API-Q1 | May browsers call the Inference API cross-origin, or is it server-to-server only? | Server-to-server only in the first release; API keys must not be embedded in browser code | Owner, with SECURITY.md |
| API-Q2 | Does the scope `inference` imply `models.read`? | Keep them independent; a key that is created without `scopes` gets both. Implemented in Phase 3; since Phase 4 `GET /v1/models` needs `models.read`. | OpenAPI |
| API-Q3 | Are cache-write tokens exposed in the inline `usage` object, which has no standard OpenAI field for them? | Expose only in the request record at first | OpenAPI |
| API-Q4 | Does Core send its own keep-alive comments on streams, given that gateway heartbeats are not forwarded and intermediaries may close idle connections? | Yes, at a configurable interval, once a proxy is chosen. Not implemented; Core sends no comments today. | Architecture |
| API-Q5 | What does the inline usage show when the provider reported none and settlement is deferred? | Omit the usage object or chunk instead of reporting zeros, which would read as "free". Implemented for both kinds of answer and written in `inference.yaml`. | OpenAPI, with BILLING_DESIGN.md |
| API-Q6 | Embeddings: handling of `user`, and the error code for token-array input | `user` accepted and not forwarded; 400 `unsupported_parameter` with `param: "input"` | OpenAPI |
| API-Q7 | Rate-limit headers: which limit they describe when key and organization limits both apply, and the format of the reset values | The one with less remaining, for requests and for tokens separately; whole seconds with the unit, such as `12s`. Implemented in Phase 3 and written in `inference.yaml`. | OpenAPI |
| API-Q8 | Which endpoint lets a customer change the low-balance threshold, which is stored on the wallet | Accept it in the notification settings. Still open: the notification settings of Phase 3 do not have it, and nothing sends the notice yet. | OpenAPI |
| API-Q9 | Key rotation: new record or same record, and is there an overlap window for the old secret? | New record and prefix; old key revoked at once; consider an optional short overlap later. Implemented in Phase 3 without an overlap. | Owner, with SECURITY.md |
| API-Q10 | Where do customers find the account to pay into for a manual top-up, and is it served by the API? | Static console content configured at deployment; no endpoint | Owner (OD-04) |
| API-Q11 | May a customer withdraw a pending claim? | Not in the first release | Owner |
| API-Q12 | How is a `private` model made available to specific organizations? | Not used in the first release; all listed models are public. Implemented in Phase 4: a private model is served to nobody and looks like an unknown one. | Owner (OD-09) |
| API-Q13 | Does the public catalog show the current exchange rate or indicative wallet-currency prices? | Show USD list prices and the current rate, labelled as subject to change. Still open: Phase 4 shows the USD list prices only. | Owner (OD-01) |
| API-Q14 | Role mapping for groups the matrix does not name (users, payments list, approvals list, gateway health); who approves an organization limit change or a raise of a guard | As mapped in sections 5.2, 5.3 and 5.15; limit changes approved by a second `owner` or `support` user. Implemented in Phase 3 for users, approvals and limits, and in Phase 4 for gateway health and for raises, which a second `owner` or `finance` user approves. | Owner (OD-17) |
| API-Q15 | Operations required by the other documents but not yet placed on an endpoint (table below) | See the table | OpenAPI, per phase |
| API-Q16 | Settled: the review of a customer claim is one staff decision, creates no approval request, is recorded on the intent (`reviewed_by_staff_id`, `reviewed_at`, `verified_amount_micros`, `verified_at`, `rejected_reason`) and in the audit log and appears in the daily review list; I9 covers `adjustment`, `goodwill_credit`, `refund`, `writeoff`, `reversal`, `chargeback` and staff-entered `topup`; customer-claim top-ups are covered by I6 (sections 5.3 and 5.15). | — | — |
| API-Q17 | Settled: every price and FX version needs an approved request; a change beyond the configured percentage can never be approved under the single-operator exception and needs a second, different staff user (sections 5.3 and 5.14). | — | — |
| API-Q18 | Settled: a claim whose verified amount differs is rejected and the customer files a corrected claim; the reference uniqueness applies only to intents that are not `rejected`, `cancelled` or `expired` (partial unique index) (sections 4.8 and 5.15). | — | — |
| API-Q19 | Behaviour of a `deprecated` model on the Inference API, and whether a model whose route was disabled answers 404 `model_not_found` or 503 `model_unavailable` | Deprecated models keep working until disabled; a temporarily unroutable model answers 503. Implemented in Phase 1. Since Phase 4 the lists show only `active` models. | OpenAPI |
| API-Q20 | Exact split between 502 and 503 for gateway faults | 503 when the gateway cannot be reached or drops the request, 502 when it answers with a fault or its answer is lost (section 3.9.3). Implemented in Phase 1. | OpenAPI |
| API-Q21 | Settled in the OpenAPI files. Phase 1: RFC 3339 timestamps in UTC, page sizes (section 2.6), the problem `type` as `urn:bdrouter:problem:<code>` (section 4.2). Phase 3: the problem codes (section 4.2), the header `x-csrf-token` on both APIs (section 4.1), the idempotency conflict codes and 24 hours of retention (section 2.7; working default). | — | — |
| API-Q22 | Programmatic access to the Management API (for example reading usage from a script) | Not in the first release; consider a read-only management scope for API keys later | Owner |
| API-Q23 | Notice period for deprecating endpoints, fields and models | None assumed | Owner |
| API-Q24 | Settled: a frozen or closed wallet answers 403, type `permission_error`, code `wallet_inactive`, not retryable; wallet status takes precedence over the balance block, so a frozen or closed wallet with a zero or negative balance answers 403, not 402; only for up to 2 seconds after a freeze, as long as a cached refusal is believed, may the early refusal at authentication still be 402 (sections 3.1, 3.9.2 and 3.9.3). | — | — |
| API-Q25 | Does a 402 carry the required and the available amount in machine-readable form, in addition to the message (section 3.9.1)? | Three response headers: `x-bdrouter-required-micros`, `x-bdrouter-available-micros`, `x-bdrouter-currency`. Not implemented; there is the message only. | OpenAPI, with BILLING_DESIGN.md |
| API-Q26 | What happens to a requested output limit below 16, which the gateway raises to 16 without a report (section 3.4)? | Raise it to 16 and show the result in the header, as Core does today; the alternative is 400 `invalid_request`. Same question as Q18 of [BILLING_DESIGN.md](./BILLING_DESIGN.md) and P1-01 of [DEVELOPMENT_ROADMAP.md](./DEVELOPMENT_ROADMAP.md) section 12.3. To be settled before the API is published, because a later change of the answer is a breaking one. | Owner |
| API-Q27 | How many messages may one request have (section 3.11)? | A fixed maximum in Core's configuration, answered with 400 `invalid_request` and enforced while the body is read. Implemented in Phase 3 with 2,048 messages and as many content parts, together with limits for stop sequences and names per object; the numbers are working defaults, awaiting the owner. P1-09 of the roadmap. | Owner |
| API-Q28 | What happens to `temperature`, `top_p`, `logprobs` and `top_logprobs` for a reasoning model, from which the gateway removes them without a report (section 3.3)? | 400 `unsupported_parameter` for models that the catalog marks. Implemented in Phase 4: the mark is the missing capability `sampling`, and `logprobs` and `top_logprobs` are refused for every model. Part of P1-08 of the roadmap. | Owner, with the disposition of CT-20 |
| API-Q29 | Does the public catalog need a limit of its own per client address (section 4.10)? | Core answers from memory, so there is none today; decide with the reverse proxy | Owner (OD-11), with SECURITY.md |
| API-Q30 | May forms open that the gateway changes for some model names only: a forced `tool_choice`, and the efforts `none`, `minimal`, `xhigh` and `max` (section 3.3)? | Closed for every model today. The dispositions of CT-29 propose to open the forced choice, as long as no model with an affected name gets the capability. | Owner, with the dispositions of CT-29 |

**API-Q15: operations required by the other documents but not yet placed on an endpoint.**

| Operation | Why it is required | Proposed home |
|---|---|---|
| Staff-entered manual top-up (no customer claim) | The manual top-up rules and approval kind `manual_topup` | Payments group |
| Wallet adjustment request | Approval kind `wallet_adjustment`; ledger type `adjustment` | Wallets group |
| Goodwill credit request | Approval kind `goodwill_credit`; ledger type `goodwill_credit` | Wallets group |
| Write-off of a negative balance; recording a chargeback | Ledger types `writeoff` and `chargeback`; staff-initiated postings use approval kind `wallet_adjustment` with the ledger type named in the payload | Wallets group; chargebacks with the payment gateway phase |
| Recording a refund payout | Refund statuses `processing` and `succeeded`; ledger type `refund_payout` | Refunds |
| Freezing and unfreezing a wallet | Wallet status `frozen` | Wallets group |
| Manual release of a hold that is stuck `held`, as the resolution of a reconciliation item | Reservation `closed_by = staff` (`held → released` through the same compare-and-set; no ledger posting); audited | Reconciliation group; roles `owner`, `finance` |
| Cancelling a pending approval; expiry of pending approvals | Approval statuses `cancelled` and `expired` | Placed and built in Phase 3 (sections 5.3 and 5.14) |
| Staff TOTP enrolment, staff recovery codes, staff password change, staff session list | Mandatory TOTP for every staff user; the first user is created from the command line | Placed and built in Phase 3 (section 5.4) |
| Staff reset of a colleague's password or second factor | Somebody is locked out | Command line only (section 5.1); no endpoint is planned |
| Staff revocation of a customer's API key | The abuse-response procedure (suspend the organization, revoke keys) and leaked-key handling | Organizations group. Until it exists, suspending the organization stops all of its keys. |
| Listing gateway profiles | Routes reference a gateway profile | Read-only, next to gateway health. Until then `POST /routes` uses the managed profile when none is named. |
| Matching gateway settlement payouts | Ledger type `payout`; reconciliation R5 | With the payment gateway phase |

Customer email change and account deletion are not in this list. The first release has no self-service
endpoint for either. Account deletion is a staff-run procedure ([SECURITY.md](./SECURITY.md), section 12.6),
available from Phase 5, before any private beta; self-service email change and account deletion are Later.

Legal, tax, banking and payment-gateway questions specific to Bangladesh are not answered anywhere in this
document. Where an endpoint depends on one (tax fields, receipts, refunds, payment methods, identity checks),
the dependency is stated and the decision is left to the owner with professional advice.
