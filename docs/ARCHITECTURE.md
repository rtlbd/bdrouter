# BDRouter — Architecture

| | |
|---|---|
| **Status** | Draft for owner review |
| **Phase** | 0 (architecture planning). Phase 1, the money core of Phase 2 and Phases 3 and 4 are built and await the owner's review; the staging milestone of Phase 2 is not built |
| **Date** | 2026-12-20; notes of Phases 1 to 3 added 2026-12-24, of the database role for staff and of Phase 4 2026-12-25 |
| **Related** | [PRD](./PRD.md) · [Database schema](./DATABASE_SCHEMA.md) · [API specification](./API_SPECIFICATION.md) · [Billing design](./BILLING_DESIGN.md) · [Security](./SECURITY.md) · [Development roadmap](./DEVELOPMENT_ROADMAP.md) |

## Purpose and scope

This document describes the system architecture of BDRouter, a unified AI model gateway and marketplace built by Route Technologies and aimed first at customers in Bangladesh who pay in Bangladeshi taka (BDT). It records what exists in the repository today, the architecture decisions taken in Phase 0, how the components fit together, how one customer request travels through the system, and how BDRouter integrates the open-source Bifrost gateway. It is a design document. What of it exists as code is listed in [section 1.1](#11-status), and the sections concerned say what is still design. No server, domain, hosting environment or payment gateway exists, nothing is deployed, and every statement about Bifrost is labelled with how it was verified.

This document is the home of the repository analysis, the architecture decision records, the component design, the request lifecycle, the Bifrost integration and deployment profile, the Bifrost capability verification matrix and the Bifrost contract tests. Topics that belong to a sibling document are summarised in two or three sentences and linked.

## Contents

1. [Purpose and status](#1-purpose-and-status)
2. [Repository analysis](#2-repository-analysis)
3. [System context](#3-system-context)
4. [Components and responsibilities](#4-components-and-responsibilities)
5. [Architecture decision records](#5-architecture-decision-records)
6. [Core design](#6-core-design)
7. [Bifrost integration](#7-bifrost-integration)
8. [Customer API request lifecycle](#8-customer-api-request-lifecycle)
9. [Data architecture overview](#9-data-architecture-overview)
10. [Frontend architecture](#10-frontend-architecture)
11. [Monorepo structure](#11-monorepo-structure)
12. [Runtime topology and Docker](#12-runtime-topology-and-docker)
13. [Observability](#13-observability)
14. [Resilience, failure modes and scaling path](#14-resilience-failure-modes-and-scaling-path)
15. [Technical risks](#15-technical-risks)
16. [Open questions and owner decisions](#16-open-questions-and-owner-decisions)

- [Appendix A. Bifrost capability verification matrix](#appendix-a-bifrost-capability-verification-matrix)
- [Appendix B. Bifrost contract tests](#appendix-b-bifrost-contract-tests)
- [Appendix C. Bifrost fact register](#appendix-c-bifrost-fact-register)

---

## 1. Purpose and status

### 1.1 Status

Phase 0 found BDRouter at a clean start and produced seven documents and nothing else: no application code, no configuration, no dependency, no deployment. The architecture below is a proposal for the owner to review. Implementation at scale starts only after that review.

Phase 1 followed. Its foundation (commit `de56e7e`, 2026-12-24) adds the first code, configuration and development environment; [section 11.1](#111-proposed-layout) shows what exists. There is still no deployment. The contract tests of Appendix B and a first billed request, end to end but not streamed, followed (commit `044a693`, same date). Where Phase 1 settled or contradicted something in this document, the section concerned says so.

Phase 2 (same date) added the money core: streamed chat, settlement of every failure branch, deferred settlement and recovery, the sweeper, the outbox, reconciliation levels R1 and R2, the reader of gateway evidence, the settings of the money path in `system_settings`, and the processes `edge` and `worker`. Several Phase 2 rules rest on questions that the owner has not answered. They are marked "working default, awaiting the owner".

Phase 3 (same date) added identity and access:

- customer accounts with sessions, email tokens and an optional second factor, one personal organization for each user, and the Management API for them and for API keys;
- the check of an API key with all its refusals, a sealed cache in Valkey, and limits for keys, organizations and client addresses;
- staff accounts with a mandatory second factor, the fixed roles, approvals by a second person, the Admin API for staff, organizations, users, wallets, requests, approvals and the audit log, and the staff console;
- the hash-chained audit log with heads exported outside the database, security events, and the clean-up job;
- the processes `api` and `admin` and the operator command `staff`.

Every number chosen in Phase 3 is a working default, awaiting the owner. The [Phase 3 report](./PHASE3_REPORT.md) has the results, the limits and the open decisions.

Phase 4 (2026-12-25) added the catalog and the prices:

- a database role for the worker, so that reconciliation, the audit log and the clean-up no longer share the rights of the processes that customers reach;
- the administration of providers, models and routes, with route probes by the worker and an activation rule that the database enforces;
- versions of provider prices, list prices and exchange rates with a guard rail, which need an approved request, and the settings that staff change at run time;
- drain mode, the drift check, the health view of the gateway and the alarm on the cost of a provider in an hour;
- the public catalog, `GET /v1/models`, and the full list of chat parameters with a check against what the model can do and what a contract test has shown.

Every number chosen in Phase 4 is a working default, awaiting the owner. All of it was tested against the mock upstream on the pinned image; no real provider was called (CT-17). The [Phase 4 report](./PHASE4_REPORT.md) has the results, the limits and the open decisions.

Still not built: the pages of the customer console, usage rollups, embeddings, top-ups and refunds, reconciliation levels R3 to R6, alert delivery and the staging milestone.

The technology stack was fixed by the owner: a Go backend, Vue 3 with TypeScript for the frontends, PostgreSQL, Valkey (an open-source in-memory data store compatible with the Redis protocol), Bifrost OSS (the open-source edition of the Bifrost gateway) as the AI gateway, and Docker.

### 1.2 Identifiers used in this document

The seven documents share a small set of identifier families so that a decision, a fact or a test can be referred to precisely.

| Prefix | Meaning | Home |
|---|---|---|
| ADR-01 … ADR-32 | Architecture decision records | [Section 5](#5-architecture-decision-records) of this document |
| BF-01 … BF-77 | Bifrost facts: the only statements about Bifrost that the documents may assert. The numbering has gaps; there are 50 facts. BF-73 to BF-77 were added in Phase 1 from the contract tests | [Appendix C](#appendix-c-bifrost-fact-register) |
| CT-01 … CT-30 | Bifrost contract tests: executable checks that turn a fact that was only read into a fact that was tested. CT-29 and CT-30 were added in Phase 4 | [Appendix B](#appendix-b-bifrost-contract-tests) |
| OD-01 … OD-17 | Owner decisions: questions only the owner can settle | [PRD](./PRD.md); the ones relevant here are in [section 16](#16-open-questions-and-owner-decisions) |
| I1 … I9 | Data invariants (for example I3: the reserved amount on a wallet equals the sum of its held reservations) | [Database schema](./DATABASE_SCHEMA.md) |
| R1 … R6 | Reconciliation levels (for example R3: Core usage compared with gateway evidence) | [Billing design](./BILLING_DESIGN.md) |

"v1" means the first release: the scope of Phases 1 to 6, hardened in Phase 9 ([Development roadmap](./DEVELOPMENT_ROADMAP.md)). Phase 7 (payment gateway) and Phase 8 (bring-your-own-key, BYOK) are increments that depend on owner decisions OD-04 and OD-08. "Later" means designed for but not part of v1.

### 1.3 Verification labels for Bifrost statements

No part of Bifrost was built or run during Phase 0. Every statement about Bifrost therefore carries one of the labels below. **"Verified" always means "read in the source code", never "executed".** The contract tests in Appendix B are what turns a reading into a tested fact, and no implementation may rely on a Bifrost behaviour before its contract test has passed against the pinned image.

| Label | Meaning |
|---|---|
| **Verified (tag)** | Read in the source at the release tag `transports/v2.9.2`, which is the version BDRouter pins. |
| **Verified (main; identifier present at tag)** | The behaviour was read on the `main` branch; the identifiers involved (function, field or configuration key names) were confirmed to exist at the release tag, but the code path was not re-read there. |
| **Verified (main)** | Read on the `main` branch only and not compared with the release tag. |
| **Docs-only** | Stated in the Bifrost documentation source; not confirmed in code. |
| **Unverified** | Claimed by the vendor or assumed; not confirmed in either code or documentation that could be checked. |
| **Enterprise-only** | Exists only in the closed Bifrost Enterprise product; not available in the open-source gateway and never to be described as available. |
| **Not supported** | Does not exist in the open-source gateway at all. |
| **Observed (CT-nn)** | The label of BF-73 to BF-77 only: first established by running the pinned image in the contract test named, not by reading. |

Where the label for a fact was established only for part of the fact (for example the route exists at the tag, but the content of its response was read on `main`), this document gives the label per part. Where no label had been established for a part, this document uses the weaker label **Verified (main)** rather than a stronger one.

Since Phase 1 the pinned image can be run. A fact that execution confirms or contradicts keeps its Phase 0 label, which describes how it was read, and gains a note that starts with **Observed**. Every such note in this document refers to `maximhq/bifrost` v2.9.2 with the image digest `sha256:1d0a243bf1d1c3e52c4673e0b8a0fca937774c3172e46023d1b5865cde76352e`, shortened to `sha256:1d0a243b…` after this point, and to 2026-12-24 unless another date is given. An observation made while the foundation was built is not a contract-test result and does not replace one. A note that names a contract test, for example "**Observed** (CT-07)", rests on that test against this image. Where it contradicts the reading, it says so, and the note counts, not the reading. The outcomes of all tests are in [Appendix B.4](#b4-outcomes-of-the-phase-1-run). They were obtained against a mock provider that speaks the OpenAI wire format; what real providers do is still open (CT-17).

---

## 2. Repository analysis

### 2.1 State of the repository today

**This section 2 describes the repository and the research at Phase 0, and is kept as that record.** "Today" in it means 2026-12-20, before any document was written. The repository as it is since Phase 1 is described in [section 11.1](#111-proposed-layout).

The repository was inspected before any document was written. No documentation directory existed, so the seven Phase 0 documents are new files, not updates.

| Item | Finding |
|---|---|
| Hosting | A public GitHub repository. Because it is public, everything committed to it is world-readable from the first commit. |
| Tracked files | Two: `README.md` (11 bytes, containing only the heading `# bdrouter`) and `CLAUDE.md` (the project instruction file that defines the Phase 0 task and its constraints). |
| History | Two commits, both dated 2026-12-20: `1c05403` "Create README.md" and `e847837` "Create CLAUDE.md". |
| Branches | `main` and one working branch created for the Phase 0 documentation. Both point at commit `e847837`, locally and on the remote. |
| Working tree | Clean at the time of inspection. |
| Application code | None. No Go module, no frontend workspace, no SQL. |
| Project configuration | None. No `go.mod`, `package.json`, `pnpm-workspace.yaml`, Dockerfile, Compose file, `Makefile` or environment template. |
| Continuous integration | None. No `.github/workflows` directory. |
| Licence | None. The repository is public but carries no `LICENSE` file, which means no rights are granted to anyone who reads it. Choosing a licence, and deciding whether the code stays public, is owner decision OD-10. |
| Ignore and editor rules | None. No `.gitignore` or `.editorconfig`. |
| Existing documentation | None beyond the one-line `README.md`. |
| Infrastructure | None exists and none is assumed: no production server, no domain, no hosting account, no payment gateway or merchant account, no AI provider account, no email provider, no public HTTPS origin. |

The foundational files that are missing, and that Phase 1 creates, are listed in [section 11.2](#112-missing-foundational-files).

### 2.2 How the Bifrost research was done

BDRouter depends on Bifrost for all traffic to AI providers, so its real behaviour was researched before any design decision was taken.

| Aspect | What was done |
|---|---|
| Source examined | A shallow clone of the public repository `github.com/maximhq/bifrost`: the `main` branch at commit `54bbd66` (2026-12-19), plus a depth-1 fetch of the release tag `transports/v2.9.2` (commit `8dd4e5c`, 2026-12-18). |
| Documentation | The hosted documentation site was not reachable from the working environment. The documentation source that lives in the same repository (its `docs/` directory) was read instead. Anything the hosted site says that differs from that source was not seen. |
| Method | Eight research passes, one per topic area (release, licence and Enterprise boundary; providers, catalogue and pricing; HTTP API surface; governance, virtual keys and budgets; reliability and routing; caching and observability; usage and cost accounting; integration, deployment and security). Each pass was followed by an independent verification pass that re-read the cited source. |
| Volume | Roughly 250 individual claims were produced. About 50 of them were corrected during independent verification. |
| Execution | Nothing was built and nothing was run. No container image was pulled, no registry was queried, no request was sent to any Bifrost process. |

### 2.3 Limits of the research

These limits shape the whole design and are the reason the contract tests exist.

1. **The `main` branch is not the release.** `git diff transports/v2.9.2 HEAD` reports 1,977 changed files. The `main` branch is a pre-release tree for an unreleased v3.0.0, although its version files are identical to those at the tag. Most code was read on `main` and then spot-checked by identifier at the tag. A behaviour read on `main` may differ in the released image.
2. **Reading is not running.** Every "Verified" label means that the code was read. Configuration defaults, error paths and timing were not observed in a running process.
3. **Providers that do not speak the OpenAI wire format were not read line by line.** How the Anthropic, Gemini, Bedrock and similar converters report usage and honour output caps is **Unverified**. Only a smoke test against the real provider (CT-17) can establish it, and that needs provider accounts the owner has not yet opened.
4. **The published artefact was not inspected.** The contents of the container registry, the image digest and whether the v2.9.2 image is signed are **Unverified**. Phase 1 has since recorded the digest and looked for a signature; see BF-04 in [Appendix C](#c1-release-and-licence).
5. **Vendor performance figures were not reproduced** and are **Unverified** (BF-62).

The consequence is a rule that runs through this document: every Bifrost-dependent assumption is listed as a contract test in [Appendix B](#appendix-b-bifrost-contract-tests), and the test must pass against the pinned image before implementation relies on the assumption.

---

## 3. System context

The diagram shows the people and systems around BDRouter and the three components inside it. Dotted lines are integrations that are planned for a later phase and for which nothing has been chosen.

```mermaid
flowchart TB
  dev["Customer application using an OpenAI-compatible client"]
  cust["Customer browser"]
  staffb["Staff browser on a restricted network"]
  psp["Payment gateway - later, none chosen"]
  mail["Mail provider - later, none chosen"]
  prov["AI providers"]

  subgraph bd["BDRouter deployment - hosting target not decided"]
    proxy["Edge reverse proxy - TLS termination, product not chosen"]
    web["web - static customer console and public catalog"]
    adminapp["admin - static staff console"]
    edge["core-edge - bdrouter edge - public inference ingress"]
    api["core-api - bdrouter api - management API and payment webhooks"]
    adm["core-admin - bdrouter admin - separate listener"]
    worker["core-worker - bdrouter worker - background jobs"]
    bifrost["bifrost - Bifrost OSS v2.9.2 - private, single replica"]
    pg[("postgres - databases bdrouter and bifrost")]
    vk[("valkey")]
  end

  dev -->|"HTTPS, Bearer BDRouter API key"| proxy
  cust -->|"HTTPS"| proxy
  proxy --> edge
  proxy --> api
  proxy --> web
  staffb -->|"VPN or IP allow-list"| adminapp
  staffb -->|"VPN or IP allow-list"| adm
  edge -->|"private HTTP, two native inference routes, health and canary"| bifrost
  worker -->|"private HTTP, logs and health, probes and drift checks"| bifrost
  bifrost -->|"HTTPS egress, provider hosts only"| prov
  edge --> pg
  api --> pg
  adm --> pg
  worker --> pg
  bifrost -->|"database bifrost only"| pg
  edge --> vk
  api --> vk
  adm --> vk
  psp -.->|"webhook, later"| proxy
  api -.->|"later"| psp
  api -.->|"later"| mail
  worker -.->|"later"| mail
```

Three properties of this picture are deliberate and are explained by the decision records in section 5:

- **BDRouter Core is the only public entry point for inference.** Customers never reach Bifrost. Bifrost's port is not published anywhere.
- **Bifrost is a private data plane.** Only Core talks to it, and Bifrost is the only component that talks to AI providers.
- **Staff use a separate entry.** The staff console and the admin API sit on their own listener, which the public reverse proxy does not route by default.

---

## 4. Components and responsibilities

### 4.1 The three components

| Component | What it is | What it is responsible for |
|---|---|---|
| **BDRouter Core** | One Go binary, `bdrouter`, run as several processes (`edge`, `api`, `admin`, `worker`) | All business logic and the control plane: identity, API keys, catalog, prices, exchange rates, wallet, reservations, ledger, payments, usage records, reconciliation, rate limiting. It is also the public inference ingress: every customer request to a model enters and leaves through Core. |
| **Bifrost OSS** | The stock, unmodified open-source Bifrost gateway image, pinned to v2.9.2 | The private AI data plane: provider protocol adapters, provider key selection, same-provider retries, and normalisation of streaming responses. It holds the platform's provider keys. |
| **Frontends** | Two Vue 3 + TypeScript applications: `apps/web` and `apps/admin` | `apps/web` is the customer console and the public marketplace catalog. `apps/admin` is the staff console. Both are static applications that call Core's HTTP APIs and nothing else. |

### 4.2 Who owns which concern

| Concern | Core | Bifrost | Frontend |
|---|---|---|---|
| Customer authentication, sessions, API keys | Owns | Not involved | User interface |
| Staff authentication, roles, approvals | Owns | Not involved | Admin user interface |
| Rate limiting and concurrency per tenant | Owns (counters in Valkey) | Not used for tenants | Shows limits |
| Model catalog, routes, prices, exchange rates | Owns | Holds provider configurations and platform keys only | Marketplace and admin user interface |
| Wallet, reservations, ledger, payments | Owns | Not involved | User interface |
| Provider protocol translation, streaming normalisation | Not involved | Owns | Not involved |
| Provider key selection, same-provider retry, key rotation | Configures (through `config.json`) | Owns | Not involved |
| Usage tokens | Parses, prices, records | Reports inline and in its logs | Displays |
| Cost | Computes; authoritative | Computes; used as evidence only | Displays |
| Request content (prompts and responses) | Relays, never stores | Relays; content logging switched off | Not involved |

### 4.3 Communication paths

| From | To | Transport | Details |
|---|---|---|---|
| Customer application | Edge reverse proxy, then `bdrouter edge` | HTTPS | `Authorization: Bearer <BDRouter API key>`. The reverse proxy terminates TLS; no product has been chosen for it. |
| Customer browser | `web` static application, then `bdrouter api` | HTTPS, JSON | Session cookie plus a CSRF (cross-site request forgery) token header. The API is built; the page is a placeholder that calls nothing yet. |
| Staff browser | `admin` static application, then `bdrouter admin` | HTTPS, JSON | A separate listener that the public proxy does not route by default. Session cookie plus CSRF token header, both different from those of customers. |
| `bdrouter edge` | Bifrost | Private HTTP | Native routes only: `POST /v1/chat/completions` and `POST /v1/embeddings` for customer requests, plus `GET /health` and the per-profile canary behind its readiness check. Every header is written by Core; see [section 7.2](#72-routes-and-headers-core-uses). |
| `bdrouter worker` | Bifrost `/api` and the inference routes | Private HTTP | Read-only evidence and health calls with a session cookie; platform-initiated probes and drift checks with the profile key, marked `x-bf-lh-purpose`; see [section 7.2](#72-routes-and-headers-core-uses). |
| Core | PostgreSQL database `bdrouter` | PostgreSQL protocol | Core's own database. |
| `bdrouter edge`, `api`, `admin` | Valkey | Valkey protocol | Rate-limit counters, concurrency leases, a sealed authentication cache and the throttles of logins ([section 9.2](#92-valkey)). Never money. The worker does not use Valkey. |
| Bifrost | PostgreSQL database `bifrost` | PostgreSQL protocol | Bifrost's own configuration and log store. |
| Bifrost | AI providers | HTTPS | Egress restricted to provider hosts (and a datasheet mirror, if one is used; today the datasheets are mounted files, see section 7.3). |
| `bdrouter api` | Payment gateway | HTTPS egress | Later. No gateway is chosen or assumed (OD-04). |
| Payment gateway | `bdrouter api` at `/webhooks/payments/{provider}` | HTTPS | Later. Needs a public HTTPS origin, which does not exist today. |
| `bdrouter api` | Mail server | SMTP without TLS and login | Development only: the local mail catcher. No provider or sender domain is chosen (OD-12), and a real one needs TLS and a login first. |

Two rules complete the picture. No component other than Core talks to Bifrost. Bifrost's port is never published.

---

## 5. Architecture decision records

Each record gives the decision, the rationale, the consequences and, where alternatives were weighed, the alternatives that were rejected. A Bifrost fact is cited by its id followed by its verification label in square brackets, for example `BF-44 [Verified (tag)]`; the facts themselves are in [Appendix C](#appendix-c-bifrost-fact-register). "v1" and "Later" are defined in [section 1.2](#12-identifiers-used-in-this-document).

| Id | Decision in one line |
|---|---|
| ADR-01 | Three components: Core, Bifrost, frontends |
| ADR-02 | Core is in the inference path; Bifrost is never exposed publicly |
| ADR-03 | Integration with Bifrost is HTTP only |
| ADR-04 | An anti-corruption layer isolates all Bifrost knowledge |
| ADR-05 | Core is the only financial source of truth |
| ADR-06 | Bifrost virtual keys are routing and credential profiles, not customer identities |
| ADR-07 | Core prices every request itself |
| ADR-08 | Reserve, dispatch, settle, with a hard output cap |
| ADR-09 | Holds are not ledger entries |
| ADR-10 | Money is integer micro-units |
| ADR-11 | Wallet currency is BDT (recommended; owner decision OD-01) |
| ADR-12 | Core generates every upstream request id |
| ADR-13 | Positive allow-list for headers and body |
| ADR-14 | Core always sends an explicit `provider/model` and no fallbacks |
| ADR-15 | A fixed hierarchy of usage sources for settlement |
| ADR-16 | Disconnects: drain by default |
| ADR-17 | The reservation row is the single settlement gate |
| ADR-18 | Valkey is never trusted for money, identity or amounts |
| ADR-19 | PostgreSQL: one server, two databases, separate roles |
| ADR-20 | Bifrost runs as a single replica in v1 |
| ADR-21 | Modular monolith |
| ADR-22 | Payments behind a port; manual top-up first |
| ADR-23 | Bring-your-own-key through a separate Bifrost instance (later phase) |
| ADR-24 | No semantic caching in v1 |
| ADR-25 | No prompt or response content is persisted |
| ADR-26 | Bifrost is pinned by version and image digest |
| ADR-27 | Three API surfaces with different contracts |
| ADR-28 | Organizations own everything billable |
| ADR-29 | Gateway configuration is config-as-code |
| ADR-30 | All hostnames and origins are configuration |
| ADR-31 | Staff identity is separate from customer identity |
| ADR-32 | Email is behind a port |

### ADR-01 — Three components

- **Decision.** The system has three components. (1) BDRouter Core, written in Go, holds the business logic and the control plane and is also the public inference ingress. (2) Bifrost OSS is the private AI data plane: provider adapters, key selection, same-provider retries and streaming normalisation. (3) Two Vue 3 + TypeScript frontends: `apps/web` (customer console and public marketplace catalog) and `apps/admin` (staff console).
- **Rationale.** Identity, money and pricing are the product and must live in code BDRouter controls and can test. Translating to and from dozens of provider protocols is undifferentiated work that an existing gateway already does. Static frontends over a documented API keep the browser tier free of business logic.
- **Consequences.** Core sits on the hot path of every inference request and must be fast and highly available. Two frontends are built and deployed separately. Bifrost becomes a dependency whose behaviour has to be pinned and tested (ADR-26).

### ADR-02 — Core is in the inference path; Bifrost is never exposed publicly

- **Decision.** Customers send inference requests to Core. Core authenticates, prices, reserves funds, then calls Bifrost on a private network and relays the result. Bifrost has no public address.
- **Rationale.** Each of the following facts rules out exposing Bifrost directly:
  - BF-20 [Verified (main); the multi-node statement is Docs-only]: with a database-backed configuration store the open-source gateway is effectively single-replica, and its configuration, virtual keys and counters live in process memory.
  - BF-32 [Verified (main; identifier present at tag)]: its budgets are US-dollar floating-point caps checked against usage that is recorded after the response, with no reservation and no BDT. Concurrent requests overshoot. A prepaid wallet cannot be enforced with them.
  - BF-40 [Verified (main; identifier present at tag)]: it does not return its computed cost to the caller.
  - BF-50 [Verified (main; identifier present at tag)]: one listener serves inference, the management API, the dashboard, metrics and more; the dashboard cannot be disabled, there is no separate admin port and no TLS.
  - BF-53 [Verified (tag)]: open-source admin authentication is one username and password.
  - BF-55 [Verified (main; identifier present at tag)]: many caller-controlled headers change gateway behaviour.
- **Consequences.** Every request takes an extra network hop and is decoded and re-encoded by Core. Core must implement a streaming relay. Core's availability bounds inference availability.
- **Rejected alternatives.** (a) Bifrost as the public ingress with a custom plugin that calls Core: this needs a self-built dynamic gateway binary, shares one listener with Bifrost's admin API and dashboard, and couples BDRouter to a plugin interface that is changing (BF-57 [Verified (main; identifier present at tag)]). (b) Embedding the Bifrost Go SDK in Core: this violates the owner's rule that Core stays independent of Bifrost internals, pins Core's Go toolchain to Bifrost's, and depends on interfaces that are changing between the release and `main` (BF-58 [Verified (main; identifier present at tag)]).

### ADR-03 — Integration mode is HTTP only

- **Decision.** Core talks to the stock, unmodified Bifrost image over private HTTP. There is no fork, no custom plugin, no SDK import and no SQL against Bifrost's database.
- **Rationale.** An unmodified image can be upgraded by changing a pin. An HTTP boundary can be tested from outside with a mock provider, which is exactly what the contract tests do. Nothing in Core's build depends on Bifrost's source.
- **Consequences.** Core can use only what Bifrost exposes over HTTP. Evidence about a request is fetched through Bifrost's logs API rather than read from its tables. Because cost is not returned inline (BF-40 [Verified (main; identifier present at tag)]), Core prices requests itself (ADR-07). Changing gateway configuration needs a restart (ADR-29).
- **Rejected alternatives.** Forking Bifrost; writing a custom plugin (BF-57 [Verified (main; identifier present at tag)]); importing the SDK (BF-58 [Verified (main; identifier present at tag)]); reading Bifrost's tables directly.

### ADR-04 — Anti-corruption layer

- **Decision.** All knowledge of Bifrost lives in one package, `internal/aigateway/bifrost`, behind the port `internal/aigateway`. No other package may import the adapter or mention Bifrost header names, virtual keys or the `extra_fields` response block. The adapter decodes gateway responses into typed structures and Core re-encodes its own output. **Gateway bytes are never forwarded to customers**: not headers, not bodies, not server-sent-event frames, not error messages.
- **Rationale.** The owner requires Core to stay independent of Bifrost internals. Bifrost releases quickly and breaks interfaces (BF-05 [cadence Docs-only; upcoming changes Verified (main)]). Re-encoding is also a security control: nothing the gateway or a provider adds to a response can leak to a customer unless Core's own schema has a field for it.
- **Consequences.** Replacing Bifrost means writing another adapter, not rewriting Core. Each response is decoded and encoded once more than strictly necessary. The import rule is enforced mechanically: `make arch-check` (package `internal/archcheck`) runs in continuous integration. Its rules are in [section 6.2](#62-packages), including the one wiring file that may import the adapter.

### ADR-05 — Core is the only financial source of truth

- **Decision.** Wallets, reservations, prices, exchange rates, the ledger and usage records live in Core's PostgreSQL database. Bifrost budgets and rate limits are not used for customers. Bifrost cost figures are reconciliation evidence only.
- **Rationale.** Bifrost's cost is a floating-point US-dollar figure computed from a vendor price sheet and is not returned to the caller (BF-40 [Verified (main; identifier present at tag)]). Its logs are written asynchronously, can be dropped, re-priced in place, bulk deleted and expired (BF-45 [routes Verified (tag); content Verified (main)]): they are evidence, not a ledger.
- **Consequences.** Core carries the full weight of financial correctness, which is why the billing design is specified in detail in [Billing design](./BILLING_DESIGN.md). Bifrost can be restarted, replaced or lose its logs without any customer balance changing.

### ADR-06 — Bifrost virtual keys are routing and credential profiles, not customer identities

- **Decision.** A Bifrost virtual key is a credential that Bifrost uses to decide which providers, models and stored provider keys a request may use. BDRouter uses one static profile in v1, named `managed-default`, declared in `config.json`. Customer identity, limits and attribution are Core concerns. Core sends attribution to Bifrost only as log metadata in `x-bf-lh-*` headers, and only as opaque ids plus, on platform-initiated calls, a fixed purpose marker (`x-bf-lh-purpose`); never email addresses or names.
- **Rationale.** Creating one virtual key per customer would put customer state into a single-replica, in-memory store (BF-20 [Verified (main)]) and make Bifrost's admin API part of sign-up. Virtual-key values are stored reversibly and returned in plaintext by the admin API unless redaction is requested (BF-30 [Verified (tag)]).
- **Consequences.** Bifrost provides no tenant isolation for stateful objects. Its object-ownership control scopes files, batches and similar objects to the virtual key that created them (BF-34 [Verified (main); not compared with the tag]), and all BDRouter customers share one virtual key. Therefore v1 exposes no files, batches, stored responses, asynchronous jobs, realtime sessions or passthrough routes.
- **Contract results.** CT-03 confirms the static profile and its deny-by-default lists. CT-21 fails on the rotation of its value: Bifrost stores the environment reference, not the value, so a changed variable is no rotation and the cooldown has no effect; and a value rotated through `/api` survives restarts (BF-30). The predefined consequence is to re-evaluate this record (Appendix B.3). **Working default, awaiting the owner:** keep the static profile in `config.json`, change its value in Core and Bifrost together under drain mode or by declaring a second variable while the first stays set, and never use the rotate route. Core refuses at its start a profile key without the `sk-bf-` prefix.

### ADR-07 — Core prices every request itself

- **Decision.** Core computes the provider cost and the customer price of every request from the usage tokens, using its own decimal price book. It never uses Bifrost's cost and never uses a `usage.cost` value reported by a provider.
- **Rationale.** Bifrost's computed cost never reaches the caller (BF-40 [Verified (main; identifier present at tag)]). A provider-reported `usage.cost` overrides Bifrost's catalogue pricing and is copied from any OpenAI-compatible upstream (BF-48 [Verified (main; identifier present at tag)]), so it is a value an upstream can set arbitrarily. Usage tokens, by contrast, are returned inline (BF-41 [Verified (main; identifier present at tag)]).
- **Consequences.** BDRouter must maintain two versioned price lists: what it pays each provider and what it charges customers. A price dimension that the price book cannot express means the model is not listed. The formulas are in [Billing design](./BILLING_DESIGN.md).

### ADR-08 — Reserve, dispatch, settle, with a hard output cap

- **Decision.** Every billable request follows three steps in PostgreSQL: reserve an upper bound of its cost, dispatch it, then settle on actual usage. Core computes one effective output cap and always sends exactly one field upstream to enforce it, `max_completion_tokens`. The number of choices `n` is always 1. The adapter fails the attempt as a gateway fault if the gateway reports that it dropped a token-limit parameter or converted the request to another type. A model may be listed only if its cap has been verified against the real provider (`provider_models.cap_verified`, set by CT-17 and protected by CT-20).
- **Rationale.** A prepaid wallet is only safe if the worst case of a request is known before it is sent. The output cap is what bounds the worst case. Bifrost's compatibility plugin is on by default and can drop `max_completion_tokens` or convert a chat request to another API (BF-63 [Verified (tag)]), which would silently remove the bound; the deployment profile switches it off and the adapter checks for it anyway.
- **Consequences.** Customers always have an output cap, either their own or a default. A request whose worst case the wallet cannot cover is refused with HTTP 402 rather than sent. Models whose provider does not honour the cap cannot be offered.
- **Contract results.** CT-20 fails. A cap of 16 or more reaches the provider unchanged, streamed or not. **A cap below 16 is raised to 16 without a report**, with every compatibility flag `false` (BF-63), so a hold computed from a smaller cap is not an upper bound. Excluding the provider, the predefined consequence, does not fit: by the source, all providers on the OpenAI wire format share this converter. **Working default, awaiting the owner:** the guarantee holds for an effective cap of at least 16, and Core raises a smaller customer value to 16, in the cap, the hold and the `x-bdrouter-max-output-tokens` header alike. The alternative is to refuse it with HTTP 400. The adapter's check cannot replace this rule, because Bifrost reports neither this change nor a cap lowered by `should_convert_params`.
- **Output above the cap.** A provider that honours the cap cannot report more output than it allows. Core does not capture such a count by itself: the request waits for a person ([section 8.5](#85-failure-branches), row 9a; Q19, working default, awaiting the owner). Since Phase 4 such an answer also withdraws the verification of the cap and stops every route of that provider model.

### ADR-09 — Holds are not ledger entries

- **Decision.** A reservation is an encumbrance recorded in `wallet_reservations` and summed in `wallets.reserved_micros`. Only captures, top-ups, refunds, credits and adjustments are posted to the immutable double-entry ledger.
- **Rationale.** The ledger records money that has moved. A hold is a short-lived promise that is usually released in part within seconds; posting and reversing it would at least double ledger volume and blur what revenue is.
- **Consequences.** The spendable amount is `balance_micros − reserved_micros`. Invariant I3 ties `reserved_micros` to the sum of held reservations and is checked by reconciliation.

### ADR-10 — Money is integer micro-units

- **Decision.** Ledger and wallet amounts are 64-bit integers counting micro-units of the wallet currency (1 BDT = 1,000,000 micros). Prices and provider costs are exact decimals in US dollars. Arithmetic uses arbitrary-precision decimals, never binary floating point. There is exactly one rounding per request: the customer charge rounds up to the next micro.
- **Rationale.** Per-token prices are far smaller than the smallest currency unit, so whole minor units would lose value on every request, while binary floating point cannot represent decimal amounts exactly and accumulates drift.
- **Consequences.** All amounts in APIs and tables are integers with a currency code. A `rounding` ledger account exists and is expected to stay at zero.

### ADR-11 — Wallet currency is BDT (recommended; owner decision OD-01)

- **Decision.** The recommendation is that wallets are denominated in BDT. Model prices are kept in US dollars per 1,000,000 tokens. A versioned, staff-managed exchange rate (USD to BDT: a mid rate plus a spread) converts at request time and is pinned on the reservation. The schema is currency-agnostic. The owner decides (OD-01), and the choice needs confirmation from finance and legal advisers.
- **Rationale.** Customers pay and think in BDT, while providers bill in US dollars. Pinning the rate on the reservation means a request is charged at the rate the customer saw when it was admitted.
- **Consequences.** BDRouter carries exchange-rate risk between top-up and usage, managed through the spread and a maximum rate age after which requests fail closed. Who sets the rate and the spread is part of OD-01.

### ADR-12 — Core generates every upstream request id

- **Decision.** Core generates an `attempt_id` (a UUID version 7) for every upstream call and sends it as `x-request-id`. Customer-supplied ids never reach Bifrost. In v1 there is exactly one upstream call per customer request.
- **Rationale.** Bifrost uses a caller-supplied `x-request-id` as its request id and as the primary key of its log row; duplicate ids are silently dropped and concurrent duplicates collide in memory (BF-44 [Verified (tag)]). If customers could choose the id, they could erase or confuse the evidence for a request.
- **Consequences.** The customer-visible id is a separate `request_id`, returned in the `x-request-id` response header. Evidence for a request is looked up by `attempt_id`.
- **Contract results.** CT-10 fails, and the predefined consequence applies: uniqueness is enforced in Core only. A duplicate is not always dropped. When a request ends after the row of a later request with the same id was written, Bifrost overwrites the tokens of that finished row and keeps its metadata, and `dropped_requests` stays 0 (BF-44). Core therefore never reuses an `attempt_id`, not even to repeat a call whose outcome is unknown.

### ADR-13 — Positive allow-list for headers and body

- **Decision.** Core builds the upstream request from scratch. No customer header is forwarded. Body fields are validated against a per-endpoint allow-list and unknown fields are rejected with HTTP 400 `unsupported_parameter`. Content URLs must be `data:` URIs in v1; `http` and `https` content URLs are rejected. Responses are re-encoded by Core (ADR-04): `extra_fields`, `usage.cost`, `x-bifrost-*` headers and provider headers never reach customers, and error messages are written by Core.
- **Rationale.** Many request headers and the body field `fallbacks` change gateway behaviour (BF-55 [Verified (main; identifier present at tag)]). Bifrost can fetch customer-supplied content URLs from its own network position (BF-66 [Verified (main; identifier present at tag)]), which would be a server-side request forgery surface inside the private network. A deny-list would miss whatever the next gateway release adds; an allow-list does not.
- **Consequences.** New upstream parameters are unavailable until Core adds them. Customers cannot reference images by URL in v1. The per-endpoint allow-list is in the [API specification](./API_SPECIFICATION.md).
- **Contract results.** CT-11 and CT-23 pass: a request with only Core's headers is sufficient, and each control header that was tried shows why customer headers must not pass. The list of such headers in BF-55 was incomplete, which is the case for an allow-list. Bifrost drops unknown body fields without a word, so Core must refuse them itself. For the answers a non-streamed chat can get, `make test-integration` sends recorded answers of the pinned image through the whole of Core and compares the complete body and header names; `make test-adapter` fails when the image sends something other than the recording. Streams have such tests since Phase 2: `TestStreamBytes` in `internal/inference` compares the bytes that Core writes, and `TestStreaming` in `tests/e2e` rebuilds each event of a streamed answer through the running system from the documented fields and compares it. Embeddings need the same test when Core offers them.

### ADR-14 — Explicit `provider/model`, no fallbacks

- **Decision.** In v1 Core always sends an explicit `provider/model` and never sends `fallbacks`. Bifrost's same-provider retries stay enabled with a small `max_retries` (1 is recommended). Cross-provider fallback chains, authored by Core and priced by the route that actually served, are Later.
- **Rationale.** A bare model name makes Bifrost choose a provider by weight and add fallbacks on its own (BF-33 [Verified (main; identifier present at tag)]). Different providers have different prices, so a request priced for one route could be served by another. One logical request can already cause several upstream calls through retries (BF-47 [default `max_retries` Verified (tag); remainder Verified (main)]).
- **Consequences.** If the single route of a model is down, the model is down. Earlier attempts inside a Bifrost retry may be billed by the provider; that cost is absorbed and made visible in reconciliation.
- **Contract results.** CT-24 passes: with an explicit provider only that provider is called, while a bare model name or the field `fallbacks` reaches a second one. CT-12 fails on the number of calls: Bifrost tries another key after a refused one in addition to `max_retries`, so a provider with n keys can be called `max_retries` + n times (3 calls observed with 1 retry and 2 keys). **Working default, awaiting the owner:** one key per provider, as in the template. The configuration lint fails when the keys and retries of a provider no longer fit into Core's limit; [section 8.4](#84-timeout-hierarchy) has the formula.

### ADR-15 — Usage source hierarchy

- **Decision.** Settlement uses the best available source of usage, in this order: `provider_reported` (usage returned inline) > `gateway_reported` (a Bifrost log row carrying provider usage) > `gateway_estimated` (Bifrost's tokenizer estimate) > `core_estimate` (Core's own estimate from what it relayed) > `none`. The source is stored on every usage record. An estimated source may be charged in three cases only: a customer-initiated termination; a success that arrives with zero usage; and a stream that Bifrost itself ended on its deadline or idle timeout and whose inline `billed_usage` is marked estimated (a charging-policy row the owner confirms under OD-03). An estimated charge is flagged `estimated = true` and is capped by the hold. After a Core crash or a Core backstop timeout a request may be captured only from provider-reported usage found in gateway evidence (`gateway_reported`); estimate-only evidence is never charged in these cases: the hold is released or expired, the cost is absorbed and a reconciliation item is opened.
- **Rationale.** Inline usage is the provider's own count. Everything else is progressively weaker evidence, and a customer should be able to see when a charge rests on an estimate.
- **Consequences.** Every usage record says where its numbers came from. Some provider cost is absorbed when no chargeable evidence exists.
- **Contract results.** CT-04, CT-05, CT-07 and CT-18 confirm the inline usage and the log row. Of the two ways in which Bifrost ends a stream, **only the idle timeout carries `billed_usage`**; the request timeout, which this record calls the deadline, ends a stream only while the provider has sent no response headers, and then there is no usage (CT-09, CT-26, both fail; BF-46). A stream that falls silent after its finish reason ends as a *success* with `total_tokens` 0, which is the usage-unknown case, not a free answer. An impossible count, such as a negative one (BF-77), is never charged as reported. Core treats such a success as usage unknown: evidence first, then its own estimate, flagged and at most the hold (Q22, working default, awaiting the owner). In a stream Core may not see a negative count: `make test-adapter` shows that Bifrost turned one into 0.

### ADR-16 — Disconnects: drain by default

- **Decision.** Non-streaming requests, and streams before the first output chunk, are always drained: when the customer disconnects, Core keeps the gateway call open to completion (bounded by the output cap and the maximum duration) and settles on exact inline usage. For streams after the first chunk the policy is set per upstream model: `on_disconnect = drain` (the default) or `cancel`. `cancel` is an explicit per-model opt-in, allowed only when `provider_models.cancel_billing` has been verified as `partial` or `none`; the default `unknown` forces drain.
- **Rationale.** When a caller disconnects, Bifrost records no usage for non-streaming calls and nothing for streams that had not yet produced a chunk, and its estimate for cancelled streams is conditional (BF-46 [Verified (tag); whether the estimate survives disabled content logging is Unverified]). Cancelling in those cases would let a customer cause provider cost and pay nothing.
- **Consequences.** Drain bills output the customer did not receive; the amount is exact and bounded by the cap. Cancel bills an estimate. Which of the two the owner prefers per model is owner decision OD-02. **Built in Phase 2:** drain, always, as the working default. `cancel` is not built, and no setting switches it on.
- **Contract results.** CT-08, CT-19 and CT-22 confirm the reading, so both options remain technically possible. A cut-off non-streaming call, or a stream before its first chunk, leaves a row without tokens; draining gives exact usage. After the first chunk a cancel stops the upstream call within about 0.5 s and leaves a flagged estimate, also with content logging disabled. The estimate counts what Bifrost received, up to 22 tokens more than was delivered in the tests, so the rule that the charge never exceeds the shrunken hold is needed. Bifrost's own policy `on_client_disconnect: complete` keeps the upstream call alive and records exact usage; it would protect the evidence when Core crashes, but would rule out `cancel`. The template leaves it at `cancel`.

### ADR-17 — The reservation row is the single settlement gate

- **Decision.** Every close of a reservation is one compare-and-set update on the reservation row. Only the transaction that wins the row may touch the wallet and the ledger. The allowed transitions are `held → captured`, `held → released`, `held → expired` (by the sweeper, when no terminal evidence exists) and `expired → captured` (a late capture). One request produces at most one capture: the usage record's primary key is the `request_id` and the ledger idempotency key is `usage:<request_id>`. Settlement is delivered by three layers in order: inline settlement, the deferred settlement worker, the sweeper. The worker performs deferred settlement, the recovery of holds whose lease has lapsed, and late captures; the sweeper only expires holds that are past `expires_at` with no terminal evidence.
- **Rationale.** Several actors can try to close the same request: the request handler, the worker after a crash, the sweeper after expiry, and late evidence. A single conditional update makes the race harmless, because exactly one of them changes the row.
- **Consequences.** Settlement is idempotent by construction. The tests are in `apps/core/internal/settlement/`: `TestEveryOrder` runs the orders of these actors, `TestRandomOrders` random ones and `TestRealConcurrency` parallel ones, against PostgreSQL; further tests end the process at each step. A trigger on `wallet_reservations` refuses every other transition in the database itself.

Illustrative shape of the gate (not implementation code):

```sql
-- ILLUSTRATIVE: the single compare-and-set that every settlement path must win
UPDATE wallet_reservations
   SET status = :to
 WHERE request_id = :id
   AND status = ANY(:allowed_from)
RETURNING *;
```

### ADR-18 — Valkey is never trusted for money, identity or amounts

- **Decision.** Valkey holds rate-limit counters, the throttles of logins, a sealed authentication cache (entries carry a message authentication code written by Core and live at most 30 seconds), concurrency leases and wake-up hints. Losing or corrupting Valkey must not lose or create money or grant access. The eviction policy is `maxmemory-policy volatile-lru`; every cache key has a time to live; concurrency slots are leases with an expiry that the owning request refreshes.
- **Rationale.** An in-memory store can be flushed, evicted or poisoned. Anything that must be right goes to PostgreSQL.
- **Consequences.** When Valkey is unavailable, Core falls back to a conservative in-process limiter and authenticates against PostgreSQL. Throughput drops; correctness does not.
- **Built in Phase 3**, except the wake-up hints: the worker polls. The absence of Valkey is an alert and never makes a process unready. Without it each process counts for itself and allows half of each limit (working default, awaiting the owner). `TestWithoutValkey` in `tests/e2e` stops and pauses Valkey under the running system: a revoked key, a suspended organization and a frozen wallet are refused on the next request, a concurrency limit of 4 admits at most 2, and of 40 expensive requests at once PostgreSQL admits only those that the wallet covers. [Section 9.2](#92-valkey) has the keys, the users and the behaviour.

### ADR-19 — PostgreSQL: one server, two databases, separate roles

- **Decision.** One PostgreSQL server hosts two databases: `bdrouter`, owned and migrated by Core, and `bifrost`, owned and migrated by Bifrost. There are no cross grants. Core never reads or writes Bifrost tables; evidence is fetched through Bifrost's HTTP logs API. PostgreSQL 16 or newer is required. The database clock (`now()`) is the authority for every expiry and effective-date decision.
- **Rationale.** Bifrost runs its own migrations into un-prefixed tables with no schema option, so it needs a database of its own, and it enforces PostgreSQL 16 or newer for its log store (BF-54 [store configuration shape and environment references Verified (tag); remainder Verified (main)]). A single clock avoids expiry decisions that depend on which host made them.
- **Consequences.** One server to operate in v1. A Bifrost upgrade can change its schema without touching Core. Evidence access is slower than SQL but stays inside the HTTP contract (ADR-03).
- **Customers and staff have separate roles** since migration `0017`: `bdrouter_app` for `edge` and `api`, and at that time also for `worker`; `bdrouter_staff` for `admin` and the operator commands. The separation of ADR-31 is therefore one of database rights too. SQL injection in the customer surface, or its stolen database credential, can no longer make or change a staff user, approve a request, raise a limit, change a price or credit a wallet through the ledger. `TestPrivileges` in `apps/core/migrations` holds the complete list of rights, and `TestTheRoleOfCustomersIsNoWayToTheRightsOfStaff` tries what must fail.
- **The worker has a role of its own** since migration `0018`: `bdrouter_worker`, which inherits the rights of `bdrouter_app` and cannot switch to it. What only the background jobs need was taken from `bdrouter_app`: the runs and checkpoints of reconciliation, the exported heads, reading the audit log, the findings and the usage records, and deleting what has expired. `edge` may open one kind of finding, output above the cap, and a finding carries the role that opened it.
- **Remaining gap.** `bdrouter_app` can still change `wallets.balance_micros` without a ledger entry. A break-in at `edge` or `api` can no longer hide it: the next run of reconciliation reports the wallet (`TestTheEdgeCannotHideABalance` in `internal/reconciliation`).

### ADR-20 — Bifrost runs as a single replica in v1

- **Decision.** One Bifrost instance. It is a single point of failure for inference; Core degrades cleanly by answering HTTP 503 and releasing holds. High-availability options are evaluated later, and each needs its own contract-test run: (a) several fully independent Bifrost instances, each with its own configuration and log database and an identical `config.json`, with Core recording which instance served a request (`gateway_instance`) and fetching evidence from that instance; (b) Bifrost Enterprise; (c) a different data plane behind the port of ADR-04.
- **Rationale.** The open-source gateway does not synchronise state between processes (BF-20 [Verified (main)]). Clustering and high availability are Enterprise-only (BF-10 [Enterprise-only]).
- **Consequences.** A Bifrost restart interrupts inference, which is why a drain mode exists (ADR-29; built in Phase 4).
- **Contract results.** CT-13 failed in Phase 1: one answer of a provider with a negative token count ends the whole Bifrost process (BF-77), which with a single replica interrupts every customer. The plugin that fails, telemetry, is now switched off in the template (working default, awaiting the owner; [section 7.3](#73-deployment-hardening-profile)), and CT-13 passes. Its control shows that the process still ends with the plugin on. The development environment also restarts a process that ended. **Proposed:** every deployment does the same and raises an alert.
- **Rejected alternatives.** The vendor-documented multi-node mode with file-only configuration [Docs-only] is not usable, because running without a configuration store removes admin authentication from `/api` (BF-53 [Verified (tag)]).

### ADR-21 — Modular monolith

- **Decision.** One Go module and one binary, `bdrouter`, with the subcommands `edge` (public inference ingress), `api` (customer management API and payment webhooks), `admin` (staff admin API on its own listener), `worker` (background jobs), `migrate`, `staff` (operator command line, for example `bdrouter staff create`) and `serve` (all listeners and the background jobs in one process, for development). No microservices in v1.
- **Rationale.** The team starts from an empty repository. Wallet, ledger and usage must change in one database transaction, which is simplest inside one codebase. Subcommands let the processes be scaled and isolated separately without splitting the code.
- **Consequences.** Module boundaries are enforced by package structure, not by network boundaries. The processes share one database schema and one release.
- **As built since Phase 3.** Every subcommand works. `serve` refuses to start unless `BDROUTER_ENVIRONMENT` is `development`, because it holds every secret and has the staff listener beside the public one. Each other process refuses to start with a secret of another one ([section 6.1](#61-one-binary-several-processes)).
- **Rejected alternatives.** Microservices in v1.

### ADR-22 — Payments behind a port; manual top-up first

- **Decision.** Payment gateways are reached through one interface, `payments.Provider`, with the operations `CreateCheckout`, `HandleReturn` (a server-side confirmation, idempotent), `ParseWebhook`, `Query`, `Refund` and `Capabilities`. No gateway is chosen or assumed. The launch payment path is a manual top-up claim that staff verify. A wallet is credited only after server-side verification of the amount, the currency and the merchant reference; a browser returning from a payment page may trigger a server-side confirmation call but never a credit by itself.
- **Rationale.** No merchant account or gateway exists, and which gateways are available is an open owner decision (OD-04). The first phases must not depend on it.
- **Consequences.** Early customers top up through a manual, staff-reviewed flow. A gateway adapter is added in a later phase without changing the wallet. Details are in [Billing design](./BILLING_DESIGN.md).

### ADR-23 — BYOK through a separate Bifrost instance (later phase)

- **Decision.** Bring-your-own-key (BYOK), where a customer uses their own provider key, is a later phase and whether to offer it is owner decision OD-08. When built, Core injects the customer's key per request as a Bifrost direct key through a **separate** Bifrost instance, `bifrost-byok`. That instance holds no platform keys and has `allow_direct_keys: true`; the managed instance keeps it `false`. Customer provider keys are envelope-encrypted in Core's database with additional authenticated data binding them to their owner, and decrypted per request. A credential that starts with `sk-bf-` is rejected at registration and at dispatch. On every BYOK response the adapter verifies that the key that served was the direct key; otherwise the attempt is a gateway fault, raises an alert and is not billed. BYOK covers built-in providers that use a single API key, has no fallbacks, and `key_mode` is `managed` or `byok` with no mixed mode in v1.
- **Rationale.** With direct keys enabled, a direct key alone satisfies inference authentication without any virtual-key restriction (BF-56 [Verified (tag)]), so the instance that accepts them must hold nothing worth stealing. A header value that starts with `sk-bf-` is never treated as a direct key but is consumed as a virtual key (BF-68 [Verified (tag)]), so such a credential could redirect a request onto platform keys.
- **Consequences.** A second gateway instance and database to operate when BYOK ships. Contract test CT-16 gates the phase.

### ADR-24 — No semantic caching in v1

- **Decision.** Bifrost's semantic cache is not used. Provider-side prompt caching is priced through the cached-token price dimensions.
- **Rationale.** The semantic cache needs a vector store; plain Valkey without a search module does not work; and a cache hit replays the original usage tokens (BF-59 [Verified (main; identifier present at tag)]), which would complicate billing for no launch benefit.
- **Consequences.** No extra infrastructure. Identical prompts are billed each time, less any cached-token discount the provider reports.

### ADR-25 — No prompt or response content is persisted

- **Decision.** BDRouter stores no prompt or response content. Bifrost content logging is disabled globally. Only metadata and token counts are stored. Content exists in memory in Core and Bifrost only for the duration of a request.
- **Rationale.** Customer prompts are the most sensitive data in the system. Not storing them removes a whole class of breach, retention and legal questions.
- **Consequences.** Support staff cannot see what a customer sent. Usage disputes are resolved from token counts and evidence rows. Core's own estimate for a cancelled stream must be computed while the content is still in memory.
- **Contract results.** CT-22 fails, and the roadmap asks for a stop and a review here. With content logging disabled, prompts, answers and tool arguments are in no table and not in the container log. **Two fragments are still stored in Bifrost's `logs` table:** the message of an upstream error, up to 2,048 bytes, in which a provider may quote the request, and the names of the functions a model calls. No setting was found that switches this off. This record can therefore not be claimed without a limit. **Proposed, for the owner to decide:** name both exceptions here and in the privacy statement; Core refuses invalid requests itself, so that few reach a provider; keep `log_retention_days` as short as evidence and reconciliation allow; treat database `bifrost` as one that may hold fragments of content; accept function names as metadata.

### ADR-26 — Bifrost is pinned by version and image digest

- **Decision.** Bifrost is pinned by version and by image digest. The first pin is v2.9.2. The digest is recorded in `deploy/bifrost/VERSION` during Phase 1, when the image is first pulled, and the image is mirrored to a registry BDRouter controls. Upgrades are deliberate and gated by the contract tests.
- **Recorded in Phase 1.** The digest of v2.9.2, pulled on 2026-12-24, is `sha256:1d0a243bf1d1c3e52c4673e0b8a0fca937774c3172e46023d1b5865cde76352e`; it identifies the index for `linux/amd64` and `linux/arm64`. The development Compose file refers to the image by it. The mirror does not exist yet: its location is for the owner to confirm, and `deploy/bifrost/README.md` holds a proposal.
- **Rationale.** Bifrost releases often, and a patch release has contained breaking changes (BF-05 [Docs-only]). No signature was found for the v2.9.2 image (BF-04 [image properties Verified (main); registry contents, digest and signing Unverified at Phase 0; see the note there]), so trust rests on the digest alone.
- **Consequences.** An upgrade is a reviewed change that must pass the contract suite. Security fixes that land only in newer releases require that process to be quick.

### ADR-27 — Three API surfaces with different contracts

- **Decision.** (1) The inference API is OpenAI-compatible: path prefix `/v1`, bearer API key, OpenAI error shape. (2) The management API: path prefix `/api/v1`, customer session cookie plus CSRF token, errors as RFC 9457 problem details (`application/problem+json`), cursor pagination. (3) The admin API: path prefix `/admin/v1`, a separate listener, staff session with mandatory time-based one-time password (TOTP) and fixed roles, problem details.
- **Rationale.** Inference clients are existing OpenAI-compatible libraries and need that exact contract. Console and admin clients are BDRouter's own and benefit from a stricter, modern contract. Staff functions need a separate trust boundary.
- **Consequences.** Three OpenAPI documents are maintained. The surfaces are specified in the [API specification](./API_SPECIFICATION.md).
- **As built.** All three surfaces answer, each with the endpoints of its phase. For the Management and the Admin API a test compares the route table with the OpenAPI file: path, session, organization scope and permission (`TestTheRoutesAreThoseOfTheContract` in `internal/management` and `internal/admin`).

### ADR-28 — Organizations own everything billable

- **Decision.** Wallets, API keys and usage (and later BYOK credentials) belong to an organization. v1 ships personal organizations only: one owner, created at sign-up. The membership table exists from the start so that team organizations can be added later without a data migration.
- **Rationale.** Moving ownership from users to organizations after launch would mean migrating every financial table.
- **Consequences.** Every billable row carries an organization id, and every query is scoped by it. The v1 user interface shows one organization per user.
- **Built in Phase 3.** A registration creates the user, the organization, the membership as owner and the wallet in one transaction, without credit. There are no invitations and no other member roles. `TestNoOrganizationPathServesAnotherUser` in `internal/management` takes every organization path of the contract and expects the same 404 for the organization of somebody else as for one that does not exist.

### ADR-29 — Gateway configuration is config-as-code

- **Decision.** `deploy/bifrost/config.json`, containing environment references only, is the only place where providers, platform keys and virtual-key profiles are declared. It sets `source_of_truth: "config.json"`. The Bifrost dashboard and admin API are never used for writes, and Core never mutates Bifrost. Core's admin "provider management" edits the Core catalog only. A route cannot become `active` without a successful probe through the gateway, and a worker drift check verifies that every active route stays routable. Changing gateway configuration needs a Bifrost restart, performed under a drain mode (`system_settings.inference_drain`).
- **Rationale.** Under the default `split` mode, edits made through the dashboard or admin API survive restarts and entries removed from the file are not removed from the database; under `config.json` mode the file is authoritative at each start (BF-64 [Verified (tag)]). A reviewed file in version control is the only way to know what the data plane is configured to do.
- **Consequences.** Adding a provider, a model on an existing provider, or a rotated platform key is a reviewed file change plus a restart. The restart requirement is an accepted operational limit of v1. The runbook is in [section 7.5](#75-restart-and-drain-runbook).
- **Contract results.** CT-21 fails. Confirmed: edits and additions to declared sections are reverted or pruned at the next start, also in the sections that the template declares as empty. Without those declarations every addition survived, and an added proxy broke all requests. The telemetry plugin that the file switches off can be switched on through `/api`, and a restart undoes that. **The file is not authoritative for four things:** the datasheet URLs under `framework.pricing`, a key value rotated through `/api`, and skills and prompt folders, for which the template has no section (BF-64). The predefined consequence is to re-evaluate this record. **Proposed, for the owner to decide:** keep config-as-code; extend the drift check to these four; forbid the rotate route in the runbook.
- **Built in Phase 4** on that proposal, as a working default: the drift check covers the datasheet URLs, skills and prompt folders, and four client settings. It cannot read the value of a key; a rotated one shows as a failed canary. It does not see a prompt that is in no folder.

### ADR-30 — All hostnames and origins are configuration

- **Decision.** Four settings carry every externally visible address: `PUBLIC_INFERENCE_BASE_URL`, `CONSOLE_BASE_URL`, `MANAGEMENT_API_BASE_URL` and `ADMIN_BASE_URL`. The recommended default is the console and the management API on one origin (routed by path, `SameSite=Lax` cookies, no cross-origin resource sharing), and the admin application and admin API on a separate listener that the public proxy does not route by default (reached through a VPN or an IP allow-list), with distinct cookie names. No domain is assumed anywhere; documents use placeholders such as `{INFERENCE_BASE_URL}`.
- **Rationale.** No domain exists. Cookie and CSRF behaviour depends on how origins are laid out, so the layout must be an explicit, changeable setting.
- **Consequences.** The same build runs in development, staging and production. The hosting decision (OD-11) fills in the values.
- **As built.** Core reads two of the four: `CONSOLE_BASE_URL` in `api`, for the links in emails, and `ADMIN_BASE_URL` in `admin`. Each is also the only origin from which its API accepts a request of another page, and outside development both must begin with `https://`. Core sends no cross-origin headers, so a console and its API need one origin; the staff console has it in development too ([section 10](#10-frontend-architecture)). `MANAGEMENT_API_BASE_URL` is read by the placeholder page only, and `PUBLIC_INFERENCE_BASE_URL` by nothing yet. The cookies are `__Host-bdrouter_session` (`SameSite=Lax`) for customers and `__Host-bdrouter_staff_session` (`SameSite=Strict`) for staff. `TRUSTED_PROXIES` names the networks of the reverse proxies whose `X-Forwarded-For` counts; outside development it must be set, if only to the word `none`.

### ADR-31 — Staff identity is separate from customer identity

- **Decision.** Staff accounts live in separate tables (`staff_users`, `staff_sessions`), use a separate listener, require TOTP, and have one role from a fixed list: `owner`, `finance`, `support`, `catalog`, `readonly`. The first staff user is created from the command line. There is no customer impersonation in v1. Financially sensitive staff actions go through `approval_requests`, a maker-checker control in which one person requests and a different person approves. The one staff action outside this control is the review of a customer-filed top-up claim, where the customer is the maker and one staff user with the finance capability is the checker; it is recorded on the payment intent and in the audit log.
- **Rationale.** A staff account can move money and change prices. Sharing tables, sessions or a login page with customers would make a customer-side flaw a staff-side breach.
- **Consequences.** Two authentication implementations. Maker-checker needs at least two staff members; a capped, reviewed single-operator mode is a temporary exception, and staffing for it is owner decision OD-17. The single-operator exception never covers a price or exchange-rate change beyond the configured percentage (a `system_settings` value); such a change needs a second, different staff user. The guard-rail percentage and `single_operator_daily_cap_micros` are themselves system settings. Every change of these two is audited, shown in the daily review list and raises an alert, and raising either needs two people (working default, tied to OD-17; [Security](./SECURITY.md), section 5.5). Controls are detailed in [Security](./SECURITY.md).
- **Built in Phase 3.** The two surfaces share no session, key, cookie or Valkey right, and since the step after Phase 3 no database role (ADR-19). Both write `idempotency_keys`, `audit_logs` and `security_events`: row-level security keeps the idempotency keys of the two apart, and a trigger lets each role write only for its own kind of actor. In Phase 3 approvals offered one kind of change, `org_limit_change`: the limits of an organization. Kinds with an amount come with the phase that builds their effect, and `single_operator_daily_cap_micros` is 0. **Working defaults, awaiting the owner:** an account that was made, enabled or given another role in the Admin API takes no part in an approval between two people for 7 days, and for 7 days after somebody was disabled there nobody approves alone. An account that its maker keeps for longer counts as a second person; `created_by`, the audit row and the alert `access_changed` show it to a review. The details are in [Security](./SECURITY.md), section 5.5.
- **Added in Phase 4.** The kinds `price_change`, `fx_change` and `setting_change`. The Admin API changes `system_settings`, with an audit row and, for the settings that guard money, the alert `money_guard_changed`. The database refuses a price or rate version without an approved request. That two people were needed for it is a rule of Core and not of the database.

### ADR-32 — Email is behind a port

- **Decision.** Email is sent through one interface, `notify.Mailer`, with a development adapter (a Mailpit container or log output). No email provider or sender domain is chosen (OD-12). Whether email verification is enforced is a system setting.
- **Rationale.** Verification, password reset and low-balance notices need email, but no provider or domain exists yet.
- **Consequences.** The early phases can be built and tested without any external mail service.
- **Built in Phase 3.** The one adapter speaks SMTP without TLS and login to the mail catcher; there is no adapter that logs, because a message can hold a token. Messages wait in a queue in the memory of `api` and are written and sent after the answer, so that its time does not tell whether an address is known. What still waits when the process ends is sent for up to 5 s and then lost; the customer asks for a new message. The setting is `email_verification_required`, `true` as a working default, awaiting the owner. The links lead to pages of the customer console that do not exist yet.

---

## 6. Core design

### 6.1 One binary, several processes

Core is a modular monolith (ADR-21): one Go module that builds one binary, `bdrouter`. The subcommand chosen at start decides which part of the system the process runs.

| Subcommand | Role | Listener | Container name |
|---|---|---|---|
| `bdrouter edge` | Public inference ingress: the OpenAI-compatible API under `/v1` and the whole request lifecycle of section 8 | Public, behind the reverse proxy | `core-edge` |
| `bdrouter api` | Customer management API under `/api/v1`. It also sends the emails and serves the public catalog endpoints. Later: payment webhooks | Public, behind the reverse proxy | `core-api` |
| `bdrouter admin` | Staff admin API under `/admin/v1` | Separate listener, not publicly routed by default | `core-admin` |
| `bdrouter worker` | Background jobs. Built: deferred settlement, recovery of holds whose lease has lapsed, late capture, the reservation sweeper, the outbox consumer, reconciliation R1 and R2, verification of the audit chain and export of its head, clean-up of what has expired, route probes that the Admin API queued, the drift check, the health of the gateway, the alarm on provider cost. Later: usage rollups, R3 to R6, partition maintenance | None for customers | `core-worker` |
| `bdrouter migrate` | Applies forward-only SQL migrations to database `bdrouter`, then exits. The script that creates the database roles has to run before it | None | Runs as a one-shot job |
| `bdrouter staff` | Operator command line: `create` (also the first staff user), `reset-password`, `reset-totp` and `rotate-totp-keys`. A generated password goes to standard output alone, once | None | Run by an operator |
| `bdrouter serve` | All listeners and all jobs in one process. It starts in development only | All of the above | `core` in the development Compose file |
| `bdrouter healthcheck` | Helper for container health checks, added in Phase 1: requests `GET /readyz` of the process in the same container, on the port of `INTERNAL_LISTEN_ADDR`, and exits non-zero unless the answer is 200. The runtime image has no shell and no HTTP client, so the binary brings its own. | None | Run inside the container of a serving process |

The five long-running processes differ as follows. "Refused" means that the process does not start when the variable is set.

| | `edge` | `api` | `admin` | `worker` | `serve` |
|---|---|---|---|---|---|
| Listeners | Inference and internal | Management and internal | Admin and internal | Internal only | All four |
| Background jobs | None | Sending of email | None | Settlement, reconciliation, audit, clean-up, watching the gateway | All |
| Ready when | PostgreSQL answers and the gateway passes its canary | PostgreSQL answers | PostgreSQL answers | PostgreSQL answers. A gateway that is away is an alert (`evidence_unavailable`), not a reason to be unready | As `edge`, and PostgreSQL answers with the roles of staff and of the worker too (`postgres_staff`, `postgres_worker`) |
| `DATABASE_URL`, role `bdrouter_app` | Required | Required | Refused | Refused | Required |
| `WORKER_DATABASE_URL`, role `bdrouter_worker` | Refused | Refused | Refused | Required | Required |
| `STAFF_DATABASE_URL`, role `bdrouter_staff` | Refused | Refused | Required | Refused | Required |
| Profile key of the gateway | Required | Refused | Refused | Required, for probes, canaries and drift checks | Required |
| Administrative credential of the gateway | Refused | Refused | Refused | Required | Required |
| Address of Valkey with a user | Required | Required | Required | Not read | Required |
| `API_KEY_PEPPER` | Required | Required | Refused | Refused | Required |
| `AUTH_CACHE_MAC_KEY` | Required | Refused | Refused | Refused | Required |
| Session, CSRF and TOTP keys of customers | Refused | Required | Refused | Refused | Required |
| Session, CSRF and TOTP keys of staff | Refused | Refused | Required | Refused | Required |

Valkey is no readiness check: each process works without it. Readiness does not look at the version of the schema either, so a deployment must run `migrate` before it starts the processes, as the development file does.

**What a process refuses at its start.** Only `migrate` accepts `MIGRATE_DATABASE_URL`, the credential that owns the schema; the development seed, a separate program, uses it too. Every address of the database must name the role that belongs to it, or the process does not start. Each new connection asks the server for its role as well. If that is another one, a running process stays unready, a command fails, and the message names both roles. The operator commands take `STAFF_DATABASE_URL` and refuse `DATABASE_URL`, except `rotate-totp-keys`, which needs both. Outside development, that is unless `BDROUTER_ENVIRONMENT` is `development`, Core also refuses

- a secret that contains `dev-only-`, also inside a URL or percent-encoded. The check covers the secrets that Core itself reads, not those of PostgreSQL, Valkey and Bifrost;
- `bdrouter serve`. It is the default command of the image, so a container without a command does not start there;
- a `CONSOLE_BASE_URL` or `ADMIN_BASE_URL` without `https://`;
- a `VALKEY_URL` without a user and a password;
- a missing `TRUSTED_PROXIES`;
- an address of the database with the parameter `options`, `role`, `session_authorization` or `user`, which could make the login of a superuser look like the right role.

Only the development Compose file sets the variable. An error names the variable and the rule, never the value. The tests are `TestAPartRefusesTheSecretsOfTheOthers` and `TestNoProcessWorksWithTheRoleOfAnotherOne` in `cmd/bdrouter`, and `TestEachAddressHasItsRole`, `TestDevelopmentSecretsAreRefusedOutsideDevelopment` and `TestSettingsForDevelopmentOnly` in `internal/platform/config`.

**The jobs** run at fixed intervals between 100 ms and 1 h:

| Variable | Default | Job |
|---|---|---|
| `SETTLEMENT_INTERVAL` | 5 s | Parked requests, lapsed leases, late evidence |
| `SWEEPER_INTERVAL` | 30 s | Holds past their expiry |
| `OUTBOX_INTERVAL` | 5 s | Outbox events |
| `RECONCILIATION_INTERVAL` | 5 min | R1 and R2 over what is new; a full run once a day |
| `AUDIT_EXPORT_INTERVAL` | 5 min | Export of the verified head of the audit chain to `AUDIT_HEAD_FILE` |
| `AUDIT_VERIFY_INTERVAL` | 15 min | Verification of the new audit rows; of the whole chain after the start and once a day |
| `CLEAN_UP_INTERVAL` | 15 min | Marks expired API keys and approval requests; deletes old sessions, email tokens, idempotency keys and security events. The audit log is never deleted. The periods are in [Security](./SECURITY.md), section 12.3 |
| `ROUTE_PROBE_INTERVAL` | 2 s | Probes that staff requested, one after the other |
| `DRIFT_CHECK_INTERVAL` | 15 min | One call for each active route, then the configuration of the gateway |
| `GATEWAY_CHECK_INTERVAL` | 1 min | Liveness, the canary of each profile, the counter of dropped logs |
| `SPEND_CHECK_INTERVAL` | 1 min | What each provider cost in the last hour |

The last four are in package `gatewaywatch`. They do not wait for each other: a gateway that hangs does not delay the check of the cost.

Several workers may run side by side. A job that ends early ends the process with an error, so that the platform restarts it.

**Other settings.** Every setting is an environment variable. `.env.example` lists them, except those that the Compose file writes itself (`BDROUTER_ENVIRONMENT`, `VALKEY_URL`, `AUDIT_HEAD_FILE`), and [Security](./SECURITY.md), section 10.3 says which process gets which secret. The numbers are working defaults, awaiting the owner.

| Variables | Read by | Default |
|---|---|---|
| `DATABASE_URL` | `edge`, `api`, and the operator command `staff rotate-totp-keys` | Required |
| `WORKER_DATABASE_URL` | `worker` | Required |
| `STAFF_DATABASE_URL` | `admin`, and the operator commands `staff` | Required |
| `INTERNAL_LISTEN_ADDR`, `LOG_LEVEL` | Every long-running process | `127.0.0.1:9090`; `info` |
| `INFERENCE_LISTEN_ADDR`, `MANAGEMENT_LISTEN_ADDR`, `ADMIN_LISTEN_ADDR` | `edge`; `api`; `admin` | Ports 8080, 8081 and 8082 of `127.0.0.1`; the image listens on every address |
| `VALKEY_URL`, `TRUSTED_PROXIES`, `MAX_REQUEST_BODY_BYTES` | `edge`, `api`, `admin` | Required; see above; 10 MiB. The Management and the Admin API take at most 64 KiB, a constant of the code |
| `DEFAULT_ORG_REQUESTS_PER_MINUTE`, `DEFAULT_ORG_TOKENS_PER_MINUTE`, `DEFAULT_ORG_CONCURRENT_REQUESTS` | `edge` | 300; 1,000,000; 20. The limits of an organization in `org_limits` replace them |
| `IP_AUTH_FAILURES_PER_MINUTE`, `MAX_MESSAGES_PER_REQUEST` | `edge` | 600; 2,048 |
| `MAX_ACTIVE_API_KEYS_PER_ORG` | `api` | 100 |
| `CUSTOMER_SESSION_IDLE_TIMEOUT`, `CUSTOMER_SESSION_LIFETIME` | `api` | 336 h; 720 h |
| `STAFF_SESSION_IDLE_TIMEOUT`, `STAFF_SESSION_LIFETIME` | `admin` | 30 min; 12 h |
| `CONSOLE_BASE_URL`, `MAIL_SMTP_ADDR`, `MAIL_FROM` | `api` | Required |
| `ADMIN_BASE_URL` | `admin` | Required |
| `GATEWAY_BASE_URL` | `edge`, `worker` | Required |
| `GATEWAY_CANARY_PROVIDER` | `edge`, `worker` | Required |

`serve` reads all of them. `API_KEY_PEPPER`, `CUSTOMER_TOTP_KEY` and `STAFF_TOTP_KEY` have a version (`…_VERSION`) and, during a rotation, a predecessor (`…_PREVIOUS`). Settings that staff change at run time are not variables but rows of `system_settings`; since Phase 4 the Admin API changes them. A connection pool has at most 8 connections unless its address says otherwise (`pool_max_conns`), and each database role has a limit of its own.

Every process exposes the internal endpoints `GET /healthz` (liveness), `GET /readyz` (readiness) and `GET /metrics`, none of which is routed publicly.

The processes hold no durable state of their own. Durable state is in PostgreSQL; shared short-lived state (rate-limit counters, concurrency leases, login throttles) is in Valkey. A small amount of approximate state is held in process memory and is allowed to be lost: the counts of wrong keys for each address, the changes of each user in a minute, the limiter that replaces Valkey, and emails that wait to be sent.

### 6.2 Packages

All packages live under `apps/core/internal/`. The table gives each package and its responsibility. The dependency rule that matters most is in the last two rows: only the adapter package knows anything about Bifrost (ADR-04). `payments`, `byok` and `analytics` do not exist yet.

| Package | Responsibility |
|---|---|
| `platform` | Shared technical foundations: configuration, the settings in `system_settings`, database access, Valkey access, logging, cryptography helpers, the HTTP server, what the two session APIs share (cookies, sessions, CSRF, pages, problem details), the address of a client behind proxies, id generation |
| `management` | The HTTP layer of the Management API: its route table, the session and membership checks, reading and writing. What a request does is decided by `identity` and `apikeys` |
| `admin` | The HTTP layer of the Admin API: its route table, the session and permission checks, reading and writing |
| `identity` | Customer users, sessions, optional multi-factor authentication, email tokens, organizations and memberships |
| `staff` | Staff users, staff sessions, mandatory TOTP, the fixed roles and their permissions, the operator commands |
| `backoffice` | What staff see and change of the data of customers, and the catalog that staff write. Its queries cross organizations |
| `pricebook` | New versions of provider prices, list prices and exchange rates: the request, the guard rail, the approval, the review before it, the withdrawal of a planned version |
| `control` | The settings that staff change, and the state of drain mode |
| `apikeys` | Creation, hashing, rotation and revocation of BDRouter API keys; the gate that checks a presented key, with its sealed cache |
| `catalog` | What Core reads of models and routes: which model can be served, the lists of models, what a model can do, the forms of a request that a contract test has proven (`shapes.go`), the withdrawal of an output cap |
| `pricing` | Which price and rate versions apply, and the price calculation |
| `gatewaywatch` | The watch of the worker over the gateway: route probes, the drift check, the health view, the alarm on provider cost |
| `wallet` | Wallets, reservations and the double-entry ledger |
| `billing` | The transactions that close a request: capture, release, park, expire, late capture; usage records and outbox events |
| `settlement` | The loops of the worker and the sweeper: they claim holds, read evidence and decide; `billing` moves the money |
| `payments` | The `payments.Provider` port, the manual top-up flow and (later) gateway adapters |
| `byok` | Customer provider credentials (later phase) |
| `inference` | The public inference handlers and the lifecycle orchestrator of section 8 |
| `ratelimit` | Request, token and concurrency limits, the limit of wrong keys for each address, the throttles of logins, the limit of changes for each user, and what replaces Valkey while it is away |
| `analytics` | Usage rollups and usage queries |
| `reconciliation` | Reconciliation runs and items, balance checkpoints and the outbox consumer |
| `approvals` | Maker-checker approval requests |
| `audit` | The append-only, hash-chained audit log: writing, listing, verification and export of its head |
| `securityevents` | Security signals that are no changes: refused logins and second factors, bursts of wrong API keys |
| `idempotency` | `Idempotency-Key` for the POST requests of the two session APIs |
| `retention` | The clean-up job. The steps belong to the packages that own the tables |
| `notify` | The `notify.Mailer` port, its SMTP adapter and the queue in memory |
| `aigateway` | The port: Core's own vocabulary for talking to an AI gateway |
| `aigateway/bifrost` | The Bifrost adapter: the only package that may know Bifrost routes, headers, virtual keys or response extensions |

The architecture check (`make arch-check`, package `internal/archcheck`) enforces the last two rows and the place of `backoffice`, `pricebook` and `control` on the whole Core module, tests included:

- **Text.** In `.go`, `.sql`, `.yaml`, `.yml` and `.json` files outside the adapter, these may not appear, comments included and in any letter case: `x-bf-`, `x-bifrost`, `sk-bf-`, `extra_fields` (also `ExtraFields`) and "virtual key". The word "bifrost" alone is allowed.
- **Import of the adapter.** Allowed in the port package, in the adapter itself and in one wiring file, `cmd/bdrouter/gateway.go`. The wiring file is an exception to the wording of ADR-04: the adapter imports the port, so Go would refuse an import in the other direction as a cycle, and some file has to connect the two. The text rule still applies to that file.
- **Import of Bifrost.** No file may import a module under `github.com/maximhq/`, not even the adapter (ADR-03).
- **Import of `backoffice`, `pricebook` and `control`.** Allowed in `internal/admin` and `cmd/bdrouter` only: the first has queries that are not limited to one organization, the other two change prices and settings.

A deliberately wrong tree under `testdata/` proves in the same test that the check fails when it should. Two more rules are kept by review and not by the check: only `platform/valkey` imports the Valkey client, and only `platform/crypto` imports `golang.org/x/crypto`.

### 6.3 The AI gateway port

The port is described here as a concept, not as code. It is the complete list of things Core needs from a data plane. Anything not on this list is not used.

| Operation | Purpose | Input | Output |
|---|---|---|---|
| `Chat` | One non-streaming chat completion | A normalised request: route, messages, parameters, the single output cap, the `attempt_id`, and a purpose when Core makes the call for itself (`probe`, `canary`, `drift-check`) | A normalised response with `Usage`, `ServedRoute`, `FinishReason` and the tool calls |
| `ChatStream` | One streaming chat completion | As above | A stream of normalised events, see below |
| `Embed` | One embeddings call | A normalised request | A normalised response with `Usage` and `ServedRoute` |
| `FetchEvidence(attempt_id)` | Look up what the gateway recorded for one upstream call; used by deferred settlement | An `attempt_id` | One of three states: not found, still processing, or terminal. A terminal record says whether the call succeeded, its usage, whether that usage is an estimate, the served route and the retries |
| `ListEvidence(window, purposes)` | Pull the evidence of calls that Core made for itself; used by the spend alarm, later by reconciliation | A time window and at least one purpose | Every matching record, or an error; never a part of them |
| `EvidenceHealth()` | Report whether the gateway has dropped evidence | None | The number of dropped records |
| `Health()` | Report whether the data plane can serve | None | Nothing when it can, otherwise the reason: liveness, or an authenticated canary of a gateway profile |
| `Inspect()` | The same questions, asked anew, for the health view | None | A word for the liveness and one for the canary of each profile |
| `CheckConfiguration()` | Compare what the gateway runs with what Core relies on | None | The names of the settings that differ, never a value |

**The events of a stream.** `ChatStream` returns when the gateway begins to answer. The caller then reads one event at a time, and may close the stream at any point:

| Event | How often | Meaning |
|---|---|---|
| `Delta` | Any number | Output for the customer: `Content`, `Refusal` or pieces of tool calls |
| `Progress` | Any number | The provider sent something that holds no text for the customer, for example while a model reasons. It shows that the provider is alive and resets Core's idle timer. Nothing is sent to the customer, and it does not count as the start of the answer. |
| `Finish` | At most once | The finish reason and the served route |
| `StreamUsage` | At most once | The usage |

The normal end comes only after the gateway's own end marker. Every other end is a `GatewayError`: one that the gateway reported, or `outcome_unknown` when the stream breaks off without a word. If the final usage had arrived before the break, it is delivered before the error. Heartbeats are not events.

Failures are reported as one error type, `GatewayError` (`aigateway.Error` in the code), with these properties:

| Property | Values | Meaning |
|---|---|---|
| `FaultDomain` | `caller`, `policy`, `provider`, `gateway` | Who caused the failure: the request itself, a gateway policy, the AI provider, or the gateway |
| `Reason` | optional | Refines the fault domain where Core treats failures differently: `context_length`, `content_filter`, `rate_limited`, `credentials`, `policy_limit`, `timeout`, `unreachable`, `cap_not_enforced`, `route_refused`, `outcome_unknown` |
| `Retryable` | yes or no | Whether the same request could succeed if sent again |
| `BilledUsage` | optional | Usage that the gateway says the provider will bill despite the failure, if it reported any, and whether it is an estimate |
| `UpstreamStatus` | optional | The HTTP status, for logs and the request row only |

The names in the port are Core's own. They deliberately do not match Bifrost's: for example Bifrost's fault-domain prefix `bifrost_` becomes the port's `gateway`, so that another data plane could implement the same port.

All operations but `Embed` are built; it follows in Phase 5. A probe needs no operation of its own: it is a `Chat` with a purpose. In the code the port is several small interfaces, so that each part of Core names only what it uses: `edge` never gets the evidence reader. The reason `outcome_unknown` means that the request was sent and its result was lost or cannot be read; the provider may bill it, so Core keeps the hold. The reason `route_refused` means that the gateway refused the route before a provider was asked. Bifrost has four such answers. One of them, for a provider that is not declared, looks like the answer to a body that Bifrost cannot read, so the adapter gives the reason there only for a call with a purpose, whose body Core wrote in full (CT-03, CT-06).

### 6.4 Naming glossary

These names are used identically in all seven documents.

| Kind | Names |
|---|---|
| Binary | `bdrouter` |
| Subcommands | `edge`, `api`, `admin`, `worker`, `migrate`, `staff`, `serve`, and the helper `healthcheck` |
| Containers | `core-edge`, `core-api`, `core-admin`, `core-worker`, `web`, `admin`, `bifrost`, `postgres`, `valkey`, `mock-upstream`, `mailpit` (development only) |
| Applications | `apps/core`, `apps/web`, `apps/admin` |
| Databases | `bdrouter`, `bifrost` |
| Database roles | `bdrouter_owner`, `bdrouter_app`, `bdrouter_worker`, `bdrouter_staff`, `bdrouter_ro`, `bifrost` |
| Gateway profile | `managed-default`; later `byok`, on a second instance named `bifrost-byok` |
| `request_id` | The customer-visible id of a request, returned in the `x-request-id` response header |
| `attempt_id` | The id of one upstream call, sent to the gateway and never shown as the customer's id |
| Virtual key | A Bifrost credential of the form `sk-bf-<uuid>`; in BDRouter it identifies a gateway profile, never a customer |
| Route | A row in `model_routes` that maps a public model to one provider model through one gateway profile |
| Evidence | What the gateway recorded about an upstream call, read through its logs API |
| Hold | A reservation of wallet funds for one request |

---

## 7. Bifrost integration

### 7.1 Integration mode

Three ways exist to use Bifrost from a Go backend. BDRouter uses the first.

| Option | What it is | Assessment | Decision |
|---|---|---|---|
| HTTP gateway | Run the published image as a separate container and call it over HTTP | Available in the open-source product as a published container image (BF-04 [Verified (main)]). Keeps Core independent of Bifrost's source and toolchain. Testable from outside. | **Chosen** (ADR-03) |
| Go SDK embedding | Import `github.com/maximhq/bifrost/core` into Core | Possible, but loses every HTTP transport feature, pins Core's Go toolchain, and its interfaces are changing between v2.9.2 and `main` (BF-58 [Verified (main; identifier present at tag)]) | Rejected (ADR-02) |
| Custom plugin | Write a Go plugin that runs inside the gateway | The open-source gateway loads only Go `.so` plugins and the stock image is statically linked, so a plugin needs a self-built dynamic binary with the identical Go toolchain; there is no WebAssembly runtime (BF-57 [Verified (main; identifier present at tag)]) | Rejected (ADR-02) |

### 7.2 Routes and headers Core uses

This is the complete surface of Bifrost that Core touches or will touch. Not called yet: `POST /v1/embeddings` (Phase 5). Everything else Bifrost offers on the same listener is unused and, where possible, switched off.

**Inference routes, from `bdrouter edge` (customer requests and the canary) and `bdrouter worker` (probes and drift checks)**

| Item | Value | Fact and label |
|---|---|---|
| Routes | `POST /v1/chat/completions` and `POST /v1/embeddings` only. These are Bifrost's native routes; the drop-in prefixes such as `/openai` or `/anthropic` are not used. The per-profile canary uses the chat route as well. | BF-51 [Verified (main; identifier present at tag)] |
| `content-type` | `application/json` | — |
| `x-bf-vk` | The virtual-key value of the gateway profile. Bifrost accepts a virtual key in this header. | BF-30 [Verified (tag)] |
| `x-request-id` | Core's `attempt_id`. Bifrost adopts it as its request id, echoes it as `x-bifrost-request-id`, and uses it as the primary key of the log row. | BF-44 [Verified (tag)] |
| `x-bf-lh-org`, `x-bf-lh-request` | Opaque ids of the organization and the request, recorded as metadata on Bifrost's log row so evidence can be matched to Core's records. Never an email address or a name. | BF-55 [Verified (main; identifier present at tag)]; observed in the row by CT-22 |
| `x-bf-lh-purpose` | Sent only on platform-initiated calls, with the value `probe`, `canary` or `drift-check`. Never sent on a customer request. It marks the log row so that reconciliation R3b (the check for gateway log rows that match no Core request) excludes it and its cost is counted as platform expense. | BF-55 [Verified (main; identifier present at tag)]; observed in the row by CT-22 |
| `traceparent` | A trace context generated by Core. A customer-supplied one is never forwarded. | BF-55 [Verified (main; identifier present at tag)] |
| Body field `model` | `"<gateway_provider_name>/<upstream_model_id>"`, always with the provider named explicitly | BF-52 [Verified (main)] |
| Body field `max_completion_tokens` | Exactly one output-cap field, computed by Core (chat only) | ADR-08 |
| Body field `fallbacks` | Never sent | BF-47 [Verified (main)] |

No other header is sent: a customer request carries every header above except `x-bf-lh-purpose`; a platform-initiated call carries `content-type`, `x-bf-vk`, a fresh Core-generated `x-request-id`, `traceparent` and `x-bf-lh-purpose`, and, having no organization and no request row, sends neither `x-bf-lh-org` nor `x-bf-lh-request`. In particular none of the customer's headers is forwarded.

**What the adapter reads from an inference response**

| Item | Use | Fact and label |
|---|---|---|
| `usage` (prompt, completion, total and cached/reasoning details) | Settlement. `prompt_tokens` is gross: it includes cache-read and cache-write tokens. A detail field that is absent means 0. `usage: null` means that the provider reported none. | BF-41 [Verified (main; identifier present at tag)]; CT-04 |
| Final usage chunk on a stream | Settlement of streams. It is the chunk that also carries the finish reason, and it comes right before `[DONE]`. When the connection breaks after this chunk and only `[DONE]` is missing, Core treats the stream as a success with that usage. A total of zero on a successful stream means "usage unknown", not "free". | BF-42 [forced usage reporting, heartbeat and `[DONE]` Verified (tag); zero-usage behaviour Verified (main); non-OpenAI-wire converters Unverified] |
| `: heartbeat` comment lines on a stream | Dropped by Core's stream parser | BF-42 [Verified (tag)] |
| `extra_fields.routing_info` | Which provider, model and key actually served; recorded as the served route | BF-43 [field placement Verified (tag); routing-info content Verified (main)] |
| `extra_fields.error_type`, `error.type`, `is_bifrost_error`, the HTTP status, and `status_code` of an error event | Mapped to the port's fault domain, see below | BF-43 [Verified (tag)], contradicted in part by CT-06 and CT-18 |
| `billed_usage` on gateway-ended streams | Settlement when Bifrost ends a stream on its idle timeout. The adapter reads it from every error event, whatever its status, because this event has no status. Timeouts before any output, streamed or not, carry none. | BF-43, BF-46 [Verified (tag)], corrected by CT-09 and CT-26 |
| `extra_fields.dropped_compat_plugin_params`, `extra_fields.converted_request_type` | If either shows a dropped token-limit parameter or a converted request, the attempt is failed as a gateway fault. The check is not complete: Bifrost reports neither a cap that it raised or lowered nor, on a provider error, a dropped one. | BF-63 [Verified (tag)]; CT-20 |

None of these fields is passed on to the customer (ADR-04, ADR-13).

**How the adapter finds the fault domain.** Bifrost names the domain only for its own refusals and for exhausted provider keys. An error that it passes on from the provider, a failed connection, a timeout and a full queue have no `extra_fields.error_type` (CT-06, CT-09, CT-18, CT-27). The adapter applies these rules in order; they apply to answers and to error events of a stream alike, and the dispositions behind them await the owner (Appendix B.4). `billed_usage` whose counts are all zero counts as none.

| Condition | Fault domain | Remark |
|---|---|---|
| A dropped cap or a converted request is reported | `gateway` | Failure branch 7 |
| `error_type` is `policy_budget_exceeded` or `policy_rate_limited` | `policy` | Failure branch 5 |
| `error_type` is `policy_model_blocked`, `policy_provider_blocked` or `caller_model_not_available` | `policy`, reason `route_refused` | Failure branch 6. The profile does not have the model or the provider, or no key of the provider has the model; no provider was asked (CT-03) |
| Any other `policy_*`, or `caller_model_*` | `policy` | Failure branch 6. The caller that Bifrost means is Core, so this is a wrong configuration and not a mistake of the customer. |
| `error_type` is `provider_credentials_exhausted` | `provider`, reason `credentials` | Failure branch 4 |
| `error.type` is `request_dropped` | `gateway`, reason `unreachable` | The queue is full; nothing was sent to the provider (BF-74) |
| `error.type` is `request_timed_out` or `provider_connection_failed` | `provider` | The first has the reason `timeout` |
| An error event of a stream with `is_bifrost_error` true and no status, no type and no `error_type` | `provider`, reason `timeout` | Bifrost's idle timeout after output began; `billed_usage` is read (CT-09) |
| `is_bifrost_error` is true, or `extra_fields.routing_info` names no provider | `gateway` | Bifrost's own errors, among them its HTTP 400 for a request it cannot read and the HTTP 500 for a stream that is silent before its first chunk. The same 400 comes for a provider that is not declared: on a call with a purpose it gets the reason `route_refused` |
| Otherwise, HTTP 401, 402 or 403 | `provider`, reason `credentials` | The raw form of an exhausted platform key, which comes through with `max_retries` 0 or when several keys are all refused (CT-12). It must not look like a bad customer key. |
| Otherwise, HTTP 400, 409, 413 or 422 | `caller` | `error.code` `context_length_exceeded` gives the reason `context_length`; `content_filter` and `content_policy_violation` give `content_filter` |
| Otherwise | `provider` | Among them 429 (reason `rate_limited`), 5xx, and 404, because Core and not the customer chose the provider's model id |

In a stream, `status_code` of the error event takes the place of the HTTP status. No rule reads the message, and none of its text is relayed or logged: Bifrost relays the provider's text in it.

**Evidence and health, from `bdrouter worker`**

| Call | Purpose | Fact and label |
|---|---|---|
| `POST /api/session/login` | Log in once with the admin credential and reuse the session cookie; log in again on HTTP 401, after a check of `/health` and with backoff: while PostgreSQL is away a valid session also gets 401, and a new login gets 500 (BF-75). As built: one session, one new login per call at most, then a pause of 1 s that doubles up to 1 min; each call may take 5 s. Basic authentication is not used because it runs a bcrypt comparison on every request. | BF-69 [Verified (tag)] |
| `GET /api/logs/{id}` | Evidence for one `attempt_id`, for deferred settlement. Until the request has ended the answer is 404. Only a 404 that says that the log was not found counts as "no record"; the route also answers 404 when logging is off, and Core treats that as an error. Usage is read from `token_usage`, never from the columns. | BF-45 [route Verified (tag); content Verified (main)]; CT-07 |
| `GET /api/logs?start_time=&end_time=&limit=&metadata_purpose=` | Evidence in bulk by time window. Used for the calls that Core made for itself, whose cost the spend alarm adds; reconciliation follows in Phase 6. The filter takes one purpose or a JSON array of them. The adapter reads all pages, checks every row against the window and the purposes, and begins again when rows moved between two pages. A row is filed under the start of its request, so a window is complete only after the maximum request duration plus the log batch interval. Bifrost ignores a malformed bound without an error, and refuses a `limit` above 1000. | BF-45 [route Verified (tag); content Verified (main)]; CT-25 |
| `GET /api/logs/dropped` | The dropped-log counter. It lives in memory and starts at 0 after every restart, and rows lost in a crash are not counted; each R2 run stores the last value and treats a decrease as a restart with an unknown loss (sections 8.6 and 13.7). A restart between two equal values cannot be seen. | BF-67 [route Verified (tag); field content read on `main`]; CT-13, CT-25 |
| `GET /api/config`, `GET /api/skills?limit=1`, `GET /api/prompt-repo/folders` | The configuration part of the drift check. The adapter reads the two datasheet URLs, four client settings, the number of skills and the list of prompt folders, and nothing else of the answers. | BF-64 [see the note there]; CT-21 |
| `GET /health` | Liveness of the gateway; also called by `bdrouter edge` behind its readiness check. HTTP 503 means that a store of Bifrost is away: inference still works, but evidence is being lost, so Core counts itself as not ready. The answer can take 10 s, so the caller needs a shorter limit of its own. | BF-04 [Verified (main)]; BF-75 |

Apart from the login call, which only creates a session, these calls are read-only. Core never writes to Bifrost's `/api`. The single exception is an optional, one-time provisioning call made by an operator, described under "Announcements feed" in the next section.

Three platform-initiated gateway interactions come from the port rather than from a customer request: the **authenticated canary** behind `Health()` (a request made with a profile's virtual key, repeatedly and not only after a start, to prove that the key is accepted), the **probe** (a minimal chat request for one catalog route, which staff ask for) and the worker's **drift check** (the same request for every active route). They have no `inference_requests` row and no usage record. Each carries the log-metadata header `x-bf-lh-purpose` with the value `canary`, `probe` or `drift-check` (BF-55 [Verified (main; identifier present at tag)]; observed in the log row by CT-22), so reconciliation R3b excludes them; their cost is summed per provider as platform expense and included in the per-provider spend-rate alarm. `core-edge` runs the canary behind its readiness check, and `core-worker` runs all three since Phase 4, including the probes that the Admin API queues for it. A probe or drift check asks for the word "ok" with an output cap of 16 and a limit of 60 s, and judges the answer: the served route, a finish reason, usage that the provider reported, and no output above the cap.

**The canary** is a chat request for the model `bdrouter-canary`, which must never exist, at the provider named by the setting `GATEWAY_CANARY_PROVIDER`. It passes only on one answer: HTTP 403 with `error_type` `policy_model_blocked`. Bifrost gives that answer after it has accepted the key and found the provider on it; a wrong, missing or inactive key gets another one (CT-03, CT-06). The request reaches no provider, costs nothing and needs no provider account, and the outage of one provider does not make Core unready. It does not prove that a provider answers; that is the task of the probe. `GET /v1/models` cannot serve as a canary, because it answers 200 with an empty list to any key and to none (CT-02).

In `core-edge` the canary has no timer of its own. Every poll of `/readyz` runs it when the last result is older than 15 s after a pass or 2 s after a failure. A key that stops working therefore turns readiness off within 15 s plus one poll interval, and only where something polls `/readyz`; the development environment polls every 10 s. This matters because a key can stop working an hour after a start that looked good (BF-30). A failed canary does not make Core refuse requests by itself. `core-worker` runs its own canary every minute, stores the result for the health view of the Admin API, and raises the alert `canary_failed`.

### 7.3 Deployment hardening profile

The profile below is the set of Bifrost settings BDRouter requires. It is expressed in `config.json` with environment references; no real secret appears in any file.

Reading the label column: settings that correspond to an entry in the fact register carry that entry's label. Settings marked **profile key** were read in the v2.9.2 configuration schema or source while the profile was drawn up but have no register entry of their own; their label is Verified (tag) for the existence of the key only, unless the cell says what else was read. For every setting, the effect is established by a contract test before implementation relies on it.

**Image and placement**

| Setting | Value | Reason | Fact and label |
|---|---|---|---|
| Image | Pinned to v2.9.2 by digest, mirrored to a registry BDRouter controls. Digest: `sha256:1d0a243bf1d1c3e52c4673e0b8a0fca937774c3172e46023d1b5865cde76352e`, recorded in `deploy/bifrost/VERSION`. The mirror does not exist yet; its location is for the owner to confirm. | Upgrades must be deliberate; no signature was found for the image, so the digest is the only integrity check | ADR-26; BF-04 [registry contents, digest and signing Unverified at Phase 0; see the note there] |
| Replicas | One | No cross-process synchronisation exists in the open-source gateway | BF-20 [Verified (main); multi-node statement Docs-only] |
| Port | Not published. Only `core-edge` and `core-worker` can reach it. The networks of section 12.2 ensure the second part. | One listener serves inference, the admin API and the dashboard, without TLS | BF-50 [Verified (main; identifier present at tag)] |
| Path-filtering proxy in front of Bifrost | **Mandatory from the moment a built-in provider `openai` is declared**, because CT-14 failed (the predefined consequence). It lets through `POST /v1/chat/completions`, `POST /v1/embeddings`, `GET /health` and the management calls of section 7.2, and nothing else. The template declares a custom provider only and does not need it yet; no proxy exists. | `/chatgpt_passthrough` ignores the empty passthrough block (BF-71). The native file routes of built-in providers, `/v1/async/*` and `/v1/models` are not covered by that block either (CT-02, CT-11, CT-14). | BF-50 [Verified (main; identifier present at tag)]; BF-71 [Verified (tag); see the note there] |
| Egress | Restricted to provider hosts and, if one is used, a datasheet mirror. In development Bifrost has no route to the internet at all (section 12.2). Proposed with CT-14: this restriction is a requirement of every deployment with a built-in provider, not only an intent. | Limits what a compromised or misbehaving gateway can reach; blocks the vendor-hosted default calls | BF-60, BF-72 [Verified (main; identifier present at tag)] |
| Restart policy | Restart when the process ends with an error; `restart: on-failure` in development. Proposed for every deployment, with an alert. | Bifrost is the only way to every model, whatever ends its process. The one known cause, a negative token count, is prevented by the telemetry setting below. The policy brings back the gateway, not the requests in flight. | BF-77 [Observed (CT-13)] |
| Stop grace period | Longer than Core's maximum request duration plus 30 s; 5 min 40 s in development | On SIGTERM Bifrost finishes the requests in flight without a limit of its own, then cleans up and writes the last log rows for at most 30 s. The usual 10 s of a container platform would cut both off. An idle gateway stops within a second. | BF-76 [Observed (CT-13); the 30 s limit read at the tag] |

**Top level and stores**

| Setting | Value | Reason | Fact and label |
|---|---|---|---|
| `version` | `2`, set explicitly | Selects the allow-list semantics the profile relies on (it is not a schema version): with `2` an empty `allowed_models`, `key_ids` or key `models` list denies everything and `["*"]` allows everything; `1` restores the older meaning in which an empty list allows everything. Deny-by-default (BF-33) depends on this value, so it is set explicitly and the configuration lint fails on any other value. | Profile key [Verified (tag), read in the configuration schema and loader]; observed by CT-03: with `1` the same empty model list lets the request through |
| Unknown top-level keys | None may be present | The v2.9.2 configuration schema rejects unknown keys at the top level, so a misplaced key (for example `log_retention_days` or `pricing_url` at the top level instead of under `client` or `framework.pricing`) is an invalid file by that schema. **Bifrost does not apply the schema when it starts**: at the tag the validation function has no caller outside tests, and an unknown key, at the top level or in the `client` block, is ignored without a warning. The configuration lint is the only guard, so it must pass before every start with a changed file. | Profile key [Verified (tag), read in the configuration schema and in `transports/bifrost-http/lib/validator.go`]. Observed on `sha256:1d0a243b…`: a file with an unknown top-level key, `log_retention_days` at the top level and an unknown `client` key started healthy without a warning. |
| `source_of_truth` | `"config.json"` | Makes the sections present in the file authoritative at each start: out-of-band edits are reverted and removed entries pruned. The default `split` would keep them. Exceptions: the datasheet URLs, a key value rotated through `/api`, and what has no section (BF-64). | BF-64 [Verified (tag); see the note there]; CT-21 |
| Sections present in the file | With content: `client`, `providers`, `governance.virtual_keys`, `governance.auth_config`, `feature_flags`, `framework.pricing`. **Declared empty:** `routing_rules`, `pricing_overrides`, `model_configs`, `providers`, `teams`, `customers`, `budgets` and `rate_limits` under `governance`; `mcp`, `model_routers`, `agents`, `relays`, `webhooks` and `datasheet_overrides` at the top level; and `proxy_config` with `enabled: false`. **`plugins` holds exactly one entry**, the one that switches telemetry off. The lint requires all of this. | A section missing from the file is not authoritative, and `null` counts as missing: an entry added to it through `/api` survives every restart. A routing rule then redirects requests, and a proxy or a plugin sends them elsewhere. | BF-64 [Verified (tag)]; CT-21, which shows for each empty section that an addition survives without it and is gone with it |
| `config_store` and `logs_store` | PostgreSQL, database `bifrost`, role `bifrost` | Bifrost needs its own database; it has no schema option | BF-54 [store shape Verified (tag); remainder Verified (main)]; CT-01 |
| Configuration store | Always enabled | With no configuration store there is no admin authentication at all | BF-53 [Verified (tag)] |

**Admin authentication and encryption**

| Setting | Value | Reason | Fact and label |
|---|---|---|---|
| `governance.auth_config` | `{admin_username: "env.…", admin_password: "env.…", is_enabled: true}` | The top-level `auth_config` is deprecated; without `is_enabled: true` authentication is treated as disabled | BF-69 [Verified (tag)]; CT-02, CT-25 |
| `setup_token` | From an environment reference | Locks `/api` in the window before admin authentication is active | BF-53 [Verified (tag)] |
| Holder of the admin credential | `core-worker` only when the processes run apart. In development the single `core` service (`bdrouter serve`) holds it, in one process with the public API. `edge` refuses to start with it. | The credential equals full control of the data plane and of all platform provider keys | BF-53 [Verified (tag)] |
| `BIFROST_ENCRYPTION_KEY` | Set before the first start; treated as non-rotatable; backed up separately. The deployment itself must refuse to start Bifrost without it; the development Compose file does so with `${BIFROST_ENCRYPTION_KEY:?}`. | Without it, secrets are stored in plaintext, and Bifrost starts healthy and logs no warning; the key cannot be rotated without wiping the database. A start with another key on the same database fails (CT-28). | BF-54 [Verified (main); see the note there]; CT-28 |

**Client settings (`client` block)**

| Setting | Value | Reason | Fact and label |
|---|---|---|---|
| `enforce_auth_on_inference` | `true` | Every inference request must present a credential | BF-31 [Verified (tag)]; CT-02 |
| `allow_direct_keys` | `false` | No caller may bring a provider key to the managed instance | BF-56 [Verified (tag)]; CT-11 |
| `extra_fields_placement` | `"body"` | The `headers` placement drops `billed_usage`, which settlement needs | BF-43 [Verified (tag)]; CT-04, CT-23 |
| `disable_content_logging` | `true` | No prompt or response content is persisted (ADR-25), with two exceptions that no setting closes: the text of an upstream error, up to 2,048 bytes, and the names of called functions | Profile key [Verified (tag), existence only]; CT-22 failed on these two |
| `allow_per_request_content_storage_override` | `false` | A request header must not be able to switch content storage back on | Profile key [Verified (tag), existence only]; CT-11 |
| `allow_per_request_raw_override` | `false` | A request header must not be able to make the gateway return raw provider payloads | Profile key [Verified (tag), existence only]; CT-11 |
| `allowed_origins` | An explicit list without a wildcard; the template uses the empty list | The dashboard and admin API are not for browsers on arbitrary origins. The key must be present: when it is absent, the default is `["*"]`. The list cannot exclude browser pages served from the local machine: origins on `localhost`, a loopback address or an unspecified address are always accepted, whatever the list says. The setting is therefore defence in depth; the control is that the port is not reachable. | Profile key [Verified (tag), default and matching read in the source] |
| `max_request_body_size_mb` | Equal to Core's own body limit | A request Core accepts must not be refused for size by the gateway, and vice versa | Profile key [Verified (tag), existence only] |
| `vk_rotation_cooldown` | Set, for example `"1h"` | How long the old value stays valid after a rotation; the default is 0. **A changed environment value is not a rotation**: Bifrost stores the reference, so the old value stops working at the start, whatever the cooldown. The cooldown applies when the declaration changes to a second variable while the first stays set, when a value is rotated through `/api`, and, harmfully, when a value without the `sk-bf-` prefix is replaced: the wrong value then works until the cooldown ends. | BF-30 [Verified (tag)], contradicted by CT-21 |
| `usage_estimation_tokenizers` | Decided explicitly; the template has the empty list, which keeps Bifrost's defaults | The estimate for cancelled streams uses OpenAI tokenizers unless this is configured | BF-46 [Verified (tag)] |
| `log_retention_days` | Set explicitly; 30 in the template | Evidence must outlive the reconciliation window; retention must be a decision, not a default (default 365). The key belongs to the `client` block, not to the top level or to a store. Proposed with CT-22: as short as evidence and reconciliation allow, because rows can hold fragments of content. | Profile key [Verified (tag), key and default read in the configuration schema] |
| `compat` | The block is present with **every** flag `false`: `convert_text_to_chat`, `convert_chat_to_responses`, `should_drop_params`, `should_convert_params`, `azure_deepseek`, `force_reasoning_only_models_to_responses`, `convert_decision_to_responses` | The compatibility plugin is on by default when its flags are omitted and can drop the output cap or convert the request type | BF-63 [Verified (tag)]; CT-20 |
| `drop_excess_requests`, and `concurrency_and_buffer_size` per provider | `true`, and `{concurrency: 1000, buffer_size: 1000}` for every provider. The lint requires both. Working default, awaiting the owner; the two numbers were not derived from a load test. | When the queue is full Bifrost answers 503 `request_dropped` at once and sends nothing, and Core releases the hold. Without the setting a request waits without any signal. | BF-74 [Observed (CT-27)] |

**Plugins, features and outbound calls**

| Setting | Value | Reason | Fact and label |
|---|---|---|---|
| Logging plugin | Stays **enabled** | It produces the evidence rows and the estimate for cancelled streams | BF-45 [routes Verified (tag); content Verified (main)]; BF-46 [Verified (tag)] |
| Telemetry plugin | **Off:** `plugins: [{"name": "telemetry", "enabled": false}]`. The lint requires exactly this list; an empty list would leave the plugin on, because it is built in. Working default, awaiting the owner. | It is the part that ends the process on a negative token count. With it switched off the process keeps running and passes the negative count on, which Core does not charge. The cost is Bifrost's own `/metrics`, which answers 404 and which BDRouter does not use. | BF-77 [Observed (CT-13)]; CT-02 for `/metrics` |
| Semantic cache, MCP (Model Context Protocol) gateway, relays | Not declared in `plugins`; `mcp` and `relays` declared empty | Not used in v1 (ADR-24, ADR-06); an absent section could be filled through `/api` | BF-11 [Verified (main; identifier present at tag)]; CT-21 |
| Asynchronous inference | No switch is used. Core never calls `/v1/async/*`. | The route is open with the profile's virtual key, and the answer of a job is stored in table `async_jobs` although content logging is off | BF-61 [Verified (main; identifier present at tag)]; observed by CT-11 and CT-22 |
| `feature_flags.flags.warp.enabled` and `feature_flags.flags.phrase-suggestions.enabled` | `false` | Unused features switched off. A flag in the file is locked: the API answers 409 to a change. | BF-70 [Verified (tag)]; CT-21 |
| `framework.pricing.mcp_library_sync_interval` | `0` | Disables an outbound synchronisation BDRouter does not need | BF-72 [Verified (main; identifier present at tag)] |
| `framework.pricing.live_models_sync_interval` | Not set in the template, so the default of 3600 seconds applies. To be decided before the first built-in provider is declared. | For every declared provider Bifrost fetches the model list with each enabled provider key, at start and then at this interval. `0` stops the periodic refresh, not the fetch at start. The calls go to the provider's own host, so the egress restriction does not stop them. A custom provider whose `allowed_requests` leaves out `list_models` is skipped, which is why the mock provider gets no such call. | BF-60 [see the note there]; BF-72 [Verified (main; identifier present at tag)] |
| Announcements feed | No `config.json` switch exists in v2.9.2 [Not supported]. Mitigation: the dashboard is not used (the feed is fetched only when the dashboard asks for it) and the egress allow-list blocks the feed host. Optionally, one `PUT /api/rss/settings {"enabled": false}` during provisioning. | Avoids an outbound call to a vendor host. The optional call is the only write BDRouter's operators ever make to `/api`. | BF-70 [Verified (tag)] |
| Datasheets | `framework.pricing.pricing_url` and `framework.pricing.model_parameters_url` pinned to versioned copies held by BDRouter. The copies are in `deploy/bifrost/datasheets/`, mounted read-only at `/app/datasheets` and read with `file:///` URLs, so no HTTP server and no internet access is needed. **They are the vendor's sample of five models from the release tag, not the full datasheets**, which must be obtained, reviewed and pinned before a real model is configured. Updating them is a reviewed change gated by the contract tests. An update only adds and changes rows: a model removed from a file keeps its rows in database `bifrost`. | Both datasheets must be reachable on first boot with an empty database, and their content drives compatibility handling and cancel-billing behaviour, so a vendor-side change could alter what Bifrost sends upstream. **The URLs are not protected by `source_of_truth`:** a change through `/api` survives restarts (CT-21; recovery in section 7.5). | BF-72 [Verified (main; identifier present at tag)]; support for `file://` read at the tag. Observed on `sha256:1d0a243b…`: a first start with these files on a network without internet access became healthy. CT-01 passes: the pinned files are loaded, a first start without either of them fails, and a later start needs neither. |

**Providers and keys**

| Setting | Value | Reason | Fact and label |
|---|---|---|---|
| Providers and platform keys | Declared in `config.json` with `env.VAR` values | Configuration is code; secrets stay in the environment | BF-54 [Verified (tag)]; ADR-29 |
| `network_config.max_retries` | `1` | A small same-provider retry budget; the default is 0. A provider can be called `max_retries` + number of keys times, so the template has one key per provider (working default, awaiting the owner). The lint compares the result with Core's limit ([section 7.4](#74-configuration-as-code)). | BF-47 [Verified (tag) for the default]; ADR-14; CT-12 |
| Request timeout and stream idle timeout | Set explicitly per provider, following the hierarchy in [section 8.4](#84-timeout-hierarchy); 120 s and 60 s in the template | Bifrost must time out before Core does. When a stream that has started goes idle, Bifrost then reports billed usage inline; a timeout before any output records no usage and the hold is released. Defaults are 300 s and 120 s. | BF-65 [Verified (tag)]; CT-26 (the order holds; the missing usage is a dispositioned failure) |
| `on_client_disconnect` | Left at `cancel` | Core decides between drain and cancel by keeping or closing its own connection (ADR-16) | BF-46 [Verified (tag)]; CT-08, CT-19 |
| `passthrough` | Every provider declares `{"allowed_routes": []}`. The configuration lint fails if any provider lacks it. | Omitting the block on a built-in provider forwards every passthrough route. The empty block does **not** close `/chatgpt_passthrough`, nor the native file routes such as `/openai/v1/files` and `/v1/files`; see the path-filtering proxy above. | BF-71 [Verified (tag)], contradicted in part by CT-14 |
| `openai_config.disable_store` | `true` where the provider honours it | Asks the provider not to retain request content. Observed (CT-20): `store: false` is sent for the built-in `openai` provider; on chat requests of a custom provider the setting has no effect. | Profile key [Verified (tag), existence only] |
| Custom and OpenAI-compatible upstreams: `ignore_provider_cost` | `true` | A provider-reported `usage.cost` would otherwise override catalogue pricing in Bifrost's own figures. It affects only the logged cost: `usage.cost` still reaches Core, which drops it. | BF-48 [Verified (main; identifier present at tag)]; CT-23 |
| Custom provider names | Must not contain `bedrock`, `cohere`, `together`, `vertex_ai`, `runwayml`, `fireworks_ai` or `github_copilot` | Bifrost's pricing lookup matches these substrings and would fold such a provider onto another provider's catalogue prices, corrupting the cost figure in the evidence | Related to BF-48 [Verified (main; identifier present at tag)]; the substring rule itself is Verified (main) |

**Virtual keys and limits**

| Setting | Value | Reason | Fact and label |
|---|---|---|---|
| Virtual keys | Static profiles declared in `governance.virtual_keys`, each with a stable `id` and `name` and a value from an environment reference of the form `sk-bf-<uuid>` | Only `config.json` can declare a chosen value | BF-30 [Verified (tag)]; CT-03 |
| Provider configurations on each virtual key | List exactly the allowed providers, models and key ids | Provider configurations are deny-by-default: an empty list allows nothing (with top-level `version: 2`, set above) | BF-33 [Verified (main; identifier present at tag)]; CT-03 |
| Canary per profile | Core's readiness for the data plane requires an authenticated canary per profile, repeated and not only after a start (section 7.2). Core also refuses to start with a profile key that lacks the prefix `sk-bf-`; the check is in the adapter (ADR-04). | A value without the `sk-bf-` prefix is replaced by a generated one and Bifrost boots healthy, with only a warning in its log. **On a database that already has the key, the wrong value goes on working until `vk_rotation_cooldown` ends, one hour in the template, so a canary after the start passes and every request fails later.** An unresolved environment reference on an existing database skips the key: Bifrost is healthy and Core gets 401. On an empty database it makes Bifrost exit instead. | BF-30 [Verified (tag); see the note there]; CT-03; CT-21 failed on the first start with an existing database |
| Bifrost budgets and rate limits | Not used for tenants. Provider-level budgets are optional. | They are ineffective for custom providers and approximate otherwise. The primary blast-radius guard is on Core's side: since Phase 4 a per-provider spend-rate alarm for the last hour ([Billing design](./BILLING_DESIGN.md), section 15.4). It only alerts and stops nothing. It is computed from total provider cost in Core's usage records (`provider_cost_usd + coalesce(absorbed_cost_usd, 0)`) plus the cost of platform-initiated calls (probe, canary, drift check), priced from their evidence rows marked `x-bf-lh-purpose`, plus the worst case of requests whose cost is not known. | BF-32, BF-48 [Verified (main; identifier present at tag)] |

**Later: BYOK instance**

| Setting | Value | Reason | Fact and label |
|---|---|---|---|
| Second instance `bifrost-byok` | Its own database, zero platform keys, `allow_direct_keys: true`, no Bifrost budgets | A direct key alone satisfies inference authentication, so that instance must hold nothing of the platform's | BF-56, BF-68 [Verified (tag)]; ADR-23 |

The template that implements this profile for development is `deploy/bifrost/config.json`; `deploy/bifrost/README.md` lists the variables it needs and what happens when one is missing. The fragment below dates from Phase 0 and shows the shape of a few of these settings. It is **illustrative only**: it is incomplete, it has not been validated against the Bifrost schema, the environment variable names are placeholders, and the `providers` section is omitted.

```json
{
  "version": 2,
  "source_of_truth": "config.json",
  "client": {
    "enforce_auth_on_inference": true,
    "allow_direct_keys": false,
    "extra_fields_placement": "body",
    "disable_content_logging": true,
    "allow_per_request_content_storage_override": false,
    "allow_per_request_raw_override": false,
    "vk_rotation_cooldown": "1h",
    "compat": {
      "convert_text_to_chat": false,
      "convert_chat_to_responses": false,
      "should_drop_params": false,
      "should_convert_params": false,
      "azure_deepseek": false,
      "force_reasoning_only_models_to_responses": false,
      "convert_decision_to_responses": false
    }
  },
  "governance": {
    "auth_config": {
      "admin_username": "env.<ADMIN_USERNAME_VARIABLE>",
      "admin_password": "env.<ADMIN_PASSWORD_VARIABLE>",
      "is_enabled": true
    }
  },
  "feature_flags": { "flags": { "warp": { "enabled": false } } }
}
```

### 7.4 Configuration as code

ADR-29 makes `deploy/bifrost/config.json` the single declaration of what the data plane may do. Three mechanisms keep Core's catalog and that file in step, because they are two separate sources: Core's admin API edits catalog rows in database `bdrouter`, while Bifrost knows only what the file declares.

| Mechanism | What it does |
|---|---|
| Probe before activation | A route cannot become `active` until a probe has succeeded through the gateway in the last hour (working default); a trigger in the database enforces this and the rest of the activation rule. The result is stored on the route (`last_probe_at`, `last_probe_status`, `last_probe_error`). Migration `0018` stopped every route that was active before it, because no such route had a probe that counts; each needs a probe and an activation by staff. A probe can run once at a time for a route, and all staff together can ask for 60 in an hour (working default). The admin API exposes `POST /routes/{id}/probe`, which queues the probe; `core-worker` executes it and writes the result. |
| Drift check | Every 15 min a worker job asks whether the gateway is alive and accepts Core's key, then calls each active route once, and then compares the configuration: the two datasheet URLs, `enforce_auth_on_inference`, `allow_direct_keys`, `disable_content_logging`, `hidden_request_types`, and that there are no skills and no prompt folders, which no section of the file prunes (CT-21). It reports under "gateway health" in the admin API and with alerts. **A route that fails stays active,** so that a short fault of a provider needs nobody to bring a model back. The exception is an output cap that does not hold: that stops every route of the provider model. A probe and a check of the same route can overlap. A result does not replace one that was stored after its own call began, in both directions; only the finding about the output cap always counts. The check does not see a prompt that is in no folder. |
| Configuration lint | A check in continuous integration validates the configuration template. It is `make bifrost-lint`, with its rules in `tests/bifrostlint/`. Its core is an exact, case-sensitive list of every key the reviewed file may contain, at every level: an unknown, misspelled, misplaced or repeated key fails, and so does a known key in another letter case, which Bifrost would obey. A new setting therefore fails until it is reviewed and added to `profile.go`. Further rules check values: the empty passthrough block, top-level `version` 2, credentials only as `env.` references, the switches of section 7.3, the sections declared empty, pinned `file:///` datasheets, telemetry off, the queue settings, and exact lists of models and keys. **Rule 8** compares the timeout formula of [section 8.4](#84-timeout-hierarchy) with Core's limits, for each provider with its own keys and retries; `TestTimeoutsOfCore` compares the lint's copy of these limits with Core's source. The limit is 270 s, the smallest maximum request duration that the Admin API accepts, not the 300 s in force. Bifrost does not validate the file itself (section 7.3), so nothing else catches a wrong key. **What it does not do:** check every value, for example a different `base_url`, or count the time a request waits in Bifrost's queue. |

Changing a virtual-key value in the environment is **not** a rotation with an overlap, although BF-30 was read that way: the new value works at the restart and the old one is refused at once, whatever `client.vk_rotation_cooldown` says (CT-21). Two ways are proposed, for the owner to choose: Core and Bifrost receive the new value in the same change under drain mode; or the declaration refers to a second variable while the first stays set, and then both values work until the cooldown ends.

`core-edge` and `core-worker` can reach the gateway network. Both hold the gateway profile key, `core-worker` for its probes, canaries and drift checks. A probe requested through the Admin API is queued in the database for it. `core-api` and `core-admin` hold no gateway credential and have no route to Bifrost ([section 12.2](#122-networks)).

### 7.5 Restart and drain runbook

Any change to gateway configuration (a new provider, a new model on a virtual key, a rotated platform key, a new pinned datasheet, a new image) needs a Bifrost restart. With a single replica no request can be served while Bifrost restarts, so it is always done under drain mode. On SIGTERM Bifrost itself finishes the requests in flight, streams included, and loses no log row, provided that the platform waits long enough; new requests get no connection (CT-13). Drain mode is built since Phase 4. `TestDrainRehearsal` in `tests/e2e` goes through these steps on the whole stack with the mock upstream, once with waiting for quiet and once with a restart during a running stream; no request failed in either.

1. Prepare the change to `deploy/bifrost/config.json` and its environment values as a reviewed change. The configuration lint passes. If the image or a datasheet changes, the contract tests pass first.
2. A staff user with the `owner` role switches on `system_settings.inference_drain` through the admin API. The change is recorded in the audit log.
3. `bdrouter edge` answers new chat requests with HTTP 503 `service_unavailable` and `retry-after: 30`. Requests already in flight continue. The reservation in PostgreSQL reads the setting itself and refuses, so no request gets a hold after the change is in force; `edge` also refuses early, from an answer that is at most a second old.
4. Wait until the drain state in `GET /admin/v1/gateway/health` says `quiet`: drain mode has been on for 15 s and no request with a live process is open. This can take up to the maximum request duration.
5. The operator restarts Bifrost with the new configuration.
6. Verify in the health view: the gateway is alive and the canary of every profile is good, each with a `checked_at` after the restart. Then ask for a probe of each affected route. Probes work while drain mode is on. The next drift check compares the datasheet URLs and the other settings.
7. Switch drain mode off. Inference resumes. Drain mode never ends by itself.

While drain mode is on, the five alerts that a restart causes are silent: `gateway_not_alive`, `canary_failed`, `route_failed`, `gateway_configuration_changed` and `spend_evidence_unavailable`. What still lasts afterwards is then reported. Switching it on and off raises an alert each time.

If step 6 fails, drain mode stays on while the operator restores the previous configuration and restarts again. Requests that were in flight when Bifrost stopped are settled by the normal failure paths of [section 8.5](#85-failure-branches).

Rules and recoveries added after the contract tests (proposed, for the owner to confirm):

- **Stop times.** The platform waits longer than the maximum request duration plus 30 s before it kills Bifrost (section 7.3), and longer than Core's own shutdown grace before it kills Core ([section 8.4](#84-timeout-hierarchy)).
- **After a crash or a kill** the requests in flight break, and the log rows since the last batch, up to about 5 s, are lost without being counted (BF-76). Missing evidence for these requests is expected and does not mean that nothing happened.
- **The rotate route of `/api` is never used.** A value rotated through it stays active, and the declared one is refused once the cooldown ends. Recovery: declare a value that was never used before (observed to work).
- **Changed datasheet URLs.** Recovery: one start with another value in `framework.pricing`, for example `live_models_sync_interval`, then a start with the reviewed file (observed to work). The API cannot undo the change, because it refuses `file://` URLs.
- **Rolling back a key** to the first variable works only while the second is still set; otherwise Bifrost exits (observed).

The restart requirement is an accepted operational limit of v1.

### 7.6 What Core deliberately does not use

Bifrost offers much more than BDRouter uses. Each item below is left unused on purpose.

| Bifrost capability | Why it is not used | Fact and label |
|---|---|---|
| Budgets | US-dollar floating-point caps checked after the fact, no reservation, no BDT; concurrent requests overshoot | BF-32 [Verified (main; identifier present at tag)] |
| Rate limits | Same mechanism and weaknesses as budgets; counters are in process memory. Core limits tenants itself ([section 8.2](#82-the-ten-steps), step 3). | BF-32 [Verified (main; identifier present at tag)] |
| Teams and customers in Bifrost governance | Customer identity is a Core concern (ADR-06) | BF-11 [Verified (main; identifier present at tag)] |
| Request-level fallbacks and automatic provider selection | A request priced for one route must not be served by another (ADR-14) | BF-33 [Verified (main; identifier present at tag)]; BF-47 [Verified (main)] |
| Bifrost's computed cost | Never returned to the caller; floating point; driven by a vendor price sheet. Kept as reconciliation evidence only. | BF-40 [Verified (main; identifier present at tag)] |
| Semantic cache | Needs a vector store; plain Valkey does not work; hits replay original usage | BF-59 [Verified (main; identifier present at tag)] |
| Passthrough routes | They would reopen provider APIs (files, batches and others) on platform keys | BF-71 [Verified (tag); see the note there] |
| Files, batches, containers, videos, realtime, stored objects | No per-customer isolation with a shared virtual key. The empty passthrough block does not close the native file routes (CT-14). | BF-34 [Verified (main); not compared with the tag] |
| MCP gateway, relays, prompt repository | Not part of the product in v1 | BF-11 [Verified (main; identifier present at tag)] |
| Asynchronous inference and its webhooks | Not offered; webhooks exist only for asynchronous-job events and there is no per-request usage webhook. Bifrost stores the answers of such jobs even with content logging off (CT-22). | BF-61 [Verified (main; identifier present at tag)] |
| Dashboard | Cannot be disabled; simply never used, and never reachable from outside the private network | BF-50 [Verified (main; identifier present at tag)] |
| Admin API writes | Configuration is code (ADR-29) | BF-64 [Verified (tag)] |
| Direct keys on the managed instance | A direct key bypasses virtual-key restrictions | BF-56 [Verified (tag)] |
| Compatibility plugin | Could drop the output cap or change the request type. Its header `x-bf-compat` works although every flag is `false` (CT-20). | BF-63 [Verified (tag)] |
| Server-side fetching of content URLs | Server-side request forgery surface; Core rejects `http` and `https` content URLs | BF-66 [Verified (main; identifier present at tag)] |
| Content logging | No content is persisted (ADR-25) | — |
| Caller-supplied request ids and control headers | Core writes every upstream header itself | BF-44 [Verified (tag)]; BF-55 [Verified (main; identifier present at tag)] |
| Custom plugins and the Go SDK | Integration is HTTP only (ADR-03) | BF-57, BF-58 [Verified (main; identifier present at tag)] |
| Any Enterprise-only feature | Not available in the open-source gateway | BF-10 [Enterprise-only] |

---

## 8. Customer API request lifecycle

This section follows one inference request through `bdrouter edge`, from the moment it arrives to the moment its cost is posted. The endpoints, parameters and error codes named here are specified in the [API specification](./API_SPECIFICATION.md); the formulas and the charging policy are in [Billing design](./BILLING_DESIGN.md); the tables are in [Database schema](./DATABASE_SCHEMA.md).

### 8.1 The guarantee

Every request that is dispatched to the gateway ends in exactly one of three ways: its hold is **captured** (the customer is charged), its hold is **released** (the customer is not charged), or it goes to **deferred settlement**, which ends in one of the first two or, when no terminal evidence exists by `expires_at`, in the expiry of the hold by the sweeper (the request is then `released` with outcome `abandoned`, section 8.7). A request that is rejected before a hold is placed stores nothing and costs nothing.

### 8.2 The ten steps

**What is built.** Steps 1 to 10 for chat, streamed or not, except rollups and notices in step 10. Embeddings are not built. The numbers of Phases 3 and 4 in this section are working defaults, awaiting the owner.

**Step 1 — Ingress.** The reverse proxy terminates TLS. Core trusts client-IP headers only when they come from configured proxy addresses. Core assigns the `request_id` (UUID version 7), which is returned in the `x-request-id` response header. The body size limit is enforced. A cheap per-IP limiter that runs before authentication, and the checksum built into every API key, reject garbage before any lookup is made. If `system_settings.inference_drain` is on, the request is refused with HTTP 503 `service_unavailable` and a `retry-after` header.

*As built:* the limiter for each address counts only requests without a valid key, because many good requests of one address are the business of their keys. An IPv4 address or an IPv6 /64 may send 600 in a minute, and a /48 four times as many, in each process; then HTTP 429 `rate_limit_exceeded` follows without a lookup. A key that this process has accepted before passes all the same, so that somebody behind a shared address cannot shut out the others. `X-Forwarded-For` counts only as far as proxies of `TRUSTED_PROXIES` wrote it.

Drain mode refuses a chat request before its key is read, with `retry-after: 30`. Each process remembers the setting for up to 1 s, and the reservation of step 6 asks for it once more, so nothing is admitted on an old answer. `GET /v1/models` goes on in drain mode, because it costs nothing.

**Step 2 — Authenticate.** Core parses the key and looks it up by its `key_prefix`: first in the sealed Valkey cache (entries live at most 30 seconds and are invalidated on revocation), then in PostgreSQL on a miss. The secret is compared in constant time against its stored HMAC. Core checks the key's status, expiry, scope and IP allow-list, and the organization's status. A malformed, unknown, revoked or expired key gives HTTP 401 `invalid_api_key`; a missing scope or a client address outside the allow-list gives 403 `permission_denied`; a suspended organization gives 403 `account_suspended`; an organization that is blocked because its available balance is zero or negative gives 402 `insufficient_balance` (see [API specification](./API_SPECIFICATION.md), section 3.9.3). This is 402, not 401 or 403. The block is a cached flag that can only refuse early, never admit; the reserve statement of step 6 stays the authority. The early balance refusal applies only while the organization's wallet is `active`. When the wallet is frozen or closed, Core answers 403 `wallet_inactive` at this step instead: the cached entry carries the wallet status next to the balance flag and, like the flag, it can only refuse early, never admit. A frozen wallet with a negative balance, the normal state after a chargeback, is therefore answered with 403, not 402. The only exception lies within the cache bound: after a freeze, a cached entry that still shows the wallet as active may answer 402 at this step for at most 2 seconds, or for at most 30 seconds let the request pass on to step 6, where the reserve statement refuses it with 403 `wallet_inactive`.

*As built:* this step runs before Core reads the body, and all these answers exist.

- **What is cached.** Only the entry of a key that was presented in full; an unknown prefix or a wrong secret is never cached. `edge` alone can write and read entries, and it alone has the sealing key. Core refuses an entry with a wrong seal (alert `cache_forged`) and one that is too old, whatever lifetime Valkey reports.
- **How long it is believed.** 30 s from the read of the database, and 2 s when it refuses because of the organization or its wallet, so that a customer who just got credit does not wait. A 402 of this step names no amounts, because the entry may be old.
- **Changes.** When a key is revoked, rotated or changed, `api` removes its entry after the commit. If that fails, the alert `not_invalidated` is raised and the old entry works for up to 30 s. A suspended organization, a frozen wallet and new limits are not announced to the cache: they reach `edge` within 30 s, or at once while Valkey is away. The tests are `TestARevokedKeyStopsAtOnce` and `TestARevokedKeyStopsWithinTheLifetimeOfTheCache` in `cmd/bdrouter`.

**Step 3 — Rate limit and concurrency.** Atomic scripts in Valkey enforce requests per minute per key, requests per minute per organization, concurrent requests per organization (as leases), and tokens per minute on estimated tokens. If Valkey is down, a conservative in-process limiter takes over; the safety of money never depends on Valkey. A failure gives HTTP 429 with `retry-after`.

*As built:* one script counts the request for the key and its organization and takes a slot of the organization, all or nothing, after step 2 and before the body is read. The tokens per minute need the parsed request, so a second script counts them between steps 5 and 6: input estimate plus output cap.

- **Limits.** 300 requests and 1,000,000 tokens per minute and 20 requests at once for an organization without limits of its own; those of a key come on top. A window begins with its first request and lasts a minute. A refused request is not counted.
- **Slots.** A slot is a lease of 60 s that Core renews every 20 s, so a process that crashed keeps none. It is given back when the request is closed and before its answer ends; when the customer has left, it stays taken until the call to the gateway has ended.
- **Answers.** HTTP 429 `rate_limit_exceeded` or `concurrency_limit_exceeded`. The `x-ratelimit-*` headers are described in the [API specification](./API_SPECIFICATION.md), section 3.
- **Without Valkey** see [section 9.2](#92-valkey).

**Step 4 — Validate and route.** The body is validated against the endpoint's allow-list (ADR-13). The `model` slug is resolved to a model, then to its single active route, then to a provider model and a gateway profile. Core checks the model's capabilities against the request and the key's model allow-list. A failure gives HTTP 400, 403 or 404, or 503 `model_unavailable` when the model exists but has no active route. *As built:* the model allow-list of the key is checked before the catalog is read, so the answer does not tell whether another model exists. The numbers of messages, content parts, stop sequences and names in an object are limited while the body is decoded, so that a large body cannot take a multiple of its size in memory.

Core notes what each field of the request needs, and compares that with two lists before it loads a price. The first is what staff entered as the capabilities of the model. The second is the list of forms that a contract test has shown to reach the provider unchanged (`internal/catalog/shapes.go`: tools, response formats, images, reasoning effort). A request that needs more gets HTTP 400 `unsupported_parameter` with the name of the field; nothing is dropped in silence. Closed for every model today are a forced `tool_choice` and the efforts `none`, `minimal`, `xhigh` and `max`, because of CT-29 ([B.4](#b4-outcomes-of-the-phase-1-run)).

**Step 5 — Price and bound.** Core loads the current price versions and exchange rate. If no valid price or rate exists, or the rate is too old, the request fails closed with HTTP 503 `pricing_unavailable`. Core then computes:

- the **effective output cap** = the minimum of the customer's `max_tokens` or `max_completion_tokens` (if present), the model's `max_output_tokens`, and the platform cap. If the customer set none, the model's `default_output_cap` is used. The result is never below 16, because Bifrost raises a smaller cap to 16 without a report (BF-63). Core raises the customer's value (working default, awaiting the owner; ADR-08);
- an **input estimate that is an upper bound**, not a typical value, built from the byte and code-point counts of the messages, a per-message overhead, the size of tools and schemas, and the image tokens that staff entered for the model. As built (`internal/pricing/estimate.go`): one token for 3 ASCII bytes, 2 for each other code point and 8 for each text part; one for each byte of JSON and of the names, ids and results of tools; 16 for each tool or call; 512 once when there are tools or a response format; and `image_input_tokens` of the model for each image. These numbers are not measured against a real tokenizer;
- the **hold**: the worst-case cost of the estimated input and the full output cap, at worst-case rates, converted at the pinned exchange rate, plus a safety margin (`reservation_safety_bps`). For embeddings only the input term applies.

The platform cap, the safety margin, the maximum request duration and the maximum age of the exchange rate are rows of `system_settings` (32,768 tokens, 5 %, 300 s and 168 h at first), which the owner changes through the Admin API. Core reads them at most every 30 s; while they cannot be read, requests are refused with 503 `service_unavailable`.

There is no automatic lowering of the cap. If the wallet cannot cover the hold, the request is refused with HTTP 402 `insufficient_balance`, stating the required and the available amounts. The cap that was applied is returned in the `x-bdrouter-max-output-tokens` response header. The exact formulas are in [Billing design](./BILLING_DESIGN.md).

**Step 6 — Reserve.** One short PostgreSQL transaction inserts the `inference_requests` row (status `reserved`) and the `wallet_reservations` row (status `held`, with a lease and an `expires_at`), and runs one conditional update on the wallet. That single statement is the only admission gate; there is no read-then-write. The statement updates zero rows both for a shortage and for a wallet that is not active. After a zero-row result Core reads the wallet status and answers HTTP 402 `insufficient_balance` for an active wallet, or HTTP 403 `wallet_inactive` (type `permission_error`, not retryable) for a frozen or closed one. That read only selects the error; it never admits a request.

```sql
-- ILLUSTRATIVE: the single conditional update that admits a request
UPDATE wallets
   SET reserved_micros = reserved_micros + :hold
 WHERE id = :wallet_id
   AND status = 'active'
   AND balance_micros - reserved_micros >= :hold;
```

The reservation expires at: database `now()` + maximum request duration + gateway retry budget + evidence grace. The lease ends at: `now()` + maximum request duration + 1 min.

**Step 7 — Dispatch.** The request status becomes `in_flight`. Through the gateway port, Core builds the upstream request from scratch (ADR-13) with `model = "<gateway_provider_name>/<upstream_model_id>"`, exactly one `max_completion_tokens` field, and `x-request-id` set to the `attempt_id`. The timeouts that apply are in [section 8.4](#84-timeout-hierarchy).

**Step 8 — Relay.** For a non-streaming request, Core decodes the gateway response, normalises the usage and re-encodes an OpenAI-shaped response. For a stream, a specification-compliant server-sent-events parser reads the gateway stream (comment lines such as `: heartbeat` are dropped); each chunk is decoded and re-encoded. The gateway's final usage chunk is always captured for settlement. The same chunk carries the finish reason (observed by CT-05), so Core never drops it as a whole: it relays the finish reason without the usage, and then emits the usage as a final chunk with `choices: []` only if the customer asked for `stream_options.include_usage`. The stream ends with `data: [DONE]`. If the stream fails midway, Core emits one error event of its own (`data: {"error": {...}}`) and closes without `[DONE]`. A failure before the first event is an ordinary error answer with its HTTP status, because Core sends nothing before the gateway's first event.

Three rules of the relay protect the settlement:

- **Core reads at its own pace.** Reading from the gateway and writing to the customer are separate. A customer who needs more than 30 s to take a piece of 64 KiB, or for whom more than 4 MiB are waiting, counts as disconnected, and so does one who is still reading a minute after the maximum request duration: the call is drained and charged like any other disconnect.
- **The lease is renewed** every minute while a stream is live. If a renewal finds that the hold is no longer Core's, the alert `lease_lost` is raised, renewal stops and the stream goes on; the gate of ADR-17 still decides who settles.
- **The customer does not wait for the settlement of a stream.** `[DONE]` is sent first.

**Step 9 — Settle.** Before the transaction starts, Core computes the provider cost and the customer charge from the usage, using the price versions pinned at reservation. Those versions are immutable, so this needs no lock. Then one PostgreSQL transaction does all of the following, or none of it:

1. wins the reservation row with the compare-and-set of ADR-17;
2. updates the wallet once and reads back the new balance: the balance decreases by the charge, the reserved amount decreases by the hold, and the non-refundable part of the balance is consumed first. The unused part of the hold is released by this same update;
3. inserts the `usage_records` row;
4. if the charge is greater than zero, posts a `usage_capture` ledger transaction (debit the customer's wallet account, credit usage revenue); the wallet entry carries the balance read back in item 2 as its balance-after value;
5. marks the request `settled`;
6. inserts the `outbox_events` row that step 10 consumes. A release writes one too.

The order follows the lock order used everywhere in Core: reservation, then wallet, then ledger, then the request row, then the outbox.

**Step 10 — After commit.** Outbox consumers recompute the usage rollups, send low-balance notices (de-duplicated), and update the key's `last_used_at`. Metrics are recorded.

*As built:* one consumer in the worker checks each closed request on its own (its usage record, ledger posting and hold agree; section 8.6) and moves `last_used_at` of the key forward. Rollups and notices are added with their features.

### 8.3 Happy path as a sequence

The diagram shows a successful non-streaming chat completion. A stream differs only in step 8: chunks are relayed as they arrive, and the usage comes in a final chunk. Rollups and notices are design; see the start of section 8.2.

```mermaid
sequenceDiagram
  autonumber
  participant C as Customer application
  participant P as Reverse proxy
  participant E as bdrouter edge
  participant V as Valkey
  participant D as PostgreSQL bdrouter
  participant B as Bifrost
  participant U as AI provider
  participant W as bdrouter worker

  C->>P: POST /v1/chat/completions with Bearer API key
  P->>E: Forward over the private network
  E->>E: Step 1 assign request_id, check drain mode, size, address and key checksum
  E->>V: Step 2 look up key in the sealed cache
  V-->>E: Hit, or miss followed by a PostgreSQL lookup
  E->>V: Step 3 rate and concurrency checks
  V-->>E: Allowed
  E->>D: Step 4 and 5 resolve model, route, price versions and exchange rate
  D-->>E: Route and pinned versions
  E->>E: Step 5 compute output cap, input upper bound and hold
  E->>V: Step 3 count the estimated tokens per minute
  V-->>E: Allowed
  E->>D: Step 6 one transaction inserts request and reservation and updates the wallet conditionally
  D-->>E: One wallet row updated, hold placed
  E->>B: Step 7 POST /v1/chat/completions with profile key and attempt_id
  B->>U: Provider call with a platform key
  U-->>B: Response with usage
  B-->>E: Normalised response with usage and routing info
  E->>E: Step 8 decode, normalise usage, re-encode
  E->>D: Step 9 one transaction wins reservation, updates wallet, inserts usage record, posts ledger, marks request settled, writes outbox
  D-->>E: Committed
  E-->>P: 200 with OpenAI-shaped body and x-request-id
  P-->>C: Response
  W->>D: Step 10 consume outbox, recompute rollups, send notices
```

### 8.4 Timeout hierarchy

Several timers watch one request. They are ordered so that the component with the best knowledge of what the provider will bill gives up first.

| Order | Timer | Owner | Relationship |
|---|---|---|---|
| 1 | Provider request timeout, multiplied by the largest number of provider calls (`max_retries` + number of keys of the provider), plus retry backoff | Bifrost | Must be shorter than timer 3. It bounds a stream only until the provider has sent its response headers. |
| 2 | Stream idle timeout | Bifrost | Must be shorter than Core's stream idle timeout |
| 3 | Maximum request duration (`system_settings.max_request_duration`) and Core's stream idle timeout | Core | Backstops; must be shorter than timer 4 |
| 4 | Reservation expiry (`expires_at`) | Core, on the database clock | Maximum request duration + gateway retry budget + evidence grace |
| 5 | Deferred-settlement grace period | Core worker | Longer than the maximum request duration plus Bifrost's log batch interval |

Because Bifrost's timers are shorter, Bifrost times out first. For a stream that Bifrost ends on its idle timeout after output began, it reports `billed_usage` inline while Core is still connected. A timeout before any output, on a non-streaming request or on a stream, records no usage, so the hold is released under failure branch 8a and any provider cost is absorbed and visible only in provider-invoice reconciliation, R4 (BF-46 [Verified (tag)], corrected by CT-09 and CT-26). Core's own timeouts are backstops for the case where Bifrost itself hangs.

Three facts about Bifrost's timers matter here (BF-65 [Verified (tag)]): the default provider request timeout is 300 seconds, the default stream idle timeout is 120 seconds, and the request timeout does **not** bound the total duration of a stream. The total duration of a stream is therefore bounded only by the output cap and by Core's maximum request duration. The deployment profile sets Bifrost's timeouts explicitly rather than relying on the defaults.

**Values.** They are set in the template, in the code and in one row of `system_settings`. They were not derived from a load test and can change with experience.

| Timer | Value | Where |
|---|---|---|
| Provider request timeout | 120 s; CT-26 saw it fire at 120.0 s | `deploy/bifrost/config.json` |
| Stream idle timeout of Bifrost | 60 s; CT-26 saw it fire at 60.0 s | The same |
| Retries and keys | `max_retries` 1, backoff 0.5 s to 2 s, one key per provider | The same |
| Maximum request duration | 300 s. The Admin API accepts 270 s to 300 s; the database itself allows 1 s to 300 s | `system_settings.max_request_duration` |
| Core's stream idle timeout | 90 s. It starts with the first event and every event resets it, `Progress` included ([section 6.3](#63-the-ai-gateway-port)). Before the first event only the maximum request duration applies. | `internal/inference` |
| Lease of a hold | Maximum request duration + 1 min; a stream renews it every minute | The same |
| Gateway retry budget and evidence grace | 5 min and 10 min, so a hold expires 20 min after admission | The same |
| Deferred-settlement grace period | 10 min after the request was parked | The same |
| Search for late evidence | 24 h after a hold expired | `internal/settlement` |
| Core's shutdown | `edge` and `serve`: 7 min for requests in flight (1 min to read a body + the longest lease), then up to 31 s. `api` and `admin`: 90 s, then up to 31 s. `worker`: only the step its jobs are at | `cmd/bdrouter` |

**What happens at a stop.** On SIGTERM a process turns its readiness off and takes no new connection. Requests in flight have 7 minutes to end, while the background jobs go on. A call that still runs then is closed by Core with the cause `core_shutdown` (row 12a of section 8.5), and its handler gets 15 s to store that. The internal endpoints close, and the jobs get 15 s to finish the step they are at. Without work in flight a stop takes about as long as those steps need, not the limits. The platform must wait longer than the sum, 7 min 31 s; the development file waits 7 min 45 s. `api` and `admin` never wait for the gateway, so their sum is 2 min 1 s, and the development file waits 2 min 15 s; it waits 1 min for `worker`. `TestStopGracePeriods` in `tests/bifrostlint/` compares these periods with the constants in the code, except that of `worker`.

**The number of calls decides, not `max_retries` alone.** After a refused key Bifrost tries another one *in addition to* `max_retries`, and each call has its own request timeout (CT-12, CT-26). The worst case is therefore:

```
calls      = max_retries + number of keys
worst case = calls × request timeout + backoff between the calls   (must be < maximum request duration)

one key:   (1 + 1) × 120 s + 2 s backoff = 242 s   < 270 s   holds
two keys:  (1 + 2) × 120 s + backoff > 360 s   > 300 s   does not hold
```

A request that ends on the request timeout is not retried (CT-09), so the worst case is a first call that fails late in another way. The template has one key per provider (working default, awaiting the owner), and rule 8 of the configuration lint compares this formula, for every provider, with 270 s: the shortest maximum request duration that the Admin API accepts. A value that the owner chooses there therefore always holds with a file that passed the lint; `TestTimeoutsOfCore` compares the 270 s of the lint with those of Core. The time a request waits in Bifrost's own queue is not part of the formula.

**What does not signal silence.** Bifrost sends its heartbeat comment about once a second also while the provider is silent (CT-05, CT-26), so a heartbeat does not reset Core's stream idle timeout. Before the first chunk of the provider the caller gets nothing at all, not even response headers.

### 8.5 Failure branches

The table lists every branch. "Outcome" is the intended value of `inference_requests.outcome`; the list of values is fixed. The branches are built, except row 11 and the count of rejections in row 1. The mapping is tested by `TestClassify` and `TestExplain` in `internal/inference`, by the tests of `internal/settlement`, and through the running system by `tests/e2e`. Where the owner has not decided the charging policy (OD-03), the row is a working default.

| # | Situation | What Core does | Customer sees | Hold | Outcome |
|---|---|---|---|---|---|
| 1 | Rejected before a hold is placed (steps 1 to 5, or step 6 when the admission update matches zero rows and the transaction rolls back) | Nothing is stored in `inference_requests`. The rejection is counted in `request_rejections_hourly`. | 400, 401, 402, 403, 404, 413 or 429; 503 for drain mode, unavailable pricing or a model without an active route | None placed | Not recorded |
| 2 | Bifrost unreachable, or a gateway fault before any upstream work | Release | 502 or 503 | Released | `gateway_error` |
| 2a | The request was sent, and its result was lost or cannot be read: the connection to Bifrost breaks, for example because its process ends, or the answer is not usable. An answer with tool calls to a request without tools counts as one that cannot be used | The provider may bill the request, so the hold stays. The cause `gateway_connection_lost` is stored, the request is set to `settling`, and the alert `outcome_unknown` is raised. The call is not repeated. Evidence decides as in row 12; after a crash of Bifrost it is usually missing. | 502, or an error event on a stream that has begun | As in row 12 | `gateway_error` |
| 3 | Provider error with no usage | Release. The error is mapped to Core's own error (section 7.2). Bifrost gives such an error no `error_type`; the adapter recognises it by its status. | 502 `upstream_error`; 429 `rate_limit_exceeded`; 400 for an input the model refuses, is too long or was filtered | Released | `upstream_error` |
| 4 | Provider rejects the platform's own key or quota. It arrives as HTTP 502 with `provider_credentials_exhausted`, or, with `max_retries` 0 or several refused keys, as the raw 401, 402 or 403 (CT-12) | Treated as a platform fault, never relayed verbatim. Alert. | 503 | Released | `platform_error` |
| 5 | Gateway policy refusal: `policy_budget_exceeded` or `policy_rate_limited` | Release. Alert class "gateway guard tripped". | 503 | Released | `gateway_error` |
| 6 | Gateway policy refusal: `policy_access_denied`, `policy_model_blocked`, `policy_provider_blocked` or `caller_model_not_available` | Release. Alert class "gateway misconfiguration". | 503 | Released | `gateway_error` |
| 7 | Gateway reports a dropped cap parameter or a converted request type (BF-63 [Verified (tag)]) | Gateway fault. Release and the alert `output_cap_not_enforced`. The verification of the cap is withdrawn, which stops every route of the provider model (alert `route_stopped`), until a person verifies the cap again and a new probe passes. It covers only what Bifrost reports; a cap raised to 16 or lowered to a datasheet maximum is not reported (CT-20). | 502 `upstream_error`, or an error event on a stream that has begun | Released | `gateway_error` |
| 8 | Bifrost-side idle timeout on a stream after output began. The error event has `is_bifrost_error` true, no status and no type, and carries inline `billed_usage` (CT-09, CT-26) | Capture that usage. When the gateway marks it as an estimate, flag it `estimated` and charge at most the hold. Without `billed_usage`: release. | An error event on the stream | Captured, or released | `timeout` |
| 8a | Bifrost-side timeout before any output, on a non-streaming request or on a stream: no usage is recorded (BF-46 [Verified (tag)]; CT-09). A stream whose provider sent response headers and then nothing arrives as HTTP 500 without a type. | Release. Any provider cost is absorbed; with no usage and no evidence figure it is visible only in provider-invoice reconciliation (R4). | 504 `upstream_timeout`; for the HTTP 500 case 502 `upstream_error` | Released | `timeout`; for the HTTP 500 case `gateway_error` |
| 9 | Success with zero or absent usage, stream or non-stream ("usage unknown"). A stream that falls silent after its finish reason also ends this way (CT-09). A success with an impossible count is treated alike (Q22, working default, awaiting the owner). | Status `settling`. Look for gateway evidence, then fall back to Core's own estimate (flagged, at most the hold). Alert `usage_unknown` or `usage_invalid`: the model is a candidate for delisting. | The normal response, without usage | Captured from evidence or estimate | `success` |
| 9a | Success whose reported output is above the cap that Core sent (Q19, working default, awaiting the owner) | Nothing is captured without a person. Status `settling` with the rule `manual_review`, a reconciliation item `usage_above_cap` of the highest severity and the alert `output_above_cap`. The routes of the provider model stop as in row 7. The hold ends by its expiry. The worker does the same with such a count in evidence. | The normal response | Expired, unless staff resolve it (no tool for that exists yet) | `success`; `abandoned` after the expiry |
| 10 | Customer disconnects, or takes the answer too slowly (step 8); policy is drain, the only one built | Core keeps reading the gateway response to the end and settles on exact usage | Nothing (the customer has left) | Captured | `client_cancelled` |
| 11 | **Not built.** Customer disconnects; policy is cancel (opt-in models, streams after the first chunk only) | Core writes `termination_cause` (the column on the request row that records, before Core closes an upstream connection, why it does so), closes the upstream connection and, in the same transaction that sets `settling`, shrinks the hold to the charge for an upper bound of the input plus the output relayed so far. The final charge comes from evidence under ADR-15 and never exceeds the shrunken hold. | Nothing (the customer has left) | Captured, at most the shrunken hold | `client_cancelled` |
| 12 | Core's backstop timeout or its stream idle timeout fires | Treated as a gateway fault. `termination_cause` (`core_backstop_timeout` or `core_idle_timeout`) is stored, then the connection is closed; settlement is deferred to evidence. Evidence with provider-reported usage: capture. Evidence that carries only a gateway estimate, or no evidence: release, plus a reconciliation item; the cost is absorbed (ADR-15: after a Core backstop timeout estimate-only evidence is never charged). | 504 `upstream_timeout`, or an error event on a stream that has begun | Captured from provider-reported evidence, else released | `timeout` |
| 12a | Core is stopped and the call outlasts its shutdown grace (section 8.4) | As row 12, with the cause `core_shutdown` | 503 `service_unavailable`, or an error event | As in row 12 | `platform_error` |
| 13 | Core crashes mid-request | The reservation stays `held`. When its lease lapses, the worker takes over. A call that was never dispatched is released at once. Otherwise the worker fetches gateway evidence by `attempt_id`. Evidence with provider-reported usage: capture. Evidence with only a gateway estimate: release, record the absorbed cost and open a reconciliation item (ADR-15). Evidence still in status `processing`: wait. No terminal evidence by `expires_at`: the sweeper expires the hold (`closed_by = sweeper`) and a reconciliation item is opened. | A broken connection | Captured from provider-reported evidence, released, or expired | From the evidence; `platform_error` when the call was never dispatched; `abandoned` when the hold is expired (the request becomes `released`) |
| 14 | Evidence with chargeable usage arrives after the hold expired | Late capture by the worker (`expired → captured`), for 24 h after the expiry: the balance is charged, the reserved amount is not touched (it was already freed), the request moves `released → settled`, and a reconciliation item is opened. ADR-15 applies as in rows 12 and 13: after a Core crash or a Core backstop timeout only provider-reported usage (`gateway_reported`) is captured late; estimate-only evidence is not, and the request stays `released`. | Nothing | Captured late | As stored when the request was parked, else from the evidence |
| 15 | PostgreSQL unavailable at settlement | Retry in process: the last try starts within 10 s of the first. If that fails, the lease lapses and the worker recovers the request from gateway evidence. | The complete answer. A streamed one was delivered already; a non-streamed one is sent after the attempt to settle, whether it succeeded or not | Settled later by the worker | Unchanged |
| 16 | Actual charge is larger than the hold (the estimate fell short) | Capture the actual amount; the balance may go negative. `overage_micros` is recorded; a metric and an alert fire; the organization is blocked from new requests while its available balance is zero or less (step 2). | The normal response | Captured in full | `success` |
| 17 | Content-filter refusal that carries usage | Capture the reported usage; the finish reason is passed through | The normal response with its finish reason | Captured | `content_filtered` |
| 18 | Stream truncated by the provider after output began | No charge in v1; when the gateway reports the usage, the provider cost is recorded as absorbed (`absorbed_cost_usd`) | An error event, no `[DONE]` | Released | `upstream_error` |

Two principles summarise the table. The customer is charged for usage that the provider reported, or that evidence supports, on a request the platform dispatched correctly. The customer is never charged for a platform or gateway fault, and an estimated charge is allowed only where ADR-15 permits it and is always flagged. Each row of the charging policy is for the owner to confirm (OD-03); the policy table itself is in [Billing design](./BILLING_DESIGN.md).

### 8.6 Deferred settlement

Deferred settlement handles every request whose usage is not known when the response ends.

1. The request is set to status `settling` and `settle_after` is set. The serving process also stores what decides the case later: the rule (`estimate_allowed`, `provider_usage_only` or `manual_review`), the outcome, and its own estimate of the output it received. Core stores no content, so nobody could compute that estimate afterwards.
2. The worker claims due rows with `FOR UPDATE SKIP LOCKED`, so several workers never process the same row. The claim is its own short transaction: it advances `settle_after`, increments `settle_attempts` and commits. A batch has 50 rows, and the pause between two tries starts at 5 s and doubles up to 5 min.
3. With no transaction open, the worker calls `FetchEvidence(attempt_id)`; claim and fetch repeat with backoff until the grace period ends. No network call is ever made inside a database transaction. The grace period is longer than the maximum request duration plus Bifrost's log batch interval, because Bifrost writes a log row only after the request completes and writes rows in batches (BF-45 [routes Verified (tag); content Verified (main)]). CT-07 found every row readable within about 5 s of the end of its request, the batch interval; the first lookup is therefore not useful earlier than that. One lookup may take 10 s. After three failures in a row the gateway counts as away: the alert `evidence_unavailable` is raised, and the rest of the round does not wait for it.
4. An evidence row in status `processing` is not evidence. "No row" can mean not finished, dropped or never arrived (BF-67 [routes Verified (tag); field content read on `main`]).
5. When the grace period ends without usable evidence, the worker falls down the hierarchy of ADR-15: Core's own estimate where an estimate may be charged, otherwise release.
6. The close is a separate settle transaction with the step order of Step 9, priced with the versions that the hold pinned. It goes through the same compare-and-set as inline settlement (ADR-17), so a late inline settlement, the worker and the sweeper cannot all succeed.

The three delivery layers, in order, are: **inline settlement** by the request handler (`closed_by = inline`); the **worker**, which performs deferred settlement, recovers holds whose lease has lapsed, and performs late captures (`closed_by = worker`); and the **sweeper**, which only expires holds that are past `expires_at` with no live lease and no terminal evidence (`closed_by = sweeper`). Before it expires a hold, the sweeper looks for evidence one last time; it expires the hold also when the gateway is away, so that a customer's money does not stay blocked. `closed_by = staff` is the exceptional manual resolution of a reconciliation item; no tool for it exists yet. ADR-17 names the tests of the interleavings, and `TestFaults` in `tests/e2e` ends Core, Bifrost and PostgreSQL at the steps of a request in the running system.

**A crash leaves no rule.** When the serving process died before it could park the request, only usage that the provider reported is charged, also where `estimate_allowed` would have applied.

**What the jobs leave for staff.** Settlement opens a reconciliation item with one of the codes `hold_expired`, `late_capture`, `released_after_platform_fault` and `usage_above_cap`.

**The outbox** has the topics `request_settled` and `request_released`. The consumer claims events with `FOR UPDATE SKIP LOCKED`. Delivery is at least once, so its work is idempotent. A failed event is tried again after 1 minute, doubling up to 64 minutes, and a processed event is deleted after a week.

**Reconciliation R1 and R2** also run in the worker: every `RECONCILIATION_INTERVAL` over what is new, and once a day over everything. A run reads one read-only snapshot, writes its findings as reconciliation items and changes no money. R1 (`ledger_integrity`) compares the ledger with wallets, holds and balance checkpoints. R2 (`request_settlement`) compares requests, usage records, holds and postings, finds holds that are overdue and requests that nothing can close, and keeps the dropped-log counter of the gateway. The checks and their codes are in [Billing design](./BILLING_DESIGN.md) and [Database schema](./DATABASE_SCHEMA.md).

### 8.7 Request status

`inference_requests.status` has five values. The diagram is derived from the steps and branches above.

```mermaid
stateDiagram-v2
  [*] --> reserved: Step 6 commits
  reserved --> in_flight: Step 7 dispatch starts
  reserved --> released: Hold released or expired before dispatch
  in_flight --> settled: Inline settlement or worker recovery captures
  in_flight --> released: Inline settlement or worker releases, or sweeper expires the hold
  in_flight --> settling: Usage unknown, result lost or Core's own timeout
  settling --> settled: Evidence or permitted estimate captured
  settling --> released: Nothing chargeable, hold released or expired
  released --> settled: Late capture by the worker after expiry
  settled --> [*]
  released --> [*]
```

| Status | Meaning | Usage record (invariant I4) |
|---|---|---|
| `reserved` | The hold is placed; the upstream call has not started | None |
| `in_flight` | The upstream call is running | None |
| `settling` | The response has ended but usage is not yet known; the worker owns the request | None yet |
| `settled` | The request is closed with a usage record | Exactly one |
| `released` | The request is closed without a charge | None, or one with a zero charge |

The reservation has its own, separate status (`held`, `captured`, `released`, `expired`) with the transitions of ADR-17. Whenever a reservation is closed, the request status changes in the same transaction.

Three rules of the diagram are fixed. `reserved → released` is allowed: the hold was released, or expired, before the dispatch happened. When the sweeper expires a hold, the request becomes `released` with outcome `abandoned`. A late capture (reservation `expired → captured`, performed by the worker) moves the request `released → settled`; this is the only way out of `released`, and a request whose reservation is `released` stays released. Core changes the request status only in the transaction that changes the hold, or from `reserved` to `in_flight`; a trigger guards the transitions of the hold, and the interleaving tests of ADR-17 exercise all of these.

---

## 9. Data architecture overview

The data model is specified in [Database schema](./DATABASE_SCHEMA.md). This section gives only the architectural frame.

### 9.1 PostgreSQL

| Aspect | Design |
|---|---|
| Topology | One PostgreSQL server, version 16 or newer, hosting two databases (ADR-19) |
| Database `bdrouter` | Owned and migrated by Core (`bdrouter migrate`, forward-only SQL migrations). Holds identity, staff, API keys, catalog, pricing, wallets, reservations, the ledger, requests, usage and operational tables. The tables for payments come with their phase. |
| Database `bifrost` | Owned and migrated by Bifrost itself: its configuration store and log store. Core never connects to it. |
| Clock | The database clock (`now()`) decides every expiry and every effective date |
| Money | 64-bit integer micro-units with a currency code; prices as exact decimals (ADR-10) |
| Immutability | Ledger and audit tables are append-only: the runtime roles have no `UPDATE` or `DELETE` on them, and triggers block both as well. The database chains the audit rows by hash as they are inserted. A worker job computes the chain again, compares it with the heads that it exported before, and exports the new head outside the database, every 5 minutes by default. Today the outside is a file: whoever runs Core can rewrite it, and where a real copy goes is open (OD-11). Rows that were not exported yet have no witness. |
| Partitioning | `inference_requests` and `usage_records` are range-partitioned by month on their UUID version 7 key. The migrations created the partitions up to December 2027; a `DEFAULT` partition exists as a safety net. A worker job that creates partitions ahead of time, and an alert when a row lands in the default one, are not built yet. Reservations, ledger and audit tables are not partitioned in v1. |
| Backups | Required and encrypted; the mechanism depends on the hosting target (OD-11) |

| Role | Used by | Privileges |
|---|---|---|
| `bdrouter_owner` | `bdrouter migrate`, and the seed in development | Owns all objects in database `bdrouter`; runs migrations |
| `bdrouter_app` | `edge`, `api`, and the command `staff rotate-totp-keys` for the secrets of customers | Reads and writes the data of customers, requests and wallets; posts only `usage_capture` to the ledger and credits no wallet; reads limits, catalog and prices; no right on the staff tables; no schema changes; no `UPDATE` or `DELETE` on `ledger_transactions`, `ledger_entries`, `audit_logs`, `security_events`; on `wallet_reservations` and `inference_requests` it may update only the columns that change, and delete nothing |
| `bdrouter_worker` | `worker` | The rights of `bdrouter_app`, which it inherits, and those that only the background jobs need: the runs and findings of reconciliation, the exported heads, reading the audit log and the usage records, deleting what has expired, the results of route probes and of the watch over the gateway. It cannot switch to another role |
| `bdrouter_staff` | `admin`, and the command `staff` | Reads and writes the staff tables, approval requests, limits, the catalog, prices, exchange rates and settings; changes the status of users and organizations; reads wallets, ledger, requests and the audit log; sees no secret of a customer and moves no money; no schema changes |
| `bdrouter_ro` | Reporting and support | Read-only |
| `bifrost` | The Bifrost container | Owns database `bifrost` only |

There are no grants across the two databases. The exact rights are in [Database schema](./DATABASE_SCHEMA.md), sections 2.2 and 4. `edge` and `api` share `bdrouter_app`; ADR-19 describes the gap that remains. Each role has a limit of connections (working defaults): `bdrouter_owner` 5, `bdrouter_app` 40, `bdrouter_worker` 20, `bdrouter_staff` 20, `bdrouter_ro` 5, `bifrost` 105, together below the 200 that Compose sets for the server.

### 9.2 Valkey

Valkey is a performance component, not a store of record (ADR-18). Core uses it since Phase 3, through one client library (`github.com/valkey-io/valkey-go`) that only the package `platform/valkey` imports. Every change of more than one step is a script, so that it is atomic.

| Used for | Not used for |
|---|---|
| Rate-limit counters (requests and tokens per minute) | Balances, holds or any amount |
| Concurrency leases with an expiry refreshed by the owning request | Identity decisions without verification: cached authentication entries are sealed with a message authentication code and live at most 30 seconds |
| The sealed authentication cache | Anything that must survive a restart |
| The throttles of logins, second factors, registrations and email requests | Email addresses and client addresses: the throttle keys hold keyed hashes |
| Later: wake-up hints for the worker (ids only). The worker polls and does not use Valkey yet | Bifrost's semantic cache: plain Valkey without a search module does not work for it (BF-59 [Verified (main; identifier present at tag)]) |

**Users.** Each process connects with its own access-control user, which has single commands on its own keys. The default user is off. The rules are in `deploy/compose/valkey/users.acl`.

| User | Keys | Rights beyond the commands of its scripts |
|---|---|---|
| `core-edge` | `bdr:rpm:*`, `bdr:tpm:*`, `bdr:lease:*`, `bdr:auth:*` | Reads and writes the authentication cache |
| `core-api` | `bdr:throttle:customer:*`, `bdr:auth:*` | May remove entries of the authentication cache, and neither read nor write them |
| `core-admin` | `bdr:throttle:staff:*` | None |
| `core-serve` | All of these | The three together, for `bdrouter serve` in development |
| `monitor` | None | `PING` and `INFO`, for the health check of the container |

`TestTheValkeyUsersHaveTheLeastRights` and `TestEachProcessWorksWithItsValkeyUser` in `cmd/bdrouter` test the rules, and `make dev-check` tests them on the running server.

**When Valkey is away** or gives no usable answer within 100 ms, a caller goes on without it, raises an alert, and leaves it alone for 1 s:

| What | Without Valkey |
|---|---|
| Authentication | Reads PostgreSQL for each request, so every change to a key, an organization or a wallet counts at once |
| Limits of requests, tokens and concurrency | Counted in each process, with half of each limit and at least 1. The gauge `bdrouter_ratelimit_degraded` is 1 |
| Throttles of logins | Counted in each process, with half of the free attempts |
| Removal of a changed key from the cache | Fails with the alert `not_invalidated`. The old entry ends with its age of 30 s, also when Valkey returns with it |
| Money | No change: the statement of step 6 decides |

Several processes without Valkey allow together more than one does. At the moment when Valkey goes away or comes back, one process can run up to 1.5 times the concurrency limit until the older requests end, because the slots of the process and those in Valkey do not know each other.

The eviction policy is `volatile-lru` and every key has a time to live. When memory runs short, counters and slots can be evicted, and the limits are weaker for a while. The development server has a limit of 128 MB.

---

## 10. Frontend architecture

| Aspect | Design |
|---|---|
| Applications | `apps/web`: the customer console and the public marketplace catalog. `apps/admin`: the staff console. Both are Vue 3 + TypeScript applications built with Vite, in one pnpm workspace. |
| Customer console (`apps/web`, signed in) | Sign-up and sign-in, API keys, wallet and transactions, manual top-up claims, usage, request history, account and notification settings; calls `/api/v1` with the session cookie. **Not built:** the application is a placeholder page. The API for accounts, organizations and keys exists. |
| Marketplace (`apps/web`, public) | Model list, model detail with capabilities and list prices, provider list; needs no session; reads only the cacheable `/catalog/*` endpoints. **The endpoints exist since Phase 4, the pages do not.** |
| Staff console (`apps/admin`) | One area per Admin API group (staff, catalog and routes, prices and exchange rates, organizations and users, wallets, approvals, payments and top-up review, requests, reconciliation, audit log, settings and drain, gateway health); what a role sees follows the permission matrix, which is enforced by the API and not by the screens. **Built in Phase 3:** login with the setup of the second factor, own account, staff, organizations with their limits, users, wallets, requests, approvals and the audit log. **Built in Phase 4:** providers, provider models, models, routes, list prices, provider prices, exchange rates, the daily review, the health of the gateway, and settings with drain mode. The other areas come with their APIs. |
| Deployment | Each is a static build served by its own container (`web`, `admin`). The `admin` application is deployed separately and is not publicly routed by default. No image serves the static build yet, and nothing sets its content security policy and other security headers: that comes with the web server (OD-11). |
| API access | Both call Core only: `apps/web` calls the management API (`/api/v1`), `apps/admin` calls the admin API (`/admin/v1`). Neither talks to Bifrost, PostgreSQL or Valkey. |
| Generated client | `packages/api-client` is a TypeScript client generated from Core's OpenAPI 3.1 documents (`management.yaml`, `admin.yaml`), so the frontends cannot drift from the API contract. The staff console uses it; `make api-client-check` fails when it differs from the documents. A shared user-interface package is added only when both applications need the same components. |
| Session model | Server-side sessions. The browser holds an opaque session cookie (`HttpOnly`, `Secure`, `SameSite`); the token is stored hashed on the server. State-changing requests carry a CSRF token header, which the console keeps in memory and gets again from `GET /me` after a reload. No credential is kept in browser storage. |
| Staff sessions | A separate cookie name, a separate listener, short sessions and mandatory TOTP (ADR-31) |
| Origins | Configuration, not code (ADR-30). Recommended default: console and management API on one origin, routed by path, so no cross-origin resource sharing is needed; admin application and admin API together on a separate listener. Placeholders: `{CONSOLE_BASE_URL}`, `{MANAGEMENT_API_BASE_URL}`, `{ADMIN_BASE_URL}`, `{INFERENCE_BASE_URL}`. In development the staff console follows it: the Vite server on port 5174 passes `/admin/v1` on to `ADMIN_API_PROXY_TARGET` (by default port 8082 of the same machine, in Compose the service `core`), and the page always calls its own origin. `make dev-check` logs in this way. The customer console is still a placeholder that calls no API; see [section 16.2](#162-technical-questions-still-open). |
| Public catalog | The catalog pages read unauthenticated, cacheable endpoints of the management API (`/catalog/models`, `/catalog/providers`) |
| Secrets in the user interface | An API key is displayed once, at creation, and can never be retrieved again |
| Scope of "marketplace" | v1 assumes a public catalog of models with prices, operated by BDRouter only. Anything beyond that is owner decision OD-09. |

---

## 11. Monorepo structure

### 11.1 Proposed layout

Phase 0 created only `docs/`. The Phase 1 foundation (commit `de56e7e`) created the rest of this tree, except `LICENSE`, `tests/contract/`, `tests/e2e/` and `tests/load/`, which did not exist at that commit. The contract suite, the end-to-end test and `tests/adapter/`, which compares the adapter with the pinned image, exist since commit `044a693`; `LICENSE` and `tests/load/` do not. Phase 2 added the packages `settlement`, `reconciliation` and `platform/settings`, the migrations `0008` to `0011` and tests; it added no new part to the tree. Phase 3 added the packages listed below, the migrations `0012` to `0016`, the staff console and `deploy/compose/valkey/`. The step after it added the migration `0017`. Phase 4 added the packages `control`, `gatewaywatch` and `pricebook`, the migrations `0018` and `0019`, and two contract tests; it added no new part to the tree.

```text
bdrouter/
├── CLAUDE.md                 project instructions
├── README.md  CONTRIBUTING.md  SECURITY.md
├── LICENSE                   owner to choose (OD-10)
├── .gitignore  .gitattributes  .editorconfig  .dockerignore  .env.example  Makefile
├── .golangci.yml  .gitleaks.toml
├── package.json  pnpm-workspace.yaml  pnpm-lock.yaml  eslint.config.js  tsconfig.base.json
├── docs/                     PRD, ARCHITECTURE, DATABASE_SCHEMA, API_SPECIFICATION,
│                             BILLING_DESIGN, SECURITY, DEVELOPMENT_ROADMAP, and a report
│                             for each phase
├── apps/
│   ├── core/                 Go module
│   │   ├── cmd/bdrouter/     main: edge | api | admin | worker | migrate | staff | serve
│   │   │                     | healthcheck
│   │   ├── cmd/devseed/      development seed, deliberately not part of bdrouter
│   │   ├── internal/         the packages of section 6.2, archcheck and devseed
│   │   ├── migrations/       forward-only SQL migrations for database bdrouter
│   │   └── api/openapi/      OpenAPI 3.1: inference.yaml, management.yaml, admin.yaml
│   ├── web/                  Vue 3 + TypeScript + Vite: customer console and public catalog
│   └── admin/                Vue 3 + TypeScript + Vite: staff console (separately deployed)
├── packages/
│   └── api-client/           TypeScript client generated from the OpenAPI documents
├── deploy/
│   ├── docker/               Dockerfiles (core, web, admin)
│   ├── compose/              docker-compose.dev.yml, devseed.Dockerfile, postgres/ (init.sql,
│   │                         pg_hba.conf), valkey/ (users.acl, start.sh)
│   └── bifrost/              VERSION (tag and digest), config.json template (environment
│                             references only), pinned copies of the pricing and
│                             model-parameters datasheets
├── tests/                    a second Go module
│   ├── bifrostlint/          configuration lint: rules, fixtures and tests
│   ├── cmd/bifrost-lint/     its command
│   ├── contract/             Bifrost contract tests (pinned image + mock upstream)
│   ├── adapter/              Core's adapter against the pinned image
│   ├── mock-upstream/        scriptable OpenAI-compatible mock provider
│   ├── e2e/                  end-to-end tests
│   └── load/                 load tests
├── scripts/                  checks called by the Makefile, Git hooks
└── .github/                  CODEOWNERS, workflows/ (ci.yml, secret-scan.yml)
```

Notes on the layout:

- **Packages.** `apps/core/internal/` holds `platform` (`clientip`, `config`, `crypto`, `database`, `health`, `httpserver`, `ids`, `logging`, `migrate`, `problem`, `settings`, `valkey`, `webapi`), `aigateway` with its adapter, `admin`, `apikeys`, `approvals`, `audit`, `backoffice`, `billing`, `catalog`, `control`, `gatewaywatch`, `idempotency`, `identity`, `inference`, `management`, `notify`, `pricebook`, `pricing`, `ratelimit`, `reconciliation`, `retention`, `securityevents`, `settlement`, `staff`, `wallet`, and the helpers `archcheck` and `devseed`. The other packages of section 6.2 are created by the work package or phase that needs them.
- **Go toolchain.** Go 1.27.5 is pinned in the `go.mod` of `apps/core` and of `tests`. Core does not import Bifrost, so Bifrost's own toolchain requirement does not apply to Core.
- **Frontend workspace.** A pnpm workspace covers `apps/web`, `apps/admin` and `packages/api-client`.
- **No dependency is installed in Phase 0.**
- **Dependencies added in Phase 3.** In Core `github.com/valkey-io/valkey-go`, the client of the Valkey project, and `golang.org/x/crypto`, for Argon2id, which the standard library lacks. In the staff console `happy-dom`, for its tests only.
- **`deploy/bifrost/VERSION`** records the pinned tag, the image repository and the image digest (`sha256:1d0a243b…`; in full under BF-04). The Compose file repeats the reference, and a unit test in `tests/bifrostlint/` fails when the two differ.
- **Frontend images.** `web.Dockerfile` and `admin.Dockerfile` build the Vite development servers of section 12.1. An image that serves the static build of section 10 does not exist yet; its web server is chosen with the hosting target (OD-11).
- **`.env.example`** holds only placeholder values that are visibly for development (prefixed `dev-only-`; the gateway profile key is `sk-bf-dev-only-…`, because Bifrost replaces a value without the `sk-bf-` prefix). No real secret is ever committed; the repository is public.

### 11.2 Missing foundational files

These files did not exist at Phase 0. They were identified here and created by the Phase 1 foundation, except the `LICENSE` file, which is still missing and follows the owner's decision.

| File or item | Why it is needed |
|---|---|
| `LICENSE` | The repository is public and grants no rights without one. The choice is owner decision OD-10; the file is added as soon as the owner decides, and Phase 1 does not wait for it. |
| `.gitignore` | Keeps build output, local environment files and editor files out of a public repository |
| `.editorconfig` | Consistent formatting across editors |
| `.env.example` | Documents required settings with placeholder values only |
| `Makefile` | One entry point for build, test, lint and local run |
| Continuous integration workflows | Lint, test and secret scanning on every change |
| `CODEOWNERS` | Review ownership, used with branch protection |
| `SECURITY.md` at the repository root | A vulnerability-reporting policy for a public repository. This is a different file from [docs/SECURITY.md](./SECURITY.md), which is the security design. |
| `CONTRIBUTING` | Contribution rules |
| A real `README.md` | The one at Phase 0 was a single heading |
| `go.mod` | The Go module for `apps/core` |
| `package.json` and `pnpm-workspace.yaml` | The frontend workspace |
| Dockerfiles | Images for `core`, `web` and `admin` |
| Compose file | The development environment of section 12.1 |

---

## 12. Runtime topology and Docker

### 12.1 Development environment (Docker Compose)

The development environment runs everything on one machine and needs nothing from outside: no provider account, no domain, no server, no payment gateway. A scriptable mock provider stands in for real AI providers.

| Service | Image or build | Starts after | Health check | Volumes | Networks | Published (development only) |
|---|---|---|---|---|---|---|
| `postgres` | PostgreSQL 16 or newer, pinned | — | `pg_isready` | `pgdata` | `db-net`, `gw-db-net` | None; `docker compose exec` reaches it |
| `postgres-init` | One-shot script that creates the databases `bdrouter` and `bifrost` and the six roles. It runs at every start, so a new role or password reaches an existing volume | `postgres` | Exits 0 | — | `db-net` | — |
| `valkey` | Valkey, pinned; `start.sh` makes the users of `users.acl` | — | `PING` as the user `monitor` | `valkey-data` | `cache-net` | — |
| `migrate` | Core image running `bdrouter migrate` | `postgres-init` | Exits 0 | — | `db-net` | — |
| `mock-upstream` | Built from `tests/mock-upstream` | — | HTTP | — | `gw-net` | — |
| `bifrost` | `maximhq/bifrost` v2.9.2, by digest | `postgres-init` | `/health` | `/app/data`; `config.json` and the datasheets mounted read-only | `gw-net`, `gw-db-net` | **None** |
| `mailpit` | Mailpit, pinned. Core sends every email to its port 1025 | — | HTTP | — | `app-net` | Its web interface port |
| `core` | Core image running `bdrouter serve` | `migrate`, `bifrost`, `valkey` | `/readyz`, through `bdrouter healthcheck` | `audit-heads`, for the exported heads of the audit chain | `app-net`, `gw-net`, `db-net`, `cache-net` | Inference, management API and admin ports |
| `core-edge`, `core-api`, `core-admin`, `core-worker` | The same image, one process each; only with the Compose profile `split` | — | As `core` | `core-worker`: `audit-heads` | [Section 12.2](#122-networks) | **None** |
| `staff` | One-shot, only through `make staff`: one command of `bdrouter staff`. It has no `DATABASE_URL` and no TOTP keys, which `rotate-totp-keys` needs in addition | `migrate` | — | — | `db-net` | — |
| `web` and `admin` | Vite development servers | `core` started, not necessarily ready | HTTP | Source mounts, read-only | `app-net` | Development ports |
| `seed` | One-shot, only through `make seed`, which creates a development organization and prints its API key, or `make credit`, which gives fake credit to an organization that signed up. It connects as `bdrouter_owner` | `migrate` | — | — | `db-net` | — |

The file is `deploy/compose/docker-compose.dev.yml`. Every published port is bound to `127.0.0.1`. `make dev-check` starts a throwaway copy of the environment and tests the statements of this section and the next one about networks, ports and database roles. It also checks that a negative token count leaves the gateway running and that Docker starts it again after a crash, that each process of Core starts apart with its own secrets and refuses those of the others, which container holds which secret, and that a new audit row has its head exported.

`bifrost` has `restart: on-failure`, because it is the only way to every model, and a stop grace period of 5 min 40 s; `core` has one of 7 min 45 s. The reasons are in sections 7.3 and 8.4, and a unit test in `tests/bifrostlint/` compares the periods with the constants in the code.

Start order follows from the "starts after" column: PostgreSQL, then the initialisation script, then migrations and Bifrost, then Core, then the frontends.

The services that run Core's code (`migrate`, `core`, those of the profile `split`, `staff`, `seed`) have `BDROUTER_ENVIRONMENT=development`. Without it they refuse the placeholder secrets of `.env.example` ([section 6.1](#61-one-binary-several-processes)). No other file sets it.

In development one `core` service runs every listener and all background jobs through `bdrouter serve`. The separate containers `core-edge`, `core-api`, `core-admin` and `core-worker` are the names used when the processes are run apart, from staging onwards. The development file has them too, in the profile `split`, so that `make dev-check` can test the separation; `make dev-up` does not start them.

### 12.2 Networks

| Network | Members | Purpose |
|---|---|---|
| `app-net` | `core`; `core-edge`, `core-api` and `core-admin` when the processes run apart; `web`, `admin`, `mailpit` | Frontends and development tools reach Core, and Core reaches the mail catcher |
| `gw-net` | `core` in development; `core-edge` and `core-worker` when the processes run apart; `bifrost`, `mock-upstream` | The only network on which Core reaches Bifrost |
| `db-net` | Every process of Core, `postgres`, `postgres-init`, `migrate`, `staff`, `seed` (development only) | Database access of Core |
| `gw-db-net` | `bifrost`, `postgres` | Database access of Bifrost. It is separate because Bifrost listens on all interfaces: on `db-net` every member could open its port. |
| `cache-net` | `core`; `core-edge`, `core-api` and `core-admin` when the processes run apart; `valkey` | Valkey access. `core-worker` is not a member, because it does not use Valkey |

Network intent for every environment:

- Bifrost is reachable only on `gw-net`, and only from `core-edge` and `core-worker` (`core-api` and `core-admin` have no route to it); in development the single `core` service takes their place. Nothing publishes Bifrost's port. Bifrost reaches PostgreSQL on `gw-db-net`, which no process of Core joins.
- `web` and `admin` never reach `db-net`, `gw-db-net`, `cache-net` or `gw-net`.
- In production, Bifrost's egress is restricted to provider hosts and, if one is used, the datasheet mirror.

**How development isolates the networks.** `gw-net`, `db-net`, `gw-db-net` and `cache-net` are Docker networks with `internal: true`, so their members have no route to the internet, and with the bridge option `com.docker.network.bridge.gateway_mode_ipv4: isolated`, so the host has no address on them. The second setting is needed because a Linux host otherwise reaches a container by its IP address even when no port is published, and Bifrost would then be reachable from the host. It requires Docker Engine 28 or newer. Only `app-net` has a route to the host and the internet. Core is attached to it, so Core's own egress is not restricted in development.

A service that is only on `db-net` has no route to Bifrost. `make dev-check` tests this, and starts the processes apart to test their networks: `core-api` and `core-admin` reach PostgreSQL and not Bifrost, and `core-worker` does not reach Valkey. This is tested in the development file only; no file for a deployment exists.

### 12.3 Process separation and credentials

When the processes are separated, each receives only the secrets it needs. The complete secrets inventory is in [Security](./SECURITY.md). The placement of the two Bifrost credentials is an architectural matter:

| Process | Needs the gateway network | Bifrost admin credential | Profile virtual key |
|---|---|---|---|
| `core-edge` | Yes | No: it does not start with it | Yes: inference requests and the canary behind its readiness check |
| `core-worker` | Yes | **Yes, and it is the only holder** | Yes: for probes (including those requested through the Admin API, which are queued for it), its canary and drift checks |
| `core-api` | No | No | No |
| `core-admin` | No | No | No: it queues probe requests for the worker |

`core-api` and `core-admin` hold no gateway credential and have no route to the gateway network; the admin credential lives only in `core-worker`. The other secrets are split in the same way ([section 6.1](#61-one-binary-several-processes)). So are the database roles, with one exception: `core-edge` and `core-api` share `bdrouter_app` (ADR-19, remaining gap). `core-worker` has `bdrouter_worker` since Phase 4, with the settings `BDROUTER_WORKER_PASSWORD` and `WORKER_DATABASE_URL`; an `.env` from before needs both lines from `.env.example`, and Compose names the one that is missing. In development `bdrouter serve` holds both gateway credentials and the three database credentials in one process with the public API. Separating them is the reason to run the processes apart wherever customers can reach Core, and `serve` refuses to start outside development.

### 12.4 Production topology

**The production topology is not designed, because the hosting target is not decided (OD-11).** No server, region, orchestrator, load balancer, registry or domain is assumed. The first staging deployment, planned as a single host running Compose, depends on that decision.

Whatever target is chosen must preserve these invariants:

| Invariant | Reason |
|---|---|
| Bifrost's port is never published and only `core-edge` and `core-worker` can reach it | BF-50 [Verified (main; identifier present at tag)]: one listener, no TLS, dashboard always on |
| The link between Core and Bifrost stays inside a private network segment | Bifrost serves plain HTTP (BF-50 [Verified (main; identifier present at tag)]), and the link carries the profile virtual key and, later, customer provider keys. How this is achieved is decided with the hosting target. |
| TLS terminates at a reverse proxy in front of `core-edge` and `core-api` | No product is chosen for the proxy |
| The admin listener is not routed by the public proxy by default | ADR-30, ADR-31 |
| `TRUSTED_PROXIES` names the networks of the proxy, and the proxy writes `X-Forwarded-For` | Otherwise all callers share the address of the proxy and its limits |
| `bdrouter migrate` has finished before a process of the same release starts | Readiness does not check the version of the schema |
| The exported heads of the audit chain are kept where the operators of the database cannot change them | ADR-31; the place is open (OD-11) |
| Bifrost's egress is limited to provider hosts and, if one is used, the datasheet mirror | Section 7.3 |
| The Bifrost image comes from a registry BDRouter controls, by digest | ADR-26 |
| PostgreSQL holds two databases with separate roles and encrypted backups | ADR-19 |
| A public HTTPS origin exists before any payment gateway webhook is enabled | Later phase; nothing exists today |

---

## 13. Observability

### 13.1 Principles

- **Ids and counts only.** Logs, metrics and traces carry identifiers, token counts, amounts, durations and status codes. They never carry prompt or response content, API keys, authorization headers, provider keys or payment credentials (ADR-25).
- **One id to follow a request.** The `request_id` is returned to the customer as `x-request-id` and is on every log line and trace span of that request. The `attempt_id` links Core's records to Bifrost's evidence row.
- **Core is the place to look.** Core's own telemetry is authoritative for what customers experienced and what they were charged. Bifrost's telemetry is supplementary.
- **Personal data.** IP addresses and email addresses are personal data and are kept out of general-purpose logs where an id will do.

### 13.2 Core metrics

Every Core process exposes `GET /metrics` on an internal address, with these metrics and those of the Go runtime and the process. No label names a customer.

| Metric | Labels | Processes |
|---|---|---|
| `bdrouter_http_requests_total` | `surface`, `route`, `method`, `status` | `edge`, `api`, `admin`, `serve`. The internal endpoints are not counted |
| `bdrouter_http_request_duration_seconds` | `surface`, `route` | The same |
| `bdrouter_http_requests_in_flight` | `surface` | The same |
| `bdrouter_inference_alerts_total` | `event` | `edge`, `serve` |
| `bdrouter_settlement_alerts_total` | `event` | `worker`, `serve` |
| `bdrouter_settlement_closes_total` | `closer`, `result`. Closes of the background jobs only | The same |
| `bdrouter_settlement_queue_depth`, `bdrouter_settlement_oldest_seconds` | `queue`: `parked`, `orphaned`, `expired`, `overdue` | The same |
| `bdrouter_reconciliation_alerts_total` | `event` | The same |
| `bdrouter_reconciliation_open_items` | `severity` | The same |
| `bdrouter_outbox_pending`, `bdrouter_outbox_oldest_seconds` | — | The same |
| `bdrouter_apikeys_cache_total` | `result`: `hit`, `miss`, `rejected`, `unavailable` | `edge`, `serve` |
| `bdrouter_apikeys_alerts_total` | `event` | The same |
| `bdrouter_apikeys_invalidation_alerts_total` | `event` | `api`, `serve` |
| `bdrouter_ratelimit_refused_total` | `limit`: `address`, `requests`, `tokens`, `concurrency` | `edge`, `serve` |
| `bdrouter_ratelimit_degraded` | None. The value is 1 while the limits are kept in the process | The same |
| `bdrouter_ratelimit_alerts_total` | `event` | The same |
| `bdrouter_throttle_alerts_total` | `surface` (`customer`, `staff`), `event` | `api`, `admin`, `serve` |
| `bdrouter_security_events_total` | `kind`, `actor_type`. Events stored inside the transaction of a change are not counted | `edge`, `api`, `admin`, `serve` |
| `bdrouter_security_alerts_total` | `event` | The same |
| `bdrouter_staff_alerts_total` | `event` | `admin`, `serve` |
| `bdrouter_notify_alerts_total` | `event` | `api`, `serve` |
| `bdrouter_audit_alerts_total` | `event` | `worker`, `serve` |
| `bdrouter_gateway_alerts_total` | `event` | The same |
| `bdrouter_provider_spend_usd` | `provider`, `part`: `recorded`, `unsettled`, `platform`. US dollars of the last hour | The same |
| `bdrouter_pricing_alerts_total` | `event`: `below_cost`, `plan_withdrawn` | `admin`, `serve` |
| `bdrouter_settings_alerts_total` | `event`: `money_guard_changed`, `drain_on`, `drain_off` | The same |
| `bdrouter_retention_rows_total`, `bdrouter_retention_alerts_total` | `step`; `event` | `worker`, `serve` |

The families below are the proposal for v1. What the table above does not contain is not built.

| Area | What is measured |
|---|---|
| Traffic | Requests by endpoint, model, HTTP status and outcome; requests in flight; request duration and time to first byte |
| Admission | Rejections by error code (also flushed to `request_rejections_hourly`); rate-limit and concurrency refusals; refusals for insufficient balance; whether the in-process fallback limiter is active |
| Reservations | Holds placed; hold amounts; holds currently held; holds past expiry |
| Settlement | Closes by `closed_by` value (inline, worker, sweeper, staff); settlement latency; depth and age of the deferred-settlement queue; estimated charges; **overage** count and amount (charge larger than hold); late captures |
| Gateway | Attempts by fault domain; upstream retries; canary status per profile; probe and drift-check results; evidence fetch latency and misses; the dropped-log counter |
| Money health | Per-provider spend rate computed from total provider cost in `usage_records` (`provider_cost_usd` plus `absorbed_cost_usd`; the two columns are disjoint) plus the cost of platform-initiated calls (probe, canary, drift check), priced from their evidence rows marked `x-bf-lh-purpose`; age of the current exchange rate; organizations with a negative balance |
| Data | Database pool usage; outbox lag; rows landing in a `DEFAULT` partition; open reconciliation items by severity |
| Operations | Drain mode on or off; Valkey availability |

### 13.3 Structured logs

Core writes structured logs, one event per line. Today a request log line carries `request_id`, surface, route, method, HTTP status, duration and size of the answer. The rest is design: a request log line carries `request_id`, `attempt_id`, organization id, API key id, model slug, served provider and model, HTTP status, outcome, fault domain, token counts, charge, durations and the usage source. Security-relevant events (failed logins, permission denials, bursts of failed key authentication) are also written to the `security_events` table, and every staff write is recorded in the hash-chained `audit_logs` table; both are specified in [Database schema](./DATABASE_SCHEMA.md) and [Security](./SECURITY.md).

Error text that comes from a provider or from the gateway is never written to a customer response and is not logged verbatim, because it can quote prompt content or account identifiers.

### 13.4 Traces

Core creates a trace for each request and generates the `traceparent` header it sends to Bifrost. A `traceparent` supplied by a customer is not forwarded upstream (ADR-13). Spans cover the lifecycle steps of section 8: authentication, rate limiting, pricing, reservation, the gateway call and settlement. Span attributes follow the same ids-and-counts rule. Only the header is built. The trace id in it is the `request_id`, so that a gateway trace can be matched to a request. No tracing library and no trace backend is chosen, and no hosted observability service is assumed.

### 13.5 Health endpoints

| Endpoint | Meaning |
|---|---|
| `GET /healthz` | The process is alive |
| `GET /readyz` | The process can do its job. For the inference path this includes PostgreSQL, gateway liveness and a passing authenticated canary for every gateway profile, because Bifrost can boot healthy while a misdeclared virtual key makes every request fail (BF-30 [Verified (tag)]). The canary is repeated by the polls themselves (section 7.2). Core is also not ready while Bifrost reports a store as away, although chat still works then (BF-75). This is the check of `edge` and `serve`; `worker` checks PostgreSQL only, because its work can wait for the gateway, and so do `api` and `admin`, which have no way to it. Valkey is part of no check. A process that is stopping answers 503. |
| `GET /metrics` | Metrics in a scrape format |

None of these is routed publicly. The Admin API additionally has a view of the gateway's health (`GET /admin/v1/gateway/health`): liveness, canaries, drift-check results and the dropped-log counter, as the worker stored them.

### 13.6 What Bifrost OSS offers

| Capability | Status | Label | Use by BDRouter |
|---|---|---|---|
| Logging plugin with a log store (SQLite, PostgreSQL or ClickHouse) | Open source | BF-11 [Verified (main; identifier present at tag)]; BF-54 [store shape Verified (tag); remainder Verified (main)] | **Used**: enabled, PostgreSQL, content logging off. It is the source of evidence rows. |
| Logs API (`GET /api/logs`, `GET /api/logs/{id}`, `GET /api/logs/dropped`) | Open source | BF-45, BF-67 [routes Verified (tag); content Verified (main)] | **Used** by the worker, read-only |
| Prometheus telemetry, served at `/metrics` on the same single listener | Open source | BF-11, BF-50 [Verified (main; identifier present at tag)] | **Switched off** (section 7.3), because the plugin behind it can end the whole gateway process (BF-77). `/metrics` then answers 404, with the admin session too (CT-02). Nothing in the design depends on it. |
| OpenTelemetry plugin | Open source | BF-11 [Verified (main; identifier present at tag)] | Not part of the v1 profile. Enabling an exporter is a later, reviewed change that must first confirm it exports no content. |
| Request id echo (`x-bifrost-request-id`) and log metadata from `x-bf-lh-*` headers | Open source | BF-44 [Verified (tag)]; BF-55 [Verified (main; identifier present at tag)] | **Used** for correlation and, through `x-bf-lh-purpose`, to mark platform-initiated calls |
| Alerting | Not in the open-source gateway | BF-10 [Enterprise-only] | Not available. Alerts are raised from Core's metrics. |
| Connectors for Datadog, BigQuery, Kafka, Pub/Sub and Splunk | Not in the open-source gateway | BF-10 [Enterprise-only] | Not available |
| Audit logs | Not in the open-source gateway | BF-10 [Enterprise-only] | Not available. Core keeps its own audit log. |

Bifrost's logs are written asynchronously in batches and can be dropped (BF-45 [routes Verified (tag); content Verified (main)]). They are evidence for reconciliation, never a ledger.

### 13.7 Conditions that raise an alert

Today an alert is one structured error line, such as `inference alert` or `audit alert`, with the name of the event, ids, counts and amounts, and an increment of the counter with the label `event`. Nothing evaluates or delivers it yet. The third column names the event; "Not built" means that no code raises it.

| Condition | Source | Event today |
|---|---|---|
| Gateway guard tripped (`policy_budget_exceeded`, `policy_rate_limited`) | Section 8.5, row 5 | `gateway_guard_tripped` |
| Gateway misconfiguration (`policy_access_denied`, `policy_model_blocked`, `policy_provider_blocked`) | Section 8.5, row 6 | `gateway_misconfigured` |
| A dropped cap parameter or converted request type was reported | Section 8.5, row 7 | `output_cap_not_enforced` and `route_stopped`; `route_not_disabled` when the routes could not be stopped |
| A canary, probe or drift check fails | Sections 7.2 to 7.4 | `gateway_not_alive`, `canary_failed`, `route_failed` for an active route, `gateway_configuration_changed`; `check_failed` when a round could not do its work. At once and then hourly while it lasts. A probe that staff asked for raises no `route_failed`: its result is on the route. A passed one ends that condition, if its result counts |
| The platform's own provider key or quota is rejected | Section 8.5, row 4 | `provider_refused_platform_credential` |
| A model returns success with zero usage | Section 8.5, row 9 | `usage_unknown`; `usage_invalid` for an impossible count |
| An overage occurs (charge larger than hold) | Section 8.5, row 16 | `overage`, inline and from the worker |
| The dropped-log counter rises | `EvidenceHealth()`; the R2 run is marked `evidence_incomplete` | `evidence_incomplete` |
| The Bifrost process ended or was restarted outside a planned restart | The platform's restart count, or a dropped-log counter that decreased; log rows of the last seconds are missing without being counted (BF-76, BF-77) | `evidence_incomplete` when the counter decreased; a restart between two equal values is not seen |
| The outcome of a dispatched request is unknown | Section 8.5, row 2a | `outcome_unknown` |
| The per-provider spend rate exceeds its threshold | Section 7.3 | `provider_spend_rate`. It stops nothing. `spend_evidence_unavailable` when the cost of Core's own calls cannot be read, `platform_call_unpriced` when one has no price |
| The exchange rate approaches its maximum age | `system_settings.fx_max_age` | No warning before: the console shows the age of the rate, and `pricing_unavailable` with the cause `rate_too_old` comes when a request is refused |
| Rows land in a `DEFAULT` partition | Section 9.1 | Not built |
| A wallet balance goes negative | Section 8.5, row 16 | `overage` when a charge causes it; no check of its own |
| A reservation stays held past its expiry without a live lease | Invariant I5 | `item_opened` for the item `hold_overdue` |
| Verification of the audit chain, or its comparison with the exported heads, fails | Section 9.1; [Security](./SECURITY.md) | `chain_broken`, `chain_gap`, `head_mismatch`; `verify_failed` when it could not run |
| The heads of the audit chain are not exported in time, or the copy lacks one | The same | `export_stale`, `head_store_incomplete`, `export_failed` |
| Valkey is away, or an entry of the authentication cache was not written by Core | Section 9.2 | `valkey_unavailable` from the limiter and the throttles, `cache_unavailable`, `cache_forged` |
| A changed key could not be removed from the authentication cache | Section 8.2, step 2 | `not_invalidated` |
| A staff account was made, enabled, disabled or given another role in the Admin API | ADR-31 | `access_changed`. The operator command writes an audit row and raises no alert |
| Wrong second factors of a staff user | [Security](./SECURITY.md) | `staff_mfa_failures`, `codes_failed`, `codes_locked` |
| A security event could not be stored | [Security](./SECURITY.md) | `event_not_stored` |
| An email could not be sent, or the queue is full | ADR-32 | `send_failed`, `queue_full` |
| A step of the clean-up failed | Section 6.1 | `step_failed` |
| Reported output is above the cap | Section 8.5, row 9a | `output_above_cap`; `usage_above_cap` from the worker |
| Core ended a call itself | Section 8.5, rows 12 and 12a | `backstop_timeout`, `core_idle_timeout`, `core_shutdown` |
| The gateway cannot be reached, or fails by itself | Section 8.5, row 2 | `gateway_unreachable`, `gateway_fault` |
| Another route served the request than the one that Core asked for | ADR-14 | `served_by_another_route` |
| Usage is possible but odd, for example more cached than input tokens. It is charged all the same. | Section 8.2, step 9 | `usage_anomaly` |
| A hold could not be closed, parked or renewed as planned | Section 8.6 | `settlement_failed`, `release_failed`, `park_failed`, `hold_already_closed`, `lease_lost` |
| Evidence cannot be read | Section 8.6 | `evidence_unavailable` |
| A hold expired, was captured late, or was given back after a fault | Section 8.5, rows 12 to 14 | `hold_expired`, `late_capture`, `uncharged_after_fault` |
| Reconciliation found something, or could not run | Section 8.6 | `item_opened`, `run_failed` |
| An outbox event waits for more than 15 minutes | Section 8.6 | `outbox_stuck` |
| A list price below the provider's cost took effect or was planned, or a planned version was withdrawn | [Billing design](./BILLING_DESIGN.md) | `below_cost`, `plan_withdrawn` |
| A setting that guards money was changed, or drain mode was switched | [Security](./SECURITY.md); section 7.5 | `money_guard_changed`; `drain_on`, `drain_off` |

The table covers the conditions that follow from the architecture. Alerts on security and money-control signals (for example a violated ledger invariant, gateway log rows that match no Core request or staff login anomalies), and the urgency of every alert, are in [Security](./SECURITY.md).

How alerts are delivered (channel, on-call arrangement) depends on the hosting and staffing decisions and is not designed here.

---

## 14. Resilience, failure modes and scaling path

### 14.1 What happens when a component fails

| Component | Effect | How the system behaves |
|---|---|---|
| Bifrost (down or unreachable) | Inference is unavailable. Bifrost is a single point of failure in v1 (ADR-20). | Core answers 502 or 503 and releases the hold. Console, top-ups, catalog and admin keep working. Requests that were in flight follow the failure branches of section 8.5. |
| Bifrost (planned restart) | Inference pauses | Drain mode (section 7.5): new requests get 503 with `retry-after`, in-flight requests finish first |
| Bifrost (crash) | In-flight requests break; evidence for them may never be written | The affected requests follow the failure branches of section 8.5, mostly row 2a: a gateway fault is never charged from an estimate, so where no usage was reported the hold is released or expires and a reconciliation item records any absorbed cost. CT-13 measured the loss: every in-flight request, and the log rows since the last batch, up to about 5 s, which no counter shows. The configuration persists. Docker restarts the process in development. The one crash that a provider is known to cause (BF-77) is prevented by the template. |
| AI provider | The models routed to it fail | Provider errors release the hold. With one route per model in v1 (ADR-14) the model is unavailable until the provider recovers or staff change the route. |
| PostgreSQL | No hold can be placed | Core fails closed: no reservation means no dispatch. A request already dispatched completes; its settlement is retried in process and then recovered by the worker from gateway evidence. Bifrost itself goes on answering inference without its database, but its log rows are lost and its `/health` turns to 503, at once when PostgreSQL is stopped and after about 10 s when it hangs. It recovers without a restart (BF-75). |
| Valkey | Limits, throttles and the authentication cache degrade | Core authenticates from PostgreSQL and counts in each process, with half of each limit ([section 9.2](#92-valkey)). No money is at risk (ADR-18). `TestWithoutValkey` in `tests/e2e` stops and pauses it. |
| `core-edge` (crash) | Requests it was serving break | Their holds stay held until the lease lapses; the worker then settles them from evidence, or the sweeper expires them (section 8.5, row 13). `TestFaults` in `tests/e2e` kills Core at each step of a request. |
| `core-api` or `core-admin` (down) | Customers cannot manage accounts and keys, or staff cannot work | Inference goes on. Emails that waited in `core-api` are lost, and customers ask for new ones. |
| Mail server | No verification, reset or notice arrives | A message is tried 3 times and then dropped with the alert `send_failed`. The requests that caused it succeed. |
| `core-worker` (down) | Deferred settlements, lapsed-lease recovery, late captures, sweeps, probes that staff asked for, drift checks, the watch over the gateway and the spend alarm, reconciliation, the export and verification of the audit chain and the clean-up pause | Inline settlement continues, so normal requests are unaffected. Holds awaiting deferred settlement stay held, which temporarily lowers those customers' available balance. Work resumes when the worker returns; nothing is lost because the queue is in PostgreSQL. No new route can be activated meanwhile, because nothing runs its probe. |
| Reverse proxy | Everything public is unreachable | Depends on the hosting target (OD-11); not designed |
| Vendor datasheet host | None in steady state, if the datasheets are pinned to BDRouter-held copies | Without pinned copies, a first boot with an empty database fails when either datasheet is unreachable (BF-72 [Verified (main; identifier present at tag)]; confirmed by CT-01). A later start with both unreachable is healthy. |
| Bifrost log pipeline (rows dropped) | Evidence is missing for some requests | The dropped-log counter rises, the reconciliation run is marked `evidence_incomplete`, and missing evidence is never taken for missing usage |
| Bifrost queue full (overload) | New requests are refused | Bifrost answers 503 at once and sends nothing (BF-74, `drop_excess_requests: true`); Core releases the hold and answers 503. The size of the queue is a working value (section 7.3). |

### 14.2 Single-replica data plane

The open-source Bifrost gateway with a database-backed configuration store is effectively single-replica: configuration, virtual keys and counters are held in process memory, loaded at start, and refreshed only after a write handled by the same process (BF-20 [Verified (main)]). Bifrost's documentation calls multi-node operation of the open-source gateway on PostgreSQL unsupported [Docs-only]. Clustering is Enterprise-only (BF-10 [Enterprise-only]).

BDRouter accepts this for v1 and limits the damage in three ways: Core releases holds and answers 503 cleanly; no financial state lives in Bifrost, so a restart changes no balance; and restarts are done under drain mode.

High-availability options for later, each of which needs its own contract-test run before it is adopted:

| Option | Description | Main cost |
|---|---|---|
| (a) Independent instances | Several fully independent Bifrost instances, each with its own configuration and log database and an identical `config.json`. Core records which instance served each request (`gateway_instance`) and fetches evidence from that instance. | More instances and databases to operate; evidence is spread across instances |
| (b) Bifrost Enterprise | The vendor's clustered product | Commercial licence; a different product to verify |
| (c) A different data plane | Another gateway behind the port of ADR-04 | A new adapter and a new contract suite |

The vendor-documented multi-node mode that uses file-only configuration is not an option, because without a configuration store Bifrost has no admin authentication on `/api` (BF-53 [Verified (tag)]).

### 14.3 Scaling path

| Tier | v1 | Path when load grows |
|---|---|---|
| `core-edge`, `core-api` | Processes hold no durable state, so more than one can run behind the proxy | Add instances. Limits, concurrency leases and login throttles are shared through Valkey. The limit of wrong keys for each address and that of changes for each user count in each process, so more instances allow more. |
| `core-worker` | Jobs claim rows with `FOR UPDATE SKIP LOCKED` | Add workers; they do not collide |
| PostgreSQL | One server | High-volume tables are already partitioned by month. Replication and failover depend on the hosting target and are not designed. |
| Valkey | One instance | Not a store of record, so it can be replaced or resized without data migration |
| Bifrost | One replica | Section 14.2 |
| Wallet row | Each request updates its wallet row twice: once to reserve and once to settle. An organization with very high concurrency contends on that one row. | `make measure-wallet` compares one wallet with many on the machine where it runs; there is no target to judge it by (OD-15). The documented path, not built in v1, is leased sub-balances or micro-batched captures. |

The lock order is always reservation, then wallet, then ledger, then the request row, then the outbox, and settlement touches the wallet row once, which keeps contention predictable and avoids deadlocks between settlement paths.

The target scale (requests per second, number of tenants) is owner decision OD-15. It sets the sizing and the target of the load test CT-15. The vendor's published performance figures for Bifrost are Unverified (BF-62) and are not used for sizing.

---

## 15. Technical risks

Financial risks and security risks have their own registers in [Billing design](./BILLING_DESIGN.md) and [Security](./SECURITY.md). This table covers the technical and architectural risks.

| # | Risk | Why it matters | Mitigation or handling |
|---|---|---|---|
| 1 | Bifrost single replica is a single point of failure for inference | Any Bifrost outage stops all inference | Clean degradation, drain mode, no financial state in Bifrost; high-availability options in section 14.2 |
| 2 | Every gateway configuration change needs a restart | Adding a model or rotating a key interrupts inference | Drain runbook (section 7.5); accepted limit of v1 |
| 3 | Bifrost release churn and breaking changes in the unreleased v3.0.0 | An upgrade can break the adapter or the configuration | Pin by version and digest (ADR-26); anti-corruption layer (ADR-04); contract suite gates every upgrade |
| 4 | Bifrost facts were verified by reading; the contract tests of Phases 1 and 4 then ran the pinned release against a mock provider | Eleven of the 27 tests find a deviation. What no test touches, and what a real provider does, can still differ. | Results and proposed dispositions in Appendix B.4, awaiting the owner; CT-15 to CT-17 are still to run; the suite runs again before every upgrade |
| 5 | Providers that do not use the OpenAI wire format are unverified | Usage and cap handling may differ for Anthropic, Gemini, Bedrock and others | CT-17 per launch model before it can be listed |
| 6 | Streaming usage reliability per provider is unverified | A stream may end with zero usage | `usage_reliability` gate on listing (a model can be active only when `provider_models.usage_reliability` is `verified`, which CT-17 sets); deferred settlement; the alerts `usage_unknown` and `usage_invalid` |
| 7 | Drain bills undelivered output; cancel bills estimates | Either policy can displease a customer | Drain is exact and bounded by the cap; it is the working default and the only policy that is built. Owner decision OD-02. The estimate of a cancel can exceed the delivered output (CT-08), so the shrunken hold limits the charge. |
| 8 | Bifrost logs are lossy, so evidence can be missing | Deferred settlement and reconciliation depend on evidence | Dropped-log counter, `evidence_incomplete` marking, Core estimates where permitted, absorbed cost recorded. The counter does not show rows lost in a crash and starts at 0 after a restart (BF-76), so a counter that decreased marks the run too. A restart between two equal values stays unnoticed. |
| 9 | Vendor datasheets influence gateway behaviour | A vendor-side change could alter what is sent upstream | Pin both datasheets to BDRouter-held copies; compatibility plugin off; CT-01, CT-20. The URLs can be changed through `/api` and stay changed; the drift check compares them (CT-21). |
| 10 | Contention on a hot wallet row | Throughput ceiling for a very active organization | `make measure-wallet` shows the effect on one machine; the load test (CT-15) decides at the target scale; documented scale path (section 14.3) |
| 11 | Input-token estimation for Bangla and mixed-script text | An estimate that is too low causes overages; too high refuses affordable requests | Upper-bound estimator with one factor for all models and a safety margin; its numbers are not measured against a real tokenizer; alert `overage` to tune it |
| 12 | Provider price changes and unsupported price dimensions | Margin can turn negative unnoticed | Versioned provider costs. A list price or rate change that leaves a price below the cost is marked for the people who approve it and raises `below_cost`; margin reconciliation (R6) is not built; models with unsupported dimensions are not listed |
| 13 | Exchange-rate management | A stale or wrong rate misprices every request | Versioned rates with approval, maximum age, fail closed: built in Phase 4. Nothing warns before a rate gets too old |
| 14 | The Bifrost encryption key cannot be rotated | A leaked key cannot be replaced without wiping Bifrost's database | Set before first start, backed up separately, tightly held; CT-28 |
| 15 | No signature was found for the v2.9.2 image (BF-04) | Supply-chain integrity cannot be checked against a signature | Pinned by digest since Phase 1; the mirror and a scan of the image are still to be done |
| 16 | Vendor performance numbers are unverified | Sizing could be wrong | Own load test (CT-15) at the target scale (OD-15) |
| 17 | Payment gateway capabilities are unknown | The payment port may not fit a real gateway | Port with a `Capabilities` operation; manual top-up first; OD-04 |
| 18 | Legal and regulatory review is outstanding | Data protection, e-commerce, payment and tax rules may impose requirements | Nothing is asserted; review is needed before launch (OD-05, OD-13, OD-14) |
| 19 | The hosted Bifrost documentation was unreachable | The documentation source in the repository was read instead and may differ from the hosted site | Code was preferred over documentation; contract tests decide |
| 20 | One provider answer with a negative token count ends the Bifrost process (BF-77) | A faulty or hostile provider interrupts every customer, and can do so again after each restart | Telemetry plugin off in the template (working default, awaiting the owner), which the lint and CT-13 check; restart policy in development. Proposed: an alert on a restart, and the defect reported to the Bifrost project (nothing has been sent). |
| 21 | `config.json` is not authoritative for everything (BF-30, BF-64) | A change through `/api` to the datasheet URLs, a key value, skills or prompt folders survives every restart | Admin credential refused by `edge` and held by the worker only once the processes run apart. Since Phase 4 the drift check compares the datasheet URLs, four client settings, the number of skills and the prompt folders. A rotated key value it cannot see: the canary shows it, once the old value stops working. Proposed: rotate route forbidden, recoveries in section 7.5 |
| 22 | A profile key can stop working long after a start that looked good (BF-30) | Every request fails, and nothing was changed at that time | Repeated canary; Core refuses a value without the prefix at its start |
| 23 | Fragments of customer content reach Bifrost's log table: upstream error texts and function names (CT-22) | ADR-25 cannot be claimed without a limit | Proposed: exceptions named in the privacy statement, short retention, access to database `bifrost` restricted |
| 24 | Bifrost changes parameters without a report: a cap below 16, and, depending on the name of the model, sampling parameters, reasoning efforts and a forced tool choice (BF-63, CT-20, CT-29) | A hold could be too small; a customer's setting would be ignored silently | Minimum cap of 16 in Core (working default, awaiting the owner). Since Phase 4 Core refuses with 400 `unsupported_parameter` what the catalog does not give a model, and the forms that CT-29 saw changed are closed. Staff enter the capability `sampling` by hand, and nothing compares it with what the gateway does for the name |
| 25 | More than one key per provider breaks the timeout hierarchy (section 8.4) | Core's backstop would fire before Bifrost has finished | One key per provider in the template (working default, awaiting the owner); rule 8 of the lint refuses a file that breaks the formula |
| 26 | The limits of Phase 2 (90 s idle, 30 s and 4 MiB for a slow customer, 1,000 requests and 1,000 waiting per provider) and those of Phase 3 (step 3 of section 8.2, section 6.1) and of Phase 4 are working values | Under real load they can refuse, disconnect or queue too early or too late | Load test (CT-15) at the target scale (OD-15); the limits of one organization can be changed through an approval |
| 27 | `bdrouter_app`, the role of `edge` and `api`, can write `wallets.balance_micros` | A flaw in the customer surface that gives access to SQL can change a balance without a ledger entry | The staff tables are out of reach since migration `0017`, and the worker has a role of its own since `0018`, so the change cannot be hidden: the next run of reconciliation reports it. It is seen, not prevented (ADR-19) |
| 28 | The exported heads of the audit chain are a file next to Core | Whoever runs Core and owns the database can rewrite both | Development only; the place of a real copy is part of OD-11 |
| 29 | One slow command to Valkey (more than 100 ms) makes a process count for itself for about a second, with half of each limit | Short refusals of a customer near the limit | Gauge and alert; the numbers are working defaults |
| 30 | The alarm on provider cost only alerts, and nothing delivers an alert yet | A runaway cost goes on until a person acts | The amount per provider is a metric and an alert; drain mode or disabling a provider stops the requests. Delivery depends on OD-11 |
| 31 | That settings which guard money and approvals need two people is a rule of Core, not of the database | Whoever has the credential of `bdrouter_staff` can go around it | The role is held by `admin` and the operator command only; the audit chain cannot be changed by the role |

---

## 16. Open questions and owner decisions

### 16.1 Owner decisions relevant to the architecture

The full list of owner decisions, OD-01 to OD-17, is in the [PRD](./PRD.md). None of them is resolved by assumption in this document. Where a recommendation exists it is stated, and the owner decides.

| Id | Decision | Why the architecture needs it | Recommendation |
|---|---|---|---|
| OD-01 | Wallet currency, and who sets the exchange rate and spread | ADR-11; the price and hold calculation | BDT wallets with USD price lists; needs finance and legal confirmation. Phase 4 built it this way, with rates that staff enter and that take effect after an approval |
| OD-02 | Disconnect policy: drain or cancel per model | ADR-16; failure branches 10 and 11 | Drain as the default. It is what Phase 2 built, as a working default; `cancel` is not built |
| OD-03 | The charging policy table | Section 8.5 depends on each row | The defaults in [Billing design](./BILLING_DESIGN.md), each to be confirmed. Phase 2 built them as working defaults |
| OD-04 | Payment gateway or gateways for BDT, merchant onboarding, minimum top-up | ADR-22; the webhook path and the need for a public HTTPS origin | None; manual top-up first |
| OD-07 | Launch providers and models | Which providers appear in `config.json`; which CT-17 runs are needed | None |
| OD-08 | Whether to offer BYOK, and the fee model | ADR-23; the second Bifrost instance | None; designed as a later phase |
| OD-09 | What "marketplace" means beyond a public model catalog | Scope of `apps/web` and the catalog | v1 assumes a public catalog operated by BDRouter only |
| OD-10 | Licence for this public repository, and whether the code stays public | Section 11.2; secrets and CI rules for a public repository | No specific licence. Decide before or during Phase 1: the repository is already public, and code published without a licence is "all rights reserved" by default. Does not block Phase 1 work |
| OD-11 | Hosting target, region and deployment model | Section 12.4; backups, high availability, alert delivery, the place of the exported audit heads, the web server of the consoles | None; a single-host Compose staging environment is the first milestone that needs it |
| OD-12 | Transactional email provider and sender domain | ADR-32. The adapter has no TLS and no login until a provider is chosen | None; development uses a local mail catcher |
| OD-13 | Provider procurement: how provider accounts are funded in US dollars from Bangladesh and by which legal entity; each provider's terms on resale and supported regions | Without provider accounts no model can be verified (CT-17) or listed | None; to be confirmed with the bank and legal advisers |
| OD-15 | Target scale: requests per second and number of tenants | Sizing, the load test CT-15 and the default limits of step 3 | None. Phases 3 and 4 built working defaults |
| OD-16 | Use of the Bifrost name in marketing | The Apache-2.0 licence grants no trademark rights (BF-02 [Verified (main; identifier present at tag)]) | None; not legal advice |
| OD-17 | Staffing for maker-checker | ADR-31; single-operator mode is a temporary exception. Phase 3 built it with working defaults: a cap of 0 and 7 days for changed accounts | At least two staff members for financial approvals |

### 16.2 Technical questions still open

These are design points this document leaves open. They are settled by the detailed design of the phase that needs them, except where an item says that the owner decides.

1. **The exact canary request: settled in Phase 1.** It is described in section 7.2. Since Phase 4 the worker runs it too and raises the alert `canary_failed`.
2. **Concrete timeout values: chosen, and compared by the lint.** They are in section 8.4. Open is whether they fit real providers and real load.
3. **Mapping of the failure branches to `outcome` values: built in Phase 2.** Section 8.5 gives it, with the tests. Two cases depend on when Core stopped and not on what the provider did, and are for the owner to confirm with OD-03. A stream that the provider broke off is not charged; after a crash of Core the same call is charged when its evidence has usage that the provider reported. A success without usable usage is charged from an estimate; after a crash of Core, or a lost connection, it is not.
4. **Whether Bifrost's metrics or trace export are used at all.** The metrics are switched off with the telemetry plugin (section 7.3). Trace export stays optional and is not enabled; any use must first be checked for authentication and for content capture.
5. **Dispositions that await the owner.** Eleven of the 27 tests fail. Appendix B.4 lists the consequence of each; those marked "proposed" are the owner's to decide. Where the code or the template already follows one, it is a working default that can be reversed. CT-15, CT-16 and CT-17 are dispositioned in the phase that runs them.
6. **Labels for unregistered configuration keys.** Several settings in section 7.3 are marked "profile key": their existence was read at the tag, but their behaviour has no entry in the fact register. The contract tests observed the behaviour of some of them (`disable_content_logging`, the two per-request overrides, `disable_store`, `vk_rotation_cooldown`); for the others, `log_retention_days` among them, only the existence is known.
7. **The pinned image digest: recorded.** It is in `deploy/bifrost/VERSION` and under BF-04. What remains open is the mirror: the owner confirms its location, then the image is copied with its digest unchanged.
8. **The route from `db-net` to Bifrost: closed in Phase 2.** Bifrost has its own database network, `gw-db-net` (section 12.2). The Compose profile `split` tests the same layout with the processes apart (Phase 3). Open is a file for a deployment.
9. **The full datasheets.** The pinned copies are a five-model sample (section 7.3). The full files must be obtained, reviewed and pinned before a real model is configured.
10. **Bifrost's model-list refresh.** Whether `framework.pricing.live_models_sync_interval` keeps its default or is set to `0` is decided before the first built-in provider is declared (section 7.3). The fetch at start stays in either case.
11. **How the consoles reach their APIs in development: settled for the staff console in Phase 3.** The Vite server passes `/admin/v1` on, so the page and the API have one origin (section 10). Open is the customer console: its placeholder calls nothing, and `MANAGEMENT_API_BASE_URL` names another port than the page. Proposed: the same proxy, before the console makes its first API call.
12. **Settings of Bifrost that the contract tests raised.** The template switches the telemetry plugin off (BF-77) and `drop_excess_requests` on, with 1,000 concurrent and 1,000 waiting requests per provider (BF-74). Both are working defaults, awaiting the owner, and each is reversed in `config.json` and in the lint. The numbers need a load test.
13. **A customer cap below 16.** Raise it to 16, as Core does (working default, awaiting the owner), or refuse it with HTTP 400 (ADR-08).
14. **How a profile key is changed.** In both processes together under drain mode, or with a second variable and an overlap (section 7.4). For the owner to decide.
15. **Database roles.** The roles of the staff surface (migration `0017`) and of the worker (`0018`) are built and await the owner's review. Open is that `bdrouter_app` can still write the balance of a wallet (ADR-19).
16. **The numbers of Phase 3.** Limits, lifetimes, waits and the 7 days of ADR-31 are working defaults, awaiting the owner. None comes from a load test, because the target scale is open (OD-15).
17. **The numbers of Phase 4.** The guard rail for prices, the level of the spend alarm, the maximum age of the exchange rate, the hour for which a probe counts, the intervals of the jobs and the numbers of the input estimate are working defaults, awaiting the owner. The [Phase 4 report](./PHASE4_REPORT.md) lists what is to be decided.

---

## Appendix A. Bifrost capability verification matrix

One row per capability. "Status" describes the open-source gateway at v2.9.2 unless the row says otherwise. The label column uses the labels of [section 1.3](#13-verification-labels-for-bifrost-statements); "Verified" means read in source. A CT id in the label column means that the Phase 1 run of that test touched the row; "confirmed" and "corrected" say with what result ([Appendix B.4](#b4-outcomes-of-the-phase-1-run)). Everything was run against a mock provider with the OpenAI wire format. The fact ids refer to [Appendix C](#appendix-c-bifrost-fact-register).

### A.1 Release, licence and product boundary

| Capability | Status in Bifrost OSS v2.9.2 | Verification label | How BDRouter uses it | Fact id |
|---|---|---|---|---|
| Current stable version | Gateway (transports) v2.9.2, released 2026-12-18. It pins core v1.21.0, framework v1.18.0, governance plugin v1.12.8 and logging plugin v1.13.4. Modules are versioned independently; the Docker version is the transports version. | Verified (tag) | First pin (ADR-26) | BF-01 |
| Release cadence and upcoming changes | Eight releases between 2026-11-06 and 2026-12-18; a patch release contained breaking changes. The unreleased v3.0.0 on `main` removes routing rules and changes SDK interfaces, plugin initialisation signatures and passthrough defaults. | Docs-only (cadence); Verified (main) (v3.0.0 changes) | Upgrades are deliberate and gated by contract tests | BF-05 |
| Licence | The whole repository is Apache-2.0, with a single root `LICENSE` and no commercially licensed directory. Forking, modifying, embedding and commercial hosting are permitted. Section 6 of the licence grants no trademark rights. This is not legal advice. | Verified (main; identifier present at tag) | Used unmodified as a separate container. Use of the name in marketing is OD-16. | BF-02 |
| Open-source versus Enterprise boundary | Enterprise is a closed module layered on at run time; there are no build tags. | Verified (main; identifier present at tag) | BDRouter uses only the open-source gateway | BF-03 |
| Enterprise-only features | Clustering, high availability and cross-node synchronisation; adaptive load balancing; circuit breaker; guardrails; role-based access control; admin API keys; SSO, OIDC and SCIM; audit logs; alerting; vault secret backends; access profiles; projects; business units; users and user-level governance; data access control; prompt deployments; branding; connectors for Datadog, BigQuery, Kafka, Pub/Sub and Splunk; Edge. | Enterprise-only | **None is used or assumed.** Where BDRouter needs the function (audit log, roles, alerting, staff authentication), Core implements it. | BF-10 |
| Open-source feature set | Virtual keys; teams and customers (simple shape); budgets and rate limits; weighted key selection; request-level fallbacks; retries with key rotation; semantic cache plugin; logging plugin and log store; Prometheus telemetry; OpenTelemetry plugin; custom providers; model catalogue and pricing overrides; prompt repository; MCP gateway; relays; asynchronous inference; webhooks for asynchronous-job events only; custom Go plugins. | Verified (main; identifier present at tag) | A small subset; see section 7.6 for what is deliberately unused | BF-11 |
| Distribution | Images at `docker.io/maximhq/bifrost` and `ghcr.io/maximhq/bifrost`, tagged `v<version>`. The image runs as uid 1000, listens on port 8080, binds all interfaces, declares a volume at `/app/data` and has a health check on `/health`. | Verified (main) for the image properties; Unverified at Phase 0 for registry contents, image digest and signing of the v2.9.2 artefacts. Since recorded: the digest `sha256:1d0a243b…`; no signature found | Pinned by digest; to be mirrored; port never published | BF-04 |
| Vendor performance claims | Roughly 11 to 59 microseconds of overhead at 5,000 requests per second against mocked upstreams | Unverified | Not used for sizing; own load test (CT-15) | BF-62 |

### A.2 Providers and API surface

| Capability | Status in Bifrost OSS v2.9.2 | Verification label | How BDRouter uses it | Fact id |
|---|---|---|---|---|
| Supported providers | 42 built-in provider identifiers on `main`, including openai, azure, anthropic, bedrock, vertex, gemini, mistral, groq, cohere, deepseek, xai, openrouter, ollama, vllm, perplexity, cerebras, fireworks and huggingface. The list was not compared with the tag. Per-provider capability varies, and the documentation's capability matrix is stale in places. | Verified (main) | Only providers the owner selects (OD-07), each proven by CT-17 before a model is listed | BF-52, BF-51 |
| Custom providers | A named instance over a base type (openai, anthropic, gemini, bedrock, cohere, huggingface, replicate, typesafe) with its own base URL. Models are addressed as `provider/model`. Custom providers get no catalogue pricing by inheritance. | Verified (main); pricing statement Verified (main; identifier present at tag); used as such in every contract test | The development mock provider is declared as a custom provider, the only provider of the template. Providers are declared in `config.json`, never through the admin API. | BF-52, BF-48 |
| API endpoints (native) | `POST /v1/chat/completions`, `/v1/completions`, `/v1/responses`, `/v1/embeddings`, `/v1/rerank`, `/v1/audio/speech`, `/v1/audio/transcriptions`, `/v1/images/generations` (and edits and variations), `GET /v1/models`; also batches, files, containers, videos, realtime over WebSocket, `/v1/decisions` and `/v1/ocr`. | Verified (main; identifier present at tag); confirmed for the two routes used (CT-04, CT-05, CT-18) | Only `POST /v1/chat/completions` and `POST /v1/embeddings`; the canary uses the chat route (section 7.2) | BF-51 |
| Moderations endpoint | There is no `/v1/moderations` | Not supported | Not offered | BF-51 |
| Drop-in provider prefixes | Prefixes such as `/openai`, `/anthropic` and `/genai` on the same listener | Verified (main; identifier present at tag) | Not used; native routes only | BF-50 |
| Listener and TLS | One listener serves inference, the `/api` management API, the dashboard, `/metrics`, `/health`, MCP and relays. No flag disables the dashboard; there is no separate admin port; there is no TLS. | Verified (main; identifier present at tag) | The reason Bifrost is never exposed (ADR-02) | BF-50 |
| Streaming | For OpenAI-wire providers Bifrost forces usage reporting upstream and reports `usage` once, in the last chunk before `[DONE]`, which also carries the finish reason. Native streams carry a `: heartbeat` comment about once per second, but only after the first upstream chunk. Chat and text streams end with `data: [DONE]`, which is suppressed after an error chunk. Streams retry or fall back only before the first real output. | Verified (tag) for forced usage reporting, heartbeat and `[DONE]`; Verified (main) for the remainder; CT-05 confirms, and corrects the shape of the last chunk | Core relays streams through its own parser and re-encodes every chunk | BF-42, BF-47 |
| Streaming for other wire formats | Converters for Anthropic, Gemini, Bedrock and others feed the same mechanism but were not read line by line | Unverified | A model is listable only after CT-17 on the real provider | BF-42 |
| Passthrough routes | Omitting a built-in provider's `passthrough` block forwards every passthrough route; `{"allowed_routes": []}` forwards none **except `/chatgpt_passthrough`**; custom providers forward none by default | Verified (tag); corrected by CT-14 | Locked down on every provider; a path-filtering proxy is mandatory once `openai` is declared | BF-71 |
| Stateful objects and ownership | `client.enforce_vk_object_ownership` (default true) scopes files, batches, videos, containers, container files, cached contents and live sessions to the virtual key that created them | Verified (main); the list of covered objects is the one read at the tag | Not exposed: all customers share one virtual key, so there is no per-customer isolation (ADR-06) | BF-34 |
| Server-side fetching of content URLs | Bifrost can fetch customer-supplied content URLs from its own network position for providers that need inline data | Verified (main; identifier present at tag) | Core rejects `http` and `https` content URLs (ADR-13) | BF-66 |
| Compatibility plugin | On by default when its flags are omitted. May convert chat requests to the Responses API, drop parameters the vendor datasheet marks unsupported (including `max_completion_tokens`) and rewrite values. Reports drops and conversions in `extra_fields`. | Verified (tag); CT-20 confirms the switches and the report | Every flag set to false; the adapter still checks the report fields. The header `x-bf-compat` works regardless of the flags, so Core never sends it. | BF-63 |
| Parameter changes outside the compatibility plugin | The OpenAI-wire converter raises an output cap below 16 to 16. For reasoning models that it knows by name it removes `temperature`, `top_p`, `logprobs` and `top_logprobs`. It also replaces some values of `reasoning_effort`, and removes a forced `tool_choice`, depending on the name of the model. None of this is reported, and no setting turns it off. | Observed by CT-20 and CT-29; the converter was read at the tag | Core never uses a cap below 16. Since Phase 4 it refuses sampling parameters for a model whose catalog entry lacks them, and the forms that CT-29 saw changed (section 15, risk 24) | BF-63 |
| Caller-controlled headers | Many request headers change behaviour: `x-bf-vk`, `x-bf-direct-key`, `x-bf-api-key(-id)`, `x-bf-eh-*`, `x-bf-dim-*`, `x-bf-lh-*`, `x-bf-cache-*`, `x-bf-session-*`, `x-bf-send-back-raw-*`, `x-bf-disable-content-logging`, `x-bf-async-*`, `x-request-id`, `traceparent` and `baggage`, session headers; plus the body field `fallbacks`. Further ones: `x-bf-compat`, `x-bf-passthrough-extra-params`, `x-model-provider`, `x-bf-prompt-cache-auto-inject`, `x-bf-parent-request-id`. | Verified (main; identifier present at tag); CT-11 confirms and extends the list | Core forwards no customer header and writes every upstream header itself (ADR-13); CT-11 | BF-55 |

### A.3 Governance, routing and reliability

| Capability | Status in Bifrost OSS v2.9.2 | Verification label | How BDRouter uses it | Fact id |
|---|---|---|---|---|
| Virtual keys | Format `sk-bf-<uuid>`. Generated by the server when created over REST; only `config.json` can declare a chosen value. Accepted in `x-bf-vk`, or in several standard credential headers when the value starts with `sk-bf-`; on the inference path the last qualifying header wins. Values are stored reversibly and returned in plaintext by the admin API unless redaction is requested. A file value without the prefix is replaced, with only a warning in the log; on an existing database that value goes on working until the rotation cooldown ends. A changed environment value takes effect without a cooldown, and a value rotated over REST survives restarts. An unresolved environment reference skips the key on an existing database and makes Bifrost exit on an empty one. | Verified (tag); CT-03 confirms the declared value, CT-21 corrects the rotation (BF-30) | One static routing profile, `managed-default`; never a customer identity (ADR-06); repeated canary | BF-30 |
| Mandatory inference authentication | `client.enforce_auth_on_inference` (code default true on fresh deployments) makes a credential mandatory and answers 401 `virtual_key_required` without one. A direct provider key also satisfies it. | Verified (tag); CT-02 confirms | Set to true explicitly; CT-02 | BF-31 |
| Deny-by-default provider access per virtual key | Provider configurations with `allowed_models` and `key_ids`; an empty list allows nothing. A bare model name triggers weighted provider selection and automatically added fallbacks. This holds with top-level `version: 2` (the value the profile sets explicitly; with `1` an empty list allows everything; Verified (tag), see section 7.3). | Verified (main; identifier present at tag); CT-03 confirms, also the difference between `version` 1 and 2 | The profile lists exactly the allowed providers, models and keys; Core always names the provider | BF-33 |
| Rate limiting | Open source. Counters are in process memory, checked against usage recorded after the response; concurrent requests overshoot; a crash can lose about 10 seconds of counters. | Verified (main; identifier present at tag) | **Not used for tenants.** Core rate-limits with Valkey. | BF-32 |
| Budget management | Open source. US-dollar floating-point caps with no currency field and no BDT. Enforcement is a check of recorded usage against the limit; usage is added asynchronously after the response and flushed to the database every 10 seconds. No reservation, no hold, no estimate of the incoming request. | Verified (main; identifier present at tag) | **Not used for tenants.** Optional as a coarse provider-level guard only; Core has a spend-rate alarm of its own since Phase 4, which only alerts. | BF-32 |
| Retries | Per provider (`network_config.max_retries`, default 0), with failure classification and key rotation. A provider can be called `max_retries` + number of keys times. With `max_retries` 1 and one key an exhausted platform key gives 502 `provider_credentials_exhausted`; with 0, or with several refused keys, the raw upstream 401, 402 or 403 comes through. Retry detail exists only in logs. | Verified (tag) for the default; Verified (main) for the remainder; CT-12 corrects the number of calls and the 502 | `max_retries` 1; one key per provider (working default); one customer charge for the serving attempt | BF-47 |
| Fallbacks | Sequential `provider/model` strings in the body field `fallbacks`. One logical request can cause several upstream calls. The serving route is reported in `extra_fields.routing_info` and in `x-bifrost-routing-info-*` headers. | Verified (main); CT-24 confirms | **Not used** in v1 (ADR-14); with an explicit provider exactly one provider is attempted | BF-47 |
| Load balancing: weighted key selection | Open source: weighted selection among a provider's stored keys | Verified (main; identifier present at tag) | Available through `config.json` when a provider has several platform keys | BF-11 |
| Load balancing: weighted provider selection | Open source: triggered when a virtual key is used with a bare model name | Verified (main; identifier present at tag) | Not used; Core always sends `provider/model` | BF-33 |
| Load balancing: adaptive | Not in the open-source gateway | Enterprise-only | Not available | BF-10 |
| Circuit breaker | Not in the open-source gateway | Enterprise-only | Not available | BF-10 |
| Multi-replica operation | With a database-backed configuration store the gateway is effectively single-replica: no cross-process synchronisation; replicas would each enforce full limits and overwrite each other's persisted usage. The documentation calls multi-node operation on PostgreSQL unsupported; its only documented multi-node pattern is identical, immutable, file-only configuration with restarts. | Verified (main) for the in-process behaviour; Docs-only for the multi-node statements | Single replica in v1 (ADR-20) | BF-20 |
| Clustering and high availability | Not in the open-source gateway | Enterprise-only | Not available | BF-10 |
| Timeouts | Provider request timeout default 300 s; stream idle timeout default 120 s; `max_retries` default 0. The request timeout holds per call and does not bound a stream that has started. A timeout is not retried. | Verified (tag); CT-26 confirms the behaviour with explicit values; the defaults were not executed | Set explicitly below Core's timeouts (section 8.4); CT-26 | BF-65 |
| Client disconnect behaviour | Bifrost detects a disconnect and by default cancels the upstream call, then records a 499 `request_cancelled` error whose `billed_usage` holds provider-reported usage topped up by a local tokenizer estimate. The estimate needs the logging plugin, covers chat, text and responses streams, counts the first choice only, is skipped when no chunk had been received or when the datasheet marks the model's cancel billing as none, and uses OpenAI tokenizers unless configured otherwise. It works with content logging disabled. A disconnected caller can see it only through logs. Unary cancels and timeouts, and provider-failed streams, record no usage. On streams only the idle timeout delivers `billed_usage` inline, in an error event without a status; the request timeout (504 `request_timed_out`) comes before any output and carries none. A per-provider `on_client_disconnect` policy exists. | Verified (tag); CT-08, CT-19 and CT-22 confirm the cancel path, CT-09 and CT-26 correct the timeout path | Core drains by default and decides cancel by closing its own connection (ADR-16) | BF-46 |

### A.4 Usage, cost and evidence

| Capability | Status in Bifrost OSS v2.9.2 | Verification label | How BDRouter uses it | Fact id |
|---|---|---|---|---|
| Usage reporting | Usage tokens are returned inline: prompt, completion and total tokens, with details for cache-read, cache-write and reasoning tokens. `prompt_tokens` is gross (it includes cache tokens). Reasoning tokens are billed inside output. The Responses API uses `input_tokens` and `output_tokens` with the same conventions. | Verified (main; identifier present at tag); confirmed by CT-04, CT-05 and CT-18 for the OpenAI wire format | The primary source for settlement (`provider_reported`); an absent detail means 0, `usage: null` means unknown | BF-41 |
| Cost reporting to the caller | Bifrost does not return its computed cost: no cost header and no cost in `extra_fields`. `usage.cost` in a response exists only when the upstream provider reported one. | Not supported (returning computed cost); Verified (main; identifier present at tag); CT-23 confirms | Core prices every request itself (ADR-07) | BF-40 |
| Cost computation inside Bifrost | A floating-point US-dollar figure from a remotely synchronised price sheet, written only to the logs table, governance counters, Prometheus and traces | Verified (main; identifier present at tag) | Reconciliation evidence only | BF-40 |
| Provider-reported cost | A provider-reported `usage.cost` greater than zero overrides catalogue pricing unless `ignore_provider_cost` is true; the shared OpenAI-compatible handler copies `usage.cost` from any upstream | Verified (main; identifier present at tag); CT-23 confirms: the setting affects only the logged cost | Never trusted; `ignore_provider_cost: true` on custom upstreams; the adapter drops `usage.cost` | BF-48 |
| Response extensions | `extra_fields` (body placement by default) carries routing information, latency and cache debug data. `extra_fields.error_type` uses the fault-domain prefixes `caller_`, `policy_`, `provider_` and `bifrost_`, but **an error passed on from the provider, a failed connection, a timeout and a full queue have none**. A stream ended by the idle timeout carries `billed_usage`. The `headers` placement drops `billed_usage`. HTTP 402 and 429 can come from Bifrost governance or from the provider. | Verified (tag) for placement, the `error_type` vocabulary and the `billed_usage` field; Verified (main) for the remainder; corrected by CT-06, CT-09 and CT-18; CT-23 confirms the places | Read by the adapter with the rules of section 7.2, never forwarded | BF-43 |
| Request ids | A caller-supplied `x-request-id` becomes the Bifrost request id, is echoed as `x-bifrost-request-id`, and is the primary key of the log row. A later duplicate is dropped without being counted; a duplicate that overlaps can overwrite the tokens of a finished row. Fallback attempts get their own rows linked by a parent id. | Verified (tag); CT-04 confirms the echo, CT-10 corrects the duplicates | Core always supplies its own unique `attempt_id` and never reuses one (ADR-12) | BF-44 |
| Client-facing idempotency | None | Not supported | Core does not deduplicate inference retries in v1; a customer-facing idempotency key is Later | BF-44 |
| Logs | `GET /api/logs/{id}` and `GET /api/logs?...` return tokens, cost breakdown, status, retries and fallback index. The `token_usage` JSON is the complete record. Writes are asynchronous, batched (5 s by default) and droppable. Rows can be re-priced in place, bulk deleted, and expire by retention. | Verified (tag) for the routes; Verified (main) for the content; CT-07, CT-10 and CT-25 confirm | Evidence for deferred settlement and reconciliation, never a ledger | BF-45 |
| Dropped-log counter | `GET /api/logs/dropped` exists. A log row is written only after the request completes; a row in status `processing` is not evidence. It is in memory, starts at 0 after a restart and does not count rows lost in a crash. | Verified (tag) for the route; field content read on `main`; CT-13 and CT-25 | `EvidenceHealth()`; marks reconciliation windows `evidence_incomplete` | BF-67 |
| Per-request usage webhook | None; outbound webhooks exist only for asynchronous-job events | Not supported | Evidence is pulled, not pushed | BF-61 |
| Caching | A semantic cache plugin exists. It needs a vector store (Redis with a search module, Weaviate, Qdrant, Pinecone, pgvector or chromem); plain Valkey without a search module does not work. The cache is opt-in per request and isolated per virtual key by default. A hit replays the original usage tokens. | Verified (main; identifier present at tag) | **Not used** in v1 (ADR-24) | BF-59 |
| Observability: logging plugin, Prometheus telemetry, OpenTelemetry plugin | Open source. The telemetry plugin ends the process on a negative token count (BF-77). | Verified (main; identifier present at tag); CT-13 | Logging plugin used for evidence; telemetry switched off in the template; OpenTelemetry not used (section 13.6) | BF-11, BF-77 |
| Observability: alerting and the Datadog, BigQuery, Kafka, Pub/Sub and Splunk connectors | Not in the open-source gateway | Enterprise-only | Not available; alerts come from Core | BF-10 |
| Pricing and model-parameter datasheets | Fetched from vendor-hosted URLs (24-hour synchronisation for pricing); no embedded copy. Both must be reachable on first boot with an empty database or the boot fails. Their content also drives compatibility parameter handling and cancel-billing behaviour. Both URLs can be pinned from `config.json`, also to `file://` paths. | Verified (main; identifier present at tag); `file://` support read at the tag; CT-01 confirms the start behaviour and the pinned files | Pinned to BDRouter-held files, today the vendor's five-model sample; the drift check compares the URLs (CT-21) | BF-60, BF-72 |
| Overload and loss of the database | A full queue lets requests wait, or gives 503 `request_dropped` with `drop_excess_requests`. Without PostgreSQL inference goes on, `/health` answers 503 and log rows are lost. | Observed by CT-25 and CT-27 | `drop_excess_requests` on; error mapping and readiness (section 7.2) | BF-74, BF-75 |
| Stop and crash | SIGTERM finishes the requests in flight and writes their rows; a kill or crash breaks them and loses up to one log batch | Observed by CT-13 | Runbook, stop grace period, restart policy | BF-76 |

### A.5 Administration, configuration and extension

| Capability | Status in Bifrost OSS v2.9.2 | Verification label | How BDRouter uses it | Fact id |
|---|---|---|---|---|
| Admin authentication | One admin username and password, presented as Basic, as a Bearer token holding the base64 of `user:pass`, or as a session cookie from `POST /api/session/login`. Configured under `governance.auth_config` with `is_enabled: true`; the top-level `auth_config` is deprecated. Basic and Bearer-base64 run a bcrypt comparison on every request. With a configuration store but no auth configuration, a setup token locks `/api`. With no configuration store there is no admin authentication at all. | Verified (tag); CT-02 and CT-25 confirm the refusal without a credential, and the session | Enabled; credential held only by `core-worker` when the processes run apart (section 12.3); one reused session cookie | BF-53, BF-69 |
| Admin API keys, role-based access control, single sign-on | Not in the open-source gateway | Enterprise-only | Not available; the single admin credential is treated as full control | BF-10 |
| Configuration and stores | `config.json` and/or a database configuration store (SQLite by default, or PostgreSQL). Log store: SQLite, PostgreSQL (16 or newer enforced) or ClickHouse. Bifrost runs its own migrations into un-prefixed tables with no schema option. Secrets can be given as `env.VAR` references. | Verified (tag) for the store configuration shape and environment references; Verified (main) for the remainder; CT-01 confirms PostgreSQL for both stores | PostgreSQL for both stores, in a separate database `bifrost` (ADR-19) | BF-54 |
| Configuration authority | `source_of_truth`: `split` (default) merges file sections into the database store and keeps database-only rows and dashboard or API edits; `config.json` makes every section present in the file authoritative at each start. Four things escape it: the datasheet URLs, a key value rotated over REST, skills and prompt folders. A section missing from the file is not authoritative. | Verified (tag); CT-21 confirms edits and pruning and corrects the four exceptions | `config.json` mode with every unused section declared empty (ADR-29); drift check | BF-64 |
| Encryption at rest | AES-256-GCM, opt-in through `BIFROST_ENCRYPTION_KEY`. Without it secrets are stored in plaintext, and the start is healthy and without a warning. The key cannot be rotated without wiping the database. | Verified (main), with the observation noted under BF-54; CT-28 confirms | Set before first start; the deployment refuses to start without it | BF-54 |
| Feature switches | `feature_flags.flags.warp.enabled: false` exists; so does `phrase-suggestions`. A flag set in the file is locked against the API (409). | Verified (tag); CT-21 confirms the lock | Switched off | BF-70 |
| Configuration switch for the announcements feed | None in `config.json` at v2.9.2; only `PUT /api/rss/settings`, stored in the configuration store. The feed is fetched only when the dashboard requests it. | Not supported (file switch); Verified (tag) | Egress blocked; optional one-time provisioning call | BF-70 |
| Direct keys | Per-request provider keys: `client.allow_direct_keys` (default false) plus the header `x-bf-direct-key: true` plus the raw key in a credential header. Only for providers with a single-string API key; applies to the first provider only; a direct key alone satisfies inference authentication with no virtual-key restrictions. A value starting with `sk-bf-` is never treated as a direct key. A request served by a direct key reports the key id `header-provided`. | Verified (tag); CT-11 confirms that the header has no effect with the template | Off on the managed instance. Later, the mechanism for BYOK on a separate instance (ADR-23); CT-16 | BF-56, BF-68 |
| Plugins | A rich hook interface: a transport pre-hook and a pre-request hook can reject; a post-request hook sees final usage. The open-source gateway loads only Go `.so` plugins. The stock image is statically linked, so a custom plugin needs a self-built dynamic binary with the identical Go toolchain (1.27.4). An undocumented compile-in route exists. | Verified (main; identifier present at tag) | **Not used** (ADR-03) | BF-57 |
| WebAssembly plugin runtime | None | Not supported | — | BF-57 |
| Go SDK embedding | Possible through `github.com/maximhq/bifrost/core`, but it loses every HTTP transport feature and its interfaces are changing between v2.9.2 and `main` | Verified (main; identifier present at tag) | **Not used** (ADR-02, ADR-03) | BF-58 |
| Integration options for a Go backend | Three: the HTTP gateway as a separate container, Go SDK embedding, or a custom plugin inside the gateway | Verified (main) for the HTTP gateway image; Verified (main; identifier present at tag) for Go SDK embedding and custom plugins | **HTTP gateway chosen** (ADR-03). SDK embedding and custom plugins rejected (ADR-02). | BF-04, BF-57, BF-58 |

---

## Appendix B. Bifrost contract tests

### B.1 Purpose

A contract test runs the pinned Bifrost image against a scriptable mock provider that speaks the OpenAI wire format, and asserts one behaviour the design depends on. The suite lives in `tests/contract/`. It turns the "read in source" facts of Appendix C into tested facts, and it is run again before every Bifrost upgrade.

Gates:

- **Phase 1 gate:** CT-01 to CT-14 and CT-18 to CT-28. Phase 1 exits when the suite is green, or each failure has been dispositioned according to B.3. The results are in [B.4](#b4-outcomes-of-the-phase-1-run).
- **CT-29 and CT-30** were added in Phase 4 and run with the whole suite. They are the gate for a form of a chat request: Core forwards one only when `internal/catalog/shapes.go` names the test that proved it, for streaming and non-streaming apart.
- **CT-15** belongs to Phase 9 (hardening and launch readiness) and needs the target scale (OD-15).
- **CT-16** belongs to Phase 8 (BYOK).
- **CT-17** runs before any model is made active and needs provider accounts supplied by the owner (OD-07, OD-13). It is the only test that covers providers that do not use the OpenAI wire format.

### B.2 The tests

| Id | What it proves | Design decision that depends on it | Phase or gate |
|---|---|---|---|
| CT-01 | Bifrost boots with `config.json` and PostgreSQL stores and answers `/health`; how it behaves when either datasheet URL is unreachable on first boot; pinned datasheet copies are accepted | ADR-19, ADR-26, ADR-29; datasheet pinning (BF-60, BF-72) | Phase 1 |
| CT-02 | Authentication: inference without a virtual key is refused with 401 `virtual_key_required`; `/api` without the admin credential is refused | ADR-02; hardening profile (BF-31, BF-53) | Phase 1 |
| CT-03 | A static virtual key declared from an environment reference authenticates; the deny-by-default provider and model configuration is enforced; `id` and `name` are stable | ADR-06, ADR-29 (BF-30, BF-33) | Phase 1 |
| CT-04 | Non-streaming chat: the usage shape, the routing information, and the echo of Core's id in `x-bifrost-request-id` | ADR-07, ADR-12, ADR-15 (BF-41, BF-43, BF-44) | Phase 1 |
| CT-05 | Streaming chat: heartbeat framing (a bare `: heartbeat` line), the final usage chunk, `[DONE]`; what is reported when the upstream omits usage | The stream parser of step 8; ADR-15; the `usage_reliability` gate (BF-42) | Phase 1 |
| CT-06 | Errors: the envelopes and `error_type` for upstream 4xx, 5xx and 429, for a governance refusal, and for a mid-stream error (no `[DONE]`) | The fault-domain mapping of the port; failure branches 3 to 6; ADR-13 (BF-43) | Phase 1 |
| CT-07 | Evidence: `GET /api/logs/{attempt_id}` returns tokens, cost and status; how long until the row is readable | Deferred settlement and its grace period; ADR-15, ADR-17 (BF-45) | Phase 1 |
| CT-08 | Client disconnect mid-stream after the first chunk: the upstream call is cancelled; the log row carries billed usage or an estimate; timing | The `cancel` option of ADR-16 (BF-46) | Phase 1 |
| CT-09 | Deadline and idle timeout. Streams: 504 with inline `billed_usage`; non-stream: nothing recorded | Timeout hierarchy; failure branches 8 and 8a (BF-46) | Phase 1 |
| CT-10 | Behaviour of a duplicate `x-request-id` | ADR-12 (BF-44) | Phase 1 |
| CT-11 | Header hygiene: the `x-bf-*` control headers and the body field `fallbacks` behave as read, so that Core's allow-list is both necessary and sufficient | ADR-13 (BF-55) | Phase 1 |
| CT-12 | Retries and key rotation: `max_retries` behaviour, what the caller sees, the retry count in the log row; an exhausted platform key gives the raw upstream error | ADR-14; failure branch 4 (BF-47) | Phase 1 |
| CT-13 | Restart and crash: configuration persists; what happens to in-flight requests; the window of log loss | ADR-20; the drain runbook; failure branch 13 (BF-45) | Phase 1 |
| CT-14 | Passthrough lock-down: with `allowed_routes: []` passthrough is refused for every configured provider | Hardening profile (BF-71) | Phase 1 |
| CT-15 | Load: latency overhead and log-drop behaviour with PostgreSQL logging at the target request rate | Sizing; evidence reliability under load (BF-62, BF-45) | Phase 9 |
| CT-16 | BYOK: a direct key works on the separate instance; a value with the `sk-bf-` prefix is not a direct key; the served key is `header-provided`; the key value never appears in logs or errors | ADR-23 (BF-56, BF-68) | Phase 8 |
| CT-17 | Real-provider smoke test per launch model: usage on stream and non-stream; cached-token and reasoning-token conventions; a small cap is honoured (`finish_reason = length`, completion tokens at most the cap); usage on tool-call streams. Sets `usage_reliability` and `cap_verified`. | ADR-08; the listing rule for models; everything Unverified about non-OpenAI-wire converters (BF-41, BF-42) | Before any model goes active; needs owner-provided provider accounts |
| CT-18 | Embeddings: the usage shape and the error envelope | The embeddings endpoint; ADR-15 (BF-41) | Phase 1 |
| CT-19 | Unary disconnect, and stream disconnect before the first chunk: what is recorded; draining (Core keeps reading after its own client has left) yields exact inline usage | The always-drain rule of ADR-16 (BF-46) | Phase 1 |
| CT-20 | Output cap: `max_completion_tokens` reaches the upstream unchanged, stream and non-stream; with every compatibility flag false nothing is dropped or converted; when a drop is forced, it is visible in `extra_fields` | ADR-08 (BF-63) | Phase 1 |
| CT-21 | Configuration authority: under `source_of_truth: "config.json"` an out-of-band `/api` edit is reverted on restart and removed entries are pruned; behaviour of an unresolved environment reference and of a virtual-key value without the prefix; a changed virtual-key value is a rotation with cooldown | ADR-29; the canary requirement (BF-64, BF-30) | Phase 1 |
| CT-22 | Privacy: with content logging disabled the log row has tokens, cost, status and `x-bf-lh-*` metadata (including `x-bf-lh-purpose`) but no content; whether the cancel estimate still appears | ADR-25; ADR-06 attribution metadata; the `cancel` option of ADR-16 (BF-46) | Phase 1 |
| CT-23 | Response surface: enumerate every `x-bifrost-*` and provider response header and every place `extra_fields` appears, to prove that Core's re-encoding drops them all; pass-through of an upstream `usage.cost` | ADR-04, ADR-13, ADR-07 (BF-43, BF-48) | Phase 1 |
| CT-24 | An explicit `provider/model` with no `fallbacks` results in exactly one provider being attempted | ADR-14 (BF-33, BF-47) | Phase 1 |
| CT-25 | Admin API: session-cookie login works for `/api/logs`; `/api/logs/dropped` is readable; the bulk query by time window works | Worker evidence access; `EvidenceHealth()`; reconciliation R3 (BF-67, BF-69) | Phase 1 |
| CT-26 | Timeouts: Bifrost's request and idle timeouts fire before Core's. Streams: 504 with inline `billed_usage`; non-stream: nothing recorded | Timeout hierarchy of section 8.4 (BF-65, BF-46) | Phase 1 |
| CT-27 | Overload: the error type when Bifrost sheds load because its queue is full; `/health` when PostgreSQL is down | Error mapping; readiness; section 14.1 | Phase 1 |
| CT-28 | At-rest encryption: provider-key and virtual-key columns are not plaintext when the encryption key is set | Hardening profile (BF-54) | Phase 1 |
| CT-29 | Forms of a chat request: tools and `tool_choice`, response formats and their schemas, images and their detail, `reasoning_effort`, numbers and the order of schema fields, and a body of almost 10 MiB reach the provider as Core wrote them; what depends on the name of the model | Which forms Core forwards (step 4 of section 8.2); ADR-13 (BF-63) | Phase 4 |
| CT-30 | Tool calls in the answer: ids, names and arguments arrive whole and in order, streamed or not, with the usage after them; a stream that is cut inside a call never looks complete | Tool calls; the stream parser of step 8; ADR-15 (BF-42) | Phase 4 |

### B.3 Dispositions: what changes if a test fails

| Test that fails | Consequence |
|---|---|
| CT-01: a datasheet is needed at boot and cannot be pinned | A datasheet mirror becomes mandatory infrastructure |
| CT-03 or CT-21: static virtual keys or configuration authority do not behave as read | Re-evaluate ADR-06 and ADR-29: provision virtual keys through `/api` at deploy time |
| CT-05: zero usage for a provider | That provider's models are not listable |
| CT-07: evidence is late or unreliable | A longer grace period; deferred settlement relies on Core's estimates where ADR-15 allows an estimate (zero-usage success, customer cancel); after a Core crash or a Core backstop timeout the hold is released or expired and the cost absorbed; `cancel` stays disabled |
| CT-08, CT-19 or CT-22: cancel evidence is absent | `cancel` is never enabled; drain only |
| CT-09 or CT-26: Bifrost does not report billed usage when it ends a stream on a timeout, or its timers do not fire before Core's | For streams only Core's backstop path remains; the cost is absorbed; a shorter maximum request duration. A non-stream timeout records no usage by design: the hold is released and any provider cost is absorbed. |
| CT-10: duplicate-id behaviour differs | Uniqueness is enforced in Core only |
| CT-11 or CT-23: a control header or field leaks through | Extend the allow-list and the set of dropped fields before any launch |
| CT-14: passthrough cannot be locked | The path-filtering proxy in front of Bifrost becomes mandatory |
| CT-20: the cap is not forwarded | The affected provider is excluded; the guarantee of ADR-08 is restated |
| CT-28: secrets are not encrypted at rest | Treat database `bifrost` as a secret store; restrict it and encrypt at the storage layer |

Phase 1 gate tests that have no row here (CT-02, CT-04, CT-06, CT-12, CT-13, CT-18, CT-24, CT-25, CT-27) are dispositioned case by case in the Phase 1 report, together with any update to the decision records. CT-15, CT-16 and CT-17 are outside the Phase 1 gate (B.1) and have no row either: a failure of one of them is dispositioned in the phase that runs it, and a model that fails CT-17 is not listed (ADR-08). CT-22 has a row above for its cancel-evidence part only; a failure of its privacy part or of its log-metadata part (the `x-bf-lh-*` values, including `x-bf-lh-purpose`, absent from the log row, on which R3b's exclusion of platform-initiated calls and their inclusion in the spend-rate alarm rest) is likewise dispositioned case by case in the Phase 1 report. CT-29 and CT-30 have no row either: a form that fails stays closed in `internal/catalog/shapes.go`, and the disposition is in B.4.

### B.4 Outcomes of the Phase 1 run

**Status since Phase 4 (run of 2026-12-25, same image): 27 tests, 16 pass and 11 fail, each failure with a disposition.** The 11 failed tests contain 28 failed checks, 4 with a predefined and 24 with a proposed consequence, all in `tests/contract/dispositions.json`. New are CT-29, which fails with 9 checks, and CT-30, which passes. The outcome of the other 25 is unchanged. Three of them check more than before: CT-03 all four refusals of a route, CT-21 that skills, prompt folders and hidden request types can be read, which the drift check needs, and CT-25 the filter of the log rows by purpose.

**Status since Phase 2: 15 of the first 25 tests pass and 10 fail.** The template switches the telemetry plugin off, so CT-13 passes; the outcome of every other test is unchanged. The 10 failed tests contain 19 failed checks, 4 with a predefined and 15 with a proposed consequence. Three tests also check the changed template: CT-02 that `/metrics` answers 404 with the admin session, CT-13 with a control that the process still ends with the plugin on, and CT-21 that a restart switches the plugin off again after a change through `/api`. The rest of this section is the record of the Phase 1 run; notes in the table say what changed.

The whole gate suite ran on 2026-12-24 against `sha256:1d0a243b…`: **14 tests pass and 11 fail.** None was inconclusive. A test fails when one of its assertions does, even if the design can live with the result; such a test stays a FAIL with a disposition and never becomes a pass. The 11 failed tests contain 20 failed checks. At that run `tests/contract/dispositions.json` had the consequence of each. The suite fails if a new deviation appears or a listed one disappears. "Predefined" consequences come from B.3 and cover 4 of the 20 checks. **The other 16 are proposed and await the owner.**

All tests ran against the mock provider, so none says anything about a real provider or another wire format.

| Id | Outcome | What the run showed | Disposition |
|---|---|---|---|
| CT-01 | Pass | Pinned `file://` datasheets are loaded. A first start without either of them exits; a later start needs neither. | — |
| CT-02 | Pass | As read. Open to anyone who can reach the port: `/`, `/health`, `/api/version`, `/api/session/is-auth-enabled`, and `/v1/models` with an empty list. | — |
| CT-03 | Pass | As read, also the effect of the top-level `version`. | — |
| CT-04 | Pass | As read. Details with the value 0 may be absent; missing usage is `null`. | — |
| CT-05 | Pass | As read, except that the usage comes in the chunk with the finish reason. Missing usage shows as `total_tokens` 0. | — |
| CT-06 | **FAIL** (1 of 17 checks) | Errors of the provider have no `error_type`. | The adapter finds the fault domain by the rules of section 7.2 (proposed) |
| CT-07 | Pass | Every row was readable within about 5 s of the end of the request. | — |
| CT-08 | Pass | Upstream cancelled within about 0.5 s; reported usage or a flagged estimate in the row. | — |
| CT-09 | **FAIL** (3 of 21 checks) | The request timeout carries no usage. The idle timeout does, but its event has no status; a stream silent before its first chunk gives 500. | Hold released and cost absorbed for the request timeout (predefined). The adapter reads `billed_usage` whatever the status, and takes the 500 for a gateway fault (proposed) |
| CT-10 | **FAIL** (1 of 8 checks) | An overlapping duplicate can overwrite the tokens of a finished row. | Uniqueness in Core only; an `attempt_id` is never reused (predefined) |
| CT-11 | Pass | Core's headers are sufficient. More control headers exist than were read (BF-55). | — |
| CT-12 | **FAIL** (2 of 25 checks) | Number of calls is `max_retries` + number of keys. An exhausted key gives 502 with the template. | Both forms of an exhausted key are a platform fault with an alert; one key per provider at first; lint rule for the formula of section 8.4 (proposed; all three are built) |
| CT-13 | **FAIL** (1 of 18 checks); **pass since Phase 2** | One negative token count ends the process. Restart and crash otherwise as designed for. | Not covered by B.3. Restart policy and alert in every deployment; telemetry plugin off (in the template since Phase 2); report to the Bifrost project (proposed) |
| CT-14 | **FAIL** (1 of 29 checks) | `/chatgpt_passthrough` ignores the empty block. | Path-filtering proxy mandatory once a built-in `openai` is declared (predefined). Egress limited to the providers' hosts (proposed) |
| CT-18 | **FAIL** (1 of 21 checks) | The usage is as read. Errors of the provider have no `error_type`. | As CT-06 (proposed) |
| CT-19 | Pass | No tokens in the row after an early disconnect; draining gives exact usage. | — |
| CT-20 | **FAIL** (2 of 20 checks) | A cap below 16 is raised to 16. Sampling parameters of a reasoning model are removed. Neither is reported. | ADR-08 restated with a minimum of 16, raise or refuse; the catalog marks reasoning models and Core refuses the parameters (proposed) |
| CT-21 | **FAIL** (4 of 38 checks) | Value without prefix works until the cooldown ends; a changed variable has no cooldown; a value rotated over REST and changed datasheet URLs survive. | ADR-06 and ADR-29 re-evaluated (B.3): static profile kept, repeated canary, key change under drain or with a second variable, rotate route forbidden, wider drift check (proposed) |
| CT-22 | **FAIL** (2 of 22 checks) | Upstream error text and function names are stored. The rest is content-free, and the cancel estimate works. | Stop and review. The two exceptions named in ADR-25 and the privacy statement; short retention (proposed) |
| CT-23 | Pass | All places are known. The re-encoding of chat, streamed or not, is proven by tests of Core (ADR-13). | — |
| CT-24 | Pass | As read. | — |
| CT-25 | Pass | The session survives a restart; the counter does not. Without PostgreSQL a valid session gets 401. | — |
| CT-26 | **FAIL** (2 of 12 checks) | Timers fire on time and before Core's; the two stream cases differ as in CT-09. | As CT-09: predefined for the request timeout, proposed for the missing status of the idle timeout |
| CT-27 | Pass | 503 `request_dropped` only when switched on, otherwise requests wait; the template switches it on since Phase 2. `/health` 503 without PostgreSQL. | — |
| CT-28 | Pass | As read. A start with another key fails. | — |
| CT-29 (Phase 4) | **FAIL** (9 of 102 checks) | Tools, response formats, images and the efforts `low`, `medium` and `high` arrive as written, at a custom provider and at the built-in `openai`, streamed or not. Not so: `reasoning_effort` `none`, `minimal`, `xhigh` and `max` are replaced by other values, depending on the provider and the name of the model (8 checks), and a forced `tool_choice` is removed for one of the nine tested names (1 check). Neither is reported. | These forms stay closed in `internal/catalog/shapes.go`. If the owner opens them, a model with such a name never gets the capability (proposed; closed is what is built) |
| CT-30 (Phase 4) | Pass | One call, several calls and text before calls arrive whole, streamed or not, also with arguments that are no valid JSON. In an answer that is not streamed every call has the `index` 0. | — |

The numbers of checks for CT-01 to CT-28 are those of the Phase 1 run. Not tested: the passthrough prefixes of Azure, Bedrock and SageMaker, Bifrost's default timeouts, and everything that belongs to CT-15, CT-16 and CT-17.

---

## Appendix C. Bifrost fact register

These are the only statements about Bifrost that the BDRouter documents may assert. The numbering has gaps by design; there are 50 facts. For BF-01 to BF-72 every label means "read", never "run". What was seen when the pinned image ran is added to a fact as a note that starts with **Observed** ([section 1.3](#13-verification-labels-for-bifrost-statements)); the label itself does not change. BF-73 to BF-77 come from the contract tests ([C.8](#c8-facts-first-established-by-the-contract-tests)).

### C.1 Release and licence

| Id | Fact | Label |
|---|---|---|
| BF-01 | The latest stable release is gateway (transports) v2.9.2, dated 2026-12-18. It pins core v1.21.0, framework v1.18.0, governance plugin v1.12.8 and logging plugin v1.13.4. Modules are versioned independently; the Docker and NPX version is the transports version. | Verified (tag) |
| BF-02 | The whole repository is Apache-2.0: a single root `LICENSE` ("Copyright 2025 H3 Labs Inc."), no `NOTICE` file, no commercially licensed directory. A third-party notices file lists MPL-2.0 Go dependencies and OFL fonts. Section 6 of the licence grants no trademark rights. Forking, modifying, embedding and commercial hosting are permitted. Not legal advice. | Verified (main; identifier present at tag) |
| BF-03 | Enterprise is a closed module (`github.com/maximhq/bifrost-enterprise`) layered on at run time; there are no build tags. | Verified (main; identifier present at tag) |
| BF-04 | Images are distributed at `docker.io/maximhq/bifrost` and `ghcr.io/maximhq/bifrost` with tags `v<version>`. The image runs as uid 1000, uses port 8080, binds `0.0.0.0`, declares `VOLUME /app/data` and has a health check on `/health`. At Phase 0 the registry was not queried. Cosign signing exists only in the pipeline on `main`. **Observed** on 2026-12-24: `docker.io` and `ghcr.io` both serve v2.9.2 with the index digest `sha256:1d0a243bf1d1c3e52c4673e0b8a0fca937774c3172e46023d1b5865cde76352e`, for `linux/amd64` and `linux/arm64`. No signature was found: no cosign tag, no OCI referrer and no attestation in the image index, and the release workflows at the tag contain no image-signing step. Nothing was verified cryptographically. The checks are listed in `deploy/bifrost/README.md`. | Verified (main) for image properties; Unverified at Phase 0 for registry contents, digest and signing |
| BF-05 | The release cadence is fast: eight releases between 2026-11-06 and 2026-12-18, and a patch release contained breaking changes. The "supported versions" table in Bifrost's security policy is stale; only the latest minor version gets fixes. The unreleased v3.0.0 on `main` removes routing rules, changes SDK interfaces (the `Account` interface grows from 3 to 10 methods), plugin initialisation signatures and passthrough defaults. | Docs-only for the cadence; Verified (main) for the remainder |

### C.2 Open-source and Enterprise boundary

| Id | Fact | Label |
|---|---|---|
| BF-10 | Enterprise-only, never to be described as available: clustering, high availability and cross-node synchronisation; adaptive load balancing; circuit breaker; guardrails; role-based access control; admin API keys; SSO, OIDC and SCIM; audit logs; alerting; vault secret backends; access profiles; projects; business units; users and user-level governance; data access control; prompt deployments; branding; the Datadog, BigQuery, Kafka, Pub/Sub and Splunk connectors; Edge. | Enterprise-only (the boundary was Verified (main; identifier present at tag)) |
| BF-11 | Implemented in the open-source repository: virtual keys; teams and customers (simple shape); budgets and rate limits; weighted key selection; request-level fallbacks; retries with key rotation; semantic cache plugin; logging plugin and log store; Prometheus telemetry; OpenTelemetry plugin; custom providers; model catalogue and pricing overrides; prompt repository; MCP gateway; relays; asynchronous inference; webhooks (asynchronous-job events only); custom Go plugins (`.so`). | Verified (main; identifier present at tag) |

### C.3 Single-replica reality

| Id | Fact | Label |
|---|---|---|
| BF-20 | With a database-backed configuration store the open-source gateway is effectively single-replica. Configuration, virtual keys and budget and rate-limit counters live in process memory, are loaded at boot, and are refreshed only after a write handled by the same process. No cross-process synchronisation exists. Several replicas would each enforce full limits independently and overwrite each other's persisted usage. Bifrost's own documentation calls multi-node operation of the open-source gateway on PostgreSQL unsupported; the only documented multi-node pattern is identical, immutable, file-only `config.json` with restarts. | Verified (main) for the in-process behaviour; Docs-only for the multi-node statements |

### C.4 Governance: virtual keys, budgets, rate limits

| Id | Fact | Label |
|---|---|---|
| BF-30 | A virtual key has the form `sk-bf-<uuid>`. Over REST it is generated by the server and the caller cannot choose the value; only `config.json` can declare a value. A `config.json` value without the `sk-bf-` prefix is silently replaced by a generated one, and an unresolved environment reference silently skips the key: warnings only, and Bifrost still boots healthy. Changing the environment value is a rotation; the old value stays valid only for `client.vk_rotation_cooldown` (default 0). A virtual key is accepted in `x-bf-vk` (any value) or, when the value starts with `sk-bf-`, in `Authorization: Bearer`, `x-api-key`, `x-goog-api-key`, `api-key`, `xi-api-key` or `ocp-apim-subscription-key`. There is no fixed header precedence on the inference path: the last qualifying header wins. Values are stored reversibly and returned in plaintext by the admin API unless `?redact_values=true`. **Observed** on `sha256:1d0a243b…` with `source_of_truth: "config.json"`: a value without the prefix behaves as read. An unresolved reference behaves as read only on an existing database: a warning, a healthy start, and 401 for Core. On an **empty** database it **contradicts** the reading: Bifrost exits with code 1 on a foreign-key error, because it skips the key but still tries to store the key's provider configurations. **Observed** (CT-03, CT-21) on `sha256:1d0a243b…`: A value declared through an environment reference authenticates, as read. **Three points contradict the reading.** (1) Bifrost stores the reference and not its value, so a changed environment value is no rotation: the new value works at the start, the old one gives 401 at once, whatever the cooldown. When the declaration refers to a second variable and the first stays set, both values work until the cooldown ends. (2) On an existing database a value without the prefix goes on authenticating until `vk_rotation_cooldown` ends, and only then gives 401; on an empty one it is refused at once. (3) A value rotated through `/api` stays active after a restart, although the file declares another one, and the declared one is refused when the cooldown is over. Declaring a value that was never used recovers. | Verified (tag) |
| BF-31 | `client.enforce_auth_on_inference` (code default true on fresh deployments, although one documentation page says otherwise) makes a credential mandatory and answers 401 `virtual_key_required`. A direct provider key also satisfies it. **Observed** (CT-02) on `sha256:1d0a243b…`: 401 `virtual_key_required` without a credential, 401 `access_not_found` with an unknown one. `GET /v1/models` answers 200 with an empty list in both cases. | Verified (tag) |
| BF-32 | Budgets are US-dollar `float64` caps with no currency field and no BDT. Enforcement is a pre-check of `usage >= limit` on already-recorded usage; usage is added after the response in an asynchronous goroutine and flushed to the database every 10 seconds. There is no reservation or hold and no estimate of the incoming request, so concurrent requests overshoot. The idempotency of Bifrost's own accounting is in memory with a 5-minute lifetime. Rate limits behave the same way. A crash can lose about 10 seconds of counters. | Verified (main; identifier present at tag) |
| BF-33 | Provider configurations on a virtual key are deny-by-default (`allowed_models`, `key_ids`; empty means none). A virtual key used with a bare model name triggers weighted provider selection and automatically populated fallbacks. The empty-list meaning is selected by the top-level `version` key (section 7.3). **Observed** (CT-03, CT-24) on `sha256:1d0a243b…`: as read. A model or provider that is not on the key gives 403 (`policy_model_blocked`, `policy_provider_blocked`), and empty `key_ids` give 400 `no_key_supports_model`. With top-level `version: 1` an empty model list lets the request through. | Verified (main; identifier present at tag) |
| BF-34 | `client.enforce_vk_object_ownership` (default true) scopes stateful objects to the virtual key that created them. At the tag this covers files, batches, videos, containers, container files, cached contents and live sessions; "stored responses" appears only in the wording on `main`. | Verified (main); not compared with the tag except for the list of covered objects |

### C.5 Usage, cost and correlation

| Id | Fact | Label |
|---|---|---|
| BF-40 | Bifrost does **not** return its computed cost to the caller: no cost header and no cost in `extra_fields`. `usage.cost` in a response exists only when the upstream provider reported one. The computed cost (`float64` US dollars, from a remotely synchronised price sheet) goes only to the logs table, governance counters, Prometheus and traces. | Verified (main; identifier present at tag) |
| BF-41 | Usage tokens **are** returned inline. Chat and text: `usage{prompt_tokens, completion_tokens, total_tokens, prompt_tokens_details{cached_read_tokens, cached_write_tokens, cached_tokens, …}, completion_tokens_details{reasoning_tokens, …}}`. `prompt_tokens` is gross: it includes cache-read and cache-write tokens. Reasoning tokens are billed inside output. The Responses API uses `input_tokens` and `output_tokens` with the same conventions. **Observed** (CT-04, CT-18) on `sha256:1d0a243b…`: as read, and `prompt_tokens` is gross. `cached_read_tokens`, `cached_write_tokens` and `reasoning_tokens` are absent when they are 0. When the provider reports no usage, `usage` is `null`; reported zeros give an object. Embeddings report only prompt and total tokens. | Verified (main; identifier present at tag) |
| BF-42 | Streaming: for OpenAI-wire providers Bifrost forces `stream_options.include_usage=true` upstream and emits one final synthetic chunk carrying `usage`. Other providers' converters feed the same mechanism but were not read line by line. A normally completed stream whose provider sent no usage yields a final chunk with zero tokens: `total_tokens == 0` on success means "usage unknown", not "free". Native streams carry a `: heartbeat` comment line about once per second. Chat and text streams end with `data: [DONE]`; after an error chunk `[DONE]` is suppressed. **Observed** (CT-05) on `sha256:1d0a243b…`: forced usage reporting, `: heartbeat` about every 1,000 ms and `[DONE]` are as read. The usage is **not** in a chunk of its own: exactly one chunk carries it, the last before `[DONE]`, together with the finish reason. Missing usage gives `{"total_tokens": 0}`, which can be told from reported zeros. Before the first upstream chunk the caller gets neither headers nor a heartbeat; during a later silence the heartbeats go on. A failed stream ends without usage and without `[DONE]`. | Verified (tag) for forced usage reporting, heartbeat and `[DONE]`; Verified (main) for the zero-usage behaviour; Unverified for all non-OpenAI-wire converters |
| BF-43 | `extra_fields` (on native `/v1` routes, in the body by default) carries `routing_info{provider, model, key (name), is_fallback, primary_*, server_side_fallback_model}`, latency and cache debug data. Errors carry `extra_fields.error_type` with the fault-domain prefixes `caller_`, `policy_`, `provider_` and `bifrost_` and, on Bifrost-ended streams, `billed_usage`. Setting `client.extra_fields_placement="headers"` drops `billed_usage`. HTTP 402 and 429 can come from either Bifrost governance or the provider; `is_bifrost_error` is false on governance refusals. **Observed** (CT-04, CT-06, CT-09, CT-18, CT-23, CT-27) on `sha256:1d0a243b…`: **contradicts the reading in part.** Only refusals of the governance (`policy_*`, `caller_model_*`) and `provider_credentials_exhausted` carry an `error_type`. An error passed on from the provider, a failed connection (`error.type` `provider_connection_failed`, 502), a timeout (`request_timed_out`, 504), a full queue and Bifrost's own 400 have none. `is_bifrost_error` is true on timeouts and on a full queue. `billed_usage` comes only with the stream idle timeout. An error in a running stream is one `data:` event with a `status_code`; the HTTP status stays 200. `routing_info` held provider, model, key name and the requested provider and model, and no `is_fallback`. Bifrost relays the provider's error text and `Retry-After`. On an answer the provider's own request id replaces Core's in `x-request-id`. | Verified (tag) for placement, the `error_type` vocabulary and the `billed_usage` field; Verified (main) for the remainder |
| BF-44 | A caller-supplied `x-request-id` becomes the Bifrost request id, is echoed as `x-bifrost-request-id`, and is the primary key of the log row. Duplicate ids are silently dropped, and concurrent duplicates collide in memory. Fallback attempts get their own rows linked by `parent_request_id`. There is no client-facing idempotency feature. **Observed** (CT-04, CT-10) on `sha256:1d0a243b…`: the echo in `x-bifrost-request-id` is as read, on answers, errors and refusals. **Duplicates are not always dropped:** when a request ends after the row of a later request with the same id was written, it overwrites the tokens of that row while the metadata stays. The dropped-log counter counts no duplicate. | Verified (tag) |
| BF-45 | `GET /api/logs/{id}` and `GET /api/logs?...` return tokens (the `token_usage` JSON is the complete record; the denormalised columns are lossy), a cost breakdown, status, retries and the fallback index. Log writes are asynchronous, batched (5 s by default) and droppable. Rows can be re-priced in place (`POST /api/logs/recalculate-cost`), bulk deleted, and expire by retention. Logs are evidence, not a ledger. **Observed** (CT-07, CT-25) on `sha256:1d0a243b…`: the routes and the token fields are as read. All 60 measured rows were readable at most 5.0 s after the end of the request (median 3.0 s). A row carries the time at which its request started. For a custom provider no cost was computed. The filter `metadata_purpose` takes one value or a JSON array; a filter with a misspelled name is ignored without an error (CT-25). | Verified (tag) for the routes; Verified (main) for the content |
| BF-46 | Client disconnect: Bifrost detects it and by default cancels the upstream call, then emits a 499 `request_cancelled` error whose `billed_usage` holds provider-reported usage topped up by a local tokenizer estimate (flagged `usage.estimation`). The estimate needs the logging plugin, covers chat, text and responses streams only, and counts the first choice only. It is skipped when the datasheet marks the model's cancel billing as none and when no chunk had been received; it uses OpenAI tokenizers unless `client.usage_estimation_tokenizers` is configured; a cancelled-stream evidence row may carry no tokens. A disconnected caller can see this only through logs. On streams, deadline (504 `request_timed_out`) and idle-timeout cases deliver `billed_usage` inline while the caller is still connected; `billed_usage` is attached only from stream-accumulated usage. A per-provider `on_client_disconnect {unary, stream}` setting with the values `cancel`, `complete` and `complete_if_billed` exists (new in v2.9.2). Unary cancels and timeouts, and provider-failed streams, record no usage. **Observed** (CT-08, CT-09, CT-19, CT-22, CT-26) on `sha256:1d0a243b…`: the cancel path is as read. The upstream call ended within about 0.5 s; the row has the status `cancelled` and either the provider's own usage, unchanged, or a flagged estimate, **also with content logging disabled**. The estimate was up to 22 tokens above the delivered output. An early or unary disconnect leaves a row without tokens. **The timeout path contradicts the reading:** the request timeout ends a stream only before the provider's response headers, as a 504 without usage; a stream with headers and no chunk ends as HTTP 500 without type and usage; the idle timeout after output does carry `billed_usage`, in an error event that has `is_bifrost_error` true and neither `status_code` nor `error.type`. Silence after the finish reason ends as a success with `total_tokens` 0. | Verified (tag) for the cancel and timeout path, the estimator and `on_client_disconnect`; whether the estimate still works with content logging disabled is Unverified (CT-22) |
| BF-47 | Retries are per provider (`network_config.max_retries`, default 0), with failure classification and key rotation. Fallbacks are sequential `provider/model` strings in the body field `fallbacks`. Streams retry or fall back only before the first real output. One logical request can cause several upstream calls. The serving route is reported in `extra_fields.routing_info` and in `x-bifrost-routing-info-*` headers; retry detail exists only in logs. With the default `max_retries=0` an exhausted platform key surfaces as the raw upstream 401, 402 or 403. **Observed** (CT-12, CT-24) on `sha256:1d0a243b…`: retries follow 429, 5xx and broken connections, not other 4xx, and leave one log row with the count. **Key rotation comes on top of `max_retries`:** with 2 keys and `max_retries` 1 the provider was called 3 times; by the source the bound is `max_retries` + number of keys. With `max_retries` 1 and one key an exhausted key gives 502 with `provider_credentials_exhausted` and `error.type` `upstream_credentials_exhausted`. The raw 401, 402 or 403 comes with `max_retries` 0, as read, and also when two keys are both refused. A timeout is not retried. | Verified (tag) for the `max_retries` default; Verified (main) for the remainder |
| BF-48 | A provider-reported `usage.cost > 0` overrides catalogue pricing unless `ignore_provider_cost=true`, and the shared OpenAI-compatible handler copies `usage.cost` from any upstream. Custom providers get no catalogue pricing by inheritance. **Observed** (CT-07, CT-23) on `sha256:1d0a243b…`: `usage.cost` of the provider reaches the caller as an object with `total_cost`, whatever `ignore_provider_cost` says; the setting affects only the logged cost. | Verified (main; identifier present at tag) |

### C.6 API surface, authentication and deployment

| Id | Fact | Label |
|---|---|---|
| BF-50 | One listener serves inference (`/v1/*` and drop-in prefixes such as `/openai`, `/anthropic`, `/genai`), the `/api` management API, the dashboard, `/metrics`, `/health`, MCP and relays. No flag disables the dashboard; there is no separate admin port; there is no TLS. | Verified (main; identifier present at tag) |
| BF-51 | Native inference routes: `POST /v1/chat/completions`, `/v1/completions`, `/v1/responses`, `/v1/embeddings`, `/v1/rerank`, `/v1/audio/speech`, `/v1/audio/transcriptions`, `/v1/images/generations` (and edits and variations), `GET /v1/models`; plus batches, files, containers, videos, and realtime over WebSocket; also `/v1/decisions` and `/v1/ocr`. There is no `/v1/moderations`. Per-provider support varies; the documentation's capability matrix is stale in places. | Verified (main; identifier present at tag) |
| BF-52 | 42 built-in provider identifiers on `main` (among them openai, azure, anthropic, bedrock, vertex, gemini, mistral, groq, cohere, deepseek, xai, openrouter, ollama, vllm, perplexity, cerebras, fireworks, huggingface). Not compared with the tag. A custom provider is a named instance over a base type (openai, anthropic, gemini, bedrock, cohere, huggingface, replicate, typesafe) with its own base URL; it can be created at run time through `POST /api/providers`, with keys added in a second call. Models are addressed as `provider/model`. | Verified (main) |
| BF-53 | Open-source admin authentication is one admin username and password (Basic, Bearer with base64 of `user:pass`, or a session cookie). With a configuration store but no auth configuration, a setup token locks `/api`. With **no** configuration store there is no admin authentication at all. | Verified (tag) |
| BF-54 | Configuration: `config.json` and/or a database configuration store (SQLite by default, or PostgreSQL). Log store: SQLite, PostgreSQL (16 or newer enforced) or ClickHouse. Bifrost runs its own migrations into un-prefixed tables with no schema option, so it needs its own database. Secrets are given as `env.VAR` references. At-rest encryption (AES-256-GCM) is opt-in through `BIFROST_ENCRYPTION_KEY`; without it secrets are stored in plaintext; the key cannot be rotated without wiping the database. `config.json` is not validated against the published schema at start (read at the tag). **Observed** on `sha256:1d0a243b…`: without `BIFROST_ENCRYPTION_KEY` Bifrost starts healthy, stores the virtual key with the status `plain_text` and logs no warning; the source has a warning for an empty key, but the start-up code does not reach it. A file with unknown or misplaced keys also starts healthy without a warning. In CT-28 the columns for keys are encrypted when the encryption key is set, and environment references are stored as references. A start with another encryption key exits with code 1. CT-01 confirms PostgreSQL for both stores. | Verified (tag) for the store configuration shape and environment references; Verified (main) for the remainder |
| BF-55 | Caller-controlled headers change behaviour: `x-bf-vk`, `x-bf-direct-key`, `x-bf-api-key(-id)`, `x-bf-eh-*`, `x-bf-dim-*`, `x-bf-lh-*`, `x-bf-cache-*`, `x-bf-session-*`, `x-bf-send-back-raw-*`, `x-bf-disable-content-logging`, `x-bf-async-*`, `x-request-id`, `traceparent` and `baggage`, and session headers of coding tools; plus the body field `fallbacks`. **Observed** (CT-11, CT-20, CT-22) on `sha256:1d0a243b…`: most of these take effect with the template, among them `x-bf-eh-*` (sent on to the provider), `x-bf-api-key(-id)`, `x-bf-lh-*`, the session headers and the field `fallbacks`. Without effect with the template: the direct key, the raw-body and content-logging overrides, `x-bf-cache-*` and `x-bf-async`. **The list is not complete:** `x-bf-compat`, `x-bf-passthrough-extra-params` and `x-model-provider` also have an effect, and `x-bf-prompt-cache-auto-inject` and `x-bf-parent-request-id` were read at the tag. Bifrost drops unknown body fields without a report. | Verified (main; identifier present at tag) |
| BF-56 | Direct keys (a provider key supplied per request): `client.allow_direct_keys` (default false) plus the header `x-bf-direct-key: true` plus the raw key in `Authorization`, `x-api-key` or `x-goog-api-key`. Only for providers with a single-string API key. It applies to the first provider only; fallbacks run on stored gateway keys. A direct key alone satisfies inference authentication with no virtual-key restrictions; with a virtual key, governance still applies and charges catalogue cost. The stored-key alternative is `provider_configs[].key_ids` on a virtual key. | Verified (tag) |
| BF-57 | Plugins have a rich hook interface: a transport pre-hook and a pre-request hook can reject; a post-request hook sees final usage and can calculate cost. The open-source gateway loads only Go `.so` plugins. The stock image is statically linked, so custom plugins need a self-built dynamic binary with the identical Go toolchain (1.27.4). There is no WebAssembly runtime. An undocumented compile-in route exists. | Verified (main; identifier present at tag) |
| BF-58 | Embedding the Go SDK (`github.com/maximhq/bifrost/core`, Go 1.27.4) is possible but loses all HTTP transport features, and its interfaces are changing between v2.9.2 and `main`. | Verified (main; identifier present at tag) |
| BF-59 | The semantic cache needs a vector store (Redis with search, Weaviate, Qdrant, Pinecone, pgvector or chromem). Plain Valkey without a search module does **not** work. The cache is opt-in per request and isolated per virtual key by default. A hit replays the original usage tokens. | Verified (main; identifier present at tag) |
| BF-60 | The pricing datasheet is fetched from the vendor-hosted URL `https://getbifrost.ai/datasheet` with a 24-hour synchronisation. There is no embedded copy. Other default outbound calls: model parameters, the MCP library, the announcements feed. See BF-72 for the boot requirement. **Observed** on `sha256:1d0a243b…`, and read at the tag: this list is incomplete. For a declared built-in provider Bifrost requests the provider's model list (`GET /v1/models`) with the platform key at start, and announces a periodic refresh, by default every hour (`framework.pricing.live_models_sync_interval`, 3600 seconds; `0` turns off the refresh, not the request at start). A custom provider whose `allowed_requests` leaves out `list_models` is skipped. The template declares only a custom provider without `list_models`, so none of these requests is made by it. | Verified (main; identifier present at tag) |
| BF-61 | Outbound webhooks exist only for asynchronous-job events; there is no per-request usage webhook. **Observed** (CT-11, CT-22) on `sha256:1d0a243b…`: `POST /v1/async/chat/completions` is open with the same virtual key, and the answer is stored in `async_jobs` with content logging disabled. | Verified (main; identifier present at tag) |
| BF-62 | Vendor performance claims (about 11 to 59 microseconds of overhead at 5,000 requests per second against mocked upstreams). | Unverified |
| BF-63 | The compatibility plugin is open source and on by default when its flags are omitted. It may convert chat requests to the Responses API, drop parameters that the vendor model-parameters datasheet marks unsupported (including `max_completion_tokens`) and rewrite parameter values. Drops are reported in `extra_fields.dropped_compat_plugin_params` and conversions in `extra_fields.converted_request_type`. **Observed** (CT-20) on `sha256:1d0a243b…`: with every flag `false` the plugin drops and converts nothing, and a forced drop or conversion is reported as read, except that an error of the provider hides the report. The header `x-bf-compat: true` switches the plugin on for one request although the flags are `false`, and `should_convert_params` lowers a cap to the datasheet's maximum without a report. **The plugin is not the only place where parameters change.** The converter for the OpenAI wire format raises an output cap below 16 to 16 (`MinMaxCompletionTokens`, read at the tag), and for reasoning models that it knows by name (observed for `o3` on the built-in provider) it removes `temperature`, `top_p`, `logprobs` and `top_logprobs`. Neither is reported. **Observed** (CT-29, 2026-12-25), without a report either: for `reasoning_effort` the built-in `openai` gets `high` in place of `xhigh` and `max`, a custom provider gets `xhigh` in place of `max`, `minimal` becomes `low` for all but two of the tested names, and `none` becomes `minimal` or `low` for some names. A `tool_choice` that forces a call is removed for one of the nine tested names; by the source the rule covers a few more names. | Verified (tag), by reading; executed in Phase 1, see the note |
| BF-64 | `source_of_truth` is a top-level `config.json` key. `split` (the default) merges file sections into the database configuration store by hash and keeps database-only rows and dashboard or API edits. `config.json` makes every section present in the file authoritative at each start: out-of-band edits are reverted and removed providers, keys and virtual keys are pruned. **Observed** (CT-21) on `sha256:1d0a243b…`: edits of the admin password, client settings, a provider and a virtual key were reverted, and added entries pruned, also in sections that the file declares as empty. Additions to a section that the file lacks survive. **Exceptions that contradict the reading:** changed datasheet URLs under `framework.pricing` stay, because Bifrost compares only a hash of the file's values; a key value rotated through `/api` stays (BF-30). Skills and prompt folders stay as well; the template has no section for them. | Verified (tag) |
| BF-65 | Timeout defaults: provider `default_request_timeout_in_seconds` is 300, the stream idle timeout is 120 s, `max_retries` is 0. The request timeout does not bound a stream's total duration. **Observed** (CT-26) on `sha256:1d0a243b…`: with explicit values of 120 s and 60 s the timers fired at 120.0 s and 60.0 s, and each call has its own request timeout. A stream that keeps sending is not ended by the request timeout. The defaults were not executed. | Verified (tag) |
| BF-66 | Bifrost can fetch customer-supplied content URLs (for example image URLs) from its own network position for providers that need inline data. This is a server-side request forgery surface unless the caller of Bifrost forbids `http` and `https` content URLs. | Verified (main; identifier present at tag) |
| BF-67 | `GET /api/logs/dropped` exists. A log row is written only after the request completes; "no row" can mean not finished, dropped or never arrived; a row in status `processing` is not evidence. **Observed** (CT-07, CT-13, CT-25) on `sha256:1d0a243b…`: the lookup of a running request gives 404; the status `processing` was never seen. The counter has the fields `dropped_requests` and `dropped_during_maintenance`, lives in memory and is 0 after a restart. Rows lost when the process is killed are not counted. Both bounds of a time window are inclusive, a `limit` above 1000 gives 400, and a malformed `start_time` is ignored without an error. | Verified (tag) for the routes; field content read on `main` |
| BF-68 | A header value that starts with `sk-bf-` (case-insensitive) is never treated as a direct key; it is consumed as a virtual key instead. A request served by a direct key reports the key id `header-provided` in the routing information. A direct key alone, with no virtual key, satisfies inference authentication. | Verified (tag) |
| BF-69 | Admin authentication is configured with `governance.auth_config {admin_username, admin_password, is_enabled: true}`; the top-level `auth_config` is deprecated; without `is_enabled: true` authentication is treated as disabled. Basic and Bearer-base64 run a bcrypt comparison on every request; `POST /api/session/login` gives a session cookie. Basic does not grant the local-admin flag. **Observed** (CT-25) on `sha256:1d0a243b…`: the session cookie works for `/api/logs` and survives a restart. While PostgreSQL is away a valid session gets 401 and a login 500. | Verified (tag) |
| BF-70 | `feature_flags.flags.warp.enabled: false` exists. The announcements feed has **no** `config.json` switch in v2.9.2: only `PUT /api/rss/settings {"enabled": false}`, stored in the configuration store. The feed is fetched only when `GET /api/rss/items` is called, which the dashboard does. **Observed** (CT-21) on `sha256:1d0a243b…`: a flag that is set in the file is locked: a change through the API gives 409. | Verified (tag) |
| BF-71 | Omitting a built-in provider's `passthrough` block forwards every passthrough route; `"passthrough": {"allowed_routes": []}` forwards none; custom providers forward none by default. **Observed** (CT-14) on `sha256:1d0a243b…`: the empty list refuses with 403 `passthrough_route_not_allowed` for openai, anthropic, gemini, elevenlabs and runware, and a custom provider without the block forwards nothing, as read. **It contradicts the reading for `/chatgpt_passthrough`:** with a built-in `openai` declared, Bifrost selects its stored key and connects to `chatgpt.com`, whatever `base_url` says; the policy exempts routes with a fixed host (read at the tag). Only the attempt was seen, because the test network has no egress. The native file routes, for example `/openai/v1/files` and `/v1/files`, are no passthrough routes and reach the provider in spite of the empty list. Azure, Bedrock and SageMaker were not tested. | Verified (tag) |
| BF-72 | Both the pricing datasheet and the model-parameters datasheet must be reachable on first boot with an empty database; otherwise the boot is fatal. Their content also drives compatibility parameter handling and cancel-billing behaviour, so a vendor-side change can alter what Bifrost sends upstream within the synchronisation interval. `framework.pricing.pricing_url` and `framework.pricing.model_parameters_url` can be pinned from `config.json`; `framework.pricing.mcp_library_sync_interval: 0` disables that synchronisation; `framework.pricing.live_models_sync_interval` exists. **Observed** (CT-01) on `sha256:1d0a243b…`: as read. A first start on an empty database without either file exits with code 1; a later start without both is healthy. Pinned `file://` copies are loaded. | Verified (main; identifier present at tag) |

### C.7 What "Unverified" still covers

For clarity, these items carry no stronger label than **Unverified** anywhere in the BDRouter documents:

- the vendor's performance figures (BF-62);
- the origin of the v2.9.2 image in the cryptographic sense: its digest is recorded, but no signature was found that could be checked (BF-04);
- all behaviour of converters for providers that do not use the OpenAI wire format (Anthropic, Gemini, Bedrock and others), for both usage reporting and output-cap handling;
- everything a real provider does differently from the mock provider of the contract tests (CT-17).

### C.8 Facts first established by the contract tests

These facts were observed by running `sha256:1d0a243b…` on 2026-12-24. Where a cause was read as well, the text says so.

| Id | Fact | Label |
|---|---|---|
| BF-73 | **Response surface.** Answers carry provider response headers and several `x-bifrost-*` headers; a non-streamed body also carries `extra_fields.provider_response_headers`. `extra_fields_placement: "headers"` removes the routing information from the body. `store: false` (`openai_config.disable_store`) is sent only by the built-in `openai` provider. | Observed (CT-04, CT-20, CT-23) |
| BF-74 | **Overload.** With `client.drop_excess_requests: true` and a full queue Bifrost answers 503 with `error.type` `request_dropped`, `is_bifrost_error` true and no `error_type`, and sends nothing to the provider. Without the setting the request waits and nothing signals it. | Observed (CT-27) |
| BF-75 | **Without PostgreSQL** inference goes on answering 200. `/health` answers 503, at once when the database is stopped and after about 10 s when it does not respond. Log rows are lost and counted, a valid admin session gets 401 and a login 500. Bifrost recovers without a restart. | Observed (CT-25, CT-27) |
| BF-76 | **Stop and crash.** On SIGTERM Bifrost takes no new connection, finishes the requests in flight, streams included, and loses no log row; the clean-up afterwards is limited to 30 s (read at the tag). A kill breaks the requests in flight and loses the rows of up to one log batch without counting them. The configuration persists in both cases. | Observed (CT-13) |
| BF-77 | **A negative token count ends the process.** A non-streamed chat answer with a negative `prompt_tokens` or `completion_tokens`, or an embeddings answer with a negative prompt count, makes the built-in telemetry plugin panic (`counter cannot decrease in value`). The process exits with code 2, all other requests in flight break, and no row is written for the request. Streams, and negative cached or reasoning counts, do not cause it. With the plugin switched off (`{"name": "telemetry", "enabled": false}`) the process goes on and passes the negative count to the caller. The template switches it off since Phase 2. | Observed (CT-13) |
