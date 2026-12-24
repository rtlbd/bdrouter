# BDRouter — Architecture

| | |
|---|---|
| **Status** | Draft for owner review |
| **Phase** | 0 (architecture planning); Phase 1 is in progress |
| **Date** | 2026-12-20; Phase 1 notes added 2026-12-24 |
| **Related** | [PRD](./PRD.md) · [Database schema](./DATABASE_SCHEMA.md) · [API specification](./API_SPECIFICATION.md) · [Billing design](./BILLING_DESIGN.md) · [Security](./SECURITY.md) · [Development roadmap](./DEVELOPMENT_ROADMAP.md) |

## Purpose and scope

This document describes the system architecture of BDRouter, a unified AI model gateway and marketplace built by Route Technologies and aimed first at customers in Bangladesh who pay in Bangladeshi taka (BDT). It records what exists in the repository today, the architecture decisions taken in Phase 0, how the components fit together, how one customer request travels through the system, and how BDRouter integrates the open-source Bifrost gateway. It is a design document: apart from the Phase 1 foundation listed in [section 11.1](#111-proposed-layout), nothing described here has been built, no server, domain, hosting environment or payment gateway exists, and every statement about Bifrost is labelled with how it was verified.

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

Phase 1 has begun since then. Its foundation (commit `de56e7e`, 2026-12-24) adds the first code, configuration and development environment; [section 11.1](#111-proposed-layout) shows what exists. There is still no deployment. Where the foundation settled or contradicted something in this document, the section concerned says so.

The technology stack was fixed by the owner: a Go backend, Vue 3 with TypeScript for the frontends, PostgreSQL, Valkey (an open-source in-memory data store compatible with the Redis protocol), Bifrost OSS (the open-source edition of the Bifrost gateway) as the AI gateway, and Docker.

### 1.2 Identifiers used in this document

The seven documents share a small set of identifier families so that a decision, a fact or a test can be referred to precisely.

| Prefix | Meaning | Home |
|---|---|---|
| ADR-01 … ADR-32 | Architecture decision records | [Section 5](#5-architecture-decision-records) of this document |
| BF-01 … BF-72 | Bifrost facts: the only statements about Bifrost that the documents may assert. The numbering has gaps; there are 45 facts | [Appendix C](#appendix-c-bifrost-fact-register) |
| CT-01 … CT-28 | Bifrost contract tests: executable checks that turn a fact that was only read into a fact that was tested | [Appendix B](#appendix-b-bifrost-contract-tests) |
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

Where the label for a fact was established only for part of the fact (for example the route exists at the tag, but the content of its response was read on `main`), this document gives the label per part. Where no label had been established for a part, this document uses the weaker label **Verified (main)** rather than a stronger one.

Since Phase 1 the pinned image can be run. A fact that execution confirms or contradicts keeps its Phase 0 label, which describes how it was read, and gains a note that starts with **Observed**. Every such note in this document refers to `maximhq/bifrost` v2.9.2 with the image digest `sha256:1d0a243bf1d1c3e52c4673e0b8a0fca937774c3172e46023d1b5865cde76352e`, shortened to `sha256:1d0a243b…` after this point, and to 2026-12-24 unless another date is given. An observation made while the foundation was built is not a contract-test result and does not replace one.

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
  worker --> vk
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
| Customer browser | `web` static application, then `bdrouter api` | HTTPS, JSON | Session cookie plus a CSRF (cross-site request forgery) token header. |
| Staff browser | `admin` static application, then `bdrouter admin` | HTTPS, JSON | A separate listener that the public proxy does not route by default. |
| `bdrouter edge` | Bifrost | Private HTTP | Native routes only: `POST /v1/chat/completions` and `POST /v1/embeddings` for customer requests, plus `GET /health` and the per-profile canary behind its readiness check. Every header is written by Core; see [section 7.2](#72-routes-and-headers-core-uses). |
| `bdrouter worker` | Bifrost `/api` and the inference routes | Private HTTP | Read-only evidence and health calls with a session cookie; platform-initiated probes and drift checks with the profile key, marked `x-bf-lh-purpose`; see [section 7.2](#72-routes-and-headers-core-uses). |
| Core | PostgreSQL database `bdrouter` | PostgreSQL protocol | Core's own database. |
| Core | Valkey | Valkey protocol | Rate-limit counters, a sealed authentication cache, concurrency leases and wake-up hints. Never money. |
| Bifrost | PostgreSQL database `bifrost` | PostgreSQL protocol | Bifrost's own configuration and log store. |
| Bifrost | AI providers | HTTPS | Egress restricted to provider hosts (and a datasheet mirror, if one is used; today the datasheets are mounted files, see section 7.3). |
| `bdrouter api` | Payment gateway | HTTPS egress | Later. No gateway is chosen or assumed (OD-04). |
| Payment gateway | `bdrouter api` at `/webhooks/payments/{provider}` | HTTPS | Later. Needs a public HTTPS origin, which does not exist today. |
| Core | Mail provider | To be decided | Later. No provider or sender domain is chosen (OD-12). Development uses a local mail catcher. |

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

### ADR-07 — Core prices every request itself

- **Decision.** Core computes the provider cost and the customer price of every request from the usage tokens, using its own decimal price book. It never uses Bifrost's cost and never uses a `usage.cost` value reported by a provider.
- **Rationale.** Bifrost's computed cost never reaches the caller (BF-40 [Verified (main; identifier present at tag)]). A provider-reported `usage.cost` overrides Bifrost's catalogue pricing and is copied from any OpenAI-compatible upstream (BF-48 [Verified (main; identifier present at tag)]), so it is a value an upstream can set arbitrarily. Usage tokens, by contrast, are returned inline (BF-41 [Verified (main; identifier present at tag)]).
- **Consequences.** BDRouter must maintain two versioned price lists: what it pays each provider and what it charges customers. A price dimension that the price book cannot express means the model is not listed. The formulas are in [Billing design](./BILLING_DESIGN.md).

### ADR-08 — Reserve, dispatch, settle, with a hard output cap

- **Decision.** Every billable request follows three steps in PostgreSQL: reserve an upper bound of its cost, dispatch it, then settle on actual usage. Core computes one effective output cap and always sends exactly one field upstream to enforce it, `max_completion_tokens`. The number of choices `n` is always 1. The adapter fails the attempt as a gateway fault if the gateway reports that it dropped a token-limit parameter or converted the request to another type. A model may be listed only if its cap has been verified against the real provider (`provider_models.cap_verified`, set by CT-17 and protected by CT-20).
- **Rationale.** A prepaid wallet is only safe if the worst case of a request is known before it is sent. The output cap is what bounds the worst case. Bifrost's compatibility plugin is on by default and can drop `max_completion_tokens` or convert a chat request to another API (BF-63 [Verified (tag)]), which would silently remove the bound; the deployment profile switches it off and the adapter checks for it anyway.
- **Consequences.** Customers always have an output cap, either their own or a default. A request whose worst case the wallet cannot cover is refused with HTTP 402 rather than sent. Models whose provider does not honour the cap cannot be offered.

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

### ADR-13 — Positive allow-list for headers and body

- **Decision.** Core builds the upstream request from scratch. No customer header is forwarded. Body fields are validated against a per-endpoint allow-list and unknown fields are rejected with HTTP 400 `unsupported_parameter`. Content URLs must be `data:` URIs in v1; `http` and `https` content URLs are rejected. Responses are re-encoded by Core (ADR-04): `extra_fields`, `usage.cost`, `x-bifrost-*` headers and provider headers never reach customers, and error messages are written by Core.
- **Rationale.** Many request headers and the body field `fallbacks` change gateway behaviour (BF-55 [Verified (main; identifier present at tag)]). Bifrost can fetch customer-supplied content URLs from its own network position (BF-66 [Verified (main; identifier present at tag)]), which would be a server-side request forgery surface inside the private network. A deny-list would miss whatever the next gateway release adds; an allow-list does not.
- **Consequences.** New upstream parameters are unavailable until Core adds them. Customers cannot reference images by URL in v1. The per-endpoint allow-list is in the [API specification](./API_SPECIFICATION.md).

### ADR-14 — Explicit `provider/model`, no fallbacks

- **Decision.** In v1 Core always sends an explicit `provider/model` and never sends `fallbacks`. Bifrost's same-provider retries stay enabled with a small `max_retries` (1 is recommended). Cross-provider fallback chains, authored by Core and priced by the route that actually served, are Later.
- **Rationale.** A bare model name makes Bifrost choose a provider by weight and add fallbacks on its own (BF-33 [Verified (main; identifier present at tag)]). Different providers have different prices, so a request priced for one route could be served by another. One logical request can already cause several upstream calls through retries (BF-47 [default `max_retries` Verified (tag); remainder Verified (main)]).
- **Consequences.** If the single route of a model is down, the model is down. Earlier attempts inside a Bifrost retry may be billed by the provider; that cost is absorbed and made visible in reconciliation.

### ADR-15 — Usage source hierarchy

- **Decision.** Settlement uses the best available source of usage, in this order: `provider_reported` (usage returned inline) > `gateway_reported` (a Bifrost log row carrying provider usage) > `gateway_estimated` (Bifrost's tokenizer estimate) > `core_estimate` (Core's own estimate from what it relayed) > `none`. The source is stored on every usage record. An estimated source may be charged in three cases only: a customer-initiated termination; a success that arrives with zero usage; and a stream that Bifrost itself ended on its deadline or idle timeout and whose inline `billed_usage` is marked estimated (a charging-policy row the owner confirms under OD-03). An estimated charge is flagged `estimated = true` and is capped by the hold. After a Core crash or a Core backstop timeout a request may be captured only from provider-reported usage found in gateway evidence (`gateway_reported`); estimate-only evidence is never charged in these cases: the hold is released or expired, the cost is absorbed and a reconciliation item is opened.
- **Rationale.** Inline usage is the provider's own count. Everything else is progressively weaker evidence, and a customer should be able to see when a charge rests on an estimate.
- **Consequences.** Every usage record says where its numbers came from. Some provider cost is absorbed when no chargeable evidence exists.

### ADR-16 — Disconnects: drain by default

- **Decision.** Non-streaming requests, and streams before the first output chunk, are always drained: when the customer disconnects, Core keeps the gateway call open to completion (bounded by the output cap and the maximum duration) and settles on exact inline usage. For streams after the first chunk the policy is set per upstream model: `on_disconnect = drain` (the default) or `cancel`. `cancel` is an explicit per-model opt-in, allowed only when `provider_models.cancel_billing` has been verified as `partial` or `none`; the default `unknown` forces drain.
- **Rationale.** When a caller disconnects, Bifrost records no usage for non-streaming calls and nothing for streams that had not yet produced a chunk, and its estimate for cancelled streams is conditional (BF-46 [Verified (tag); whether the estimate survives disabled content logging is Unverified]). Cancelling in those cases would let a customer cause provider cost and pay nothing.
- **Consequences.** Drain bills output the customer did not receive; the amount is exact and bounded by the cap. Cancel bills an estimate. Which of the two the owner prefers per model is owner decision OD-02.

### ADR-17 — The reservation row is the single settlement gate

- **Decision.** Every close of a reservation is one compare-and-set update on the reservation row. Only the transaction that wins the row may touch the wallet and the ledger. The allowed transitions are `held → captured`, `held → released`, `held → expired` (by the sweeper, when no terminal evidence exists) and `expired → captured` (a late capture). One request produces at most one capture: the usage record's primary key is the `request_id` and the ledger idempotency key is `usage:<request_id>`. Settlement is delivered by three layers in order: inline settlement, the deferred settlement worker, the sweeper. The worker performs deferred settlement, the recovery of holds whose lease has lapsed, and late captures; the sweeper only expires holds that are past `expires_at` with no terminal evidence.
- **Rationale.** Several actors can try to close the same request: the request handler, the worker after a crash, the sweeper after expiry, and late evidence. A single conditional update makes the race harmless, because exactly one of them changes the row.
- **Consequences.** Settlement is idempotent by construction. A property test over the interleavings of these actors is an exit criterion of Phase 2.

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

- **Decision.** Valkey holds rate-limit counters, a sealed authentication cache (entries carry a message authentication code written by Core and live at most 30 seconds), concurrency leases and wake-up hints. Losing or corrupting Valkey must not lose or create money or grant access. The eviction policy is `maxmemory-policy volatile-lru`; every cache key has a time to live; concurrency slots are leases with an expiry that the owning request refreshes.
- **Rationale.** An in-memory store can be flushed, evicted or poisoned. Anything that must be right goes to PostgreSQL.
- **Consequences.** When Valkey is unavailable, Core falls back to a conservative in-process limiter and authenticates against PostgreSQL. Throughput drops; correctness does not.

### ADR-19 — PostgreSQL: one server, two databases, separate roles

- **Decision.** One PostgreSQL server hosts two databases: `bdrouter`, owned and migrated by Core, and `bifrost`, owned and migrated by Bifrost. There are no cross grants. Core never reads or writes Bifrost tables; evidence is fetched through Bifrost's HTTP logs API. PostgreSQL 16 or newer is required. The database clock (`now()`) is the authority for every expiry and effective-date decision.
- **Rationale.** Bifrost runs its own migrations into un-prefixed tables with no schema option, so it needs a database of its own, and it enforces PostgreSQL 16 or newer for its log store (BF-54 [store configuration shape and environment references Verified (tag); remainder Verified (main)]). A single clock avoids expiry decisions that depend on which host made them.
- **Consequences.** One server to operate in v1. A Bifrost upgrade can change its schema without touching Core. Evidence access is slower than SQL but stays inside the HTTP contract (ADR-03).

### ADR-20 — Bifrost runs as a single replica in v1

- **Decision.** One Bifrost instance. It is a single point of failure for inference; Core degrades cleanly by answering HTTP 503 and releasing holds. High-availability options are evaluated later, and each needs its own contract-test run: (a) several fully independent Bifrost instances, each with its own configuration and log database and an identical `config.json`, with Core recording which instance served a request (`gateway_instance`) and fetching evidence from that instance; (b) Bifrost Enterprise; (c) a different data plane behind the port of ADR-04.
- **Rationale.** The open-source gateway does not synchronise state between processes (BF-20 [Verified (main)]). Clustering and high availability are Enterprise-only (BF-10 [Enterprise-only]).
- **Consequences.** A Bifrost restart interrupts inference, which is why a drain mode exists (ADR-29).
- **Rejected alternatives.** The vendor-documented multi-node mode with file-only configuration [Docs-only] is not usable, because running without a configuration store removes admin authentication from `/api` (BF-53 [Verified (tag)]).

### ADR-21 — Modular monolith

- **Decision.** One Go module and one binary, `bdrouter`, with the subcommands `edge` (public inference ingress), `api` (customer management API and payment webhooks), `admin` (staff admin API on its own listener), `worker` (background jobs), `migrate`, `staff` (operator command line, for example `bdrouter staff create`) and `serve` (all listeners in one process, for development and early staging). No microservices in v1.
- **Rationale.** The team starts from an empty repository. Wallet, ledger and usage must change in one database transaction, which is simplest inside one codebase. Subcommands let the processes be scaled and isolated separately without splitting the code.
- **Consequences.** Module boundaries are enforced by package structure, not by network boundaries. The processes share one database schema and one release.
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

### ADR-26 — Bifrost is pinned by version and image digest

- **Decision.** Bifrost is pinned by version and by image digest. The first pin is v2.9.2. The digest is recorded in `deploy/bifrost/VERSION` during Phase 1, when the image is first pulled, and the image is mirrored to a registry BDRouter controls. Upgrades are deliberate and gated by the contract tests.
- **Recorded in Phase 1.** The digest of v2.9.2, pulled on 2026-12-24, is `sha256:1d0a243bf1d1c3e52c4673e0b8a0fca937774c3172e46023d1b5865cde76352e`; it identifies the index for `linux/amd64` and `linux/arm64`. The development Compose file refers to the image by it. The mirror does not exist yet: its location is for the owner to confirm, and `deploy/bifrost/README.md` holds a proposal.
- **Rationale.** Bifrost releases often, and a patch release has contained breaking changes (BF-05 [Docs-only]). No signature was found for the v2.9.2 image (BF-04 [image properties Verified (main); registry contents, digest and signing Unverified at Phase 0; see the note there]), so trust rests on the digest alone.
- **Consequences.** An upgrade is a reviewed change that must pass the contract suite. Security fixes that land only in newer releases require that process to be quick.

### ADR-27 — Three API surfaces with different contracts

- **Decision.** (1) The inference API is OpenAI-compatible: path prefix `/v1`, bearer API key, OpenAI error shape. (2) The management API: path prefix `/api/v1`, customer session cookie plus CSRF token, errors as RFC 9457 problem details (`application/problem+json`), cursor pagination. (3) The admin API: path prefix `/admin/v1`, a separate listener, staff session with mandatory time-based one-time password (TOTP) and fixed roles, problem details.
- **Rationale.** Inference clients are existing OpenAI-compatible libraries and need that exact contract. Console and admin clients are BDRouter's own and benefit from a stricter, modern contract. Staff functions need a separate trust boundary.
- **Consequences.** Three OpenAPI documents are maintained. The surfaces are specified in the [API specification](./API_SPECIFICATION.md).

### ADR-28 — Organizations own everything billable

- **Decision.** Wallets, API keys and usage (and later BYOK credentials) belong to an organization. v1 ships personal organizations only: one owner, created at sign-up. The membership table exists from the start so that team organizations can be added later without a data migration.
- **Rationale.** Moving ownership from users to organizations after launch would mean migrating every financial table.
- **Consequences.** Every billable row carries an organization id, and every query is scoped by it. The v1 user interface shows one organization per user.

### ADR-29 — Gateway configuration is config-as-code

- **Decision.** `deploy/bifrost/config.json`, containing environment references only, is the only place where providers, platform keys and virtual-key profiles are declared. It sets `source_of_truth: "config.json"`. The Bifrost dashboard and admin API are never used for writes, and Core never mutates Bifrost. Core's admin "provider management" edits the Core catalog only. A route cannot become `active` without a successful probe through the gateway, and a worker drift check verifies that every active route stays routable. Changing gateway configuration needs a Bifrost restart, performed under a drain mode (`system_settings.inference_drain`).
- **Rationale.** Under the default `split` mode, edits made through the dashboard or admin API survive restarts and entries removed from the file are not removed from the database; under `config.json` mode the file is authoritative at each start (BF-64 [Verified (tag)]). A reviewed file in version control is the only way to know what the data plane is configured to do.
- **Consequences.** Adding a provider, a model on an existing provider, or a rotated platform key is a reviewed file change plus a restart. The restart requirement is an accepted operational limit of v1. The runbook is in [section 7.5](#75-restart-and-drain-runbook).

### ADR-30 — All hostnames and origins are configuration

- **Decision.** Four settings carry every externally visible address: `PUBLIC_INFERENCE_BASE_URL`, `CONSOLE_BASE_URL`, `MANAGEMENT_API_BASE_URL` and `ADMIN_BASE_URL`. The recommended default is the console and the management API on one origin (routed by path, `SameSite=Lax` cookies, no cross-origin resource sharing), and the admin application and admin API on a separate listener that the public proxy does not route by default (reached through a VPN or an IP allow-list), with distinct cookie names. No domain is assumed anywhere; documents use placeholders such as `{INFERENCE_BASE_URL}`.
- **Rationale.** No domain exists. Cookie and CSRF behaviour depends on how origins are laid out, so the layout must be an explicit, changeable setting.
- **Consequences.** The same build runs in development, staging and production. The hosting decision (OD-11) fills in the values.

### ADR-31 — Staff identity is separate from customer identity

- **Decision.** Staff accounts live in separate tables (`staff_users`, `staff_sessions`), use a separate listener, require TOTP, and have one role from a fixed list: `owner`, `finance`, `support`, `catalog`, `readonly`. The first staff user is created from the command line. There is no customer impersonation in v1. Financially sensitive staff actions go through `approval_requests`, a maker-checker control in which one person requests and a different person approves. The one staff action outside this control is the review of a customer-filed top-up claim, where the customer is the maker and one staff user with the finance capability is the checker; it is recorded on the payment intent and in the audit log.
- **Rationale.** A staff account can move money and change prices. Sharing tables, sessions or a login page with customers would make a customer-side flaw a staff-side breach.
- **Consequences.** Two authentication implementations. Maker-checker needs at least two staff members; a capped, reviewed single-operator mode is a temporary exception, and staffing for it is owner decision OD-17. The single-operator exception never covers a price or exchange-rate change beyond the configured percentage (a `system_settings` value); such a change needs a second, different staff user. The guard-rail percentage and `single_operator_daily_cap_micros` are themselves system settings, so in single-operator mode the one operator could change them and then approve their own request. In v1 every change of these two settings is audited, shown in the daily review list and raises an alert; a stronger control (putting such changes under approval themselves) is an open design question tied to OD-17 ([Security](./SECURITY.md), section 5.5). Controls are detailed in [Security](./SECURITY.md).

### ADR-32 — Email is behind a port

- **Decision.** Email is sent through one interface, `notify.Mailer`, with a development adapter (a Mailpit container or log output). No email provider or sender domain is chosen (OD-12). Whether email verification is enforced is a system setting.
- **Rationale.** Verification, password reset and low-balance notices need email, but no provider or domain exists yet.
- **Consequences.** The early phases can be built and tested without any external mail service.

---

## 6. Core design

### 6.1 One binary, several processes

Core is a modular monolith (ADR-21): one Go module that builds one binary, `bdrouter`. The subcommand chosen at start decides which part of the system the process runs.

| Subcommand | Role | Listener | Container name |
|---|---|---|---|
| `bdrouter edge` | Public inference ingress: the OpenAI-compatible API under `/v1` and the whole request lifecycle of section 8 | Public, behind the reverse proxy | `core-edge` |
| `bdrouter api` | Customer management API under `/api/v1`, the public catalog endpoints, and (later) payment webhooks | Public, behind the reverse proxy | `core-api` |
| `bdrouter admin` | Staff admin API under `/admin/v1` | Separate listener, not publicly routed by default | `core-admin` |
| `bdrouter worker` | Background jobs: deferred settlement, recovery of holds whose lease has lapsed, late capture, the reservation sweeper, outbox consumers, usage rollups, reconciliation, partition maintenance, audit chain head export and verification, route probes (including those queued by the Admin API), gateway drift checks and evidence collection | None for customers | `core-worker` |
| `bdrouter migrate` | Applies forward-only SQL migrations to database `bdrouter`, then exits | None | Runs as a one-shot job |
| `bdrouter staff` | Operator command line, for example `bdrouter staff create` to create the first staff user | None | Run by an operator |
| `bdrouter serve` | All listeners and the worker in one process, for development and early staging | All of the above | `core` in the development Compose file |
| `bdrouter healthcheck` | Helper for container health checks, added in Phase 1: requests `GET /readyz` of the process in the same container, on the port of `INTERNAL_LISTEN_ADDR`, and exits non-zero unless the answer is 200. The runtime image has no shell and no HTTP client, so the binary brings its own. | None | Run inside the container of a serving process |

At the foundation commit `serve`, `migrate` and `healthcheck` run. `edge`, `worker`, `api`, `admin` and `staff` are recognised and exit with a message that names the phase that delivers them (Phase 2 for `edge` and `worker`, Phase 3 for the others).

Every process exposes the internal endpoints `GET /healthz` (liveness), `GET /readyz` (readiness) and `GET /metrics`, none of which is routed publicly.

The processes hold no durable state of their own. Durable state is in PostgreSQL; shared short-lived state (rate-limit counters, concurrency leases) is in Valkey; a small amount of approximate state (rejection counters, a fallback limiter) is held in process memory and is allowed to be lost.

### 6.2 Packages

All packages live under `apps/core/internal/`. The table gives each package and its responsibility. The dependency rule that matters most is in the last two rows: only the adapter package knows anything about Bifrost (ADR-04).

| Package | Responsibility |
|---|---|
| `platform` | Shared technical foundations: configuration, database access, Valkey access, logging, telemetry, cryptography helpers, HTTP helpers, the clock, id generation |
| `identity` | Customer users, sessions, optional multi-factor authentication, email tokens, organizations and memberships |
| `staff` | Staff users, staff sessions, mandatory TOTP, the fixed roles |
| `apikeys` | Creation, hashing, lookup, rotation and revocation of BDRouter API keys |
| `catalog` | Providers, provider models, public models, gateway profiles, routes and route probes |
| `pricing` | Provider price versions, model price versions, exchange-rate versions and price calculation |
| `wallet` | Wallets, reservations and the double-entry ledger |
| `billing` | Settlement and usage records |
| `payments` | The `payments.Provider` port, the manual top-up flow and (later) gateway adapters |
| `byok` | Customer provider credentials (later phase) |
| `inference` | The public inference handlers and the lifecycle orchestrator of section 8 |
| `ratelimit` | Request, token and concurrency limits |
| `analytics` | Usage rollups and usage queries |
| `reconciliation` | Reconciliation runs and items |
| `approvals` | Maker-checker approval requests |
| `audit` | The append-only audit log |
| `notify` | The `notify.Mailer` port and its adapters |
| `aigateway` | The port: Core's own vocabulary for talking to an AI gateway |
| `aigateway/bifrost` | The Bifrost adapter: the only package that may know Bifrost routes, headers, virtual keys or response extensions |

The architecture check (`make arch-check`, package `internal/archcheck`) enforces the last two rows on the whole Core module, tests included:

- **Text.** In `.go`, `.sql`, `.yaml`, `.yml` and `.json` files outside the adapter, these may not appear, comments included and in any letter case: `x-bf-`, `x-bifrost`, `sk-bf-`, `extra_fields` (also `ExtraFields`) and "virtual key". The word "bifrost" alone is allowed.
- **Import of the adapter.** Allowed in the port package, in the adapter itself and in one wiring file, `cmd/bdrouter/gateway.go`. The wiring file is an exception to the wording of ADR-04: the adapter imports the port, so Go would refuse an import in the other direction as a cycle, and some file has to connect the two. The text rule still applies to that file.
- **Import of Bifrost.** No file may import a module under `github.com/maximhq/`, not even the adapter (ADR-03).

A deliberately wrong tree under `testdata/` proves in the same test that the check fails when it should.

### 6.3 The AI gateway port

The port is described here as a concept, not as code. It is the complete list of things Core needs from a data plane. Anything not on this list is not used.

| Operation | Purpose | Input | Output |
|---|---|---|---|
| `Chat` | One non-streaming chat completion | A normalised request: route, messages, parameters, the single output cap, the `attempt_id` | A normalised response with `Usage`, `ServedRoute` and `FinishReason` |
| `ChatStream` | One streaming chat completion | As above | A stream of normalised events ending with `Usage`, `ServedRoute` and `FinishReason` |
| `Embed` | One embeddings call | A normalised request | A normalised response with `Usage` and `ServedRoute` |
| `FetchEvidence(attempt_id)` | Look up what the gateway recorded for one upstream call; used by deferred settlement | An `attempt_id` | An evidence record (tokens, status, retries, served route, the gateway's own cost) or "not found" or "still processing" |
| `ListEvidence(window)` | Pull evidence in bulk for a time window; used by reconciliation | A time window | A list of evidence records |
| `EvidenceHealth()` | Report whether the gateway has dropped evidence | None | The dropped-log counter |
| `Health()` | Report whether the data plane can serve | None | Liveness plus the result of an authenticated canary per gateway profile |
| `Probe(route)` | Prove that one catalog route is actually routable through the gateway | A route | Success, or the reason for failure |

Failures are reported as one error type, `GatewayError`, with three properties:

| Property | Values | Meaning |
|---|---|---|
| `FaultDomain` | `caller`, `policy`, `provider`, `gateway` | Who caused the failure: the request itself, a gateway policy, the AI provider, or the gateway |
| `Retryable` | yes or no | Whether the same request could succeed if sent again |
| `BilledUsage` | optional | Usage that the gateway says the provider will bill despite the failure, if it reported any |

The names in the port are Core's own. They deliberately do not match Bifrost's: for example Bifrost's fault-domain prefix `bifrost_` becomes the port's `gateway`, so that another data plane could implement the same port.

### 6.4 Naming glossary

These names are used identically in all seven documents.

| Kind | Names |
|---|---|
| Binary | `bdrouter` |
| Subcommands | `edge`, `api`, `admin`, `worker`, `migrate`, `staff`, `serve`, and the helper `healthcheck` |
| Containers | `core-edge`, `core-api`, `core-admin`, `core-worker`, `web`, `admin`, `bifrost`, `postgres`, `valkey`, `mock-upstream`, `mailpit` (development only) |
| Applications | `apps/core`, `apps/web`, `apps/admin` |
| Databases | `bdrouter`, `bifrost` |
| Database roles | `bdrouter_owner`, `bdrouter_app`, `bdrouter_ro`, `bifrost` |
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

This is the complete surface of Bifrost that Core touches. Everything else Bifrost offers on the same listener is unused and, where possible, switched off.

**Inference routes, from `bdrouter edge` (customer requests and the canary) and `bdrouter worker` (probes and drift checks)**

| Item | Value | Fact and label |
|---|---|---|
| Routes | `POST /v1/chat/completions` and `POST /v1/embeddings` only. These are Bifrost's native routes; the drop-in prefixes such as `/openai` or `/anthropic` are not used. The per-profile canary may use one further authenticated route, chosen in Phase 1; it must need no real provider account. | BF-51 [Verified (main; identifier present at tag)] |
| `content-type` | `application/json` | — |
| `x-bf-vk` | The virtual-key value of the gateway profile. Bifrost accepts a virtual key in this header. | BF-30 [Verified (tag)] |
| `x-request-id` | Core's `attempt_id`. Bifrost adopts it as its request id, echoes it as `x-bifrost-request-id`, and uses it as the primary key of the log row. | BF-44 [Verified (tag)] |
| `x-bf-lh-org`, `x-bf-lh-request` | Opaque ids of the organization and the request, recorded as metadata on Bifrost's log row so evidence can be matched to Core's records. Never an email address or a name. | BF-55 [Verified (main; identifier present at tag)]; to be confirmed by CT-22 |
| `x-bf-lh-purpose` | Sent only on platform-initiated calls, with the value `probe`, `canary` or `drift-check`. Never sent on a customer request. It marks the log row so that reconciliation R3b (the check for gateway log rows that match no Core request) excludes it and its cost is counted as platform expense. | BF-55 [Verified (main; identifier present at tag)]; presence in the log row to be confirmed by CT-22 |
| `traceparent` | A trace context generated by Core. A customer-supplied one is never forwarded. | BF-55 [Verified (main; identifier present at tag)] |
| Body field `model` | `"<gateway_provider_name>/<upstream_model_id>"`, always with the provider named explicitly | BF-52 [Verified (main)] |
| Body field `max_completion_tokens` | Exactly one output-cap field, computed by Core (chat only) | ADR-08 |
| Body field `fallbacks` | Never sent | BF-47 [Verified (main)] |

No other header is sent: a customer request carries every header above except `x-bf-lh-purpose`; a platform-initiated call carries `content-type`, `x-bf-vk`, a fresh Core-generated `x-request-id`, `traceparent` and `x-bf-lh-purpose`, and, having no organization and no request row, sends neither `x-bf-lh-org` nor `x-bf-lh-request`. In particular none of the customer's headers is forwarded.

**What the adapter reads from an inference response**

| Item | Use | Fact and label |
|---|---|---|
| `usage` (prompt, completion, total and cached/reasoning details) | Settlement. `prompt_tokens` is gross: it includes cache-read and cache-write tokens. | BF-41 [Verified (main; identifier present at tag)] |
| Final usage chunk on a stream | Settlement of streams. A total of zero on a successful stream means "usage unknown", not "free". | BF-42 [forced usage reporting, heartbeat and `[DONE]` Verified (tag); zero-usage behaviour Verified (main); non-OpenAI-wire converters Unverified] |
| `: heartbeat` comment lines on a stream | Dropped by Core's stream parser | BF-42 [Verified (tag)] |
| `extra_fields.routing_info` | Which provider, model and key actually served; recorded as the served route | BF-43 [field placement Verified (tag); routing-info content Verified (main)] |
| `extra_fields.error_type` | Mapped to the port's fault domain | BF-43 [Verified (tag)] |
| `billed_usage` on gateway-ended streams | Settlement when Bifrost ends a stream (deadline or idle timeout); non-streaming timeouts carry none | BF-43, BF-46 [Verified (tag)] |
| `extra_fields.dropped_compat_plugin_params`, `extra_fields.converted_request_type` | If either shows a dropped token-limit parameter or a converted request, the attempt is failed as a gateway fault | BF-63 [Verified (tag)] |

None of these fields is passed on to the customer (ADR-04, ADR-13).

**Evidence and health, from `bdrouter worker`**

| Call | Purpose | Fact and label |
|---|---|---|
| `POST /api/session/login` | Log in once with the admin credential and reuse the session cookie; log in again on HTTP 401. Basic authentication is not used on hot paths because it runs a bcrypt comparison on every request. | BF-69 [Verified (tag)] |
| `GET /api/logs/{id}` | Evidence for one `attempt_id`, for deferred settlement | BF-45 [route Verified (tag); content Verified (main)] |
| `GET /api/logs?start_time=&end_time=&limit=` | Evidence in bulk by time window, for reconciliation | BF-45 [route Verified (tag); content Verified (main)] |
| `GET /api/logs/dropped` | The dropped-log counter | BF-67 [route Verified (tag); field content read on `main`] |
| `GET /health` | Liveness of the gateway; also called by `bdrouter edge` behind its readiness check | BF-04 [Verified (main)] |

Apart from the login call, which only creates a session, these calls are read-only. Core never writes to Bifrost's `/api`. The single exception is an optional, one-time provisioning call made by an operator, described under "Announcements feed" in the next section.

Three platform-initiated gateway interactions come from the port rather than from a customer request: the **authenticated canary** behind `Health()` (a request made with a profile's virtual key after every Bifrost start, to prove the key was accepted), `Probe(route)` (a minimal request for one catalog route) and the worker's **drift check**. They have no `inference_requests` row and no usage record. Each carries the log-metadata header `x-bf-lh-purpose` with the value `canary`, `probe` or `drift-check` (BF-55 [Verified (main; identifier present at tag)]; presence in the log row to be confirmed by CT-22), so reconciliation R3b excludes them; their cost is summed per provider as platform expense and included in the per-provider spend-rate alarm. `core-edge` runs the canary behind its readiness check; `core-worker` runs probes and drift checks, including probes requested through the Admin API, which are queued for it. The exact route used for the per-profile canary is chosen in Phase 1; it must be authenticated with the profile's virtual key and need no real provider account.

### 7.3 Deployment hardening profile

The profile below is the set of Bifrost settings BDRouter requires. It is expressed in `config.json` with environment references; no real secret appears in any file.

Reading the label column: settings that correspond to an entry in the fact register carry that entry's label. Settings marked **profile key** were read in the v2.9.2 configuration schema or source while the profile was drawn up but have no register entry of their own; their label is Verified (tag) for the existence of the key only, unless the cell says what else was read. For every setting, the effect is established by a contract test before implementation relies on it.

**Image and placement**

| Setting | Value | Reason | Fact and label |
|---|---|---|---|
| Image | Pinned to v2.9.2 by digest, mirrored to a registry BDRouter controls. Digest: `sha256:1d0a243bf1d1c3e52c4673e0b8a0fca937774c3172e46023d1b5865cde76352e`, recorded in `deploy/bifrost/VERSION`. The mirror does not exist yet; its location is for the owner to confirm. | Upgrades must be deliberate; no signature was found for the image, so the digest is the only integrity check | ADR-26; BF-04 [registry contents, digest and signing Unverified at Phase 0; see the note there] |
| Replicas | One | No cross-process synchronisation exists in the open-source gateway | BF-20 [Verified (main); multi-node statement Docs-only] |
| Port | Not published. Only `core-edge` and `core-worker` can reach it. The networks of section 12.2 do not guarantee the second part yet once the processes run apart; see the gap described there. | One listener serves inference, the admin API and the dashboard, without TLS | BF-50 [Verified (main; identifier present at tag)] |
| Path-filtering proxy in front of Bifrost | Optional: allows only the routes Core uses. Becomes mandatory if CT-14 fails. | Defence in depth against the unused surface | BF-50 [Verified (main; identifier present at tag)]; BF-71 [Verified (tag)] |
| Egress | Restricted to provider hosts and, if one is used, a datasheet mirror. In development Bifrost has no route to the internet at all (section 12.2). | Limits what a compromised or misbehaving gateway can reach; blocks the vendor-hosted default calls | BF-60, BF-72 [Verified (main; identifier present at tag)] |

**Top level and stores**

| Setting | Value | Reason | Fact and label |
|---|---|---|---|
| `version` | `2`, set explicitly | Selects the allow-list semantics the profile relies on (it is not a schema version): with `2` an empty `allowed_models`, `key_ids` or key `models` list denies everything and `["*"]` allows everything; `1` restores the older meaning in which an empty list allows everything. Deny-by-default (BF-33) depends on this value, so it is set explicitly and the configuration lint fails on any other value. | Profile key [Verified (tag), read in the configuration schema and loader]; CT-03 |
| Unknown top-level keys | None may be present | The v2.9.2 configuration schema rejects unknown keys at the top level, so a misplaced key (for example `log_retention_days` or `pricing_url` at the top level instead of under `client` or `framework.pricing`) is an invalid file by that schema. **Bifrost does not apply the schema when it starts**: at the tag the validation function has no caller outside tests, and an unknown key, at the top level or in the `client` block, is ignored without a warning. The configuration lint is the only guard, so it must pass before every start with a changed file. | Profile key [Verified (tag), read in the configuration schema and in `transports/bifrost-http/lib/validator.go`]. Observed on `sha256:1d0a243b…`: a file with an unknown top-level key, `log_retention_days` at the top level and an unknown `client` key started healthy without a warning. |
| `source_of_truth` | `"config.json"` | Makes every section present in the file authoritative at each start: out-of-band edits are reverted and removed entries pruned. The default `split` would keep them. | BF-64 [Verified (tag)] |
| Sections present in the file | `client`, `providers`, `governance.virtual_keys`, `governance.auth_config`, `feature_flags`, `framework.pricing` | A section missing from the file is not authoritative | BF-64 [Verified (tag)] |
| `config_store` and `logs_store` | PostgreSQL, database `bifrost`, role `bifrost` | Bifrost needs its own database; it has no schema option | BF-54 [store shape Verified (tag); remainder Verified (main)] |
| Configuration store | Always enabled | With no configuration store there is no admin authentication at all | BF-53 [Verified (tag)] |

**Admin authentication and encryption**

| Setting | Value | Reason | Fact and label |
|---|---|---|---|
| `governance.auth_config` | `{admin_username: "env.…", admin_password: "env.…", is_enabled: true}` | The top-level `auth_config` is deprecated; without `is_enabled: true` authentication is treated as disabled | BF-69 [Verified (tag)] |
| `setup_token` | From an environment reference | Locks `/api` in the window before admin authentication is active | BF-53 [Verified (tag)] |
| Holder of the admin credential | `core-worker` only | The credential equals full control of the data plane and of all platform provider keys | BF-53 [Verified (tag)] |
| `BIFROST_ENCRYPTION_KEY` | Set before the first start; treated as non-rotatable; backed up separately. The deployment itself must refuse to start Bifrost without it; the development Compose file does so with `${BIFROST_ENCRYPTION_KEY:?}`. | Without it, secrets are stored in plaintext, and Bifrost starts healthy and logs no warning; the key cannot be rotated without wiping the database | BF-54 [Verified (main); see the note there]; CT-28 |

**Client settings (`client` block)**

| Setting | Value | Reason | Fact and label |
|---|---|---|---|
| `enforce_auth_on_inference` | `true` | Every inference request must present a credential | BF-31 [Verified (tag)] |
| `allow_direct_keys` | `false` | No caller may bring a provider key to the managed instance | BF-56 [Verified (tag)] |
| `extra_fields_placement` | `"body"` | The `headers` placement drops `billed_usage`, which settlement needs | BF-43 [Verified (tag)] |
| `disable_content_logging` | `true` | No prompt or response content is persisted (ADR-25) | Profile key [Verified (tag), existence only]; CT-22 |
| `allow_per_request_content_storage_override` | `false` | A request header must not be able to switch content storage back on | Profile key [Verified (tag), existence only] |
| `allow_per_request_raw_override` | `false` | A request header must not be able to make the gateway return raw provider payloads | Profile key [Verified (tag), existence only] |
| `allowed_origins` | An explicit list without a wildcard; the template uses the empty list | The dashboard and admin API are not for browsers on arbitrary origins. The key must be present: when it is absent, the default is `["*"]`. The list cannot exclude browser pages served from the local machine: origins on `localhost`, a loopback address or an unspecified address are always accepted, whatever the list says. The setting is therefore defence in depth; the control is that the port is not reachable. | Profile key [Verified (tag), default and matching read in the source] |
| `max_request_body_size_mb` | Equal to Core's own body limit | A request Core accepts must not be refused for size by the gateway, and vice versa | Profile key [Verified (tag), existence only] |
| `vk_rotation_cooldown` | Set, for example `"1h"` | Changing a virtual-key value is a rotation; with the default of 0 the old value stops working at once. A cooldown lets a profile key be rotated by restart without a hard cut-over. | BF-30 [Verified (tag)] |
| `usage_estimation_tokenizers` | Decided explicitly | The estimate for cancelled streams uses OpenAI tokenizers unless this is configured | BF-46 [Verified (tag)] |
| `log_retention_days` | Set explicitly | Evidence must outlive the reconciliation window; retention must be a decision, not a default (default 365). The key belongs to the `client` block, not to the top level or to a store. | Profile key [Verified (tag), key and default read in the configuration schema] |
| `compat` | The block is present with **every** flag `false`: `convert_text_to_chat`, `convert_chat_to_responses`, `should_drop_params`, `should_convert_params`, `azure_deepseek`, `force_reasoning_only_models_to_responses`, `convert_decision_to_responses` | The compatibility plugin is on by default when its flags are omitted and can drop the output cap or convert the request type | BF-63 [Verified (tag)]; CT-20 |

**Plugins, features and outbound calls**

| Setting | Value | Reason | Fact and label |
|---|---|---|---|
| Logging plugin | Stays **enabled** | It produces the evidence rows and the estimate for cancelled streams | BF-45 [routes Verified (tag); content Verified (main)]; BF-46 [Verified (tag)] |
| Semantic cache, MCP (Model Context Protocol) gateway, asynchronous jobs, relays | Not configured | Not used in v1 (ADR-24, ADR-06) | BF-11 [Verified (main; identifier present at tag)] |
| `feature_flags.flags.warp.enabled` | `false` | Unused feature switched off | BF-70 [Verified (tag)] |
| `framework.pricing.mcp_library_sync_interval` | `0` | Disables an outbound synchronisation BDRouter does not need | BF-72 [Verified (main; identifier present at tag)] |
| `framework.pricing.live_models_sync_interval` | Not set in the template, so the default of 3600 seconds applies. To be decided before the first built-in provider is declared. | For every declared provider Bifrost fetches the model list with each enabled provider key, at start and then at this interval. `0` stops the periodic refresh, not the fetch at start. The calls go to the provider's own host, so the egress restriction does not stop them. A custom provider whose `allowed_requests` leaves out `list_models` is skipped, which is why the mock provider gets no such call. | BF-60 [see the note there]; BF-72 [Verified (main; identifier present at tag)] |
| Announcements feed | No `config.json` switch exists in v2.9.2 [Not supported]. Mitigation: the dashboard is not used (the feed is fetched only when the dashboard asks for it) and the egress allow-list blocks the feed host. Optionally, one `PUT /api/rss/settings {"enabled": false}` during provisioning. | Avoids an outbound call to a vendor host. The optional call is the only write BDRouter's operators ever make to `/api`. | BF-70 [Verified (tag)] |
| Datasheets | `framework.pricing.pricing_url` and `framework.pricing.model_parameters_url` pinned to versioned copies held by BDRouter. The copies are in `deploy/bifrost/datasheets/`, mounted read-only at `/app/datasheets` and read with `file:///` URLs, so no HTTP server and no internet access is needed. **They are the vendor's sample of five models from the release tag, not the full datasheets**, which must be obtained, reviewed and pinned before a real model is configured. Updating them is a reviewed change gated by the contract tests. An update only adds and changes rows: a model removed from a file keeps its rows in database `bifrost`. Pending CT-01. | Both datasheets must be reachable on first boot with an empty database, and their content drives compatibility handling and cancel-billing behaviour, so a vendor-side change could alter what Bifrost sends upstream | BF-72 [Verified (main; identifier present at tag)]; support for `file://` read at the tag. Observed on `sha256:1d0a243b…`: a first start with these files on a network without internet access became healthy. |

**Providers and keys**

| Setting | Value | Reason | Fact and label |
|---|---|---|---|
| Providers and platform keys | Declared in `config.json` with `env.VAR` values | Configuration is code; secrets stay in the environment | BF-54 [Verified (tag)]; ADR-29 |
| `network_config.max_retries` | `1` | A small same-provider retry budget; the default is 0 | BF-47 [Verified (tag)]; ADR-14 |
| Request timeout and stream idle timeout | Set explicitly per provider, following the hierarchy in [section 8.4](#84-timeout-hierarchy) | Bifrost must time out before Core does so that, for a stream, it can report billed usage inline; a non-streaming timeout records no usage and the hold is released. Defaults are 300 s and 120 s. | BF-65 [Verified (tag)]; CT-26 |
| `on_client_disconnect` | Left at `cancel` | Core decides between drain and cancel by keeping or closing its own connection (ADR-16) | BF-46 [Verified (tag)] |
| `passthrough` | Every built-in provider declares `{"allowed_routes": []}`. A configuration lint in continuous integration fails if any provider lacks it. | Omitting the block on a built-in provider forwards every passthrough route | BF-71 [Verified (tag)]; CT-14 |
| `openai_config.disable_store` | `true` where the provider honours it | Asks the provider not to retain request content | Profile key [Verified (tag), existence only] |
| Custom and OpenAI-compatible upstreams: `ignore_provider_cost` | `true` | A provider-reported `usage.cost` would otherwise override catalogue pricing in Bifrost's own figures | BF-48 [Verified (main; identifier present at tag)] |
| Custom provider names | Must not contain `bedrock`, `cohere`, `together`, `vertex_ai`, `runwayml`, `fireworks_ai` or `github_copilot` | Bifrost's pricing lookup matches these substrings and would fold such a provider onto another provider's catalogue prices, corrupting the cost figure in the evidence | Related to BF-48 [Verified (main; identifier present at tag)]; the substring rule itself is Verified (main) |

**Virtual keys and limits**

| Setting | Value | Reason | Fact and label |
|---|---|---|---|
| Virtual keys | Static profiles declared in `governance.virtual_keys`, each with a stable `id` and `name` and a value from an environment reference of the form `sk-bf-<uuid>` | Only `config.json` can declare a chosen value | BF-30 [Verified (tag)] |
| Provider configurations on each virtual key | List exactly the allowed providers, models and key ids | Provider configurations are deny-by-default: an empty list allows nothing (with top-level `version: 2`, set above) | BF-33 [Verified (main; identifier present at tag)] |
| Canary per profile | Core's readiness for the data plane requires an authenticated canary per profile after every Bifrost start | A value without the `sk-bf-` prefix is replaced by a generated one and Bifrost boots healthy, with only a warning in its log. An unresolved environment reference does the same on an existing database: the key is skipped, Bifrost is healthy and Core gets 401. On an empty database it makes Bifrost exit instead. | BF-30 [Verified (tag); see the note there]; CT-03, CT-21 |
| Bifrost budgets and rate limits | Not used for tenants. Provider-level budgets are optional. | They are ineffective for custom providers and approximate otherwise. The primary blast-radius guard is on Core's side: a per-provider spend-rate alarm computed from total provider cost in Core's usage records (`provider_cost_usd + coalesce(absorbed_cost_usd, 0)`) plus the cost of platform-initiated calls (probe, canary, drift check), priced from their evidence rows marked `x-bf-lh-purpose`. | BF-32, BF-48 [Verified (main; identifier present at tag)] |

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
| Probe before activation | A route cannot become `active` until `Probe(route)` has succeeded through the gateway. The result is stored on the route (`last_probe_at`, `last_probe_status`, `last_probe_error`). The admin API exposes `POST /routes/{id}/probe`, which queues the probe; `core-worker` executes it and writes the result. |
| Drift check | A worker job periodically verifies that every active route is still routable, and reports the result under "gateway health" in the admin API together with the canaries and the dropped-log counter. |
| Configuration lint | A check in continuous integration validates the configuration template, for example that every built-in provider carries the empty passthrough block, that top-level `version` is `2`, that no unknown top-level key is present, that `log_retention_days` and `usage_estimation_tokenizers` sit under `client` and `pricing_url`, `model_parameters_url` and `mcp_library_sync_interval` under `framework.pricing`, and that no literal secret is present. It is `make bifrost-lint`, with its rules in `tests/bifrostlint/`. It also refuses a file that repeats a key, in any mix of upper and lower case, because Bifrost ignores case and merges repeated keys. Bifrost does not validate the file itself (section 7.3), so nothing else catches a misplaced key. The lint has known gaps, among them a single optional key in another letter case; they are listed in work package 1.5 of [Development roadmap](./DEVELOPMENT_ROADMAP.md). |

Changing a virtual-key value in the environment is a rotation (BF-30 [Verified (tag)]): the new value becomes active at restart and the old one stays valid only for `client.vk_rotation_cooldown`. Core and Bifrost therefore receive the new value in the same change, and the cooldown covers the overlap.

`core-edge` and `core-worker` hold the gateway profile key and can reach the gateway network. `core-worker` performs probes and drift checks; a probe requested through the Admin API is queued and executed by `core-worker`. `core-api` and `core-admin` hold no gateway credential and have no route to the gateway network. They would still reach Bifrost over the database network; see the gap in [section 12.2](#122-networks).

### 7.5 Restart and drain runbook

Any change to gateway configuration (a new provider, a new model on a virtual key, a rotated platform key, a new pinned datasheet, a new image) needs a Bifrost restart. With a single replica, a restart interrupts every in-flight stream, so it is always done under drain mode.

1. Prepare the change to `deploy/bifrost/config.json` and its environment values as a reviewed change. The configuration lint passes. If the image or a datasheet changes, the contract tests pass first.
2. A staff user with the `owner` role switches on `system_settings.inference_drain` through the admin API. The change is recorded in the audit log.
3. `bdrouter edge` answers new inference requests with HTTP 503 `service_unavailable` and a `retry-after` header. Requests already in flight continue.
4. Wait for in-flight requests to finish, up to the maximum request duration.
5. The operator restarts Bifrost with the new configuration.
6. Verify: `GET /health` succeeds, the authenticated canary passes for every gateway profile, and the probes for affected routes pass.
7. Switch drain mode off. Inference resumes.

If step 6 fails, drain mode stays on while the operator restores the previous configuration and restarts again. Requests that were in flight when Bifrost stopped are settled by the normal failure paths of [section 8.5](#85-failure-branches).

The restart requirement is an accepted operational limit of v1.

### 7.6 What Core deliberately does not use

Bifrost offers much more than BDRouter uses. Each item below is left unused on purpose.

| Bifrost capability | Why it is not used | Fact and label |
|---|---|---|
| Budgets | US-dollar floating-point caps checked after the fact, no reservation, no BDT; concurrent requests overshoot | BF-32 [Verified (main; identifier present at tag)] |
| Rate limits | Same mechanism and weaknesses as budgets; counters are in process memory. Core limits tenants itself with Valkey. | BF-32 [Verified (main; identifier present at tag)] |
| Teams and customers in Bifrost governance | Customer identity is a Core concern (ADR-06) | BF-11 [Verified (main; identifier present at tag)] |
| Request-level fallbacks and automatic provider selection | A request priced for one route must not be served by another (ADR-14) | BF-33 [Verified (main; identifier present at tag)]; BF-47 [Verified (main)] |
| Bifrost's computed cost | Never returned to the caller; floating point; driven by a vendor price sheet. Kept as reconciliation evidence only. | BF-40 [Verified (main; identifier present at tag)] |
| Semantic cache | Needs a vector store; plain Valkey does not work; hits replay original usage | BF-59 [Verified (main; identifier present at tag)] |
| Passthrough routes | They would reopen provider APIs (files, batches and others) on platform keys | BF-71 [Verified (tag)] |
| Files, batches, containers, videos, realtime, stored objects | No per-customer isolation with a shared virtual key | BF-34 [Verified (main); not compared with the tag] |
| MCP gateway, relays, prompt repository | Not part of the product in v1 | BF-11 [Verified (main; identifier present at tag)] |
| Asynchronous inference and its webhooks | Not offered; webhooks exist only for asynchronous-job events and there is no per-request usage webhook | BF-61 [Verified (main; identifier present at tag)] |
| Dashboard | Cannot be disabled; simply never used, and never reachable from outside the private network | BF-50 [Verified (main; identifier present at tag)] |
| Admin API writes | Configuration is code (ADR-29) | BF-64 [Verified (tag)] |
| Direct keys on the managed instance | A direct key bypasses virtual-key restrictions | BF-56 [Verified (tag)] |
| Compatibility plugin | Could drop the output cap or change the request type | BF-63 [Verified (tag)] |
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

**Step 1 — Ingress.** The reverse proxy terminates TLS. Core trusts client-IP headers only when they come from configured proxy addresses. Core assigns the `request_id` (UUID version 7), which is returned in the `x-request-id` response header. The body size limit is enforced. A cheap per-IP limiter that runs before authentication, and the checksum built into every API key, reject garbage before any lookup is made. If `system_settings.inference_drain` is on, the request is refused with HTTP 503 `service_unavailable` and a `retry-after` header.

**Step 2 — Authenticate.** Core parses the key and looks it up by its `key_prefix`: first in the sealed Valkey cache (entries live at most 30 seconds and are invalidated on revocation), then in PostgreSQL on a miss. The secret is compared in constant time against its stored HMAC. Core checks the key's status, expiry, scope and IP allow-list, and the organization's status. A malformed, unknown, revoked or expired key gives HTTP 401 `invalid_api_key`; a missing scope or a client address outside the allow-list gives 403 `permission_denied`; a suspended organization gives 403 `account_suspended`; an organization that is blocked because its available balance is zero or negative gives 402 `insufficient_balance` (see [API specification](./API_SPECIFICATION.md), section 3.9.3). This is 402, not 401 or 403. The block is a cached flag that can only refuse early, never admit; the reserve statement of step 6 stays the authority. The early balance refusal applies only while the organization's wallet is `active`. When the wallet is frozen or closed, Core answers 403 `wallet_inactive` at this step instead: the cached entry carries the wallet status next to the balance flag and, like the flag, it can only refuse early, never admit. A frozen wallet with a negative balance, the normal state after a chargeback, is therefore answered with 403, not 402. The only exception lies within the cache bound: for at most 30 seconds after a freeze, a cached entry that still shows the wallet as active may answer 402 at this step, or let the request pass on to step 6, where the reserve statement refuses it with 403 `wallet_inactive`.

**Step 3 — Rate limit and concurrency.** Atomic scripts in Valkey enforce requests per minute per key, requests per minute per organization, concurrent requests per organization (as leases), and tokens per minute on estimated tokens. If Valkey is down, a conservative in-process limiter takes over; the safety of money never depends on Valkey. A failure gives HTTP 429 with `retry-after`.

**Step 4 — Validate and route.** The body is validated against the endpoint's allow-list (ADR-13). The `model` slug is resolved to a model, then to its single active route, then to a provider model and a gateway profile. Core checks the model's capabilities against the request and the key's model allow-list. A failure gives HTTP 400, 403 or 404, or 503 `model_unavailable` when the model exists but has no active route.

**Step 5 — Price and bound.** Core loads the current price versions and exchange rate (cached by version id). If no valid price or rate exists, or the rate is too old, the request fails closed with HTTP 503 `pricing_unavailable`. Core then computes:

- the **effective output cap** = the minimum of the customer's `max_tokens` or `max_completion_tokens` (if present), the model's `max_output_tokens`, and the platform cap. If the customer set none, the model's `default_output_cap` is used;
- an **input estimate that is an upper bound**, not a typical value, built from the byte and code-point counts of the messages, a per-message overhead, the size of tools and schemas, and worst-case image token counts per model family;
- the **hold**: the worst-case cost of the estimated input and the full output cap, at worst-case rates, converted at the pinned exchange rate, plus a safety margin (`reservation_safety_bps`). For embeddings only the input term applies.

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

The reservation expires at: database `now()` + maximum request duration + gateway retry budget + evidence grace.

**Step 7 — Dispatch.** The request status becomes `in_flight`. Through the gateway port, Core builds the upstream request from scratch (ADR-13) with `model = "<gateway_provider_name>/<upstream_model_id>"`, exactly one `max_completion_tokens` field, and `x-request-id` set to the `attempt_id`. The timeouts that apply are in [section 8.4](#84-timeout-hierarchy).

**Step 8 — Relay.** For a non-streaming request, Core decodes the gateway response, normalises the usage and re-encodes an OpenAI-shaped response. For a stream, a specification-compliant server-sent-events parser reads the gateway stream (comment lines such as `: heartbeat` are dropped); each chunk is decoded and re-encoded. The gateway's final usage chunk is always captured for settlement. It is emitted to the customer as a final chunk with `choices: []` and the usage only if the customer asked for `stream_options.include_usage`; otherwise it is dropped. The stream ends with `data: [DONE]`. If the stream fails midway, Core emits one error event of its own (`data: {"error": {...}}`) and closes without `[DONE]`. The reservation lease is renewed for as long as the request is live.

**Step 9 — Settle.** Before the transaction starts, Core computes the provider cost and the customer charge from the usage, using the price versions pinned at reservation. Those versions are immutable, so this needs no lock. Then one PostgreSQL transaction does all of the following, or none of it:

1. wins the reservation row with the compare-and-set of ADR-17;
2. updates the wallet once and reads back the new balance: the balance decreases by the charge, the reserved amount decreases by the hold, and the non-refundable part of the balance is consumed first. The unused part of the hold is released by this same update;
3. inserts the `usage_records` row;
4. if the charge is greater than zero, posts a `usage_capture` ledger transaction (debit the customer's wallet account, credit usage revenue); the wallet entry carries the balance read back in item 2 as its balance-after value;
5. marks the request `settled`;
6. inserts the `outbox_events` rows that later steps consume.

The order follows the lock order used everywhere in Core: reservation, then wallet, then ledger, then the request row. The `inference_requests` row is always touched last.

**Step 10 — After commit.** Outbox consumers recompute the usage rollups, send low-balance notices (de-duplicated), and update the key's `last_used_at`. Metrics are recorded.

### 8.3 Happy path as a sequence

The diagram shows a successful non-streaming chat completion. A stream differs only in step 8: chunks are relayed as they arrive, and the usage comes in a final chunk.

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
  E->>E: Step 1 assign request_id, check drain mode, size and key checksum
  E->>V: Step 2 look up key in the sealed cache
  V-->>E: Hit, or miss followed by a PostgreSQL lookup
  E->>V: Step 3 rate and concurrency checks
  V-->>E: Allowed
  E->>D: Step 4 and 5 resolve model, route, price versions and exchange rate
  D-->>E: Route and pinned versions
  E->>E: Step 5 compute output cap, input upper bound and hold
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
| 1 | Provider request timeout, multiplied by (`max_retries` + 1), plus retry backoff | Bifrost | Must be shorter than timer 3 |
| 2 | Stream idle timeout | Bifrost | Must be shorter than Core's stream idle timeout |
| 3 | Maximum request duration (`system_settings.max_request_duration`) and Core's stream idle timeout | Core | Backstops; must be shorter than timer 4 |
| 4 | Reservation expiry (`expires_at`) | Core, on the database clock | Maximum request duration + gateway retry budget + evidence grace |
| 5 | Deferred-settlement grace period | Core worker | Longer than the maximum request duration plus Bifrost's log batch interval |

Because Bifrost's timers are shorter, Bifrost times out first. For a stream that Bifrost ends on its deadline or idle timeout it reports `billed_usage` inline while Core is still connected; for a non-streaming request a Bifrost timeout records no usage, so the hold is released under failure branch 8a and any provider cost is absorbed and visible only in provider-invoice reconciliation, R4 (BF-46 [Verified (tag)]). Core's own timeouts are backstops for the case where Bifrost itself hangs.

Three facts about Bifrost's timers matter here (BF-65 [Verified (tag)]): the default provider request timeout is 300 seconds, the default stream idle timeout is 120 seconds, and the request timeout does **not** bound the total duration of a stream. The total duration of a stream is therefore bounded only by the output cap and by Core's maximum request duration. The deployment profile sets Bifrost's timeouts explicitly rather than relying on the defaults. Concrete values are chosen in Phase 1 and confirmed by CT-26; none is fixed here.

### 8.5 Failure branches

The table lists every branch. "Outcome" is the intended value of `inference_requests.outcome`; the list of values is fixed, and the mapping from branch to value is finalised with the Phase 2 state-machine tests; the outcome `abandoned` for an expired hold is fixed (section 8.7).

| # | Situation | What Core does | Customer sees | Hold | Outcome |
|---|---|---|---|---|---|
| 1 | Rejected before a hold is placed (steps 1 to 5, or step 6 when the admission update matches zero rows and the transaction rolls back) | Nothing is stored in `inference_requests`. The rejection is counted in `request_rejections_hourly`. | 400, 401, 402, 403, 404, 413 or 429; 503 for drain mode, unavailable pricing or a model without an active route | None placed | Not recorded |
| 2 | Bifrost unreachable, or a gateway fault before any upstream work | Release | 502 or 503 | Released | `gateway_error` |
| 3 | Provider error with no usage | Release. The error is mapped to Core's own error (502, 429, 400 and so on). | Mapped error | Released | `upstream_error` |
| 4 | Provider rejects the platform's own key or quota | Treated as a platform fault, never relayed verbatim. Alert. | 503 | Released | `platform_error` |
| 5 | Gateway policy refusal: `policy_budget_exceeded` or `policy_rate_limited` | Release. Alert class "gateway guard tripped". | 503 | Released | `gateway_error` |
| 6 | Gateway policy refusal: `policy_access_denied`, `policy_model_blocked` or `policy_provider_blocked` | Release. Alert class "gateway misconfiguration". | 503 | Released | `gateway_error` |
| 7 | Gateway reports a dropped cap parameter or a converted request type (BF-63 [Verified (tag)]) | Gateway fault. Release, alert, and the route is disabled. | A Core-authored 5xx error | Released | `gateway_error` |
| 8 | Bifrost-side deadline or idle timeout on a stream; the 504 carries inline `billed_usage` | Capture that usage; flag it `estimated` when the gateway marks it as an estimate | An error event on the stream (504 `upstream_timeout` if no byte was sent yet) | Captured | `timeout` |
| 8a | Bifrost-side timeout on a non-streaming request: no usage is recorded (BF-46 [Verified (tag)]) | Release. Any provider cost is absorbed; with no usage and no evidence figure it is visible only in provider-invoice reconciliation (R4). | 504 `upstream_timeout` | Released | `timeout` |
| 9 | Success with zero or absent usage, stream or non-stream ("usage unknown") | Status `settling`. Look for gateway evidence, then fall back to Core's own estimate (flagged). The model is reported for delisting. | The normal response | Captured from evidence or estimate | `success` |
| 10 | Customer disconnects; policy is drain | Core keeps reading the gateway response to the end and settles on exact usage | Nothing (the customer has left) | Captured | `client_cancelled` |
| 11 | Customer disconnects; policy is cancel (opt-in models, streams after the first chunk only) | Core writes `termination_cause` (the column on the request row that records, before Core closes an upstream connection, why it does so), closes the upstream connection and, in the same transaction that sets `settling`, shrinks the hold to the charge for an upper bound of the input plus the output relayed so far. The final charge comes from evidence under ADR-15 and never exceeds the shrunken hold. | Nothing (the customer has left) | Captured, at most the shrunken hold | `client_cancelled` |
| 12 | Core's backstop timeout fires | Treated as a gateway fault. `termination_cause` is written, the connection is closed, settlement is deferred to evidence. Evidence with provider-reported usage: capture. Evidence that carries only a gateway estimate, or no evidence: release, plus a reconciliation item; the cost is absorbed (ADR-15: after a Core backstop timeout estimate-only evidence is never charged). | 504 `upstream_timeout` | Captured from provider-reported evidence, else released | `timeout` |
| 13 | Core crashes mid-request | The reservation stays `held`. When its lease lapses, the worker fetches gateway evidence by `attempt_id`. Evidence with provider-reported usage: capture. Evidence with only a gateway estimate: release, record the absorbed cost and open a reconciliation item (ADR-15). Evidence still in status `processing`: wait. No terminal evidence by `expires_at`: the sweeper expires the hold (`closed_by = sweeper`) and a reconciliation item is opened. | A broken connection | Captured from provider-reported evidence, released, or expired | `abandoned` when the hold is expired (the request becomes `released`) |
| 14 | Evidence with chargeable usage arrives after the hold expired | Late capture by the worker (`expired → captured`): the balance is charged, the reserved amount is not touched (it was already freed), the request moves `released → settled`, and a reconciliation item is opened. ADR-15 applies as in rows 12 and 13: after a Core crash or a Core backstop timeout only provider-reported usage (`gateway_reported`) is captured late; estimate-only evidence is not, and the request stays `released`. | Nothing | Captured late | As recorded by the evidence |
| 15 | PostgreSQL unavailable at settlement | Bounded retry in process. If that fails, the lease lapses and the worker recovers the request from gateway evidence. Valkey may carry a wake-up hint containing ids only, never amounts. | The response was already delivered | Settled later by the worker | Unchanged |
| 16 | Actual charge is larger than the hold (the estimate fell short) | Capture the actual amount; the balance may go negative. `overage_micros` is recorded; a metric and an alert fire; the organization is blocked from new requests while its available balance is zero or less. | The normal response | Captured in full | `success` |
| 17 | Content-filter refusal that carries usage | Capture the reported usage; the finish reason is passed through | The normal response with its finish reason | Captured | `content_filtered` |
| 18 | Stream truncated by the provider after output began | No charge in v1; the provider cost is recorded as absorbed (`absorbed_cost_usd`) | An error event, no `[DONE]` | Released | `upstream_error` |

Two principles summarise the table. The customer is charged for usage that the provider reported, or that evidence supports, on a request the platform dispatched correctly. The customer is never charged for a platform or gateway fault, and an estimated charge is allowed only where ADR-15 permits it and is always flagged. Each row of the charging policy is for the owner to confirm (OD-03); the policy table itself is in [Billing design](./BILLING_DESIGN.md).

### 8.6 Deferred settlement

Deferred settlement handles every request whose usage is not known when the response ends.

1. The request is set to status `settling` and `settle_after` is set.
2. The worker claims due rows with `FOR UPDATE SKIP LOCKED`, so several workers never process the same row. The claim is its own short transaction: it advances `settle_after`, increments `settle_attempts` and commits.
3. With no transaction open, the worker calls `FetchEvidence(attempt_id)`; claim and fetch repeat with backoff until the grace period ends. No network call is ever made inside a database transaction. The grace period is longer than the maximum request duration plus Bifrost's log batch interval, because Bifrost writes a log row only after the request completes and writes rows in batches (BF-45 [routes Verified (tag); content Verified (main)]).
4. An evidence row in status `processing` is not evidence. "No row" can mean not finished, dropped or never arrived (BF-67 [routes Verified (tag); field content read on `main`]).
5. When the grace period ends without usable evidence, the worker falls down the hierarchy of ADR-15: Core's own estimate where an estimate may be charged, otherwise release.
6. The close is a separate settle transaction with the step order of Step 9. It goes through the same compare-and-set as inline settlement (ADR-17), so a late inline settlement, the worker and the sweeper cannot all succeed.

The three delivery layers, in order, are: **inline settlement** by the request handler (`closed_by = inline`); the **worker**, which performs deferred settlement, recovers holds whose lease has lapsed, and performs late captures (`closed_by = worker`); and the **sweeper**, which only expires holds that are past `expires_at` with no live lease and no terminal evidence (`closed_by = sweeper`). `closed_by = staff` is the exceptional manual resolution of a reconciliation item. A property test of the interleavings of inline settlement, worker, sweeper and late evidence is an exit criterion of Phase 2.

### 8.7 Request status

`inference_requests.status` has five values. The diagram is derived from the steps and branches above.

```mermaid
stateDiagram-v2
  [*] --> reserved: Step 6 commits
  reserved --> in_flight: Step 7 dispatch starts
  reserved --> released: Hold released or expired before dispatch
  in_flight --> settled: Inline settlement or worker recovery captures
  in_flight --> released: Inline settlement or worker releases, or sweeper expires the hold
  in_flight --> settling: Usage unknown, cancel or backstop timeout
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

Three rules of the diagram are fixed. `reserved → released` is allowed: the hold was released, or expired, before the dispatch happened. When the sweeper expires a hold, the request becomes `released` with outcome `abandoned`. A late capture (reservation `expired → captured`, performed by the worker) moves the request `released → settled`; this is the only way out of `released`, and a request whose reservation is `released` stays released. These transitions are exercised by the interleaving property tests of Phase 2.

---

## 9. Data architecture overview

The data model is specified in [Database schema](./DATABASE_SCHEMA.md). This section gives only the architectural frame.

### 9.1 PostgreSQL

| Aspect | Design |
|---|---|
| Topology | One PostgreSQL server, version 16 or newer, hosting two databases (ADR-19) |
| Database `bdrouter` | Owned and migrated by Core (`bdrouter migrate`, forward-only SQL migrations). Holds identity, staff, API keys, catalog, pricing, wallets, reservations, the ledger, requests, usage, payments and operational tables. |
| Database `bifrost` | Owned and migrated by Bifrost itself: its configuration store and log store. Core never connects to it. |
| Clock | The database clock (`now()`) decides every expiry and every effective date |
| Money | 64-bit integer micro-units with a currency code; prices as exact decimals (ADR-10) |
| Immutability | Ledger and audit tables are append-only: the runtime role has no `UPDATE` or `DELETE` on them, and on the ledger a trigger blocks both as well. The audit log is hash-chained. Its chain head is exported periodically outside the database and a worker job verifies the chain against the exported heads; both are delivered in Phase 3 with the audit log. |
| Partitioning | `inference_requests` and `usage_records` are range-partitioned by month on their UUID version 7 key. A worker job creates partitions ahead of time; a `DEFAULT` partition exists as a safety net, and an alert fires if any row lands in it. Reservations, ledger and audit tables are not partitioned in v1. |
| Backups | Required and encrypted; the mechanism depends on the hosting target (OD-11) |

| Role | Used by | Privileges |
|---|---|---|
| `bdrouter_owner` | `bdrouter migrate` | Owns all objects in database `bdrouter`; runs migrations |
| `bdrouter_app` | `edge`, `api`, `admin`, `worker` at run time | Reads and writes data; no schema changes; no `UPDATE` or `DELETE` on `ledger_transactions`, `ledger_entries`, `audit_logs`, `security_events` |
| `bdrouter_ro` | Reporting and support | Read-only |
| `bifrost` | The Bifrost container | Owns database `bifrost` only |

There are no grants across the two databases.

### 9.2 Valkey

Valkey is a performance component, not a store of record (ADR-18).

| Used for | Not used for |
|---|---|
| Rate-limit counters (requests and tokens per minute) | Balances, holds or any amount |
| Concurrency leases with an expiry refreshed by the owning request | Identity decisions without verification: cached authentication entries are sealed with a message authentication code and live at most 30 seconds |
| The sealed authentication cache | Anything that must survive a restart |
| Wake-up hints for the worker (ids only) | Bifrost's semantic cache: plain Valkey without a search module does not work for it (BF-59 [Verified (main; identifier present at tag)]) |

The eviction policy is `volatile-lru` and every key has a time to live. Each process connects with its own access-control user. If Valkey is lost, Core authenticates from PostgreSQL and limits with a conservative in-process limiter.

---

## 10. Frontend architecture

| Aspect | Design |
|---|---|
| Applications | `apps/web`: the customer console and the public marketplace catalog. `apps/admin`: the staff console. Both are Vue 3 + TypeScript applications built with Vite, in one pnpm workspace. |
| Customer console (`apps/web`, signed in) | Sign-up and sign-in, API keys, wallet and transactions, manual top-up claims, usage, request history, account and notification settings; calls `/api/v1` with the session cookie. |
| Marketplace (`apps/web`, public) | Model list, model detail with capabilities and list prices, provider list; needs no session; reads only the cacheable `/catalog/*` endpoints. |
| Staff console (`apps/admin`) | One area per Admin API group (staff, catalog and routes, prices and exchange rates, organizations and users, wallets, approvals, payments and top-up review, requests, reconciliation, audit log, settings and drain, gateway health); what a role sees follows the permission matrix, which is enforced by the API and not by the screens. |
| Deployment | Each is a static build served by its own container (`web`, `admin`). The `admin` application is deployed separately and is not publicly routed by default. |
| API access | Both call Core only: `apps/web` calls the management API (`/api/v1`), `apps/admin` calls the admin API (`/admin/v1`). Neither talks to Bifrost, PostgreSQL or Valkey. |
| Generated client | `packages/api-client` is a TypeScript client generated from Core's OpenAPI 3.1 documents (`management.yaml`, `admin.yaml`), so the frontends cannot drift from the API contract. A shared user-interface package is added only when both applications need the same components. |
| Session model | Server-side sessions. The browser holds an opaque session cookie (`HttpOnly`, `Secure`, `SameSite`); the token is stored hashed on the server. State-changing requests carry a CSRF token header. No credential is kept in browser storage. |
| Staff sessions | A separate cookie name, a separate listener, short sessions and mandatory TOTP (ADR-31) |
| Origins | Configuration, not code (ADR-30). Recommended default: console and management API on one origin, routed by path, so no cross-origin resource sharing is needed; admin application and admin API together on a separate listener. Placeholders: `{CONSOLE_BASE_URL}`, `{MANAGEMENT_API_BASE_URL}`, `{ADMIN_BASE_URL}`, `{INFERENCE_BASE_URL}`. The development environment does not follow this default yet: the consoles and their APIs are on different ports, and Core sends no cross-origin headers. The placeholder pages call no API; see [section 16.2](#162-technical-questions-still-open). |
| Public catalog | The catalog pages read unauthenticated, cacheable endpoints of the management API (`/catalog/models`, `/catalog/providers`) |
| Secrets in the user interface | An API key is displayed once, at creation, and can never be retrieved again |
| Scope of "marketplace" | v1 assumes a public catalog of models with prices, operated by BDRouter only. Anything beyond that is owner decision OD-09. |

---

## 11. Monorepo structure

### 11.1 Proposed layout

Phase 0 created only `docs/`. The Phase 1 foundation (commit `de56e7e`) created the rest of this tree, except `LICENSE`, `tests/contract/`, `tests/e2e/` and `tests/load/`, which did not exist at that commit.

```text
bdrouter/
├── CLAUDE.md                 project instructions
├── README.md  CONTRIBUTING.md  SECURITY.md
├── LICENSE                   owner to choose (OD-10)
├── .gitignore  .gitattributes  .editorconfig  .dockerignore  .env.example  Makefile
├── .golangci.yml  .gitleaks.toml
├── package.json  pnpm-workspace.yaml  pnpm-lock.yaml  eslint.config.js  tsconfig.base.json
├── docs/                     PRD, ARCHITECTURE, DATABASE_SCHEMA, API_SPECIFICATION,
│                             BILLING_DESIGN, SECURITY, DEVELOPMENT_ROADMAP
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
│   │                         pg_hba.conf)
│   └── bifrost/              VERSION (tag and digest), config.json template (environment
│                             references only), pinned copies of the pricing and
│                             model-parameters datasheets
├── tests/                    a second Go module
│   ├── bifrostlint/          configuration lint: rules, fixtures and tests
│   ├── cmd/bifrost-lint/     its command
│   ├── contract/             Bifrost contract tests (pinned image + mock upstream)
│   ├── mock-upstream/        scriptable OpenAI-compatible mock provider
│   ├── e2e/                  end-to-end tests
│   └── load/                 load tests
├── scripts/                  checks called by the Makefile, Git hooks
└── .github/                  CODEOWNERS, workflows/ (ci.yml, secret-scan.yml)
```

Notes on the layout:

- **Packages.** At the foundation commit `apps/core/internal/` holds `platform` (`config`, `database`, `health`, `httpserver`, `ids`, `logging`, `migrate`), `apikeys`, `archcheck` and `devseed`. The other packages of section 6.2 are created by the work package or phase that needs them.
- **Go toolchain.** Go 1.27.5 is pinned in the `go.mod` of `apps/core` and of `tests`. Core does not import Bifrost, so Bifrost's own toolchain requirement does not apply to Core.
- **Frontend workspace.** A pnpm workspace covers `apps/web`, `apps/admin` and `packages/api-client`.
- **No dependency is installed in Phase 0.**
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
| `postgres` | PostgreSQL 16 or newer, pinned | — | `pg_isready` | `pgdata` | `db-net` | None; `docker compose exec` reaches it |
| `postgres-init` | One-shot script that creates the databases `bdrouter` and `bifrost` and the four roles | `postgres` | Exits 0 | — | `db-net` | — |
| `valkey` | Valkey, pinned | — | `PING` | `valkey-data` | `cache-net` | — |
| `migrate` | Core image running `bdrouter migrate` | `postgres-init` | Exits 0 | — | `db-net` | — |
| `mock-upstream` | Built from `tests/mock-upstream` | — | HTTP | — | `gw-net` | — |
| `bifrost` | `maximhq/bifrost` v2.9.2, by digest | `postgres-init` | `/health` | `/app/data`; `config.json` and the datasheets mounted read-only | `gw-net`, `db-net` | **None** |
| `mailpit` | Mailpit, pinned | — | HTTP | — | `app-net` | Its web interface port |
| `core` | Core image running `bdrouter serve` | `migrate`, `bifrost`, `valkey` | `/readyz`, through `bdrouter healthcheck` | — | `app-net`, `gw-net`, `db-net`, `cache-net` | Inference, management API and admin ports |
| `web` and `admin` | Vite development servers | `core` started, not necessarily ready | HTTP | Source mounts, read-only | `app-net` | Development ports |
| `seed` | One-shot, only through `make seed`: creates a development organization and prints its API key | `migrate` | — | — | `db-net` | — |

The file is `deploy/compose/docker-compose.dev.yml`. Every published port is bound to `127.0.0.1`. `make dev-check` starts a throwaway copy of the environment and tests the statements of this section and the next one about networks, ports and database roles.

Start order follows from the "starts after" column: PostgreSQL, then the initialisation script, then migrations and Bifrost, then Core, then the frontends.

In development one `core` service runs every listener through `bdrouter serve`. The separate containers `core-edge`, `core-api`, `core-admin` and `core-worker` are the names used when the processes are run apart, from staging onwards.

### 12.2 Networks

| Network | Members | Purpose |
|---|---|---|
| `app-net` | Core, `web`, `admin`, `mailpit` | Frontends and development tools reach Core |
| `gw-net` | `core` in development; `core-edge` and `core-worker` when the processes run apart; `bifrost`, `mock-upstream` | The network on which Core reaches Bifrost; meant to be the only one, see the known gap below |
| `db-net` | Core, `bifrost`, `postgres`, `postgres-init`, `migrate`, `seed` (development only) | Database access |
| `cache-net` | Core, `valkey` | Valkey access |

Network intent for every environment (the known gap below describes where the first rule is not met yet):

- Bifrost is reachable only on `gw-net`, and only from `core-edge` and `core-worker` (`core-api` and `core-admin` have no route to it); in development the single `core` service takes their place. Nothing publishes Bifrost's port. Bifrost reaches PostgreSQL on `db-net`.
- `web` and `admin` never reach `db-net`, `cache-net` or `gw-net`.
- In production, Bifrost's egress is restricted to provider hosts and, if one is used, the datasheet mirror.

**How development isolates the networks.** `gw-net`, `db-net` and `cache-net` are Docker networks with `internal: true`, so their members have no route to the internet, and with the bridge option `com.docker.network.bridge.gateway_mode_ipv4: isolated`, so the host has no address on them. The second setting is needed because a Linux host otherwise reaches a container by its IP address even when no port is published, and Bifrost would then be reachable from the host. It requires Docker Engine 28 or newer. Only `app-net` has a route to the host and the internet. Core is attached to it, so Core's own egress is not restricted in development.

**Known gap: `db-net` also leads to Bifrost.** Bifrost listens on all interfaces and is a member of `db-net`, so every other member of that network can open its port. In development this gives the single `core` service nothing it does not already have, and the only other members are the database and one-shot jobs. When the processes run apart, `core-api` and `core-admin` need `db-net` for PostgreSQL and would therefore have a route to Bifrost, against the first rule above and against section 12.3. They would still hold no credential for it. The networks must be changed before the processes run apart, that is before the Phase 2 staging deployment. A separate network for Bifrost and PostgreSQL is one way; the solution is not chosen yet (section 16.2).

### 12.3 Process separation and credentials

When the processes are separated, each receives only the secrets it needs. The complete secrets inventory is in [Security](./SECURITY.md). The placement of the two Bifrost credentials is an architectural matter:

| Process | Needs the gateway network | Bifrost admin credential | Profile virtual key |
|---|---|---|---|
| `core-edge` | Yes | No | Yes: inference requests and the canary behind its readiness check |
| `core-worker` | Yes | **Yes, and it is the only holder** | Yes: probes (including those requested through the Admin API, which are queued for it) and drift checks |
| `core-api` | No | No | No |
| `core-admin` | No | No | No: it queues probe requests for the worker |

`core-api` and `core-admin` hold no gateway credential and have no route to the gateway network; the admin credential lives only in `core-worker`. For the path over `db-net` this is a requirement that the network layout does not meet yet; see the known gap in [section 12.2](#122-networks).

### 12.4 Production topology

**The production topology is not designed, because the hosting target is not decided (OD-11).** No server, region, orchestrator, load balancer, registry or domain is assumed. The first staging deployment, planned as a single host running Compose, depends on that decision.

Whatever target is chosen must preserve these invariants:

| Invariant | Reason |
|---|---|
| Bifrost's port is never published and only `core-edge` and `core-worker` can reach it | BF-50 [Verified (main; identifier present at tag)]: one listener, no TLS, dashboard always on |
| The link between Core and Bifrost stays inside a private network segment | Bifrost serves plain HTTP (BF-50 [Verified (main; identifier present at tag)]), and the link carries the profile virtual key and, later, customer provider keys. How this is achieved is decided with the hosting target. |
| TLS terminates at a reverse proxy in front of `core-edge` and `core-api` | No product is chosen for the proxy |
| The admin listener is not routed by the public proxy by default | ADR-30, ADR-31 |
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

Every Core process exposes `GET /metrics` on an internal address. The metric families below are a proposal; names are fixed in Phase 1.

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

Core writes structured logs, one event per line. A request log line carries `request_id`, `attempt_id`, organization id, API key id, model slug, served provider and model, HTTP status, outcome, fault domain, token counts, charge, durations and the usage source. Security-relevant events (failed logins, permission denials, bursts of failed key authentication) are also written to the `security_events` table, and every staff write is recorded in the hash-chained `audit_logs` table; both are specified in [Database schema](./DATABASE_SCHEMA.md) and [Security](./SECURITY.md).

Error text that comes from a provider or from the gateway is never written to a customer response and is not logged verbatim, because it can quote prompt content or account identifiers.

### 13.4 Traces

Core creates a trace for each request and generates the `traceparent` header it sends to Bifrost. A `traceparent` supplied by a customer is not forwarded upstream (ADR-13). Spans cover the lifecycle steps of section 8: authentication, rate limiting, pricing, reservation, the gateway call and settlement. Span attributes follow the same ids-and-counts rule. The tracing library and the trace backend are chosen in Phase 1; none is installed in Phase 0, and no hosted observability service is assumed.

### 13.5 Health endpoints

| Endpoint | Meaning |
|---|---|
| `GET /healthz` | The process is alive |
| `GET /readyz` | The process can do its job. For the inference path this includes PostgreSQL, gateway liveness and a passing authenticated canary for every gateway profile, because Bifrost can boot healthy while a misdeclared virtual key makes every request fail (BF-30 [Verified (tag)]). |
| `GET /metrics` | Metrics in a scrape format |

None of these is routed publicly. The admin API additionally exposes a "gateway health" view: canaries, drift-check results and the dropped-log counter.

### 13.6 What Bifrost OSS offers

| Capability | Status | Label | Use by BDRouter |
|---|---|---|---|
| Logging plugin with a log store (SQLite, PostgreSQL or ClickHouse) | Open source | BF-11 [Verified (main; identifier present at tag)]; BF-54 [store shape Verified (tag); remainder Verified (main)] | **Used**: enabled, PostgreSQL, content logging off. It is the source of evidence rows. |
| Logs API (`GET /api/logs`, `GET /api/logs/{id}`, `GET /api/logs/dropped`) | Open source | BF-45, BF-67 [routes Verified (tag); content Verified (main)] | **Used** by the worker, read-only |
| Prometheus telemetry, served at `/metrics` on the same single listener | Open source | BF-11, BF-50 [Verified (main; identifier present at tag)] | Optional. It may be scraped from inside the private network; nothing in the design depends on it. How scraping authenticates must be checked before it is used. |
| OpenTelemetry plugin | Open source | BF-11 [Verified (main; identifier present at tag)] | Not part of the v1 profile. Enabling an exporter is a later, reviewed change that must first confirm it exports no content. |
| Request id echo (`x-bifrost-request-id`) and log metadata from `x-bf-lh-*` headers | Open source | BF-44 [Verified (tag)]; BF-55 [Verified (main; identifier present at tag)] | **Used** for correlation and, through `x-bf-lh-purpose`, to mark platform-initiated calls |
| Alerting | Not in the open-source gateway | BF-10 [Enterprise-only] | Not available. Alerts are raised from Core's metrics. |
| Connectors for Datadog, BigQuery, Kafka, Pub/Sub and Splunk | Not in the open-source gateway | BF-10 [Enterprise-only] | Not available |
| Audit logs | Not in the open-source gateway | BF-10 [Enterprise-only] | Not available. Core keeps its own audit log. |

Bifrost's logs are written asynchronously in batches and can be dropped (BF-45 [routes Verified (tag); content Verified (main)]). They are evidence for reconciliation, never a ledger.

### 13.7 Conditions that raise an alert

| Condition | Source |
|---|---|
| Gateway guard tripped (`policy_budget_exceeded`, `policy_rate_limited`) | Section 8.5, row 5 |
| Gateway misconfiguration (`policy_access_denied`, `policy_model_blocked`, `policy_provider_blocked`) | Section 8.5, row 6 |
| A dropped cap parameter or converted request type was reported | Section 8.5, row 7 |
| A canary, probe or drift check fails | Sections 7.3 and 7.4 |
| The platform's own provider key or quota is rejected | Section 8.5, row 4 |
| A model returns success with zero usage | Section 8.5, row 9 |
| An overage occurs (charge larger than hold) | Section 8.5, row 16 |
| The dropped-log counter rises | `EvidenceHealth()`; the affected reconciliation windows are marked `evidence_incomplete` |
| The per-provider spend rate exceeds its threshold | Section 7.3 |
| The exchange rate approaches its maximum age | `system_settings.fx_max_age` |
| Rows land in a `DEFAULT` partition | Section 9.1 |
| A wallet balance goes negative | Section 8.5, row 16 |
| A reservation stays held past its expiry without a live lease | Invariant I5 |
| Verification of the audit chain against an exported head fails | Section 9.1; [Security](./SECURITY.md) |

The table covers the conditions that follow from the architecture. Alerts on security and money-control signals (for example a violated ledger invariant, gateway log rows that match no Core request, staff login anomalies, or a change to the price and exchange-rate guard-rail percentage or to the single-operator daily cap of ADR-31), and the urgency of every alert, are in [Security](./SECURITY.md).

How alerts are delivered (channel, on-call arrangement) depends on the hosting and staffing decisions and is not designed here.

---

## 14. Resilience, failure modes and scaling path

### 14.1 What happens when a component fails

| Component | Effect | How the system behaves |
|---|---|---|
| Bifrost (down or unreachable) | Inference is unavailable. Bifrost is a single point of failure in v1 (ADR-20). | Core answers 502 or 503 and releases the hold. Console, top-ups, catalog and admin keep working. Requests that were in flight follow the failure branches of section 8.5. |
| Bifrost (planned restart) | Inference pauses | Drain mode (section 7.5): new requests get 503 with `retry-after`, in-flight requests finish first |
| Bifrost (crash) | In-flight requests break; evidence for them may never be written | The affected requests follow the failure branches of section 8.5: a gateway fault is never charged from an estimate, so where no usage was reported the hold is released or expires and a reconciliation item records any absorbed cost. What Bifrost loses on a crash is measured by CT-13. |
| AI provider | The models routed to it fail | Provider errors release the hold. With one route per model in v1 (ADR-14) the model is unavailable until the provider recovers or staff change the route. |
| PostgreSQL | No hold can be placed | Core fails closed: no reservation means no dispatch. A request already dispatched completes; its settlement is retried in process and then recovered by the worker from gateway evidence. How Bifrost itself behaves without its database is measured by CT-27. |
| Valkey | Rate limiting and the authentication cache degrade | Core authenticates from PostgreSQL and uses a conservative in-process limiter. No money is at risk (ADR-18). |
| `core-edge` (crash) | Requests it was serving break | Their holds stay held until the lease lapses; the worker then settles them from evidence, or the sweeper expires them (section 8.5, row 13) |
| `core-worker` (down) | Deferred settlements, lapsed-lease recovery, late captures, sweeps, rollups, notices, probes, drift checks and reconciliation pause | Inline settlement continues, so normal requests are unaffected. Holds awaiting deferred settlement stay held, which temporarily lowers those customers' available balance. Work resumes when the worker returns; nothing is lost because the queue is in PostgreSQL. |
| Reverse proxy | Everything public is unreachable | Depends on the hosting target (OD-11); not designed |
| Vendor datasheet host | None in steady state, if the datasheets are pinned to BDRouter-held copies | Without pinned copies, a first boot with an empty database fails when either datasheet is unreachable (BF-72 [Verified (main; identifier present at tag)]); CT-01 establishes the exact behaviour |
| Bifrost log pipeline (rows dropped) | Evidence is missing for some requests | The dropped-log counter rises, the windows are marked `evidence_incomplete`, and missing evidence is treated as "unverified", not as an error |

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
| `core-edge`, `core-api` | Processes hold no durable state, so more than one can run behind the proxy | Add instances. Limits and leases are already shared through Valkey. |
| `core-worker` | Jobs claim rows with `FOR UPDATE SKIP LOCKED` | Add workers; they do not collide |
| PostgreSQL | One server | High-volume tables are already partitioned by month. Replication and failover depend on the hosting target and are not designed. |
| Valkey | One instance | Not a store of record, so it can be replaced or resized without data migration |
| Bifrost | One replica | Section 14.2 |
| Wallet row | Each request updates its wallet row twice: once to reserve and once to settle. An organization with very high concurrency contends on that one row. | Measured in the load test. The documented path, not built in v1, is leased sub-balances or micro-batched captures. |

The lock order is always reservation, then wallet, then ledger, then the request row, and settlement touches the wallet row once, which keeps contention predictable and avoids deadlocks between settlement paths.

The target scale (requests per second, number of tenants) is owner decision OD-15. It sets the sizing and the target of the load test CT-15. The vendor's published performance figures for Bifrost are Unverified (BF-62) and are not used for sizing.

---

## 15. Technical risks

Financial risks and security risks have their own registers in [Billing design](./BILLING_DESIGN.md) and [Security](./SECURITY.md). This table covers the technical and architectural risks.

| # | Risk | Why it matters | Mitigation or handling |
|---|---|---|---|
| 1 | Bifrost single replica is a single point of failure for inference | Any Bifrost outage stops all inference | Clean degradation, drain mode, no financial state in Bifrost; high-availability options in section 14.2 |
| 2 | Every gateway configuration change needs a restart | Adding a model or rotating a key interrupts inference | Drain runbook (section 7.5); accepted limit of v1 |
| 3 | Bifrost release churn and breaking changes in the unreleased v3.0.0 | An upgrade can break the adapter or the configuration | Pin by version and digest (ADR-26); anti-corruption layer (ADR-04); contract suite gates every upgrade |
| 4 | Bifrost facts were verified by reading, not by running the pinned release | A behaviour may differ in the real image | Contract tests CT-01 to CT-28 before any reliance; dispositions in Appendix B |
| 5 | Providers that do not use the OpenAI wire format are unverified | Usage and cap handling may differ for Anthropic, Gemini, Bedrock and others | CT-17 per launch model before it can be listed |
| 6 | Streaming usage reliability per provider is unverified | A stream may end with zero usage | `usage_reliability` gate on listing (a model can be active only when `provider_models.usage_reliability` is `verified`, which CT-17 sets); deferred settlement; alert for delisting |
| 7 | Drain bills undelivered output; cancel bills estimates | Either policy can displease a customer | Drain is exact and bounded by the cap; owner decision OD-02 |
| 8 | Bifrost logs are lossy, so evidence can be missing | Deferred settlement and reconciliation depend on evidence | Dropped-log counter, `evidence_incomplete` marking, Core estimates where permitted, absorbed cost recorded |
| 9 | Vendor datasheets influence gateway behaviour | A vendor-side change could alter what is sent upstream | Pin both datasheets to BDRouter-held copies; compatibility plugin off; CT-01, CT-20 |
| 10 | Contention on a hot wallet row | Throughput ceiling for a very active organization | Measured in the load test; documented scale path (section 14.3) |
| 11 | Input-token estimation for Bangla and mixed-script text | An estimate that is too low causes overages; too high refuses affordable requests | Upper-bound estimator with a per-family factor and a safety margin; overage metric to tune it |
| 12 | Provider price changes and unsupported price dimensions | Margin can turn negative unnoticed | Versioned provider costs; margin reconciliation (R6); models with unsupported dimensions are not listed |
| 13 | Exchange-rate management | A stale or wrong rate misprices every request | Versioned rates with approval, maximum age, fail closed |
| 14 | The Bifrost encryption key cannot be rotated | A leaked key cannot be replaced without wiping Bifrost's database | Set before first start, backed up separately, tightly held; CT-28 |
| 15 | No signature was found for the v2.9.2 image (BF-04) | Supply-chain integrity cannot be checked against a signature | Pinned by digest since Phase 1; the mirror and a scan of the image are still to be done |
| 16 | Vendor performance numbers are unverified | Sizing could be wrong | Own load test (CT-15) at the target scale (OD-15) |
| 17 | Payment gateway capabilities are unknown | The payment port may not fit a real gateway | Port with a `Capabilities` operation; manual top-up first; OD-04 |
| 18 | Legal and regulatory review is outstanding | Data protection, e-commerce, payment and tax rules may impose requirements | Nothing is asserted; review is needed before launch (OD-05, OD-13, OD-14) |
| 19 | The hosted Bifrost documentation was unreachable | The documentation source in the repository was read instead and may differ from the hosted site | Code was preferred over documentation; contract tests decide |

---

## 16. Open questions and owner decisions

### 16.1 Owner decisions relevant to the architecture

The full list of owner decisions, OD-01 to OD-17, is in the [PRD](./PRD.md). None of them is resolved by assumption in this document. Where a recommendation exists it is stated, and the owner decides.

| Id | Decision | Why the architecture needs it | Recommendation |
|---|---|---|---|
| OD-01 | Wallet currency, and who sets the exchange rate and spread | ADR-11; the price and hold calculation | BDT wallets with USD price lists; needs finance and legal confirmation |
| OD-02 | Disconnect policy: drain or cancel per model | ADR-16; failure branches 10 and 11 | Drain as the default |
| OD-03 | The charging policy table | Section 8.5 depends on each row | The defaults in [Billing design](./BILLING_DESIGN.md), each to be confirmed |
| OD-04 | Payment gateway or gateways for BDT, merchant onboarding, minimum top-up | ADR-22; the webhook path and the need for a public HTTPS origin | None; manual top-up first |
| OD-07 | Launch providers and models | Which providers appear in `config.json`; which CT-17 runs are needed | None |
| OD-08 | Whether to offer BYOK, and the fee model | ADR-23; the second Bifrost instance | None; designed as a later phase |
| OD-09 | What "marketplace" means beyond a public model catalog | Scope of `apps/web` and the catalog | v1 assumes a public catalog operated by BDRouter only |
| OD-10 | Licence for this public repository, and whether the code stays public | Section 11.2; secrets and CI rules for a public repository | No specific licence. Decide before or during Phase 1: the repository is already public, and code published without a licence is "all rights reserved" by default. Does not block Phase 1 work |
| OD-11 | Hosting target, region and deployment model | Section 12.4; backups, high availability, alert delivery | None; a single-host Compose staging environment is the first milestone that needs it |
| OD-12 | Transactional email provider and sender domain | ADR-32 | None; development uses a local mail catcher |
| OD-13 | Provider procurement: how provider accounts are funded in US dollars from Bangladesh and by which legal entity; each provider's terms on resale and supported regions | Without provider accounts no model can be verified (CT-17) or listed | None; to be confirmed with the bank and legal advisers |
| OD-15 | Target scale: requests per second and number of tenants | Sizing and the load test CT-15 | None |
| OD-16 | Use of the Bifrost name in marketing | The Apache-2.0 licence grants no trademark rights (BF-02 [Verified (main; identifier present at tag)]) | None; not legal advice |
| OD-17 | Staffing for maker-checker | ADR-31; single-operator mode is a temporary exception | At least two staff members for financial approvals |

### 16.2 Technical questions still open

These are design points this document leaves open. They are not owner decisions; they are settled by the Phase 1 contract results or by the detailed design of the phase that needs them.

1. **The exact canary request.** It must authenticate with the profile's virtual key and must not need a real provider account. Chosen in Phase 1.
2. **Concrete timeout values.** Section 8.4 fixes the order, not the numbers. Chosen in Phase 1 and confirmed by CT-26.
3. **Mapping of the remaining failure branches to `outcome` values.** The outcome of an expired hold is fixed: `abandoned` (section 8.7). For the other branches section 8.5 gives the intended mapping, finalised with the Phase 2 state-machine tests.
4. **Whether Bifrost's metrics or trace export are used at all.** Section 13.6 treats both as optional. Any use must first be checked for authentication and for content capture.
5. **Contract tests without a listed disposition.** Appendix B lists what changes when certain tests fail. Phase 1 gate tests without an entry are dispositioned case by case in the Phase 1 report; CT-15, CT-16 and CT-17 in the phase that runs them.
6. **Labels for unregistered configuration keys.** Several settings in section 7.3 are marked "profile key": their existence was read at the tag, but their behaviour has no entry in the fact register. Their behaviour is to be confirmed in Phase 1 before the configuration template is accepted.
7. **The pinned image digest: recorded.** It is in `deploy/bifrost/VERSION` and under BF-04. What remains open is the mirror: the owner confirms its location, then the image is copied with its digest unchanged.
8. **The route from `db-net` to Bifrost.** `core-api` and `core-admin` would reach Bifrost over the database network once the processes run apart (section 12.2). To be solved before the Phase 2 staging deployment.
9. **The full datasheets.** The pinned copies are a five-model sample (section 7.3). The full files must be obtained, reviewed and pinned before a real model is configured.
10. **Bifrost's model-list refresh.** Whether `framework.pricing.live_models_sync_interval` keeps its default or is set to `0` is decided before the first built-in provider is declared (section 7.3). The fetch at start stays in either case.
11. **How the consoles reach their APIs in development.** The consoles run on ports 5173 and 5174 and the APIs on 8081 and 8082, which are different origins, and Core sends no cross-origin headers. In `.env.example`, `ADMIN_BASE_URL` names the console's port, where no admin API answers, although the staff console uses that setting as its API address. To be settled before a console makes its first API call; ADR-30 recommends one origin per console and its API.

---

## Appendix A. Bifrost capability verification matrix

One row per capability. "Status" describes the open-source gateway at v2.9.2 unless the row says otherwise. The label column uses the labels of [section 1.3](#13-verification-labels-for-bifrost-statements); "Verified" means read in source, not executed. The fact ids refer to [Appendix C](#appendix-c-bifrost-fact-register).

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
| Custom providers | A named instance over a base type (openai, anthropic, gemini, bedrock, cohere, huggingface, replicate, typesafe) with its own base URL. Models are addressed as `provider/model`. Custom providers get no catalogue pricing by inheritance. | Verified (main); pricing statement Verified (main; identifier present at tag) | The development mock provider is expected to be declared as a custom provider. Providers are declared in `config.json`, never through the admin API. | BF-52, BF-48 |
| API endpoints (native) | `POST /v1/chat/completions`, `/v1/completions`, `/v1/responses`, `/v1/embeddings`, `/v1/rerank`, `/v1/audio/speech`, `/v1/audio/transcriptions`, `/v1/images/generations` (and edits and variations), `GET /v1/models`; also batches, files, containers, videos, realtime over WebSocket, `/v1/decisions` and `/v1/ocr`. | Verified (main; identifier present at tag) | Only `POST /v1/chat/completions` and `POST /v1/embeddings`; the per-profile canary may use one further authenticated route, chosen in Phase 1 (section 7.2) | BF-51 |
| Moderations endpoint | There is no `/v1/moderations` | Not supported | Not offered | BF-51 |
| Drop-in provider prefixes | Prefixes such as `/openai`, `/anthropic` and `/genai` on the same listener | Verified (main; identifier present at tag) | Not used; native routes only | BF-50 |
| Listener and TLS | One listener serves inference, the `/api` management API, the dashboard, `/metrics`, `/health`, MCP and relays. No flag disables the dashboard; there is no separate admin port; there is no TLS. | Verified (main; identifier present at tag) | The reason Bifrost is never exposed (ADR-02) | BF-50 |
| Streaming | For OpenAI-wire providers Bifrost forces usage reporting upstream and emits one final synthetic chunk carrying `usage`. Native streams carry a `: heartbeat` comment about once per second. Chat and text streams end with `data: [DONE]`, which is suppressed after an error chunk. Streams retry or fall back only before the first real output. | Verified (tag) for forced usage reporting, heartbeat and `[DONE]`; Verified (main) for the remainder | Core relays streams through its own parser and re-encodes every chunk | BF-42, BF-47 |
| Streaming for other wire formats | Converters for Anthropic, Gemini, Bedrock and others feed the same mechanism but were not read line by line | Unverified | A model is listable only after CT-17 on the real provider | BF-42 |
| Passthrough routes | Omitting a built-in provider's `passthrough` block forwards every passthrough route; `{"allowed_routes": []}` forwards none; custom providers forward none by default | Verified (tag) | Locked down on every provider; CT-14 | BF-71 |
| Stateful objects and ownership | `client.enforce_vk_object_ownership` (default true) scopes files, batches, videos, containers, container files, cached contents and live sessions to the virtual key that created them | Verified (main); the list of covered objects is the one read at the tag | Not exposed: all customers share one virtual key, so there is no per-customer isolation (ADR-06) | BF-34 |
| Server-side fetching of content URLs | Bifrost can fetch customer-supplied content URLs from its own network position for providers that need inline data | Verified (main; identifier present at tag) | Core rejects `http` and `https` content URLs (ADR-13) | BF-66 |
| Compatibility plugin | On by default when its flags are omitted. May convert chat requests to the Responses API, drop parameters the vendor datasheet marks unsupported (including `max_completion_tokens`) and rewrite values. Reports drops and conversions in `extra_fields`. | Verified (tag) | Every flag set to false; the adapter still checks the report fields; CT-20 | BF-63 |
| Caller-controlled headers | Many request headers change behaviour: `x-bf-vk`, `x-bf-direct-key`, `x-bf-api-key(-id)`, `x-bf-eh-*`, `x-bf-dim-*`, `x-bf-lh-*`, `x-bf-cache-*`, `x-bf-session-*`, `x-bf-send-back-raw-*`, `x-bf-disable-content-logging`, `x-bf-async-*`, `x-request-id`, `traceparent` and `baggage`, session headers; plus the body field `fallbacks` | Verified (main; identifier present at tag) | Core forwards no customer header and writes every upstream header itself (ADR-13); CT-11 | BF-55 |

### A.3 Governance, routing and reliability

| Capability | Status in Bifrost OSS v2.9.2 | Verification label | How BDRouter uses it | Fact id |
|---|---|---|---|---|
| Virtual keys | Format `sk-bf-<uuid>`. Generated by the server when created over REST; only `config.json` can declare a chosen value. Accepted in `x-bf-vk`, or in several standard credential headers when the value starts with `sk-bf-`; on the inference path the last qualifying header wins. Values are stored reversibly and returned in plaintext by the admin API unless redaction is requested. A file value without the prefix is replaced, with only a warning in the log. An unresolved environment reference skips the key in the same way on an existing database and makes Bifrost exit on an empty one. | Verified (tag), with the observation noted under BF-30 | One static routing profile, `managed-default`; never a customer identity (ADR-06); canary after every start | BF-30 |
| Mandatory inference authentication | `client.enforce_auth_on_inference` (code default true on fresh deployments) makes a credential mandatory and answers 401 `virtual_key_required` without one. A direct provider key also satisfies it. | Verified (tag) | Set to true explicitly; CT-02 | BF-31 |
| Deny-by-default provider access per virtual key | Provider configurations with `allowed_models` and `key_ids`; an empty list allows nothing. A bare model name triggers weighted provider selection and automatically added fallbacks. This holds with top-level `version: 2` (the value the profile sets explicitly; with `1` an empty list allows everything; Verified (tag), see section 7.3). | Verified (main; identifier present at tag) | The profile lists exactly the allowed providers, models and keys; Core always names the provider | BF-33 |
| Rate limiting | Open source. Counters are in process memory, checked against usage recorded after the response; concurrent requests overshoot; a crash can lose about 10 seconds of counters. | Verified (main; identifier present at tag) | **Not used for tenants.** Core rate-limits with Valkey. | BF-32 |
| Budget management | Open source. US-dollar floating-point caps with no currency field and no BDT. Enforcement is a check of recorded usage against the limit; usage is added asynchronously after the response and flushed to the database every 10 seconds. No reservation, no hold, no estimate of the incoming request. | Verified (main; identifier present at tag) | **Not used for tenants.** Optional as a coarse provider-level guard only; the real guard is Core's spend-rate alarm. | BF-32 |
| Retries | Per provider (`network_config.max_retries`, default 0), with failure classification and key rotation. With the default of 0 an exhausted platform key surfaces as the raw upstream 401, 402 or 403. Retry detail exists only in logs. | Verified (tag) for the default; Verified (main) for the remainder | `max_retries` 1; one customer charge for the serving attempt; CT-12 | BF-47 |
| Fallbacks | Sequential `provider/model` strings in the body field `fallbacks`. One logical request can cause several upstream calls. The serving route is reported in `extra_fields.routing_info` and in `x-bifrost-routing-info-*` headers. | Verified (main) | **Not used** in v1 (ADR-14); CT-24 proves exactly one provider is attempted | BF-47 |
| Load balancing: weighted key selection | Open source: weighted selection among a provider's stored keys | Verified (main; identifier present at tag) | Available through `config.json` when a provider has several platform keys | BF-11 |
| Load balancing: weighted provider selection | Open source: triggered when a virtual key is used with a bare model name | Verified (main; identifier present at tag) | Not used; Core always sends `provider/model` | BF-33 |
| Load balancing: adaptive | Not in the open-source gateway | Enterprise-only | Not available | BF-10 |
| Circuit breaker | Not in the open-source gateway | Enterprise-only | Not available | BF-10 |
| Multi-replica operation | With a database-backed configuration store the gateway is effectively single-replica: no cross-process synchronisation; replicas would each enforce full limits and overwrite each other's persisted usage. The documentation calls multi-node operation on PostgreSQL unsupported; its only documented multi-node pattern is identical, immutable, file-only configuration with restarts. | Verified (main) for the in-process behaviour; Docs-only for the multi-node statements | Single replica in v1 (ADR-20) | BF-20 |
| Clustering and high availability | Not in the open-source gateway | Enterprise-only | Not available | BF-10 |
| Timeouts | Provider request timeout default 300 s; stream idle timeout default 120 s; `max_retries` default 0. The request timeout does not bound a stream's total duration. | Verified (tag) | Set explicitly below Core's timeouts (section 8.4); CT-26 | BF-65 |
| Client disconnect behaviour | Bifrost detects a disconnect and by default cancels the upstream call, then records a 499 `request_cancelled` error whose `billed_usage` holds provider-reported usage topped up by a local tokenizer estimate. The estimate needs the logging plugin, covers chat, text and responses streams, counts the first choice only, is skipped when no chunk had been received or when the datasheet marks the model's cancel billing as none, and uses OpenAI tokenizers unless configured otherwise. A disconnected caller can see it only through logs. Unary cancels and timeouts, and provider-failed streams, record no usage. On streams, deadline (504 `request_timed_out`) and idle-timeout cases deliver `billed_usage` inline; it is attached only from stream-accumulated usage. A per-provider `on_client_disconnect` policy exists. | Verified (tag); whether the estimate still works with content logging disabled is Unverified | Core drains by default and decides cancel by closing its own connection (ADR-16); CT-08, CT-09, CT-19, CT-22 | BF-46 |

### A.4 Usage, cost and evidence

| Capability | Status in Bifrost OSS v2.9.2 | Verification label | How BDRouter uses it | Fact id |
|---|---|---|---|---|
| Usage reporting | Usage tokens are returned inline: prompt, completion and total tokens, with details for cache-read, cache-write and reasoning tokens. `prompt_tokens` is gross (it includes cache tokens). Reasoning tokens are billed inside output. The Responses API uses `input_tokens` and `output_tokens` with the same conventions. | Verified (main; identifier present at tag) | The primary source for settlement (`provider_reported`); CT-04, CT-05, CT-18 | BF-41 |
| Cost reporting to the caller | Bifrost does not return its computed cost: no cost header and no cost in `extra_fields`. `usage.cost` in a response exists only when the upstream provider reported one. | Not supported (returning computed cost); Verified (main; identifier present at tag) | Core prices every request itself (ADR-07) | BF-40 |
| Cost computation inside Bifrost | A floating-point US-dollar figure from a remotely synchronised price sheet, written only to the logs table, governance counters, Prometheus and traces | Verified (main; identifier present at tag) | Reconciliation evidence only | BF-40 |
| Provider-reported cost | A provider-reported `usage.cost` greater than zero overrides catalogue pricing unless `ignore_provider_cost` is true; the shared OpenAI-compatible handler copies `usage.cost` from any upstream | Verified (main; identifier present at tag) | Never trusted; `ignore_provider_cost: true` on custom upstreams; CT-23 | BF-48 |
| Response extensions | `extra_fields` (body placement by default) carries routing information, latency and cache debug data. Errors carry `extra_fields.error_type` with the fault-domain prefixes `caller_`, `policy_`, `provider_` and `bifrost_` and, on Bifrost-ended streams, `billed_usage`. The `headers` placement drops `billed_usage`. HTTP 402 and 429 can come from Bifrost governance or from the provider. | Verified (tag) for placement, the `error_type` vocabulary and the `billed_usage` field; Verified (main) for the remainder | Read by the adapter, never forwarded; CT-06, CT-23 | BF-43 |
| Request ids | A caller-supplied `x-request-id` becomes the Bifrost request id, is echoed as `x-bifrost-request-id`, and is the primary key of the log row. Duplicate ids are silently dropped and concurrent duplicates collide in memory. Fallback attempts get their own rows linked by a parent id. | Verified (tag) | Core always supplies its own unique `attempt_id` (ADR-12); CT-10 | BF-44 |
| Client-facing idempotency | None | Not supported | Core does not deduplicate inference retries in v1; a customer-facing idempotency key is Later | BF-44 |
| Logs | `GET /api/logs/{id}` and `GET /api/logs?...` return tokens, cost breakdown, status, retries and fallback index. The `token_usage` JSON is the complete record. Writes are asynchronous, batched (5 s by default) and droppable. Rows can be re-priced in place, bulk deleted, and expire by retention. | Verified (tag) for the routes; Verified (main) for the content | Evidence for deferred settlement and reconciliation, never a ledger; CT-07, CT-25 | BF-45 |
| Dropped-log counter | `GET /api/logs/dropped` exists. A log row is written only after the request completes; a row in status `processing` is not evidence. | Verified (tag) for the route; field content read on `main` | `EvidenceHealth()`; marks reconciliation windows `evidence_incomplete` | BF-67 |
| Per-request usage webhook | None; outbound webhooks exist only for asynchronous-job events | Not supported | Evidence is pulled, not pushed | BF-61 |
| Caching | A semantic cache plugin exists. It needs a vector store (Redis with a search module, Weaviate, Qdrant, Pinecone, pgvector or chromem); plain Valkey without a search module does not work. The cache is opt-in per request and isolated per virtual key by default. A hit replays the original usage tokens. | Verified (main; identifier present at tag) | **Not used** in v1 (ADR-24) | BF-59 |
| Observability: logging plugin, Prometheus telemetry, OpenTelemetry plugin | Open source | Verified (main; identifier present at tag) | Logging plugin used for evidence; the other two optional (section 13.6) | BF-11 |
| Observability: alerting and the Datadog, BigQuery, Kafka, Pub/Sub and Splunk connectors | Not in the open-source gateway | Enterprise-only | Not available; alerts come from Core | BF-10 |
| Pricing and model-parameter datasheets | Fetched from vendor-hosted URLs (24-hour synchronisation for pricing); no embedded copy. Both must be reachable on first boot with an empty database or the boot fails. Their content also drives compatibility parameter handling and cancel-billing behaviour. Both URLs can be pinned from `config.json`, also to `file://` paths. | Verified (main; identifier present at tag); `file://` support read at the tag | Pinned to BDRouter-held files, today the vendor's five-model sample; CT-01 | BF-60, BF-72 |

### A.5 Administration, configuration and extension

| Capability | Status in Bifrost OSS v2.9.2 | Verification label | How BDRouter uses it | Fact id |
|---|---|---|---|---|
| Admin authentication | One admin username and password, presented as Basic, as a Bearer token holding the base64 of `user:pass`, or as a session cookie from `POST /api/session/login`. Configured under `governance.auth_config` with `is_enabled: true`; the top-level `auth_config` is deprecated. Basic and Bearer-base64 run a bcrypt comparison on every request. With a configuration store but no auth configuration, a setup token locks `/api`. With no configuration store there is no admin authentication at all. | Verified (tag) | Enabled; credential held only by `core-worker`; session cookie on hot paths; CT-02, CT-25 | BF-53, BF-69 |
| Admin API keys, role-based access control, single sign-on | Not in the open-source gateway | Enterprise-only | Not available; the single admin credential is treated as full control | BF-10 |
| Configuration and stores | `config.json` and/or a database configuration store (SQLite by default, or PostgreSQL). Log store: SQLite, PostgreSQL (16 or newer enforced) or ClickHouse. Bifrost runs its own migrations into un-prefixed tables with no schema option. Secrets can be given as `env.VAR` references. | Verified (tag) for the store configuration shape and environment references; Verified (main) for the remainder | PostgreSQL for both stores, in a separate database `bifrost` (ADR-19) | BF-54 |
| Configuration authority | `source_of_truth`: `split` (default) merges file sections into the database store and keeps database-only rows and dashboard or API edits; `config.json` makes every section present in the file authoritative at each start | Verified (tag) | `config.json` mode (ADR-29); CT-21 | BF-64 |
| Encryption at rest | AES-256-GCM, opt-in through `BIFROST_ENCRYPTION_KEY`. Without it secrets are stored in plaintext, and the start is healthy and without a warning. The key cannot be rotated without wiping the database. | Verified (main), with the observation noted under BF-54 | Set before first start; the deployment refuses to start without it; CT-28 | BF-54 |
| Feature switches | `feature_flags.flags.warp.enabled: false` exists | Verified (tag) | Switched off | BF-70 |
| Configuration switch for the announcements feed | None in `config.json` at v2.9.2; only `PUT /api/rss/settings`, stored in the configuration store. The feed is fetched only when the dashboard requests it. | Not supported (file switch); Verified (tag) | Egress blocked; optional one-time provisioning call | BF-70 |
| Direct keys | Per-request provider keys: `client.allow_direct_keys` (default false) plus the header `x-bf-direct-key: true` plus the raw key in a credential header. Only for providers with a single-string API key; applies to the first provider only; a direct key alone satisfies inference authentication with no virtual-key restrictions. A value starting with `sk-bf-` is never treated as a direct key. A request served by a direct key reports the key id `header-provided`. | Verified (tag) | Off on the managed instance. Later, the mechanism for BYOK on a separate instance (ADR-23); CT-16 | BF-56, BF-68 |
| Plugins | A rich hook interface: a transport pre-hook and a pre-request hook can reject; a post-request hook sees final usage. The open-source gateway loads only Go `.so` plugins. The stock image is statically linked, so a custom plugin needs a self-built dynamic binary with the identical Go toolchain (1.27.4). An undocumented compile-in route exists. | Verified (main; identifier present at tag) | **Not used** (ADR-03) | BF-57 |
| WebAssembly plugin runtime | None | Not supported | — | BF-57 |
| Go SDK embedding | Possible through `github.com/maximhq/bifrost/core`, but it loses every HTTP transport feature and its interfaces are changing between v2.9.2 and `main` | Verified (main; identifier present at tag) | **Not used** (ADR-02, ADR-03) | BF-58 |
| Integration options for a Go backend | Three: the HTTP gateway as a separate container, Go SDK embedding, or a custom plugin inside the gateway | Verified (main) for the HTTP gateway image; Verified (main; identifier present at tag) for Go SDK embedding and custom plugins | **HTTP gateway chosen** (ADR-03). SDK embedding and custom plugins rejected (ADR-02). | BF-04, BF-57, BF-58 |

---

## Appendix B. Bifrost contract tests

### B.1 Purpose

A contract test runs the pinned Bifrost image against a scriptable mock provider that speaks the OpenAI wire format, and asserts one behaviour the design depends on. The suite lives in `tests/contract/`. It turns the "read in source" facts of Appendix C into tested facts, and it is run again before every Bifrost upgrade.

Gates:

- **Phase 1 gate:** CT-01 to CT-14 and CT-18 to CT-28. Phase 1 exits when the suite is green, or each failure has been dispositioned according to B.3.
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

Phase 1 gate tests that have no row here (CT-02, CT-04, CT-06, CT-12, CT-13, CT-18, CT-24, CT-25, CT-27) are dispositioned case by case in the Phase 1 report, together with any update to the decision records. CT-15, CT-16 and CT-17 are outside the Phase 1 gate (B.1) and have no row either: a failure of one of them is dispositioned in the phase that runs it, and a model that fails CT-17 is not listed (ADR-08). CT-22 has a row above for its cancel-evidence part only; a failure of its privacy part or of its log-metadata part (the `x-bf-lh-*` values, including `x-bf-lh-purpose`, absent from the log row, on which R3b's exclusion of platform-initiated calls and their inclusion in the spend-rate alarm rest) is likewise dispositioned case by case in the Phase 1 report.

---

## Appendix C. Bifrost fact register

These are the only statements about Bifrost that the BDRouter documents may assert. The numbering has gaps by design; there are 45 facts. Every label means "read", never "run". What was seen when the pinned image ran is added to a fact as a note that starts with **Observed** ([section 1.3](#13-verification-labels-for-bifrost-statements)); the label itself does not change.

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
| BF-30 | A virtual key has the form `sk-bf-<uuid>`. Over REST it is generated by the server and the caller cannot choose the value; only `config.json` can declare a value. A `config.json` value without the `sk-bf-` prefix is silently replaced by a generated one, and an unresolved environment reference silently skips the key: warnings only, and Bifrost still boots healthy. Changing the environment value is a rotation; the old value stays valid only for `client.vk_rotation_cooldown` (default 0). A virtual key is accepted in `x-bf-vk` (any value) or, when the value starts with `sk-bf-`, in `Authorization: Bearer`, `x-api-key`, `x-goog-api-key`, `api-key`, `xi-api-key` or `ocp-apim-subscription-key`. There is no fixed header precedence on the inference path: the last qualifying header wins. Values are stored reversibly and returned in plaintext by the admin API unless `?redact_values=true`. **Observed** on `sha256:1d0a243b…` with `source_of_truth: "config.json"`: a value without the prefix behaves as read. An unresolved reference behaves as read only on an existing database: a warning, a healthy start, and 401 for Core. On an **empty** database it **contradicts** the reading: Bifrost exits with code 1 on a foreign-key error, because it skips the key but still tries to store the key's provider configurations. | Verified (tag) |
| BF-31 | `client.enforce_auth_on_inference` (code default true on fresh deployments, although one documentation page says otherwise) makes a credential mandatory and answers 401 `virtual_key_required`. A direct provider key also satisfies it. | Verified (tag) |
| BF-32 | Budgets are US-dollar `float64` caps with no currency field and no BDT. Enforcement is a pre-check of `usage >= limit` on already-recorded usage; usage is added after the response in an asynchronous goroutine and flushed to the database every 10 seconds. There is no reservation or hold and no estimate of the incoming request, so concurrent requests overshoot. The idempotency of Bifrost's own accounting is in memory with a 5-minute lifetime. Rate limits behave the same way. A crash can lose about 10 seconds of counters. | Verified (main; identifier present at tag) |
| BF-33 | Provider configurations on a virtual key are deny-by-default (`allowed_models`, `key_ids`; empty means none). A virtual key used with a bare model name triggers weighted provider selection and automatically populated fallbacks. The empty-list meaning is selected by the top-level `version` key (section 7.3). | Verified (main; identifier present at tag) |
| BF-34 | `client.enforce_vk_object_ownership` (default true) scopes stateful objects to the virtual key that created them. At the tag this covers files, batches, videos, containers, container files, cached contents and live sessions; "stored responses" appears only in the wording on `main`. | Verified (main); not compared with the tag except for the list of covered objects |

### C.5 Usage, cost and correlation

| Id | Fact | Label |
|---|---|---|
| BF-40 | Bifrost does **not** return its computed cost to the caller: no cost header and no cost in `extra_fields`. `usage.cost` in a response exists only when the upstream provider reported one. The computed cost (`float64` US dollars, from a remotely synchronised price sheet) goes only to the logs table, governance counters, Prometheus and traces. | Verified (main; identifier present at tag) |
| BF-41 | Usage tokens **are** returned inline. Chat and text: `usage{prompt_tokens, completion_tokens, total_tokens, prompt_tokens_details{cached_read_tokens, cached_write_tokens, cached_tokens, …}, completion_tokens_details{reasoning_tokens, …}}`. `prompt_tokens` is gross: it includes cache-read and cache-write tokens. Reasoning tokens are billed inside output. The Responses API uses `input_tokens` and `output_tokens` with the same conventions. | Verified (main; identifier present at tag) |
| BF-42 | Streaming: for OpenAI-wire providers Bifrost forces `stream_options.include_usage=true` upstream and emits one final synthetic chunk carrying `usage`. Other providers' converters feed the same mechanism but were not read line by line. A normally completed stream whose provider sent no usage yields a final chunk with zero tokens: `total_tokens == 0` on success means "usage unknown", not "free". Native streams carry a `: heartbeat` comment line about once per second. Chat and text streams end with `data: [DONE]`; after an error chunk `[DONE]` is suppressed. | Verified (tag) for forced usage reporting, heartbeat and `[DONE]`; Verified (main) for the zero-usage behaviour; Unverified for all non-OpenAI-wire converters |
| BF-43 | `extra_fields` (on native `/v1` routes, in the body by default) carries `routing_info{provider, model, key (name), is_fallback, primary_*, server_side_fallback_model}`, latency and cache debug data. Errors carry `extra_fields.error_type` with the fault-domain prefixes `caller_`, `policy_`, `provider_` and `bifrost_` and, on Bifrost-ended streams, `billed_usage`. Setting `client.extra_fields_placement="headers"` drops `billed_usage`. HTTP 402 and 429 can come from either Bifrost governance or the provider; `is_bifrost_error` is false on governance refusals. | Verified (tag) for placement, the `error_type` vocabulary and the `billed_usage` field; Verified (main) for the remainder |
| BF-44 | A caller-supplied `x-request-id` becomes the Bifrost request id, is echoed as `x-bifrost-request-id`, and is the primary key of the log row. Duplicate ids are silently dropped, and concurrent duplicates collide in memory. Fallback attempts get their own rows linked by `parent_request_id`. There is no client-facing idempotency feature. | Verified (tag) |
| BF-45 | `GET /api/logs/{id}` and `GET /api/logs?...` return tokens (the `token_usage` JSON is the complete record; the denormalised columns are lossy), a cost breakdown, status, retries and the fallback index. Log writes are asynchronous, batched (5 s by default) and droppable. Rows can be re-priced in place (`POST /api/logs/recalculate-cost`), bulk deleted, and expire by retention. Logs are evidence, not a ledger. | Verified (tag) for the routes; Verified (main) for the content |
| BF-46 | Client disconnect: Bifrost detects it and by default cancels the upstream call, then emits a 499 `request_cancelled` error whose `billed_usage` holds provider-reported usage topped up by a local tokenizer estimate (flagged `usage.estimation`). The estimate needs the logging plugin, covers chat, text and responses streams only, and counts the first choice only. It is skipped when the datasheet marks the model's cancel billing as none and when no chunk had been received; it uses OpenAI tokenizers unless `client.usage_estimation_tokenizers` is configured; a cancelled-stream evidence row may carry no tokens. A disconnected caller can see this only through logs. On streams, deadline (504 `request_timed_out`) and idle-timeout cases deliver `billed_usage` inline while the caller is still connected; `billed_usage` is attached only from stream-accumulated usage. A per-provider `on_client_disconnect {unary, stream}` setting with the values `cancel`, `complete` and `complete_if_billed` exists (new in v2.9.2). Unary cancels and timeouts, and provider-failed streams, record no usage. | Verified (tag) for the cancel and timeout path, the estimator and `on_client_disconnect`; whether the estimate still works with content logging disabled is Unverified (CT-22) |
| BF-47 | Retries are per provider (`network_config.max_retries`, default 0), with failure classification and key rotation. Fallbacks are sequential `provider/model` strings in the body field `fallbacks`. Streams retry or fall back only before the first real output. One logical request can cause several upstream calls. The serving route is reported in `extra_fields.routing_info` and in `x-bifrost-routing-info-*` headers; retry detail exists only in logs. With the default `max_retries=0` an exhausted platform key surfaces as the raw upstream 401, 402 or 403. | Verified (tag) for the `max_retries` default; Verified (main) for the remainder |
| BF-48 | A provider-reported `usage.cost > 0` overrides catalogue pricing unless `ignore_provider_cost=true`, and the shared OpenAI-compatible handler copies `usage.cost` from any upstream. Custom providers get no catalogue pricing by inheritance. | Verified (main; identifier present at tag) |

### C.6 API surface, authentication and deployment

| Id | Fact | Label |
|---|---|---|
| BF-50 | One listener serves inference (`/v1/*` and drop-in prefixes such as `/openai`, `/anthropic`, `/genai`), the `/api` management API, the dashboard, `/metrics`, `/health`, MCP and relays. No flag disables the dashboard; there is no separate admin port; there is no TLS. | Verified (main; identifier present at tag) |
| BF-51 | Native inference routes: `POST /v1/chat/completions`, `/v1/completions`, `/v1/responses`, `/v1/embeddings`, `/v1/rerank`, `/v1/audio/speech`, `/v1/audio/transcriptions`, `/v1/images/generations` (and edits and variations), `GET /v1/models`; plus batches, files, containers, videos, and realtime over WebSocket; also `/v1/decisions` and `/v1/ocr`. There is no `/v1/moderations`. Per-provider support varies; the documentation's capability matrix is stale in places. | Verified (main; identifier present at tag) |
| BF-52 | 42 built-in provider identifiers on `main` (among them openai, azure, anthropic, bedrock, vertex, gemini, mistral, groq, cohere, deepseek, xai, openrouter, ollama, vllm, perplexity, cerebras, fireworks, huggingface). Not compared with the tag. A custom provider is a named instance over a base type (openai, anthropic, gemini, bedrock, cohere, huggingface, replicate, typesafe) with its own base URL; it can be created at run time through `POST /api/providers`, with keys added in a second call. Models are addressed as `provider/model`. | Verified (main) |
| BF-53 | Open-source admin authentication is one admin username and password (Basic, Bearer with base64 of `user:pass`, or a session cookie). With a configuration store but no auth configuration, a setup token locks `/api`. With **no** configuration store there is no admin authentication at all. | Verified (tag) |
| BF-54 | Configuration: `config.json` and/or a database configuration store (SQLite by default, or PostgreSQL). Log store: SQLite, PostgreSQL (16 or newer enforced) or ClickHouse. Bifrost runs its own migrations into un-prefixed tables with no schema option, so it needs its own database. Secrets are given as `env.VAR` references. At-rest encryption (AES-256-GCM) is opt-in through `BIFROST_ENCRYPTION_KEY`; without it secrets are stored in plaintext; the key cannot be rotated without wiping the database. `config.json` is not validated against the published schema at start (read at the tag). **Observed** on `sha256:1d0a243b…`: without `BIFROST_ENCRYPTION_KEY` Bifrost starts healthy, stores the virtual key with the status `plain_text` and logs no warning; the source has a warning for an empty key, but the start-up code does not reach it. A file with unknown or misplaced keys also starts healthy without a warning. | Verified (tag) for the store configuration shape and environment references; Verified (main) for the remainder |
| BF-55 | Caller-controlled headers change behaviour: `x-bf-vk`, `x-bf-direct-key`, `x-bf-api-key(-id)`, `x-bf-eh-*`, `x-bf-dim-*`, `x-bf-lh-*`, `x-bf-cache-*`, `x-bf-session-*`, `x-bf-send-back-raw-*`, `x-bf-disable-content-logging`, `x-bf-async-*`, `x-request-id`, `traceparent` and `baggage`, and session headers of coding tools; plus the body field `fallbacks`. | Verified (main; identifier present at tag) |
| BF-56 | Direct keys (a provider key supplied per request): `client.allow_direct_keys` (default false) plus the header `x-bf-direct-key: true` plus the raw key in `Authorization`, `x-api-key` or `x-goog-api-key`. Only for providers with a single-string API key. It applies to the first provider only; fallbacks run on stored gateway keys. A direct key alone satisfies inference authentication with no virtual-key restrictions; with a virtual key, governance still applies and charges catalogue cost. The stored-key alternative is `provider_configs[].key_ids` on a virtual key. | Verified (tag) |
| BF-57 | Plugins have a rich hook interface: a transport pre-hook and a pre-request hook can reject; a post-request hook sees final usage and can calculate cost. The open-source gateway loads only Go `.so` plugins. The stock image is statically linked, so custom plugins need a self-built dynamic binary with the identical Go toolchain (1.27.4). There is no WebAssembly runtime. An undocumented compile-in route exists. | Verified (main; identifier present at tag) |
| BF-58 | Embedding the Go SDK (`github.com/maximhq/bifrost/core`, Go 1.27.4) is possible but loses all HTTP transport features, and its interfaces are changing between v2.9.2 and `main`. | Verified (main; identifier present at tag) |
| BF-59 | The semantic cache needs a vector store (Redis with search, Weaviate, Qdrant, Pinecone, pgvector or chromem). Plain Valkey without a search module does **not** work. The cache is opt-in per request and isolated per virtual key by default. A hit replays the original usage tokens. | Verified (main; identifier present at tag) |
| BF-60 | The pricing datasheet is fetched from the vendor-hosted URL `https://getbifrost.ai/datasheet` with a 24-hour synchronisation. There is no embedded copy. Other default outbound calls: model parameters, the MCP library, the announcements feed. See BF-72 for the boot requirement. **Observed** on `sha256:1d0a243b…`, and read at the tag: this list is incomplete. For a declared built-in provider Bifrost requests the provider's model list (`GET /v1/models`) with the platform key at start, and announces a periodic refresh, by default every hour (`framework.pricing.live_models_sync_interval`, 3600 seconds; `0` turns off the refresh, not the request at start). A custom provider whose `allowed_requests` leaves out `list_models` is skipped. | Verified (main; identifier present at tag) |
| BF-61 | Outbound webhooks exist only for asynchronous-job events; there is no per-request usage webhook. | Verified (main; identifier present at tag) |
| BF-62 | Vendor performance claims (about 11 to 59 microseconds of overhead at 5,000 requests per second against mocked upstreams). | Unverified |
| BF-63 | The compatibility plugin is open source and on by default when its flags are omitted. It may convert chat requests to the Responses API, drop parameters that the vendor model-parameters datasheet marks unsupported (including `max_completion_tokens`) and rewrite parameter values. Drops are reported in `extra_fields.dropped_compat_plugin_params` and conversions in `extra_fields.converted_request_type`. | Verified (tag), by reading; behaviour not executed |
| BF-64 | `source_of_truth` is a top-level `config.json` key. `split` (the default) merges file sections into the database configuration store by hash and keeps database-only rows and dashboard or API edits. `config.json` makes every section present in the file authoritative at each start: out-of-band edits are reverted and removed providers, keys and virtual keys are pruned. | Verified (tag) |
| BF-65 | Timeout defaults: provider `default_request_timeout_in_seconds` is 300, the stream idle timeout is 120 s, `max_retries` is 0. The request timeout does not bound a stream's total duration. | Verified (tag) |
| BF-66 | Bifrost can fetch customer-supplied content URLs (for example image URLs) from its own network position for providers that need inline data. This is a server-side request forgery surface unless the caller of Bifrost forbids `http` and `https` content URLs. | Verified (main; identifier present at tag) |
| BF-67 | `GET /api/logs/dropped` exists. A log row is written only after the request completes; "no row" can mean not finished, dropped or never arrived; a row in status `processing` is not evidence. | Verified (tag) for the routes; field content read on `main` |
| BF-68 | A header value that starts with `sk-bf-` (case-insensitive) is never treated as a direct key; it is consumed as a virtual key instead. A request served by a direct key reports the key id `header-provided` in the routing information. A direct key alone, with no virtual key, satisfies inference authentication. | Verified (tag) |
| BF-69 | Admin authentication is configured with `governance.auth_config {admin_username, admin_password, is_enabled: true}`; the top-level `auth_config` is deprecated; without `is_enabled: true` authentication is treated as disabled. Basic and Bearer-base64 run a bcrypt comparison on every request; `POST /api/session/login` gives a session cookie. Basic does not grant the local-admin flag. | Verified (tag) |
| BF-70 | `feature_flags.flags.warp.enabled: false` exists. The announcements feed has **no** `config.json` switch in v2.9.2: only `PUT /api/rss/settings {"enabled": false}`, stored in the configuration store. The feed is fetched only when `GET /api/rss/items` is called, which the dashboard does. | Verified (tag) |
| BF-71 | Omitting a built-in provider's `passthrough` block forwards every passthrough route; `"passthrough": {"allowed_routes": []}` forwards none; custom providers forward none by default. | Verified (tag) |
| BF-72 | Both the pricing datasheet and the model-parameters datasheet must be reachable on first boot with an empty database; otherwise the boot is fatal. Their content also drives compatibility parameter handling and cancel-billing behaviour, so a vendor-side change can alter what Bifrost sends upstream within the synchronisation interval. `framework.pricing.pricing_url` and `framework.pricing.model_parameters_url` can be pinned from `config.json`; `framework.pricing.mcp_library_sync_interval: 0` disables that synchronisation; `framework.pricing.live_models_sync_interval` exists. | Verified (main; identifier present at tag) |

### C.7 What "Unverified" still covers

For clarity, these items carry no stronger label than **Unverified** anywhere in the BDRouter documents:

- the vendor's performance figures (BF-62);
- the origin of the v2.9.2 image in the cryptographic sense: its digest is recorded, but no signature was found that could be checked (BF-04);
- all behaviour of converters for providers that do not use the OpenAI wire format (Anthropic, Gemini, Bedrock and others), for both usage reporting and output-cap handling;
- whether Bifrost's cancel estimate still appears when content logging is disabled (BF-46; CT-22).
