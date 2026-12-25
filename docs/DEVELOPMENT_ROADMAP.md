# BDRouter — Development Roadmap

| Field | Value |
|---|---|
| Status | Draft for owner review |
| Phase | Phases 1 to 4 are built and await the owner's review; Phase 5 is next |
| Date | 2026-12-20; notes on Phases 1 to 3 added 2026-12-24, on the step after them and on Phase 4 2026-12-25 |
| Related | [PRD](./PRD.md) · [ARCHITECTURE](./ARCHITECTURE.md) · [DATABASE_SCHEMA](./DATABASE_SCHEMA.md) · [API_SPECIFICATION](./API_SPECIFICATION.md) · [BILLING_DESIGN](./BILLING_DESIGN.md) · [SECURITY](./SECURITY.md) |

## Purpose and scope

This document is the development roadmap for BDRouter, a unified AI model gateway and marketplace built by
Route Technologies. It orders the work into phases, states what each phase must prove before the next one
starts, and gives a detailed plan for Phase 1. It also records which owner decisions block which phase and
which tests of the AI gateway gate which piece of work.

The roadmap contains no schedule dates and no duration estimates. The only dates in it are the date of this
document, the dates of the Bifrost commits and releases that were examined, and the dates of observations in Phases 1
to 4. Phases are ordered by risk and by dependency, not by calendar. **Phases 1 to 4 are built, and
none is closed**; their state is in [section 4](#4-phase-1-in-detail), [section 5.1](#51-phase-2-money-core-hardening),
[section 5.2](#52-phase-3-identity-and-access) and [section 5.3](#53-phase-4-catalog-and-pricing).
No production domain, server, hosting environment, payment
gateway, AI provider account or email provider exists, and nothing in this plan assumes one before the point
where the plan says so explicitly.

This document owns the phase plan, the Phase 1 work packages, the mapping of contract tests to phases and the
mapping of owner decisions to phases. The architecture, the data model, the API, the billing rules and the
security controls are owned by the sibling documents listed above; this roadmap summarises them only as far as
needed to explain the order of work.

## Contents

1. [How to read this roadmap](#1-how-to-read-this-roadmap)
2. [Phase overview](#2-phase-overview)
3. [Phase 0 in review](#3-phase-0-in-review)
4. [Phase 1 in detail](#4-phase-1-in-detail)
5. [Phases 2 to 9](#5-phases-2-to-9)
6. [Later backlog](#6-later-backlog)
7. [Contract-test gating](#7-contract-test-gating)
8. [Owner inputs](#8-owner-inputs)
9. [Cross-cutting tracks](#9-cross-cutting-tracks)
10. [Risks to the plan](#10-risks-to-the-plan)
11. [Recommended next task](#11-recommended-next-task)
12. [Open questions and owner decisions](#12-open-questions-and-owner-decisions)

---

## 1. How to read this roadmap

### 1.1 Terms used in this document

| Term | Meaning |
|---|---|
| BDRouter Core, or Core | The Go backend that BDRouter builds. It holds all business logic and all money logic, and it is also the public entry point for inference requests. It is one binary, `bdrouter`, with the subcommands `edge`, `api`, `admin`, `worker`, `migrate`, `staff` and `serve`. |
| Bifrost | Bifrost OSS, the open-source AI gateway published in the repository `maximhq/bifrost` under the Apache-2.0 licence (BF-02, Verified (main; identifier present at tag)). BDRouter runs the stock, unmodified image as a private component that translates requests to AI providers. Customers never reach it directly. |
| The gateway | In this document, always Bifrost in its role as BDRouter's private data plane. A payment gateway is always written out as "payment gateway". |
| Mock upstream | A small scriptable program, built in Phase 1, that speaks the OpenAI wire format and plays the part of an AI provider in tests. It lets the whole request path be exercised without any provider account. |
| Virtual key (VK) | Bifrost's own credential type (`sk-bf-<uuid>`). BDRouter uses one static virtual key as a routing and credential profile named `managed-default`; it is not a customer identity. |
| Hold, or reservation | Money set aside in a customer's wallet before a request is sent upstream, so that the request can always be paid for. |
| Settle, capture, release | Settling closes a reservation. A capture charges the customer for the usage that occurred; a release frees the hold without a charge. |
| Evidence | The log row that Bifrost keeps for a request. Core reads it over HTTP when it could not see the usage inline. Evidence supports a settlement; it is never the ledger. |
| Drain and cancel | Two policies for a customer who disconnects. Under drain, Core keeps reading the upstream response to its end and bills the exact usage. Under cancel, Core closes the upstream connection and bills an estimate. |
| Contract test | An automated test that runs the pinned Bifrost image against the mock upstream and checks one behaviour that the BDRouter design relies on. |
| Walking skeleton | The thinnest possible end-to-end version of the product: one request that passes through every layer, including the money path, with almost no features around it. |
| Review gate | A stop at the end of a phase. The results are presented to the owner, and the next phase starts only after the owner has reviewed them. |
| v1, first release | The same thing: the scope of Phases 1 to 6, hardened in Phase 9. Phase 7 (payment gateway) and Phase 8 (BYOK) are increments that depend on owner decisions (OD-04, OD-08); they may come before or after the v1 launch gate, the review gate at the end of Phase 9. |
| Maker-checker | A rule that a financially sensitive staff action is requested by one person and approved by a different person. |
| TOTP | Time-based one-time password: the code from an authenticator app, used as a second login factor. |
| KYC | Know your customer: identity checks on customers, if the owner decides they are required (OD-14). |
| CSRF | Cross-site request forgery, an attack in which another web site makes a logged-in browser send requests. |

### 1.2 Identifier families

The seven documents share a set of identifiers. Each family has one home document where every member is
defined in full. This roadmap gives a short gloss the first time an identifier appears.

| Family | What it identifies | Home document |
|---|---|---|
| ADR-01 to ADR-32 | Architecture decisions | [ARCHITECTURE.md](./ARCHITECTURE.md) |
| BF-01 to BF-77 (not contiguous) | Facts about Bifrost established during Phase 0 or, from BF-73, by the contract tests of Phase 1, each with a label | [ARCHITECTURE.md](./ARCHITECTURE.md) |
| CT-01 to CT-30 | Bifrost contract tests; CT-29 and CT-30 were added in Phase 4 | [ARCHITECTURE.md](./ARCHITECTURE.md) |
| OD-01 to OD-17 | Decisions that only the owner can take | [PRD.md](./PRD.md) |
| I1 to I9 | Data invariants of the money model | [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md) |
| R1 to R6, and R3b | Reconciliation levels | [BILLING_DESIGN.md](./BILLING_DESIGN.md) |
| P1-01 to P1-09 | Proposals from Phase 1 that await the owner | This roadmap, [section 12.3](#123-proposals-from-phase-1-that-await-the-owner) |
| P2-01 to P2-20 | All open owner questions after Phase 2, the older ones included | [PHASE2_REPORT.md](./PHASE2_REPORT.md), section 8 |

### 1.3 Verification labels for statements about Bifrost

Every statement in this document about what Bifrost does carries one of the labels below. The labels describe
how the statement was established during Phase 0.

| Label | Meaning |
|---|---|
| Verified (tag) | Read in the source code of the release tag `transports/v2.9.2`. |
| Verified (main; identifier present at tag) | Read in the source code of the `main` branch, and the identifier involved was confirmed to exist at the release tag. |
| Verified (main) | Read in the source code of the `main` branch only; not compared with the release tag. |
| Docs-only | Stated in Bifrost's documentation source; not confirmed in code. |
| Unverified | Not confirmed by any reading. |
| Enterprise-only | Exists only in Bifrost Enterprise, a closed product. It is not available in the open-source edition and BDRouter does not plan on it. |
| Not supported | Confirmed to be absent from the open-source edition. |

"Verified" always means "read in source". It never means "executed": during Phase 0 nothing was built and
nothing was run. Where a label is attached to only part of a fact in the home document, this roadmap names the
part, and treats the remainder as Verified (main). Turning a reading into a tested fact is the job of the
contract tests in Phase 1.

Notes marked **Observed in Phase 1** record what the running gateway did while the foundation was built, on
2026-12-24, with the image `maximhq/bifrost:v2.9.2` at the digest
`sha256:1d0a243bf1d1c3e52c4673e0b8a0fca937774c3172e46023d1b5865cde76352e`. A note that names a contract test, such as
"observed by CT-21", records a result of the suite against the same digest. The other notes come from single
observations. Neither kind changes a label.

### 1.4 Principles

The order of the phases follows six principles.

1. **Verify the gateway before building on it.** The design depends on about two dozen specific behaviours of
   Bifrost. All of them were established by reading source code, most of it on a development branch that
   differs from the release (see [section 3](#3-phase-0-in-review)). Phase 1 therefore runs a contract-test
   suite against the pinned release image before any feature is built on those behaviours. A failed test
   changes a decision before it has cost anything.
2. **A thin end-to-end slice early.** The riskiest integration is a request that travels from Core through
   Bifrost to a provider and comes back with usage that Core can price, reserve for and settle. Phase 1 ends
   with exactly that request working against the mock upstream, on a minimal schema. Identity, catalog and
   consoles are built around a path that already works, not before it.
3. **Money correctness before features.** Phase 2 hardens the wallet, the reservation and the ledger, with
   concurrency and property tests, before any customer-facing feature exists. A feature phase never starts
   while a known money defect is open.
4. **Nothing external is needed until the plan says so.** Phase 1 needs no provider account, domain, server,
   payment gateway or email provider. Each later phase states which external thing it needs first, and which
   owner decision supplies it.
5. **Every phase ends with a review gate.** A phase is finished when its exit criteria are met and the owner
   has reviewed the result. Large-scale implementation never runs ahead of a review.
6. **Build the shapes that are expensive to change first, and defer the rest explicitly.** The ledger, the
   wallet, reservations, request and usage records, price versions and exchange-rate versions get their final
   shape early. Features that can be added later without a data migration (team organizations, tiered prices,
   provider fallback chains, additional endpoints) stay in the [later backlog](#6-later-backlog) and are not
   built speculatively.

---

## 2. Phase overview

### 2.1 Phase table

The column "Owner inputs" lists the owner decisions (OD ids, defined in [PRD.md](./PRD.md) and mapped to
phases in [section 8](#8-owner-inputs)) that the phase needs. "Before exit" means the phase cannot be closed
without the decision; "milestone" means the decision is needed only for the milestone named.

| Phase | Goal | Depends on | Owner inputs | Exit criteria (summary) |
|---|---|---|---|---|
| 0 — Repository analysis and architecture | Understand the repository and Bifrost; agree the architecture on paper | — | None to do the work; the owner's review closes it | Seven documents delivered; owner review held |
| 1 — Foundation, verification and a walking skeleton | Turn the Bifrost readings into tested facts; scaffold the repository; push one billed request through every layer | Phase 0 reviewed | None blocking. OD-10 (licence) is recommended before or during Phase 1 and is needed only for the `LICENSE` file | Contract suite green, or every failure dispositioned; skeleton request leaves a balanced ledger; CI green; no secret in the repository |
| 2 — Money core hardening | Make reserve, dispatch and settle correct under concurrency, streaming, disconnects, crashes and timeouts | Phase 1 | Before exit: OD-02, OD-03. Milestone (staging): OD-11 | Interleaving property test passes; invariants hold under concurrency and fault injection; R1 and R2 run clean; first staging deployment done or explicitly carried forward |
| 3 — Identity and access | Real customers, sessions, API keys and rate limits; staff accounts, roles, approvals and audit | Phase 2 | None blocking the build. Before real users: OD-12, OD-14, OD-17 | Tenant-isolation and permission tests pass; audit chain verifies; the seeded organization and key replaced by real flows |
| 4 — Catalog and pricing | Staff-managed providers, models, routes, prices and exchange rate, with probes and guard rails | Phase 3 | Before exit: OD-01, OD-09. Useful: OD-07 | A route cannot become active without a probe; pricing fails closed; drain mode proven around a gateway restart |
| 5 — Top-ups, console, analytics | A customer can add money by a manual top-up claim, use the console, see usage; embeddings endpoint | Phase 4 | None blocking the build. Milestone (private beta): OD-04 (minimum top-up amount), OD-05, OD-06, OD-07, OD-11, OD-12, OD-13, OD-14, OD-17, in addition to those above | Top-up invariants hold; rollups rebuildable; console flows pass end to end. Private beta additionally needs CT-17 per launch model |
| 6 — Reconciliation and admin console | Detect and correct differences; refunds and goodwill credits; complete staff console | Phase 5 | Before start: OD-06. Also OD-05 | R3, R3b and R6 detect injected faults; refund rule enforced; every admin area has a screen |
| 7 — Payment gateway | Online BDT payments through the payment gateway the owner selects | Phase 6; blocked on OD-04 and its prerequisites | Before start: OD-04. Also OD-05, OD-11 | Sandbox scenarios pass, including forged and replayed callbacks; R5 matches a settlement report |
| 8 — BYOK | Customers use their own provider keys, on a separate gateway instance | Phase 6; blocked on OD-08 | Before start: OD-08 | CT-16 green; served-key verification proven; key never appears in logs or errors |
| 9 — Hardening and launch readiness | Load, security review, recovery drill, runbooks, production deployment plan | Phase 6 (and whichever of 7 and 8 has been built) | OD-15, OD-11, OD-14. Before launch: OD-10 if it is still open (recommended before or during Phase 1), OD-16 | CT-15 run at the agreed target; restore drill succeeds; review findings closed or accepted; deployment plan reviewed |
| Later | Backlog, unordered | — | Various | — |

BYOK means "bring your own key": the customer supplies a key for an AI provider and pays that provider
directly. CT-15, CT-16 and CT-17 are the three contract tests that are not part of the Phase 1 gate; they are
explained in [section 7](#7-contract-test-gating).

### 2.2 Phase order

```mermaid
flowchart TD
    P0["Phase 0: Repository analysis and architecture"] --> G0{"Owner review"}
    G0 --> P1["Phase 1: Foundation, verification and a walking skeleton"]
    P1 --> P2["Phase 2: Money core hardening"]
    P2 --> P3["Phase 3: Identity and access"]
    P3 --> P4["Phase 4: Catalog and pricing"]
    P4 --> P5["Phase 5: Top-ups, console, analytics"]
    P5 --> P6["Phase 6: Reconciliation and admin console"]
    P6 --> P9["Phase 9: Hardening and launch readiness (v1 launch gate)"]
    P6 -.->|"increment, needs OD-04"| P7["Phase 7: Payment gateway"]
    P6 -.->|"increment, needs OD-08"| P8["Phase 8: BYOK"]
    P2 -.-> M1["Milestone: first staging deployment, needs OD-11"]
    P5 -.-> M2["Milestone: private beta possible, needs OD-07, OD-13 and CT-17"]
```

Solid arrows show the default order; dashed arrows lead to increments and milestones. Every arrow between two
phases passes through a review gate; only the first gate is drawn. Two points need explanation.

- **v1 is the scope of Phases 1 to 6, hardened in Phase 9, and Phase 9 can follow Phase 6 directly.** Phases 7
  and 8 are increments that depend on owner decisions, not on engineering: Phase 7 cannot start until a
  payment gateway is chosen and merchant onboarding is complete (OD-04), and Phase 8 is built only if the
  owner decides to offer BYOK (OD-08). Either may come before or after the v1 launch gate. ADR-22 (payments
  sit behind a port, and the manual top-up claim is the launch payment path) means that a launch does not
  depend on Phase 7. Whatever is added after Phase 9 repeats the security review and the load test for the
  added part.
- **The two milestones are not phases.** The first staging deployment belongs to Phase 2 but needs a hosting
  decision (OD-11). A private beta becomes possible at the end of Phase 5 but needs real provider accounts
  (OD-07, OD-13) and a real-provider test per launch model (CT-17). Neither milestone is assumed to happen at
  a particular time.

---

## 3. Phase 0 in review

Phase 0 is the work that produced this document and its six siblings. It wrote documentation only. It created
no application code, installed no dependency, deployed nothing and changed no file outside `docs/`.

### 3.1 What was produced

| Document | Content |
|---|---|
| [PRD.md](./PRD.md) | Product requirements, v1 scope, and the list of owner decisions OD-01 to OD-17 |
| [ARCHITECTURE.md](./ARCHITECTURE.md) | The components, the 32 architecture decisions, the Bifrost facts and their labels, the request lifecycle, the proposed monorepo structure, the Bifrost deployment profile and the 30 contract tests |
| [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md) | The PostgreSQL design for the database `bdrouter`, its roles, and the invariants I1 to I9 |
| [API_SPECIFICATION.md](./API_SPECIFICATION.md) | The three API surfaces: inference, management and admin |
| [BILLING_DESIGN.md](./BILLING_DESIGN.md) | Pricing arithmetic, reservation and settlement, ledger postings, the charging policy, reconciliation R1 to R6 and the financial risk register |
| [SECURITY.md](./SECURITY.md) | Trust boundaries, controls, the secrets inventory and the security risk register |
| DEVELOPMENT_ROADMAP.md | This document |

### 3.2 What was verified, and how

| Subject | Method | Result |
|---|---|---|
| The BDRouter repository | Every file and the Git history were inspected | Two files (`README.md` and a project instruction file), two commits. No code, configuration, CI, licence file or `.gitignore`. |
| Bifrost source code | A clone of `maximhq/bifrost` was read: the `main` branch at commit `54bbd66` (2026-12-19) and the release tag `transports/v2.9.2` (commit `8dd4e5c`, 2026-12-18) | The BF facts in [ARCHITECTURE.md](./ARCHITECTURE.md), each with a label from [section 1.3](#13-verification-labels-for-statements-about-bifrost) |
| Bifrost documentation | The documentation source inside the same repository was read | Used as supporting evidence; statements that rest on it alone are labelled Docs-only |
| Reliability of the readings | Eight research passes over the source were each followed by an independent verification pass | About 250 claims were recorded; about 50 of them were corrected on verification |
| Latest stable release | Version files at the tag | Gateway v2.9.2, 2026-12-18 (BF-01, Verified (tag)) |
| Open-source and Enterprise boundary | Source reading | Clustering and cross-node synchronisation, among others, are Enterprise-only (BF-10, Verified (main; identifier present at tag)); the open-source edition's in-process state makes it effectively single-replica (BF-20, Verified (main); its statement that multi-node operation on PostgreSQL is unsupported is Docs-only) |

### 3.3 What was not verified

The following limits apply to everything the seven documents say about Bifrost, and they are the reason for
the first principle in [section 1.4](#14-principles).

| Limit | Consequence for the plan |
|---|---|
| Nothing was built or run. Every Bifrost fact is a reading of source code, not an observed behaviour. | The contract tests of Phase 1 exist to observe each behaviour on the pinned image. |
| The `main` branch is not the release. The two trees differ in 1,977 files, and `main` is a pre-release tree of an unreleased version 3.0.0 that contains breaking changes (BF-05, Verified (main)). Most code was read on `main` and spot-checked by identifier at the tag. | A fact labelled Verified (main; identifier present at tag) may behave differently in the release. Phase 1 tests the release, not `main`. |
| The container registries were not queried. The image digest of v2.9.2 is unknown, and whether the v2.9.2 artefacts are signed is Unverified (BF-04). | Work package 1.5 records the digest when the image is first pulled. Until then every document shows `<to be recorded>`. This has since been done; see the Phase 1 record in work package 1.5. |
| The public documentation site was not reachable; the documentation source in the repository was read in its place. | Possible small differences between the published site and the source read. |
| Only OpenAI-wire behaviour was read in detail. The converters for other provider protocols (Anthropic, Gemini, Bedrock and others) are Unverified for usage reporting and for output-cap handling. | Covered only by CT-17, a real-provider test per launch model, which needs provider accounts that do not exist yet. |
| The list of built-in providers was read on `main` and not compared with the tag (BF-52, Verified (main)). | A launch provider must be confirmed against the pinned release before it is planned on. |
| The vendor's performance figures are Unverified (BF-62). | Measured in Phase 9 by CT-15. |
| Nothing about Bangladesh payment gateways, banking, tax or data-protection law was researched or assumed. No AI provider's terms on resale or on supported regions were checked. | These are owner decisions (OD-04, OD-05, OD-13, OD-14) and need professional advice. |

### 3.4 The Phase 0 review gate

Phase 0 ends when the owner has reviewed the seven documents. The review is asked to produce three things:

1. Acceptance of, or changes to, the architecture decisions ADR-01 to ADR-32.
2. Answers to the owner decisions that are needed earliest. [Section 8](#8-owner-inputs) lists them in order;
   none of them blocks the start of Phase 1.
3. A decision to start Phase 1, or a request for further analysis.

No implementation starts before this review.

---

## 4. Phase 1 in detail

Phase 1 is named "Foundation, verification and a walking skeleton". It is the only phase planned in detail,
because its results can change the plan for every later phase.

**Status on 2026-12-24: built, not closed.** The code and the tests exist, and the suites pass on a developer machine
and on GitHub. The phase is not closed: the owner has not answered the proposals of the
[Phase 1 report](./PHASE1_REPORT.md) yet, and the pull request is not merged. At the owner's request Phase 2 was built
meanwhile, with the recommended values as working defaults ([section 5.1](#51-phase-2-money-core-hardening)). The records
below describe the state at the end of Phase 1; where Phase 2 has changed it, a note says so. [Section 4.7](#47-phase-1-exit-criteria) gives the state of each exit criterion. "In the
repository" means that the deliverables exist, with the exceptions named. Choices that this plan left open and
that Phase 1 has made are written under the work packages as "Phase 1 record".

| Work package | State |
|---|---|
| 1.1 Repository foundations | In the repository. Outstanding: the licence (OD-10) and the owner's repository settings (see 1.11) |
| 1.2 Go module and binary skeleton | In the repository |
| 1.3 Frontend workspace skeleton | In the repository |
| 1.4 Development Compose and roles | In the repository |
| 1.5 Bifrost pin, template and lint | In the repository, **except the image mirror**, whose location awaits the owner's confirmation |
| 1.6 Mock upstream | In the repository |
| 1.7 Contract tests | In the repository. All 25 gate tests have a result: 14 pass and 11 fail, and 15 and 10 since Phase 2. Every failure has a disposition, and most dispositions await the owner's approval ([section 7.5](#75-phase-1-results)) |
| 1.8 Migration runner and minimal schema | In the repository, with the development seed |
| 1.9 Gateway port and adapter | In the repository. Its error mapping follows proposed dispositions |
| 1.10 Walking skeleton | In the repository. The end-to-end test passes on a developer machine |
| 1.11 CI pipeline | Workflows in the repository. Both have passed on GitHub, for the pull request and on `main` (since the state after Phase 3) |
| 1.12 Phase 1 report | Written: [PHASE1_REPORT.md](./PHASE1_REPORT.md). It cites the first CI run. The owner's answers are open |

### 4.1 Objectives

1. **Verification.** Run the 25 contract tests of the Phase 1 gate against the pinned Bifrost release and
   record, for each Bifrost behaviour the design relies on, whether it was observed.
2. **Foundation.** Create the monorepo structure, the foundational files that are missing today, a local
   development environment in Docker Compose, and a CI pipeline.
3. **Walking skeleton.** Send one non-streaming chat request from a seeded API key through Core, through
   Bifrost, to the mock upstream and back, with a wallet reservation before the call and a ledger settlement
   after it.
4. **A report.** Present the contract results, the disposition of every failure and the architecture decisions
   that changed, for the owner's review.

### 4.2 Explicit non-goals

Phase 1 does not build any of the following. Each item names the phase that does.

| Not in Phase 1 | Where it is planned |
|---|---|
| Streaming responses, disconnect handling, deferred settlement, the sweeper, reconciliation | Phase 2 |
| A deployment of any kind outside a developer machine and CI | Phase 2 milestone (needs OD-11) |
| Customer sign-up, login, sessions, API-key management, rate limits, staff login and roles, the approval workflow, audit log (work package 1.8 creates only the minimal `staff_users` and `approval_requests` tables that the seeded price versions reference) | Phase 3 |
| Catalog and price management, exchange-rate management, route probes, drain mode | Phase 4 |
| Top-ups, customer console, usage analytics, the embeddings endpoint | Phase 5 |
| Calls to any real AI provider, and the real-provider test CT-17 | Before any model goes active (needs OD-07 and OD-13) |
| A payment gateway integration | Phase 7 (needs OD-04) |
| BYOK | Phase 8 (needs OD-08) |
| Load testing | Phase 9 (needs OD-15) |
| Any user interface beyond a placeholder page in each frontend application | Phases 3, 5 and 6 |
| Any change to Bifrost: no fork, no custom plugin, no SDK import, no SQL against its database | Never in v1 (ADR-03, integration is HTTP only) |

The walking skeleton is deliberately incomplete. In Phase 1 a Core process that crashes in the middle of a
request leaves its reservation held, because the worker that recovers it and the sweeper that expires it
arrive in Phase 2.
That is acceptable only because Phase 1 has no real customer and no real money.

### 4.3 What Phase 1 needs from outside

**Phase 1 needs no AI provider account, no domain, no server, no hosting account, no payment gateway and no
email provider.** Everything runs on a developer machine and in CI.

| External thing | Needed in Phase 1 | What stands in for it |
|---|---|---|
| AI provider account and API key | No | The mock upstream (work package 1.6) |
| Domain name, TLS certificate | No | Local ports in Docker Compose. Base URLs are configuration values such as `{INFERENCE_BASE_URL}` (ADR-30, all hostnames and origins are configuration) |
| Server or hosting account | No | Docker Compose on a developer machine; CI runners |
| Payment gateway or merchant account | No | Not needed: the skeleton's wallet is funded by a development seed |
| Email provider and sender domain | No | Not needed in Phase 1; from Phase 3 the development mail catcher `mailpit` |
| Secrets | No real secret | Development placeholders prefixed `dev-only-` (one exception, see 1.1); a seeded API key generated locally and never committed |

Phase 1 does download public artefacts once: the Bifrost container image, the other pinned base images, and
the two Bifrost datasheets described in work package 1.5. None of these needs an account.

Two items are open and are raised again in [section 12](#12-open-questions-and-owner-decisions): the
repository has no licence (OD-10), and the location for the mirror of the Bifrost image is proposed (work
package 1.5) but not confirmed by the owner. Neither blocks Phase 1.

### 4.4 Work packages

The twelve work packages and their dependencies:

```mermaid
flowchart LR
    W11["1.1 Repository foundations"] --> W12["1.2 Go module and binary skeleton"]
    W11 --> W15["1.5 Bifrost pin, mirror, config template, config lint"]
    W11 --> W16["1.6 Mock upstream"]
    W11 --> W111["1.11 CI pipeline"]
    W12 --> W13["1.3 Frontend workspace skeleton"]
    W15 --> W14["1.4 Dev Compose, postgres-init, roles"]
    W16 --> W14
    W14 --> W17["1.7 Contract test harness and CT groups"]
    W12 --> W18["1.8 Migration runner and minimal schema"]
    W14 --> W18
    W12 --> W19["1.9 aigateway port and Bifrost adapter"]
    W17 --> W19
    W18 --> W110["1.10 Walking skeleton"]
    W19 --> W110
    W17 --> W112["1.12 Phase 1 report"]
    W110 --> W112
    W111 --> W112
```

The diagram shows a deliberate property: the contract tests (1.7) depend only on the pinned gateway, the mock
upstream and the Compose file. They do not wait for any Core code. The gateway can therefore be verified
first, in line with the first principle. The Compose file (1.4) and the CI pipeline (1.11) grow as other work
packages deliver: the `core` service joins Compose when 1.2 produces an image, and each new test suite is
added to CI when it exists.

#### 1.1 Repository foundations

*Depends on:* Phase 0 review.

*Deliverables*

- The directory layout of the proposed monorepo (described in [ARCHITECTURE.md](./ARCHITECTURE.md)): `apps/core`,
  `apps/web`, `apps/admin`, `packages/api-client`, `deploy/docker`, `deploy/compose`, `deploy/bifrost`,
  `tests/contract`, `tests/mock-upstream`, `tests/e2e`, `tests/load`, `scripts`, `.github/workflows`.
- The foundational files that are missing today: `.gitignore`, `.editorconfig`, `.env.example`, `Makefile`,
  `CODEOWNERS`, `CONTRIBUTING`, a real `README.md`, and a root `SECURITY.md` policy file that tells outsiders
  how to report a vulnerability. The root policy file is a different file from the design document
  [docs/SECURITY.md](./SECURITY.md).
- `LICENSE`, **only if** the owner has decided OD-10 (the licence for this public repository). If OD-10 is
  open, no licence file is added and the Phase 1 report lists it as outstanding. A licence is never chosen by
  assumption. If the decision comes later, the file is added as soon as the owner decides, in whichever phase
  is then running.
- A pre-commit secret-scanning hook (gitleaks), matching the scan that CI runs.

*Acceptance criteria*

- A secret scan of the full Git history passes.
- `.env.example` contains only placeholder values prefixed `dev-only-`, and no value that looks like a live
  key.
- No file contains a real-looking domain for BDRouter; origins appear only as configuration names
  (`PUBLIC_INFERENCE_BASE_URL`, `CONSOLE_BASE_URL`, `MANAGEMENT_API_BASE_URL`, `ADMIN_BASE_URL`).
- The README explains how to start the development environment and how to run the tests, and says plainly
  that no production environment exists.

*Phase 1 record*

- **Variable names** are fixed by `.env.example`; the names of the secrets are listed in section 10.4 of
  [SECURITY.md](./SECURITY.md). One placeholder does not start with `dev-only-`: the profile credential is
  `sk-bf-dev-only-managed-default`, because Bifrost replaces a value without the `sk-bf-` prefix.
- **Make targets** are the one entry point for local work and CI:

  | Purpose | Targets |
  |---|---|
  | Setup | `help`, `tools` (pinned tools into `.bin/`), `hooks` (enables the pre-commit secret scan in this clone) |
  | Checks without containers | `lint`, `test`, `build`, `arch-check`, `bifrost-lint`, `web-check`, `api-client`, `api-client-check`, `vuln-check`, `secret-scan`, `secret-scan-staged` |
  | Development environment | `dev-up`, `dev-down` (keeps the data), `dev-reset` (deletes the data), `seed`, `dev-check` |
  | Images and suites that need Docker | `images`, `test-integration`, `test-adapter`, `test-contract`, `test-e2e` |

- `make secret-scan` first runs `secret-scan-check`, which plants random secrets in a throwaway repository and fails
  if the scan misses one.
- `tests/load` is not created before Phase 9 needs it.

#### 1.2 Go module and `bdrouter` binary skeleton

*Depends on:* 1.1.

*Deliverables*

- One Go module in `apps/core`, with the Go toolchain pinned to the stable release current at scaffolding
  time. Core does not import Bifrost, so Bifrost's own toolchain requirement does not constrain this choice.
- The binary `bdrouter` in `apps/core/cmd/bdrouter` with the subcommands `edge`, `api`, `admin`, `worker`,
  `migrate`, `staff` and `serve` (ADR-21, a modular monolith). In Phase 1 only `serve` (all listeners in one
  process) and `migrate` do real work; the others exist as entry points.
- The platform packages needed by the skeleton: configuration from environment variables, structured logging,
  health endpoints, identifier generation, database access.
- The internal endpoints `GET /healthz`, `GET /readyz` and `GET /metrics`.
- Skeleton OpenAPI 3.1 files in `apps/core/api/openapi/`: `inference.yaml`, `management.yaml`, `admin.yaml`.
  Each declares the surface's conventions and, in Phase 1, only the endpoints that exist.
- An automated architecture check for ADR-04 (the anti-corruption layer): no package other than
  `internal/aigateway/bifrost` may mention Bifrost header names, virtual keys or `extra_fields`, and no
  package other than its parent port may import it.

*Acceptance criteria*

- `bdrouter serve` starts with only the documented environment variables set and answers `/healthz`.
- `/readyz` reports not-ready while PostgreSQL or the gateway is unavailable.
- Logs are structured and carry identifiers and counts only; a test asserts that request bodies never appear
  in log output.
- The architecture check fails when a deliberately wrong import is introduced, and passes on the real tree.
- Lint and unit tests pass.

*Phase 1 record*

- The binary has an eighth subcommand, `healthcheck`, which asks the local process for `/readyz`. The minimal
  base image has no shell or HTTP client that a container health check could use.
- The adapter imports its port, so the port cannot import the adapter in Go. The architecture check therefore
  also allows one wiring file, `cmd/bdrouter/gateway.go`, to import it. That file may still not mention gateway
  headers, virtual keys or `extra_fields`.
- `bdrouter serve` refuses to start when it is given `MIGRATE_DATABASE_URL`, the credential of the owner role, or a
  profile credential without the prefix `sk-bf-` (see 1.5).
- **Stop.** After a stop signal, Core takes no new connection and lets running requests finish for up to 7 minutes:
  60 s for reading a body, 5 minutes for the call and 1 minute for closing the hold. An idle process stops at
  once. A platform that kills the process earlier cuts requests off and leaves their holds open.
- The refusal of `dev-only-` secrets outside development was not part of Phase 1. *Phase 2 built it* for the secrets that
  Core reads: they are accepted only with `BDROUTER_ENVIRONMENT=development`.

#### 1.3 Frontend workspace skeleton

*Depends on:* 1.1; 1.2 for the OpenAPI skeletons.

*Deliverables*

- A pnpm workspace with two Vue 3 + TypeScript + Vite applications: `apps/web` (customer console and public
  model catalog) and `apps/admin` (staff console), each showing a placeholder page.
- `packages/api-client`: a TypeScript client generated from the OpenAPI files. No shared user-interface
  package is created; one is added only when both applications need the same components.

*Acceptance criteria*

- Both applications install, type-check, lint and build from a clean checkout.
- API base URLs come from build-time or runtime configuration; nothing is hard-coded.
- Regenerating the API client from the OpenAPI files produces no difference (CI checks this).
- Dependencies are limited to what the skeleton uses. Nothing is added "for later".

#### 1.4 Development Compose, `postgres-init` and roles

*Depends on:* 1.1, 1.5 and 1.6 for the gateway side; 1.2 for the `core` service.

*Deliverables*

- `deploy/compose/docker-compose.dev.yml` with the services `postgres`, `postgres-init`, `valkey`, `migrate`,
  `mock-upstream`, `bifrost`, `mailpit`, the development `core` service running `bdrouter serve`, and the two
  frontend development servers. Every image is pinned.
- `postgres-init`: a one-shot script that creates the two databases `bdrouter` and `bifrost` and the four
  roles `bdrouter_owner`, `bdrouter_app`, `bdrouter_ro` and `bifrost`, with no grant across the two databases
  (ADR-19, one PostgreSQL server, two databases, separate roles).
- Four networks with the intended separation: `db-net`, `cache-net`, `gw-net` and `app-net`. Bifrost is
  attached to `gw-net` and `db-net` only and publishes no port.

*Acceptance criteria*

- One documented command brings the environment up from a clean checkout, and every service with a
  healthcheck reports healthy.
- The role `bifrost` cannot connect to the database `bdrouter`, and `bdrouter_app` cannot connect to the
  database `bifrost`. `bdrouter_app` cannot run DDL.
- Bifrost's port is not reachable from the host. The frontend containers cannot reach `db-net`, `cache-net`
  or `gw-net`.
- Valkey runs with `maxmemory-policy volatile-lru` (ADR-18, Valkey is never trusted for money, identity or
  amounts).
- A second start reuses the existing volumes without re-initialising them, and a documented command resets
  the environment.

The production topology is not designed here. It is decided together with the hosting target (OD-11).

*Phase 1 record*

- `gw-net`, `db-net` and `cache-net` use Docker's isolated mode, because on Linux a host otherwise reaches a
  container by its address although no port is published. This needs Docker Engine 28 or newer.
- The step after Phase 3 added a fifth role, `bdrouter_staff` ([section 5.2](#52-phase-3-identity-and-access)).
- Published ports are bound to `127.0.0.1`. PostgreSQL publishes none.
- `make dev-check` tests the isolation, the roles, the recovery of the gateway, the restart and the reset on a
  throwaway stack, and so does a CI job (see 1.11).
- **Restart and stop.** Docker starts Bifrost again when its process fails, because one answer of a provider can end
  it (CT-13, [section 7.5](#75-phase-1-results)). The stop limits are 5 min 40 s for Bifrost and, since Phase 2,
  7 min 45 s for Core. A unit test compares them with the limits in Core's code.
- In Phase 1, every member of `db-net` could reach Bifrost. *Phase 2 closed this:* Bifrost and PostgreSQL meet on a fifth
  network, `gw-db-net`, and `make dev-check` tests it (section 8.1 of [SECURITY.md](./SECURITY.md)).

#### 1.5 Bifrost pin, mirror, configuration template and configuration lint

*Depends on:* 1.1.

*Deliverables*

- `deploy/bifrost/VERSION`, holding the release tag v2.9.2 and the image digest, as required by ADR-26 (pin
  Bifrost by version and image digest). The digest is recorded when the image is first pulled. It is not
  known today, because the registries were not queried during Phase 0. The same step records whether the
  release artefacts carry a signature, which is currently Unverified (BF-04).
- A mirror of the pinned image in a registry location that BDRouter controls. The location is a configuration
  value. Which registry is used has not been decided in any Phase 0 document; this work package proposes one
  and the owner confirms it. It must not require a new external account during Phase 1.
- Pinned, versioned copies of Bifrost's two datasheets (the pricing datasheet and the model-parameters
  datasheet) in `deploy/bifrost`, each with its download date and checksum. Bifrost needs both to be
  reachable on a first start with an empty database, and their content influences what Bifrost sends upstream
  (BF-72, Verified (main; identifier present at tag)). The template points Bifrost at the pinned copies. How
  the copies are served to Bifrost inside Compose and CI is settled here; serving them from the
  `mock-upstream` container is the simplest option and adds no service.
- `deploy/bifrost/config.json` as a template in which every secret is an `env.VAR` reference and no value is
  a secret.
- A configuration lint that runs in CI and fails on an unsafe template.

The template implements the Bifrost deployment profile, whose full definition and rationale are in
section 7.3 of [ARCHITECTURE.md](./ARCHITECTURE.md). The table below lists the properties of the template
file. The settings of the profile that are not properties of the file (among them the image pin, the single
replica, the unpublished port, the egress restriction and the canary per profile) are not repeated here; where
this table and the profile differ, the profile prevails. Every configuration key named below was read in the
v2.9.2 configuration schema or source. The behaviour behind each key carries the label of the fact cited, and
is checked by the contract test or the lint named. A row marked "Profile key" has no fact id of its own: its
label covers the existence of the key, and its effect is established by the test or lint named.

| Template property | Purpose | Bifrost fact and label | Checked by |
|---|---|---|---|
| `version: 2`, set explicitly | Empty allow-lists deny everything; the deny-by-default virtual-key configuration depends on it. The v2.9.2 schema describes the value `1` as "empty = allow all". The value selects allow-list semantics; it is not a schema version. | Profile key, Verified (tag) for the key and for the schema's description of it | CT-03 |
| `source_of_truth: "config.json"`, and every unused section declared as empty | The file is authoritative on every start; edits made elsewhere are reverted and removed entries are pruned, but only in sections that the file contains. Two exceptions were observed by CT-21, see the Phase 1 record | BF-64, Verified (tag) | CT-21 |
| `config_store` and `logs_store` on the PostgreSQL database `bifrost` | Bifrost keeps its own data in its own database | BF-54, Verified (tag) for the store configuration and the `env.` references | CT-01 |
| `governance.auth_config` with `is_enabled: true`, and a setup token from the environment | Bifrost's management API requires the admin credential | BF-69, Verified (tag) | CT-02, CT-25 |
| `BIFROST_ENCRYPTION_KEY` set before the first start | Secrets in Bifrost's database are encrypted; the key is treated as non-rotatable | BF-54, Verified (main) for the encryption behaviour | CT-28 |
| `client.enforce_auth_on_inference: true` | Inference without a credential is refused | BF-31, Verified (tag) | CT-02 |
| `client.allow_direct_keys: false` | A caller cannot inject a provider key | BF-56, Verified (tag) | CT-11 |
| `client.extra_fields_placement: "body"` | Routing information and billed usage arrive in the response body | BF-43, Verified (tag) | CT-04, CT-09 |
| `client.disable_content_logging: true`, with both per-request override switches false | Prompts and responses are not written to Bifrost's log store (ADR-25, no content is persisted) | Verified (tag) for the existence of the keys; the combined behaviour with the logging plugin enabled is not confirmed (BF-46) | CT-22 |
| `client.compat` present with every flag false | Bifrost does not drop or rewrite the output-cap parameter and does not convert the request type | BF-63, Verified (tag) | CT-20 |
| `client.log_retention_days` set explicitly | Evidence outlives the settlement grace period and the reconciliation window | Profile key, Verified (tag) for the key | Configuration lint |
| `client.allowed_origins` without a wildcard; `client.max_request_body_size_mb` equal to Core's limit | The dashboard and the management API are not callable from arbitrary origins; one consistent size limit | Profile keys, Verified (tag) for the keys | Configuration lint |
| `client.vk_rotation_cooldown` set (for example `"1h"`) | Overlap of the old and the new profile key. Observed by CT-21: it does **not** apply when the value of the same variable changes; see section 10.5 of [SECURITY.md](./SECURITY.md) | BF-30, Verified (tag) | CT-21 |
| `client.usage_estimation_tokenizers` decided explicitly; every provider's `on_client_disconnect` left at `cancel` | Core decides between drain and cancel by keeping or closing its own connection | BF-46, Verified (tag) | CT-08, CT-19 |
| Every built-in provider declares `"passthrough": {"allowed_routes": []}` | No passthrough route is forwarded. Observed by CT-14: `/chatgpt_passthrough` is not covered once a built-in provider `openai` is declared | BF-71, Verified (tag) | CT-14 |
| `openai_config.disable_store: true` where the provider honours it | The provider is asked not to store request content | Profile key, Verified (tag) for the key | Configuration lint |
| `network_config.max_retries: 1` and explicit request and stream-idle timeouts | One same-provider retry; Bifrost times out before Core does | BF-47, Verified (tag) for the default of 0 and Verified (main) for the remaining retry behaviour; BF-65, Verified (tag) | CT-12, CT-26 |
| `ignore_provider_cost: true` on custom and OpenAI-compatible upstreams | A cost figure sent by an upstream does not override Bifrost's own cost record | BF-48, Verified (main; identifier present at tag) | CT-23 |
| One static virtual key, `managed-default`, with its value from the environment and a deny-by-default provider configuration | Core authenticates to Bifrost with a profile credential that allows exactly the configured providers, models and keys | BF-30, Verified (tag); BF-33, Verified (main; identifier present at tag) | CT-03, CT-21 |
| `framework.pricing.pricing_url` and `framework.pricing.model_parameters_url` pinned to the BDRouter-held copies | A vendor-side change cannot alter gateway behaviour without a reviewed change | BF-72, Verified (main; identifier present at tag) | CT-01; configuration lint |
| `feature_flags.flags.warp.enabled: false` and `framework.pricing.mcp_library_sync_interval: 0` | Unused features and their outbound calls are switched off | BF-70, Verified (tag); BF-72, Verified (main; identifier present at tag) | CT-01; configuration lint |
| Logging plugin enabled; no semantic cache; MCP, relays and all other unused sections declared as empty | Evidence rows exist; unused surface stays off | BF-11, Verified (main; identifier present at tag) | CT-07 |
| Announcements feed: `config.json` has no switch for it at v2.9.2 (Not supported); the feed host is blocked at egress; optionally one `PUT /api/rss/settings {"enabled": false}` during provisioning | No outbound call to the vendor's feed | BF-70, Verified (tag) | — |

One caution shapes the acceptance criteria. A virtual-key value in `config.json` that lacks the `sk-bf-` prefix
is silently replaced by a generated one, and an unresolved environment reference silently skips the key;
Bifrost still starts and reports healthy (BF-30, Verified (tag)). A healthy Bifrost is therefore not proof of a
working profile, and the lint cannot catch this case. Only an authenticated request can.

**Observed in Phase 1:** the unresolved reference behaves this way only with an existing database. On a first
start with an empty database, Bifrost exits with an error instead. Three other missing values do give a healthy
gateway without any warning: the encryption key (secrets are then stored in plaintext), the setup token and the
provider key. The Compose file therefore refuses to start the gateway while one of its variables is empty.

**Observed by CT-21:** with an existing database, a value without the prefix works at first and is refused only when
`vk_rotation_cooldown` ends, one hour in the template. A canary right after a deployment passes. Core therefore
refuses to start with such a value, and its readiness check repeats the canary.

*Configuration lint rules.* The first rule is required by the deployment profile in
[ARCHITECTURE.md](./ARCHITECTURE.md). The others are proposed here, derived from the same profile, and are
confirmed when this work package starts.

1. Fail if any built-in provider lacks the `passthrough` block with an empty `allowed_routes` list.
2. Fail if a field that holds a credential contains a literal value instead of an `env.` reference.
3. Fail if `version` is absent or not `2`, if `source_of_truth` is not `"config.json"`, if
   `client.enforce_auth_on_inference` is not `true`, if `client.allow_direct_keys` is not `false`, if
   `governance.auth_config.is_enabled` is not `true`, or if any flag of the `client.compat` block is missing
   or not `false`.
4. Fail if `client.log_retention_days`, `client.max_request_body_size_mb`, `client.vk_rotation_cooldown` or
   `client.usage_estimation_tokenizers` is absent, if `client.allowed_origins` is absent or contains a
   wildcard, or if a provider that declares an `openai_config` block does not set `disable_store` to `true`.
5. Fail if a custom upstream lacks `ignore_provider_cost: true`, or if its name contains one of the
   substrings `bedrock`, `cohere`, `together`, `vertex_ai`, `runwayml`, `fireworks_ai` or `github_copilot`.
   Bifrost's pricing logic gives such names special treatment; this is a naming rule of the deployment
   profile, read in source without a fact id of its own, and treated here as Verified (main).
6. Fail if the file has a top-level key that the v2.9.2 configuration schema does not define (the top level
   rejects unknown keys); if `log_retention_days` or `usage_estimation_tokenizers` appears outside `client`,
   or `pricing_url`, `model_parameters_url` or `mcp_library_sync_interval` outside `framework.pricing`; if
   `framework.pricing.pricing_url` or `framework.pricing.model_parameters_url` is absent; or if
   `framework.pricing.mcp_library_sync_interval` is not `0`.
7. *(Added when the lint was built.)* Fail if a file property of the profile that rules 1 to 6 do not name is
   missing or wrong: both stores enabled on PostgreSQL; the setup token, the encryption key and the admin
   credential present; `extra_fields_placement`, the logging plugin, content logging off and both per-request
   overrides off; the `warp` flag off; both datasheet URLs of the form `file:///`; `max_retries` of 1, explicit
   timeouts for every provider, and `on_client_disconnect` at `cancel` where it is set; `openai_config` declared where the
   provider type honours it; every virtual key with an exact list of providers, models and keys; no route exempt
   from authentication; and every unused section present and empty. The rule also refuses every key that is not
   in the reviewed profile (`tests/bifrostlint/profile.go`), at any level and in any other spelling. Without this
   rule, a file with content logging switched on would pass. Since Phase 2 it also requires the telemetry plugin to be off
   and `drop_excess_requests` to be on.
8. *(Added in Phase 2.)* Fail if, for a provider, the calls that the gateway may make (`max_retries` + number of keys),
   with their timeouts and pauses, do not fit into Core's longest request, or if the gateway's stream idle timeout is
   not shorter than Core's.

*Phase 1 record*

- **Digest.** `deploy/bifrost/VERSION` holds v2.9.2 and the digest given in
  [section 1.3](#13-verification-labels-for-statements-about-bifrost), recorded when the image was pulled.
- **Signature.** None was found on `docker.io` or `ghcr.io` on 2026-12-24. The label Unverified of BF-04 stays;
  trust rests on the digest.
- **Mirror: proposed, awaiting the owner's confirmation.** The proposed location is
  `ghcr.io/<repository owner>/bdrouter-bifrost`, as a private package of the account that owns this repository. It
  needs no new account. Nothing has been pushed, so this deliverable is open.
- **Datasheets are served as files.** The directory `deploy/bifrost/datasheets/` is mounted read-only and the
  template uses `file:///` URLs. This replaces the suggestion to serve them from the `mock-upstream` container.
  The copies are the vendor's sample of five models from the release tag; the full datasheets must be pinned
  before any real model is configured.
- **The lint is the only check of the file.** Rule 6 relies on what the schema says. Observed in Phase 1: the
  gateway itself never checks the file against the schema, and a file with a misplaced or unknown key started
  healthy without a warning. The lint also refuses a repeated key, in any mix of upper and lower case, and
  applies rule 1 to custom providers too. A new setting therefore needs a change of the profile in the lint, which
  makes the review visible.
- **Limits of the lint.** It does not judge the value of a listed key that no rule names, such as another
  `base_url` without credentials, and it does not check that the provider of a virtual key is declared.
- **Unused sections are declared as empty.** Observed by CT-21: an entry that somebody adds through the management API
  to a section that the file lacks survives every restart; with the section present and empty it is gone. That
  covers routing rules, pricing overrides, plugins, MCP, relays, webhooks, a proxy and the other sections listed in
  `deploy/bifrost/README.md`. **Not covered:** the datasheet URLs under `framework.pricing`, the value of a virtual key
  that was rotated through the API, and skills and prompt folders. The response is proposal P1-04 in
  [section 12.3](#123-proposals-from-phase-1-that-await-the-owner).
- **No built-in provider is declared,** because the schema requires at least one key for each and no provider
  account exists.

*Acceptance criteria*

- `VERSION` holds the tag and the digest that was actually pulled, and Compose refers to the image by digest.
  No document or file contains an invented digest.
- The lint passes on the template and fails on a set of negative fixtures, one per rule.
- The template contains no secret value; the secret scan passes.
- Bifrost starts in Compose from the template and the pinned datasheet copies. This is the first part of
  CT-01.
- After the start, an authenticated request with the `managed-default` credential succeeds against the mock
  upstream. This is the first part of CT-03.

#### 1.6 Mock upstream

*Depends on:* 1.1.

*Deliverables*

- `tests/mock-upstream`: a small OpenAI-compatible HTTP server whose behaviour is chosen per request by the
  test that calls it. Bifrost reaches it as a custom provider, that is, a named provider instance over the
  base type `openai` with its own base URL (BF-52, Verified (main)).
- The scripted scenarios listed in [section 4.6](#46-mock-upstream-scenarios).
- A recording interface: the mock keeps every request it received (method, path, headers, body) so that a
  test can assert what actually reached the upstream.

*Acceptance criteria*

- Each scenario has its own test that exercises the mock directly, without Bifrost.
- Responses are deterministic for a given script, so that contract tests are repeatable.
- The mock makes no outbound call and holds no state between test runs.
- The mock never has to be given a real credential. Unless a script says otherwise, any key value is accepted
  and recorded.

A green suite against the mock shows how Bifrost behaves towards an OpenAI-wire upstream that behaves as the
mock does. It shows nothing about a real provider. That gap is closed only by CT-17.

#### 1.7 Contract test harness and contract-test groups

*Depends on:* 1.4, 1.5, 1.6. It does not depend on any Core code.

*Deliverables*

- `tests/contract`: a harness that starts PostgreSQL, the pinned Bifrost image with the template of 1.5, and
  the mock upstream, on a network with no internet egress. The harness plays the part that Core will play: it
  sends requests to Bifrost exactly as the design says Core will, with only the headers Core authors
  (`content-type`, `x-bf-vk`, `x-request-id`, `x-bf-lh-org`, `x-bf-lh-request`, `traceparent`, and, on
  platform-initiated calls only, `x-bf-lh-purpose` with the value `probe`, `canary` or `drift-check`). The
  hygiene tests are the exception: they deliberately send what Core must never send, to observe what Bifrost
  does with it.
- The 25 tests of the Phase 1 gate, organised in the six groups of [section 4.5](#45-contract-test-groups).
- A result record per test: the Bifrost tag and digest, the datasheet versions, the outcome (pass, fail or
  inconclusive) and the observed values.

The harness lives outside `apps/core`. It necessarily knows Bifrost's headers and response fields; that does
not weaken ADR-04, which constrains Core's packages, not the tests of the gateway.

*Recommended order.* The boot, authentication and configuration group first, because every other test needs a
working profile. Then the non-streaming parts of the usage and error groups, together with CT-23 from the
hygiene group, because the adapter (1.9) is written against them. Then the rest.

*Acceptance criteria*

- All 25 tests exist, each carries its CT id, and the suite runs from one command and in CI.
- Every test has a recorded outcome. No test is skipped silently; a test that cannot be made conclusive is
  recorded as inconclusive with the reason, and is treated as a failure for gating.
- Each test is shown to be able to fail, by a control variant where the test's definition provides one (for
  example, CT-20 forces a parameter drop and checks that the drop becomes visible).
- Two consecutive runs give the same outcomes. A flaky test counts as failing until it is fixed.
- Tests that produce a measurement rather than a yes or no record the measurement: the time until a log row
  is readable (CT-07), the timing of a cancelled stream's evidence (CT-08) and the log-loss window on a crash
  (CT-13). In Phase 2 the waiting times became constants of the code, not settings.

*Phase 1 record*

- The suite runs with `make test-contract` against the pinned image and takes a few minutes. Outcomes, dispositions
  and measurements are in [section 7.5](#75-phase-1-results).
- **A deviation is a failure.** `tests/contract/dispositions.json` names the check, the observed value and the
  consequence. The run accepts a failed check only if all three are there and the observed value is still the
  same. The test itself stays "fail" in the result file.
- Two consecutive full runs gave the same outcomes and observed values. After that, checks were added to CT-13 and
  CT-21; the changed suite has had two full runs, with the same outcome of every check.
- `make test-adapter` is a separate suite: Core's own adapter against the pinned image (work package 1.9).

#### 1.8 Migration runner and minimal schema

*Depends on:* 1.2, 1.4.

*Deliverables*

- `bdrouter migrate`: a forward-only migration runner for the database `bdrouter`, connecting as
  `bdrouter_owner`. The running application connects as `bdrouter_app`; since the step after Phase 3 the staff processes
  connect as `bdrouter_staff`.
- A first set of SQL migrations in `apps/core/migrations` that creates the minimal schema for the walking
  skeleton.
- A development seed (not a migration) that creates one organization, one wallet with a starting balance, one
  API key, one provider and model routed to the mock upstream, and one set of price and exchange-rate
  versions, together with one staff user and the approved approval requests that those versions reference
  (one of kind `price_change` for the provider and model price versions and one of kind `fx_change` for the
  exchange-rate version), marked `single_operator = true` because the seed has a single staff user. They are
  seeded because every version requires an approved request. All seeded prices and the seeded exchange rate
  are ILLUSTRATIVE.

*The minimal schema.* The design fixes the full schema ([DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md)) but does
not list which part of it the skeleton needs. The subset proposed here is the smallest one that lets a usage
record carry its real references, and it is confirmed when this work package starts:

| Area | Tables in the Phase 1 subset |
|---|---|
| Tenant and key | `organizations`, `api_keys` |
| Catalog | `providers`, `provider_models`, `models`, `gateway_profiles`, `model_routes` |
| Pricing | `provider_price_versions`, `model_price_versions`, `fx_rates` |
| Staff and approvals (minimal) | `staff_users`, `approval_requests` |
| Wallet and ledger | `wallets`, `wallet_reservations`, `ledger_accounts`, `ledger_transactions`, `ledger_entries` |
| Requests and usage | `inference_requests`, `usage_records` |

Table and column names are the ones in [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md), so that Phase 2 extends
this schema instead of replacing it. Because migrations are forward-only, the two tables that the full design
partitions by month (`inference_requests` and `usage_records`) should be created partitioned from the first
migration. The remaining constraints, triggers and tables arrive with their phases. The two staff and
approval tables exist only so that the seeded versions can carry their mandatory approval reference; staff
login, roles and the approval workflow itself stay in Phase 3.

*Acceptance criteria*

- `bdrouter migrate` on an empty database creates the schema; a second run changes nothing.
- `bdrouter_app` can run the skeleton and cannot run DDL; it has no UPDATE or DELETE privilege on
  `ledger_transactions` and `ledger_entries`.
- Money columns are `bigint` micro-units with a currency column, and price columns are `numeric`; there is no
  floating-point column for money (ADR-10, money is integer micro-units).
- A price or exchange-rate version without an approved request cannot be inserted.
- The seed prints the generated API key once on the local console, in the format
  `bdr_live_<key_prefix>_<secret><checksum>`. The key is stored only as a keyed hash and appears in no file.

*Phase 1 record*

- The migrations create the subset above. The remaining choices they made are recorded in
  [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md).
- **The seed command is `make seed`,** after `make dev-up`. It runs the Compose service `seed`, that is, the
  separate program `apps/core/cmd/devseed` with the flag `-dev`, in an image of its own; the `bdrouter` binary and
  the Core image do not contain it. It connects as `bdrouter_owner` (until the step after Phase 3 as `bdrouter_app`) and
  refuses an `API_KEY_PEPPER` without the `dev-only-` prefix.
- Standard output holds only the key; the notice goes to standard error. Each run issues one more key, while the
  organization, the prices and the balance are created once.
- The starting balance of 500 BDT (ILLUSTRATIVE) is posted as a goodwill credit, because a top-up would need a
  payment intent. The seed therefore creates a third approved request, of kind `goodwill_credit`.
- The key encoding that the seed uses is described in section 4.3 of [SECURITY.md](./SECURITY.md).
- Two later migrations close gaps found in review: `0006` protects committed ledger transactions, the chart of
  accounts, the approval behind a posting and the numeric columns; `0007` leaves `bdrouter_app` only the wallet
  columns that Core changes. A later function that changes another wallet column needs a migration that grants it.

#### 1.9 The `aigateway` port and the Bifrost adapter (non-streaming chat)

*Depends on:* 1.2; the relevant contract results from 1.7 (CT-02, CT-03, CT-04, CT-06, CT-20, CT-23, CT-24).

*Deliverables*

- The port `internal/aigateway`: Core's own, gateway-neutral description of a chat request, a normalised
  response with usage, the route that served it and the finish reason, and a typed error with a fault domain
  (`caller`, `policy`, `provider` or `gateway`). The port also names the operations that later phases
  implement: streaming chat, embeddings, evidence lookup, evidence listing, evidence health and route probe.
- The adapter `internal/aigateway/bifrost`, implementing non-streaming chat and a health check that combines
  liveness with an authenticated canary request for the `managed-default` profile; the canary carries
  `x-bf-lh-purpose: canary` and creates no request row. The exact route used for the canary is chosen in this
  work package; it must be authenticated with the profile key and need no real provider account.
- Tests of the adapter against the real pinned Bifrost and the mock upstream, reusing the fixtures of 1.7.

*Acceptance criteria*

- The upstream request is built from scratch. It carries the model as `provider/model`, exactly one output-cap
  field (`max_completion_tokens`), no `fallbacks` field, and only Core-authored headers (ADR-13, a positive
  allow-list for headers and body; ADR-14, an explicit `provider/model` and no fallbacks).
- The adapter decodes the gateway response into typed structures. No gateway bytes are forwarded: a test
  feeds the adapter a response containing `extra_fields`, a `usage.cost` figure and `x-bifrost-*` headers and
  asserts that none of them appears in Core's output.
- Usage is normalised by the rules in [BILLING_DESIGN.md](./BILLING_DESIGN.md), including the convention that
  the prompt-token count is gross of cached tokens (BF-41, Verified (main; identifier present at tag)).
- If the gateway reports a dropped token-limit parameter or a converted request type, the attempt fails as a
  gateway fault (ADR-08, reserve, dispatch and settle with a hard output cap).
- Error responses are mapped to a fault domain from the gateway's error-type vocabulary (BF-43, Verified
  (tag)). No gateway or provider error message is passed on.
- The health check reports not-ready when the canary fails, even though Bifrost's own health endpoint
  reports healthy.
- The architecture check of 1.2 passes: no Bifrost knowledge exists outside the adapter package.

*Phase 1 record*

- **The canary** is a chat request for a model that the profile key does not allow. Only the refusal of that model
  passes, because Bifrost gives it after it has accepted the key and found the provider on it. The request reaches
  no provider and costs nothing; it does not prove that a provider answers. The new setting
  `GATEWAY_CANARY_PROVIDER` names the provider.
- The canary runs when something asks for `/readyz`, at most once in 15 s after a pass and once in 2 s after a
  failure. Where nothing polls `/readyz`, no canary runs. A failed canary turns readiness off; it does not make
  Core refuse requests by itself.
- **The error mapping follows proposed dispositions** of CT-06, CT-09, CT-12 and CT-18, because Bifrost does not name
  the fault domain of most errors. If the owner decides otherwise, only the adapter changes.
- **An output cap below 16 is raised to 16,** because Bifrost does so without a report (CT-20). The hold, the
  response header and the value sent upstream agree. This is provisional, see P1-01 in
  [section 12.3](#123-proposals-from-phase-1-that-await-the-owner).
- Recorded answers of the pinned image, with all their headers and extra fields, run through the whole of Core in
  a test, and only documented fields and headers come out. This covers non-streaming chat, tool calls, provider
  errors and refusals. Streams and embeddings follow when Core offers them.

#### 1.10 Walking skeleton: reserve, dispatch, settle

*Depends on:* 1.8, 1.9.

*Deliverables*

- `POST /v1/chat/completions`, non-streaming only, served by `bdrouter serve`, with the money path of the full
  design and a deliberately thin surrounding.
- An end-to-end test in Compose that sends requests with the seeded key and inspects the database afterwards.

The table shows how much of the ten-step request lifecycle (defined in [ARCHITECTURE.md](./ARCHITECTURE.md))
the skeleton contains.

| Lifecycle step | In the skeleton | Left for later |
|---|---|---|
| 1. Ingress | `request_id` assigned and returned as `x-request-id`; body size limit | Pre-authentication per-IP limiter (Phase 3); drain mode (Phase 4) |
| 2. Authenticate | Key parsed and its checksum verified; lookup by `key_prefix` in PostgreSQL; constant-time comparison of the keyed hash | Valkey auth cache, expiry, scopes, IP allow-list, organization status (Phase 3) |
| 3. Rate limit and concurrency | Absent | Phase 3 |
| 4. Validate and route | A small allow-list of chat parameters; unknown fields rejected; the single seeded route | Streaming (Phase 2); the full parameter table and capability checks (Phase 4) |
| 5. Price and bound | Effective output cap; upper-bound input estimate for text; hold computed from the seeded price and exchange-rate versions with decimal arithmetic | Image and tool terms of the estimate, cached price versions, guard rails (Phases 2 and 4) |
| 6. Reserve | Final form: one short transaction whose single conditional `UPDATE` on the wallet is the only admission gate | Lease renewal and expiry handling; the wallet-status read after a zero-row result that selects 403 `wallet_inactive` (Phase 2) |
| 7. Dispatch | Through the port; `attempt_id` generated by Core and sent as the upstream request id (ADR-12) | Timeout hierarchy tuned from CT-26 (Phase 2) |
| 8. Relay | Decode, normalise usage, re-encode an OpenAI-shaped response | Streaming relay (Phase 2) |
| 9. Settle | Final form: one transaction that wins the reservation row by compare-and-set, updates the wallet once and reads back the new balance, inserts the usage record, posts the `usage_capture` ledger transaction when the charge is above zero, and marks the request settled, in that order | Deferred settlement, worker, sweeper, outbox events (Phase 2) |
| 10. After commit | Absent | Rollups and notices (Phase 5) |

The two statements at the heart of money correctness, the admission `UPDATE` of step 6 and the compare-and-set
of step 9, are written in their final form in Phase 1. ADR-17 (the reservation row is the single settlement
gate) is therefore exercised from the first request.

*Acceptance criteria*

After one successful request, the end-to-end test finds:

- an `inference_requests` row with status `settled` and outcome `success`;
- a `wallet_reservations` row with status `captured`;
- exactly one `usage_records` row with `usage_source = provider_reported`, token counts equal to those the
  mock returned, and `charge_micros` equal to the value computed independently by the test;
- exactly one `usage_capture` ledger transaction with the idempotency key `usage:<request_id>`, whose debits
  equal its credits (invariant I1);
- a wallet whose `balance_micros` fell by exactly `charge_micros` and whose `reserved_micros` returned to its
  previous value (invariants I2 and I3);
- a response in the OpenAI shape, carrying `x-request-id` and `x-bdrouter-max-output-tokens`, and carrying no
  `extra_fields`, no `usage.cost` and no `x-bifrost-*` header.

Further cases:

- The canonical worked example of [BILLING_DESIGN.md](./BILLING_DESIGN.md) is reproduced as a fixture. With
  its ILLUSTRATIVE prices and exchange rate, a request that uses 1,000 prompt tokens and 500 completion
  tokens is charged 937,500 micros.
- A wallet that cannot cover the hold gets HTTP 402 `insufficient_balance`; no request row and no reservation
  are stored.
- A mock upstream error with no usage leads to a release: no charge, no ledger transaction, and
  `reserved_micros` returns to its previous value.
- Replaying the settlement of an already settled request changes nothing.
- A request with an unknown body field is rejected with HTTP 400 `unsupported_parameter` and never reaches
  the gateway.
- A small concurrent run (many parallel requests against one wallet whose balance covers only some of them)
  never admits more holds than the balance covers. The thorough concurrency and property tests belong to
  Phase 2; this one guards the admission statement from the start.

*Phase 1 record*

- `make test-e2e` passes on a developer machine with nine cases: the canonical request (937,500 micros), rounding,
  the output cap, a provider error, the replay, an unknown field, 40 parallel requests, an insufficient balance,
  and a success without usage. Of the 40 parallel requests, exactly the 22 that the balance covered were
  admitted.
- **A success without usage is not free.** The customer gets the answer without a `usage` object, the request stays
  `settling` and the hold stays held. *Since Phase 2* the worker then settles it.
- 403 `wallet_inactive` is already implemented, earlier than the table above plans, because the text of a 402 needs
  the same read.
- **Holds that Phase 1 never frees:** requests in `settling`, and requests whose settlement failed for longer than
  the bounded retry of about 10 s or whose process was killed. Each one that Core can still report raises an alert.
  *The worker of Phase 2 closes them,* also those that Phase 1 left behind; they are never charged by an estimate.

#### 1.11 CI pipeline

*Depends on:* 1.1; it grows with every other work package.

*Deliverables*

- Workflows in `.github/workflows` that run, on every pull request and on the default branch: lint and
  type-check (Go and TypeScript), unit tests, the secret scan, the configuration lint of 1.5, the architecture
  check of 1.2, the API-client drift check of 1.3, the image builds, the contract suite of 1.7 and the
  end-to-end skeleton test of 1.10.
- The contract results published as a build artefact, so that the Phase 1 report can cite a specific run.
- Dependency scanning from Phase 1. Container scanning and a software bill of materials are added when
  images are first built for a deployment (the Phase 2 staging milestone).

*Acceptance criteria*

- Third-party actions are pinned by commit SHA.
- The pipeline needs no secret at all in Phase 1. A pull request from a fork can therefore run every job, and
  no secret can be exposed to it.
- The secret scan is proven to fail on a planted fake credential. The proof is done on a throwaway branch and
  is not merged.
- The pipeline is green on the default branch at the end of the phase.

Branch protection and the enforcement of `CODEOWNERS` are repository settings. They need an action by the
repository owner and are listed in the Phase 1 report if they are not yet in place.

*Phase 1 record*

- There are two workflows. `ci.yml` runs on pull requests and on the default branch, with the jobs Go checks,
  frontend, Core integration tests, dependency scan, image builds, adapter tests, contract tests, end-to-end test
  and development environment (`make dev-check`). The results of the contract and the end-to-end suite are kept as
  artefacts for 90 days.
  `secret-scan.yml` runs on every push to any branch and on every pull request, over the full history. Its
  scope and limits are in section 15.2 of [SECURITY.md](./SECURITY.md).
- On 2026-12-24 both workflows passed on GitHub for the pull request (run 51622301400 of `ci.yml`, all nine jobs at the
  first attempt). On `main`, `ci.yml` first passed on 2026-12-25, for the state after Phase 3 (run 51767722659).
- The proof with a planted credential is part of the scan: every run, on GitHub too, first plants random secrets
  in a throwaway repository and must find them all. A branch with a planted credential was not pushed.
- The dependency scan covers the Go modules and the frontend packages. A cool-down of 7 days applies to newly
  resolved frontend packages only. Automated update pull requests are not configured and belong to no phase
  yet (section 15.4 of [SECURITY.md](./SECURITY.md)).
- **Settings that need the owner on GitHub,** none of them in place on 2026-12-24: private vulnerability
  reporting; secret scanning and push protection; protection of `main` with pull requests, passing checks and
  code-owner review.

#### 1.12 Phase 1 report

*Depends on:* 1.7, 1.10, 1.11.

*Deliverable:* the report described in [section 4.8](#48-the-phase-1-report), together with the edits to the
seven documents that its findings require.

*Acceptance criteria*

- Every contract test of the gate has a line in the report.
- Every failure has a disposition, and every disposition that alters an architecture decision is reflected in
  [ARCHITECTURE.md](./ARCHITECTURE.md) in the same change.
- The report cites the CI run and the image digest it is based on.

### 4.5 Contract-test groups

The Phase 1 gate consists of CT-01 to CT-14 and CT-18 to CT-28: 25 tests. They are organised here in six
groups; the grouping is this roadmap's. The full definition of every test is in
[ARCHITECTURE.md](./ARCHITECTURE.md). Each row states the expectation under test; the expectation comes from
the Bifrost fact cited and has that fact's label until the test has run.

**Group A: boot, authentication and configuration**

| Test | What it checks | Fact under test and label |
|---|---|---|
| CT-01 | Bifrost starts from `config.json` with PostgreSQL stores and answers `/health`; what happens when either datasheet URL is unreachable on a first start; pinned datasheet copies are accepted | BF-54, Verified (tag); BF-72, Verified (main; identifier present at tag) |
| CT-02 | Inference without a virtual key is refused with 401 `virtual_key_required`; the management API refuses a caller without the admin credential | BF-31, Verified (tag); BF-69, Verified (tag) |
| CT-03 | A static virtual key whose value comes from an environment reference authenticates; the deny-by-default provider and model configuration is enforced; its `id` and `name` are stable | BF-30, Verified (tag); BF-33, Verified (main; identifier present at tag) |
| CT-21 | Under `source_of_truth: "config.json"`, an out-of-band edit through the management API is reverted on restart and removed entries are pruned; behaviour of an unresolved environment reference and of a virtual-key value without the prefix; changing the value is a rotation with a cooldown | BF-64, Verified (tag); BF-30, Verified (tag) |

**Group B: usage and streaming**

| Test | What it checks | Fact under test and label |
|---|---|---|
| CT-04 | Non-streaming chat: the shape of the usage object, the routing information, and the echo of Core's request id | BF-41, Verified (main; identifier present at tag); BF-43, Verified (tag); BF-44, Verified (tag) |
| CT-05 | Streaming chat: heartbeat comment lines, the final usage chunk, the `[DONE]` terminator; a stream whose upstream omits usage ends with zero tokens | BF-42, Verified (tag) for forced usage reporting, heartbeat and `[DONE]`; Verified (main) for the zero-usage final chunk |
| CT-18 | Embeddings: the usage shape and the error envelope | The route exists (BF-51, Verified (main; identifier present at tag)); no fact about the embeddings usage shape is on record, so the test establishes it |
| CT-20 | The output cap `max_completion_tokens` reaches the upstream unchanged, streaming and non-streaming; with every compat flag false nothing is dropped or converted; a forced drop is visible in the response | BF-63, Verified (tag) |
| CT-24 | An explicit `provider/model` with no `fallbacks` field causes exactly one provider to be attempted | BF-33, Verified (main; identifier present at tag); BF-47, Verified (main) for the fallback behaviour |

**Group C: errors and timeouts**

| Test | What it checks | Fact under test and label |
|---|---|---|
| CT-06 | Error envelopes and error types for upstream 4xx, 5xx and 429 responses, for a governance refusal, and for a mid-stream error (which ends without `[DONE]`) | BF-43, Verified (tag); BF-42, Verified (tag) |
| CT-09 | A deadline or an idle timeout inside Bifrost. Streams: 504 with inline billed usage; non-stream: nothing recorded | BF-46, Verified (tag) |
| CT-12 | Retries and key rotation: the effect of `max_retries`, what the caller sees, the retry count in the log row; an exhausted platform key surfaces as the raw upstream error | BF-47, Verified (tag) for the default and Verified (main) for the remaining behaviour |
| CT-26 | Bifrost's request and idle timeouts fire before Core's. Streams: 504 with inline billed usage; non-stream: nothing recorded | BF-65, Verified (tag); BF-46, Verified (tag) |

**Group D: evidence and logs**

| Test | What it checks | Fact under test and label |
|---|---|---|
| CT-07 | The log row for a request, fetched by Core's `attempt_id`, returns tokens, cost and status; how long it takes to become readable | BF-45, Verified (tag) for the routes and Verified (main) for the asynchronous, batched and droppable writes |
| CT-08 | A client disconnect in mid-stream, after the first chunk: the upstream call is cancelled; a log row carries billed usage or an estimate; timing | BF-46, Verified (tag) |
| CT-10 | The behaviour of a duplicate request id | BF-44, Verified (tag) |
| CT-19 | A disconnect on a non-streaming request, and on a stream before its first chunk: what is recorded; draining (the caller keeps reading after its own client left) yields exact inline usage | BF-46, Verified (tag) |
| CT-25 | A session-cookie login to the management API works for the log routes; the dropped-log counter is readable; a bulk query by time window works | BF-69, Verified (tag); BF-67, Verified (tag) for the routes |

**Group E: hygiene and privacy**

| Test | What it checks | Fact under test and label |
|---|---|---|
| CT-11 | The caller-controlled `x-bf-*` headers and the body field `fallbacks` behave as read, so that Core's allow-list is both necessary and sufficient | BF-55, Verified (main; identifier present at tag) |
| CT-14 | With `allowed_routes: []`, passthrough is refused for every configured provider | BF-71, Verified (tag) |
| CT-22 | With content logging disabled, the log row holds tokens, cost, status and the `x-bf-lh-*` metadata, including `x-bf-lh-purpose` on a platform-initiated call, but no content; whether the cancel estimate still appears | BF-45, Verified (tag) for the routes; BF-55, Verified (main; identifier present at tag) for the log-metadata headers; the estimate under disabled content logging is explicitly not confirmed (BF-46) |
| CT-23 | Every `x-bifrost-*` and provider response header, and every place where `extra_fields` appears, is enumerated, to prove that Core's re-encoding drops them all; pass-through of an upstream `usage.cost` | BF-43, Verified (tag); BF-48, Verified (main; identifier present at tag) |
| CT-28 | With the encryption key set, the provider-key and virtual-key columns in Bifrost's database are not plaintext | BF-54, Verified (main) for the encryption behaviour |

**Group F: resilience**

| Test | What it checks | Fact under test and label |
|---|---|---|
| CT-13 | Restart and crash: configuration persists; what happens to an in-flight request; the log-loss window; whether the process survives a negative token count of a provider *(added in Phase 1)* | BF-64, Verified (tag); BF-45, Verified (main) for the write behaviour |
| CT-27 | Overload: the error type when the queue is full; the answer of `/health` when PostgreSQL is down | No fact is on record; the test establishes the behaviour |

The tables state what was expected before the run. What the tests observed is in [section 7.5](#75-phase-1-results).

Two tests, CT-18 and CT-27, do not confirm a reading; they establish a behaviour for the first time. Their
results are recorded as new facts in [ARCHITECTURE.md](./ARCHITECTURE.md).

### 4.6 Mock upstream scenarios

The mock upstream supports seven scripted scenarios. The column "Used by" maps each to the tests that need it.

| Scenario | Behaviour of the mock | Used by |
|---|---|---|
| Normal | A valid chat completion with a usage object, streaming or non-streaming | CT-03, CT-04, CT-05, CT-07, CT-10, CT-20, CT-22 to CT-25, the walking skeleton |
| Missing usage | A successful response, or a completed stream, with no usage | CT-05; from Phase 2 the "success with zero usage" branch of settlement |
| Mid-stream error | Some chunks, then an error event or a dropped connection | CT-06; from Phase 2 the streaming relay |
| Hang | The request is accepted and never answered, or a stream stops without closing | CT-09, CT-26; from Phase 2 Core's backstop timeout |
| 429 | A rate-limit response | CT-06, CT-12 |
| Slow | A delayed first byte or a slow token cadence | CT-08, CT-13, CT-19, CT-26 |
| Ignores cap | More completion tokens than the requested cap | No Phase 1 gate test. It models a provider that does not honour the cap: from Phase 2 it drives the overage branch of settlement, and it is the negative case when the CT-17 procedure is rehearsed |

The contract tests also need the following abilities, which follow from the test definitions and are not in
the list of named scenarios. They are part of work package 1.6.

| Ability | Needed by |
|---|---|
| Record every received request, with headers and body | CT-11, CT-12, CT-20, CT-24 |
| Return a chosen upstream status (400, 401, 402, 403, 500 and others) | CT-06, CT-12 |
| Include cached-token and reasoning-token details in the usage object | CT-04 |
| Include a `usage.cost` figure and arbitrary response headers | CT-23 |
| Serve an embeddings endpoint | CT-18 |
| Notice that its client closed the connection, and report when | CT-08, CT-19 |
| Distinguish several configured keys, so that key rotation can be observed | CT-12 |

Bifrost reaches the mock as a custom provider. Two facts differ between custom and built-in providers: a
custom provider forwards no passthrough route by default (BF-71, Verified (tag)), and a custom provider
inherits no catalog pricing (BF-48, Verified (main; identifier present at tag)). CT-14 must therefore also
declare at least one built-in provider in the test configuration. The test network has no internet egress, so
no request can reach a real provider and no real key is needed.

### 4.7 Phase 1 exit criteria

Phase 1 is complete when all of the following hold.

1. **Contract suite.** Each of the 25 gate tests has a recorded outcome against the pinned image. Every test
   passes, or every failure has a disposition as described in [section 7](#7-contract-test-gating).
2. **Balanced ledger.** The skeleton request leaves a balanced ledger: the acceptance criteria of work
   package 1.10 pass in CI.
3. **CI green** on the default branch.
4. **No secret in the repository**, confirmed by a scan of the full history.
5. The image digest is recorded in `deploy/bifrost/VERSION`.
6. The documents are updated wherever a test result changed a fact, a label or a decision.
7. The Phase 1 report is delivered and the owner has reviewed it.

**State on 2026-12-24, at the end of the work of Phase 1.** The phase cannot be closed yet.

| Criterion | State |
|---|---|
| 1. Contract suite | Done on a developer machine and in CI: 25 results, 14 pass, 11 fail with a disposition. **Open:** the owner's approval of the proposed dispositions |
| 2. Balanced ledger | Done. The end-to-end test passes on a developer machine and in CI |
| 3. CI green | Green for the pull request. **Open:** a green run on `main`, after the merge |
| 4. No secret in the repository | The scan of the full history passed on GitHub for every commit pushed so far. It is repeated for the final state |
| 5. Digest in `deploy/bifrost/VERSION` | Done. The mirror of the image is a separate open item (work package 1.5) |
| 6. Documents updated | Done. An answer of the owner may change them again |
| 7. Report and review | The report is [PHASE1_REPORT.md](./PHASE1_REPORT.md). It cites the CI run. **Open:** the owner's answers |

The pull request, its green run and the entry in the report are done. What still closes the phase, in this order:
the owner's review with answers to P1-01, P1-02, P1-04 and P1-08 of
[section 12.3](#123-proposals-from-phase-1-that-await-the-owner), and the merge with a green run on `main`. The dispositions
of CT-13 and of the additional calls in CT-12 rest on P1-05 to P1-07. Proposed: at the review the owner confirms that
these three can be answered at the later dates given there. Without that confirmation, the rule of
[section 7.3](#73-tests-without-a-predefined-disposition) holds back the work that depends on CT-13. The worker of Phase 2
is such work; it was built at the owner's request to continue, on working defaults. P1-05 and P1-06 are built the same way. The licence (OD-10) and the repository settings of work
package 1.11 are outstanding owner actions; they are listed in the report but are not exit criteria.

### 4.8 The Phase 1 report

The report is the input to the review gate at the end of Phase 1. It is [PHASE1_REPORT.md](./PHASE1_REPORT.md) and
contains:

| Part | Content |
|---|---|
| Basis | The Bifrost tag and image digest tested, whether the image is signed, the datasheet versions, the CI run |
| Contract results | One line per test: outcome, observed behaviour, measured values, and the Bifrost facts it confirms or contradicts |
| Dispositions | For every failed or inconclusive test: the predefined consequence from [section 7.2](#72-dispositions), or a proposed consequence for the owner to approve where none is predefined |
| Updated decisions | The architecture decisions that changed, with the old and the new text, and the Bifrost facts whose wording or label changed |
| Settings derived from measurements | For example, the evidence grace period derived from CT-07 and the timeout values derived from CT-26 |
| Skeleton evidence | The end-to-end test results of 1.10 |
| Outstanding items | Owner decisions still open that affect Phase 2, repository settings not yet in place, the licence file if OD-10 is open, the mirror location if not confirmed |
| Recommendation | Proceed to Phase 2 as planned, proceed with a changed plan, or stop and re-evaluate the gateway choice |

A fact confirmed by a contract test keeps its Phase 0 label, which describes how it was read, and gains a
note naming the test and the image digest that confirmed it by execution.

---

## 5. Phases 2 to 9

Phases 2 to 9 are described at the level needed to order them and to judge when each is finished. Each gets a
detailed plan, like the one above for Phase 1, when the phase before it is reviewed. Phases 2 to 4 were built from the
descriptions below, at the owner's request before that review.

The exit criteria below are proposed by this roadmap and are confirmed at each review gate; the interleaving
property test of Phase 2 is also required by ADR-17 in [ARCHITECTURE.md](./ARCHITECTURE.md). The criteria are
derived from the invariants, the charging policy and the risk registers.

### 5.1 Phase 2: Money core hardening

**Status on 2026-12-24: built, not closed.** The results are in the [Phase 2 report](./PHASE2_REPORT.md). Everything below
exists except the staging milestone and the conditional `cancel` policy. The rules that depend on an open owner decision are
working defaults. `ci.yml` passed on GitHub for the pull request (run 51645984018, all nine jobs), and on `main` for the state
after Phase 3 (run 51767722659).

**Scope.** Everything that makes reserve, dispatch and settle correct when things go wrong: concurrency,
streaming, customers who disconnect, timeouts, crashes of Core, and an unavailable PostgreSQL, Valkey or
Bifrost. The phase works on the walking skeleton with seeded data; real customers arrive in Phase 3.

**Deliverables**

- The full wallet, ledger and reservation schema with its constraints: the deferred check that debits equal
  credits per transaction and currency, the append-only protection of the ledger, balance checkpoints,
  reservation leases and expiry, the outbox table, the reconciliation tables and the system settings the
  money path reads.
- The streaming relay: a spec-compliant server-sent-events parser, chunk-by-chunk decoding and re-encoding,
  capture of the gateway's final usage chunk, and a Core-authored error event on a mid-stream failure.
- Disconnect handling by drain (ADR-16, disconnects drain by default): non-streaming requests and streams
  before their first chunk are always drained.
- Deferred settlement and recovery by the worker: the `settling` state; the claim as its own short
  transaction (advance `settle_after`, increment `settle_attempts`, commit) with evidence fetched by
  `attempt_id` while no transaction is open; recovery of holds whose lease has lapsed; the late capture of an
  expired hold when evidence arrives afterwards; and the usage-source hierarchy of ADR-15
  (`provider_reported`, then `gateway_reported`, then `gateway_estimated`, then `core_estimate`, then `none`).
- The sweeper: only the expiry of holds that are past `expires_at` with no terminal evidence; the request
  becomes `released` with outcome `abandoned` and a reconciliation item is opened.
- Every failure branch of the request lifecycle, including the timeout hierarchy (Bifrost times out before
  Core; Core's timeouts are backstops), the overage case (actual charge above the hold), the block on new
  requests while the available balance is not positive (402 `insufficient_balance`), and the refusal of a
  frozen or closed wallet with 403 `wallet_inactive`, chosen by reading the wallet status after a zero-row
  admission.
- Reconciliation R1 (ledger integrity) and R2 (request settlement completeness).
- A first measurement of contention on a single busy wallet row.
- **Milestone: first staging deployment**, on a single host with Docker Compose. It needs the hosting decision
  OD-11. It can run entirely against the mock upstream, so it needs no provider account, and it does not need
  to be reachable from the internet. **Not built.** Two of its preconditions exist since Phase 2: Core refuses `dev-only-`
  secrets in a non-development start (section 10.4 of [SECURITY.md](./SECURITY.md)), and in the development layout `db-net`
  gives no route to Bifrost (section 8.1 there). Still missing: a Compose file that runs `edge` and `worker` apart, the same
  check for the secrets of PostgreSQL and Bifrost in a deployment script, something that watches the gateway and
  its restarts, and the container scan and software bill of materials.

No architecture decision assigns the `cancel` disconnect policy to a phase; this roadmap places it here, as
conditional work: it is built only if CT-08, CT-19 and CT-22 showed that cancel evidence exists, and it stays
disabled for every model until the owner has decided OD-02 and the model's cancel billing has been verified.
If any of those three tests failed, `cancel` is never enabled and is not built. *Phase 1 result:* CT-08 and CT-19 pass.
CT-22 fails, but in its privacy part; its cancel-evidence part holds, also with content logging disabled. Read as in
[section 7.3](#73-tests-without-a-predefined-disposition), the option stays open and waits for OD-02. *Phase 2* builds drain
only and no part of `cancel`.

**What the Phase 1 results change in this plan.** The results are in [section 7.5](#75-phase-1-results). All points are
built, except the platform's part of the last one.

- *Streaming relay (CT-05, CT-09, CT-26).*
  - Bifrost sends nothing, not even headers, before the first chunk of the provider, so Core's first-byte timeout
    has to cover the wait for headers.
  - The finish reason and the usage arrive in one final chunk. Core has to split it: a client that did not ask for
    usage still needs the finish reason.
  - Core's idle timer must be longer than the 60 s of Bifrost and must not be reset by heartbeat lines, which come
    about once a second even when the provider is silent.
- *Streams that Bifrost ends (CT-09, CT-26).* The relay reads the billed usage from every error event, whatever its
  status, because an idle timeout carries usage but no status. A provider that is silent before the first chunk
  gives HTTP 500 without usage; the hold is released.
- *A success with zero usage (CT-05, CT-09)* also occurs when a provider goes silent after the finish reason. It is
  unknown usage, never a free request.
- *Worker (CT-07, CT-10, CT-13, CT-25).*
  - A log row was readable at most about 5 s after the answer. A crash of the gateway loses the rows of the last
    seconds, and the dropped-log counter does not show that loss: it starts at zero again after every restart.
    Core has to store the last value and treat a decrease as an unknown loss.
  - A 401 on a valid session can mean that the gateway's database is down, so a new login needs a back-off.
  - An `attempt_id` is never used twice, not even after an unknown outcome: a duplicate can overwrite a finished row.
- *Holds left over from Phase 1* and usage that Core refused as impossible, for example negative counts, need a
  recovery rule. It is in section 7.1 of [BILLING_DESIGN.md](./BILLING_DESIGN.md), as a working default (Q22 there).
- *Queue (CT-27).* Without a setting, a full queue makes requests wait without a signal. Working default, awaiting the
  owner: Bifrost refuses them (`client.drop_excess_requests`), with 1,000 running and 1,000 waiting requests per provider.
  The sizes are not load-tested.
- *Staging.* The platform needs a restart policy for the gateway with an alert, and stop timeouts above 7 minutes for
  Core and above 5.5 minutes for Bifrost (P1-07).

**Exit criteria**

1. *(Required by ADR-17.)* A property test of interleavings passes: for every ordering of inline settlement,
   the worker, the sweeper and late evidence, a request is captured at most once, has at most one usage
   record, and invariants I1 to I4 and I7 hold (test T2 in [BILLING_DESIGN.md](./BILLING_DESIGN.md),
   section 13.5). I4 says that a settled request has exactly one usage record, and I7 that a charged usage
   record has exactly one ledger capture of the same amount. The request status follows only the allowed
   transitions: `reserved → released` when dispatch never happened; an expired hold leaves the request
   `released` with outcome `abandoned`; a late capture moves it `released → settled`, and nothing else leaves
   `released`.
2. Parallel reservations against one wallet never reserve more than the available balance. A frozen or closed
   wallet admits nothing and is answered 403 `wallet_inactive`, not 402, at the admission statement; an early
   402 is possible only within the 30-second cache bound after a freeze.
3. Fault injection: Core is killed at each lifecycle step; PostgreSQL is made unavailable at settlement;
   Bifrost is stopped during a request; Valkey is absent. In every case the request ends in exactly one of
   capture, release or deferred settlement, and no reservation stays held beyond its expiry plus the sweeper
   interval (invariants I4 and I5).
4. Every row of the charging policy that can occur without BYOK has an automated test, and the charged amount
   matches the policy as the owner confirmed it under OD-03. In particular, after a Core crash or a Core
   backstop timeout a request is captured only from provider-reported usage in gateway evidence;
   estimate-only evidence is released or expired with a reconciliation item.
5. Streaming passes end to end for these cases: normal, missing usage, mid-stream error, hang, slow upstream,
   disconnect before the first chunk, disconnect after the first chunk.
6. No gateway bytes reach the customer on the streaming path (the same assertion as in work package 1.9).
7. R1 and R2 run clean on the test data and detect deliberately injected violations.
8. The staging milestone is done, or it is carried forward with OD-11 recorded as the blocker. It is the only
   Phase 2 item that may be carried forward.

**State on 2026-12-24.** The evidence for each row, with test names and files, is in section 1 of the
[Phase 2 report](./PHASE2_REPORT.md#1-exit-criteria).

| Criterion | State |
|---|---|
| 1. Interleavings | Met: `TestEveryOrder`, `TestRandomOrders`, `TestRealConcurrency` |
| 2. Parallel reservations, frozen wallet | Met. The authentication cache came with Phase 3. A cached refusal is believed for 2 seconds only (`TestARefusalOfTheAccountEndsSoon`), and a cached entry never admits |
| 3. Fault injection | Met: `TestFaults` on the whole stack, `TestCrashAtEveryStatement` |
| 4. Charging policy | Every row has a test. **Open:** the owner's confirmation (OD-02, OD-03) |
| 5. Streaming | Met: `TestStreaming` through the pinned gateway |
| 6. No gateway bytes | Met: `TestStreaming`, `TestStreamBytes` |
| 7. R1 and R2 | Met: clean after every end-to-end case, and `TestEveryViolationIsFoundOnce` |
| 8. Staging | **Carried forward. Blocker: OD-11** |

The workflows are green on GitHub for the pull request. What still closes the phase: the owner's review with answers to
the open points of OD-02 and OD-03. The answers of Phase 1 ([section 12.3](#123-proposals-from-phase-1-that-await-the-owner)) are
needed as well.

**Owner inputs.** OD-03 (the charging policy; every row that can occur without BYOK is implemented in this
phase) and OD-02 (the disconnect policy) before the phase can exit. OD-11 for the staging milestone. OD-15
(target scale) is useful for judging the contention measurement.

**Main risks**

- The settlement state machine has many paths; a missed interleaving is a money defect. The property test and
  the single settlement gate (ADR-17) are the controls.
- If CT-07 showed that gateway evidence is late or unreliable, more requests settle on Core's own estimate
  where the charging policy allows an estimate, or are absorbed as cost.
- Draining keeps upstream connections open after the customer has gone. This is bounded by the output cap and
  the maximum request duration, but it consumes capacity.
- A staging environment exists before staff authentication and drain mode do. It holds seeded data only and
  must not be exposed publicly.

### 5.2 Phase 3: Identity and access

**Status on 2026-12-24: built, not closed.** The results are in the [Phase 3 report](./PHASE3_REPORT.md). Everything below
exists, with these exceptions:

- One approval kind is offered, the change of an organization's limits. The schema knows the other kinds; each is offered by
  the phase that builds its effect. The daily cap is built, and no request of Phase 3 has an amount that it could apply to.
- The links in the emails lead to pages of the customer console, which Phase 5 builds. The low-balance setting is stored,
  and nothing sends the notice yet.
- Requests and tokens per minute are limited per key and per organization, requests at the same time per organization only,
  as FR-KEY-07 in [PRD.md](./PRD.md) asks.
- The audit head goes to a file in a development location (OD-11), and email to the development mail catcher (OD-12).
- At the end of the phase, customer and staff processes shared the database role `bdrouter_app` (P3-16 in the report). The
  step below changed that.

Every number in this phase is a working default, awaiting the owner.

**Step after Phase 3: a database role for staff (P3-16), 2026-12-25.** Built, awaiting the owner's review. It follows the
recommendation of the report.

- `bdrouter admin` and the operator commands connect as `bdrouter_staff`, with `STAFF_DATABASE_URL`. `edge`, `api` and
  `worker` keep `bdrouter_app`. A process refuses the address of another role (`TestEachAddressHasItsRole`,
  `TestNoProcessWorksWithTheRoleOfAnotherOne`).
- Migration `0017` gives each role only what its processes need. A break-in at a customer process can no longer make a staff
  user, approve a request, raise a limit, change a price, end a suspension or credit a wallet through the ledger. The role of
  staff sees no secret of a customer and moves no money. The tests are in
  `apps/core/migrations/privileges_integration_test.go`; `TestPrivileges` has the complete list of rights.
- The same migration closes a gap of `0014`: one statement could break the audit chain for good
  (`TestARowThatIsLeftOutBreaksNoAuditChain`).
- **An existing environment needs two new lines in `.env`** (`BDROUTER_STAFF_PASSWORD`, `STAFF_DATABASE_URL`); see
  [README.md](../README.md). On any server the script that creates the roles runs before `bdrouter migrate`.
- **Open at the end of this step, closed in [Phase 4](#53-phase-4-catalog-and-pricing).** `edge`, `api` and `worker` shared
  `bdrouter_app`, so a break-in there could change a balance and hide it from reconciliation, and could read the whole audit
  log. The roles had no limit of connections, and the script that creates them did not reset settings that a role changed for
  itself. `bdrouter_app` can still change a balance without a ledger entry; reconciliation now reports it.

**Scope.** Real customers and real staff, replacing the seeded fixtures. ADR-28 (organizations own everything
billable) applies: v1 ships personal organizations only.

**Deliverables**

- Customer accounts: registration, login, email verification, password reset and change, sessions, optional
  TOTP with recovery codes; the `auth`, `orgs` and `api-keys` groups of the management API.
- Personal organizations, created at sign-up, with their limits and notification settings.
- API keys: creation (the secret is shown once), listing, update, revocation and rotation; scopes, model and
  IP allow-lists; the sealed authentication cache in Valkey with a lifetime of at most 30 seconds, invalidated
  on revocation; the entry carries the organization's balance flag and the wallet status, which can only
  refuse early, never admit, and the wallet status takes precedence (403 `wallet_inactive` for a frozen or
  closed wallet, 402 `insufficient_balance` only for an active one).
- Rate limits and concurrency limits in Valkey (per key and per organization), a pre-authentication per-IP
  limiter, and a conservative in-process limiter for when Valkey is down.
- Staff identity, separate from customer identity (ADR-31): staff users with the fixed roles `owner`,
  `finance`, `support`, `catalog` and `readonly`; mandatory TOTP; a separate listener; the first staff user
  created by `bdrouter staff create`.
- Approval requests (maker-checker) including the single-operator mode, the hash-chained audit log with its
  verification job and the periodic export of the chain head outside the database, security events, and
  idempotency keys for management and admin requests. Until OD-11 fixes the real export target, the head is
  exported to a development location.
- The mail port `notify.Mailer` with its development adapter (ADR-32, email is behind a port).
- Minimal admin screens for what exists at this point: staff login, staff users, organizations (view,
  suspend, limits), users (view, disable), a read-only wallet and ledger view, request and usage search by
  `request_id` and organization, and the approvals list.

**What the Phase 2 results changed in this plan.** The results are in the [Phase 2 report](./PHASE2_REPORT.md). All points
are built, except the clock and the comparison of a posting with its approval, which belongs to the first staff posting
(Phase 5).

- *Limits.* One stream that its customer does not read can take about 8 MiB of Core's memory, so the concurrency limit also
  protects the process (section 20.2 of [SECURITY.md](./SECURITY.md), item 25). Working default: 20 requests at a time for each
  organization. A request can have at most 2,048 messages (P1-09).
- *Rights in the database.* Before the first staff function that moves money: one use per approval, a posting that is
  compared with its approval, and column rights on `api_keys`, so that Core cannot move a key to another organization
  (the same section, item 23).
- *Authentication cache.* It replaces the early wallet read of a request; the admission statement in PostgreSQL still decides.
  The end-to-end test `TestWithoutValkey` stops Valkey, sends 40 requests at once and checks the books. The loss of Valkey under
  a real load (test T12 in [BILLING_DESIGN.md](./BILLING_DESIGN.md)) is not tested; proposed for the load test of Phase 9.
- *Clock.* Core does not compare the clock of its host with the database. Proposed: an alert, before a second host runs
  Core (Q25 in [BILLING_DESIGN.md](./BILLING_DESIGN.md)).

**Exit criteria**

1. Tenant isolation: for every management endpoint that takes an organization id, a user of another
   organization is refused. The list of endpoints is derived from the OpenAPI file, so that a new endpoint
   cannot be missed.
2. The staff permission matrix is tested cell by cell, and the admin API is unusable without a staff session
   verified by TOTP.
3. A revoked key stops working at once where the cache is invalidated, and in the worst case within the cache
   lifetime. Replaying a request to a secret-bearing endpoint (API key creation, API key rotation, TOTP
   enrolment, recovery-code generation) never returns the secret again and stores no response body: it
   answers 409 `idempotency_replay` with the resource id.
4. With Valkey stopped, the conservative in-process limiter takes over, authentication falls back to
   PostgreSQL, no access is granted that PostgreSQL would refuse, and no money is created or lost.
5. The audit chain verifies against an exported head, and a tampered row is detected. The chain head is
   exported outside the database, and a chain rewritten consistently inside the database is detected against
   the exported head. `bdrouter_app` cannot update or delete audit rows.
6. An approver cannot approve their own request except in single-operator mode, which is possible only while
   exactly one active staff user exists and only under the configured daily cap.
7. Login and reset endpoints are throttled and answer uniformly whether or not an account exists.
8. The end-to-end test no longer uses a seeded key: it signs up, verifies the email through the development
   mail catcher, creates a key and makes a billed request. The wallet balance, the catalog and the prices
   still come from the development seed; they are replaced by real flows in Phases 4 and 5.

**State on 2026-12-24.** The evidence for each row, with test names and files, is in section 1 of the
[Phase 3 report](./PHASE3_REPORT.md#1-exit-criteria).

| Criterion | State |
|---|---|
| 1. Tenant isolation | Met: `TestNoOrganizationPathServesAnotherUser`, with the endpoints taken from the OpenAPI file |
| 2. Permission matrix, second factor | Met: `TestTheMatrixIsEnforcedCellByCell`, `TestEveryRoleOnEveryEndpointWithRealSessions` |
| 3. Revocation, replay | Met: `TestARevokedKeyStopsAtOnce`, `TestARevokedKeyStopsWithinTheLifetimeOfTheCache`, `TestARepetitionNeverShowsASecret` |
| 4. Valkey stopped | Met: `TestWithoutValkey` on the whole stack |
| 5. Audit chain | Met, with the head in a development location: `TestVerifyFindsWhatWasAltered`, `TestPrivileges` |
| 6. Approvals | Met. The daily cap is tested below the API: `TestTheCapOfASingleOperator` |
| 7. Throttling, uniform answers | Met: `TestAuthAnswersAreTheSameForKnownAndUnknownAddresses`, `TestAuthIsThrottledForKnownAndUnknownAddresses` |
| 8. End-to-end without the seeded key | Met: `TestSignUp`; the whole suite runs as a customer who signed up |

What still closes the phase: the owner's review with answers to P3-01 to P3-17.

**Owner inputs.** None blocked the build, which started before the review of Phases 1 and 2. Before real users exist:
OD-12 (email provider and sender domain),
OD-14 (retention periods, privacy policy, any KYC requirement) and OD-17 (staffing for maker-checker).

**Main risks**

- A missing organization scope on one query is a tenant data leak. Exit criterion 1 is the control.
- Scope growth towards team organizations, invitations and member roles, all of which are Later.
- Lock-out of the only staff owner (lost TOTP device): `bdrouter staff reset-totp` removes the factor and sets a new password.
  A customer who has lost both the device and the recovery codes has no way back yet (P3-08).
- Email deliverability cannot be tested until a provider exists.

### 5.3 Phase 4: Catalog and pricing

**Status on 2026-12-25: built, waiting for the owner's review, not closed.** The results are in the
[Phase 4 report](./PHASE4_REPORT.md). Everything below exists, with these exceptions and limits:

- Everything about the gateway was tested against the mock upstream on the pinned image. No provider account exists, CT-17 has
  not run, and no real model, price or rate is configured.
- The spend-rate alarm only alerts. It stops nothing.
- That two people are needed for a price, a rate or a higher limit of what one person may do alone is a rule of Core. The
  database refuses a version without an approved request; it does not know whether the change needed a second person.
- No alert comes before an exchange rate is too old. The staff console shows the age of the rate, and a request that finds the
  rate too old is refused and reported.
- Some forms of a chat request stay closed, because the gateway changes them without a report (CT-29): a forced tool choice,
  and the reasoning efforts `none`, `minimal`, `xhigh` and `max`.
- **An existing environment needs two new lines in `.env`** (`BDROUTER_WORKER_PASSWORD`, `WORKER_DATABASE_URL`); see
  [README.md](../README.md). After migration `0018` every active route stops until it has passed a probe. In
  development `make seed` starts the seeded route again; it writes the passed result itself, without a call.

Every number in this phase is a working default, awaiting the owner.

**Scope.** Staff manage what is sold and at what price. ADR-29 (gateway configuration is config-as-code)
applies: Core's catalog and Bifrost's `config.json` are two separate things, Core never changes Bifrost, and a
change to the gateway configuration needs a Bifrost restart.

**Deliverables**

- First, a database role of its own for the worker (`bdrouter_worker`), so that a process which customers can reach can no
  longer hide a changed balance from reconciliation, and has no right that only the background jobs need. `edge` still opens
  one kind of finding when it settles a request. A finding carries the role that opened it, so it never takes the place of one
  of the worker (`TestTheEdgeCannotHideABalance`).
- Admin API and screens for providers, provider models, models and routes, including the route probe. A
  probe requested through the admin API is queued and executed by `core-worker`; `core-admin` holds no
  gateway credential and has no route to the gateway network.
- Immutable price versions for provider cost and for the customer list price, and versioned exchange rates,
  with the database constraint that forbids overlapping validity ranges.
- Guard rails: a price or rate change beyond the configured percentage (a system setting) can never be
  approved under the single-operator exception and needs a second, different staff user; a maximum age for
  the exchange rate; requests fail closed with HTTP 503 `pricing_unavailable` when no valid price or rate
  exists. The guard-rail percentage and the single-operator daily cap are themselves system settings:
  every change of either is audited, shown in the daily review list and raises an alert. To raise either of them
  takes two people (approval kind `setting_change`); one person can lower them. This is a working default, tied to
  OD-17 ([SECURITY.md](./SECURITY.md) section 20.2, item 19).
- The activation rule: a model can be active only if its single route is active and probed, its usage
  reporting is verified and its output cap is verified.
- The drift check: a worker job that verifies that every active route is still routable through the gateway.
- Probes and drift checks carry `x-bf-lh-purpose` (`probe`, `drift-check`) and create no request row and no
  usage record.
- Drain mode: new inference requests get HTTP 503 with `retry-after`, in-flight requests finish, the operator
  restarts Bifrost, the probes pass, drain ends.
- The public catalog endpoints of the management API, `GET /v1/models` on the inference API, and the full
  chat parameter allow-list with its capability checks.
- The per-provider spend-rate alarm, computed from total provider cost in Core's usage records
  (`provider_cost_usd + coalesce(absorbed_cost_usd, 0)`) plus the cost of platform-initiated gateway calls
  (probe, canary, drift check) taken from their marked evidence rows
  ([BILLING_DESIGN.md](./BILLING_DESIGN.md), section 15.4). It is the main guard against a runaway cost at a
  provider. For this, `core-worker` reads the evidence rows marked `x-bf-lh-purpose` by time window through
  the gateway port's evidence listing, which is therefore implemented in this phase (CT-25); R3 and R3b reuse
  it in Phase 6.
- The gateway-health view of the admin API (the canary per profile, the drift check result and the gateway's
  dropped-log counter) and the system-settings endpoints.

Until CT-17 has run against a real provider, only models routed to the mock upstream can satisfy the
activation rule. Phase 4 was therefore built and tested without a provider account. That a person marks the usage
reporting or the output cap of a real model as verified only after CT-17 is a rule of the procedure; Core cannot see
whether the test ran.

**What the Phase 1 results changed in this plan.** The results are in [section 7.5](#75-phase-1-results); each point
that changes the design is a proposal in [section 12.3](#123-proposals-from-phase-1-that-await-the-owner). The drift check,
drain mode and the refusal of sampling parameters are built. The proxy and the full datasheets are not; they come before the
first real provider.

- *Drift check (CT-21).* A routable route is not enough. The check also compares what a restart does not repair:
  the datasheet URLs in the gateway's effective configuration, and skills and prompt folders, which BDRouter does
  not use.
- *Change of the profile key (CT-21).* It is no longer a rotation with an overlap. Either Core and Bifrost switch
  together under drain mode, or the configuration refers to a second variable while the first stays set. The
  procedure is in section 10.5 of [SECURITY.md](./SECURITY.md).
- *Drain mode (CT-13).* On a stop signal Bifrost finishes the requests in flight and writes their log rows; the
  drain therefore needs a stop timeout that is longer than the longest request.
- *Path-filtering proxy (CT-14).* It must exist before a built-in provider `openai` is declared. Its list of allowed
  paths also closes the provider-native routes that an empty passthrough block leaves open.
- *Catalog (CT-20).* A model whose sampling parameters the gateway removes silently needs a mark, so that Core can
  refuse them. No output cap below 16 can be promised.
- *Provider keys (CT-12).* Every further key of a provider allows one more upstream call per request, beyond
  `max_retries`. The number of keys therefore belongs in the timeout formula.
- *Datasheets.* The pinned copies are a sample of five models. The full files must be pinned and reviewed before a
  real model is configured.

**What the Phase 2 results changed in this plan.** The table `system_settings` had six keys, which only a migration could
change. It now has ten, and the Admin API changes them: added are drain mode, the maximum age of the exchange rate
(`fx_max_age`), the guard-rail percentage and the level of the spend alarm. The maximum request duration has a lower end of
270 s in the endpoint, and lint rule 8 calculates with the same 270 s, because the lint cannot see the database. Core checks
whether a model may stream, and a route is active only while its usage reporting is verified.

**What the Phase 3 results changed in this plan.** The results are in the [Phase 3 report](./PHASE3_REPORT.md). All points
are built.

- *Approvals.* The kinds `price_change`, `fx_change` and `setting_change` came with their effect, and the single operator is
  refused beyond the guard-rail percentage. A price or rate request has no amount in the sense of the daily cap, so the guard
  rail is its only limit.
- *A second person.* An account that was made, enabled or given a role in the Admin API takes no part in a two-person
  decision for 7 days (working default). Exit criterion 3 needs accounts from the command line, or older ones.
- *Settings.* The endpoints also cover `email_verification_required`, `single_operator_daily_cap_micros` and
  `approval_lifetime_hours`. The daily cap is seeded with 0.
- *Audit log.* All writers wait for the one end of the chain. A staff user's request for a probe writes an audit row, the calls
  of probes and drift checks do not.
- *Cached keys.* A suspension or a changed limit reaches edge after up to 30 seconds. Drain mode does not travel with the cached
  key: the reservation in PostgreSQL reads it and refuses, and edge asks at most a second late.
- *Database roles.* The role for the worker came first. Migrations `0018` and `0019` state the rights of every role on what
  they create, and `TestPrivileges` has the list. The script that creates the roles resets their settings and limits their
  connections. `withdraw_output_cap()`, which replaced `disable_model_route()`, writes an audit row
  ([SECURITY.md](./SECURITY.md) sections 9.1 and 20.2, item 32).

**Exit criteria**

1. A route cannot be set active without a successful probe, and a model cannot be set active without the
   three conditions of the activation rule.
2. The database rejects overlapping price or rate versions.
3. A change beyond the guard-rail percentage cannot take effect without a second, different staff user, also
   while exactly one active staff user exists (the guard rail of
   [BILLING_DESIGN.md](./BILLING_DESIGN.md), section 3.6); every price and exchange-rate version references
   its approved request.
4. With a missing or stale price or rate, inference answers 503 `pricing_unavailable` and reserves nothing.
5. A request is priced with the versions pinned at its reservation, even when a new version becomes effective
   while it is in flight.
6. Drain rehearsal: a gateway configuration change is applied by a restart under drain mode, and no in-flight
   request fails because of the restart.
7. The drift check detects a route whose model was removed from the gateway configuration.
8. The public catalog lists only active, public models, and `GET /v1/models` lists only what the calling key
   may use.
9. The spend-rate alarm fires when seeded provider cost, charged or absorbed, for one provider exceeds the
   configured level, and the cost of seeded probe, canary and drift-check evidence rows (marked
   `x-bf-lh-purpose`) is included in the rate.
10. A probe requested through the admin API is executed by `core-worker`, and `core-admin` cannot open a
    connection to Bifrost.

**State on 2026-12-25.** The evidence for each row is in the [Phase 4 report](./PHASE4_REPORT.md). Package names are those below
`apps/core/internal`; the end-to-end tests are in `tests/e2e/catalog_test.go`, those of the adapter on the pinned image in
`tests/adapter`.

| Criterion | State |
|---|---|
| 1. Activation | Met, in the database and in the API: `TestARouteStartsOnlyWhenItIsFit`, `TestAModelStartsOnlyWithAnActiveRoute`, `TestWithdrawalAndActivationAtTheSameTime` (`apps/core/migrations`), `TestTheLifeOfAModel` (`backoffice`), `TestStaffPutAModelIntoTheCatalog` (`admin`) |
| 2. Overlapping versions | Met: the `no_overlap` constraints in `apps/core/migrations/schema_integration_test.go`, `TestTwoApprovalsAtOnce`, `TestVersionsFollowEachOther` (`pricebook`) |
| 3. Guard rail, approved request | Met: `TestTheGuardRailOfOnePerson`, `TestSmallStepsDoNotAddUp`, `TestWhatAlwaysNeedsASecondPerson`, `TestBelowCost` (`pricebook`), `TestARaiseNeedsTwoPeople` (`control`), `TestRaisingTheGuardRailTakesTwoPeople` (`admin`). The rule of the two people is one of Core, not of the database |
| 4. Missing or old price or rate | Met: `TestWithoutAPriceNothingIsHeld`, `TestARateGetsTooOldWhileARequestRuns` (`inference`), `TestNoPriceWithoutEveryVersion` (`pricing`) |
| 5. Pinned versions | Met: `TestPricesChangeDuringAStream` on the whole stack |
| 6. Drain rehearsal | Met on the mock upstream: `TestDrainRehearsal` on the whole stack, `TestRequestsAroundTheSwitch`, `TestAReservationThatIsNotCommittedYet` (`control`), `TestDrainMode` (`inference`) |
| 7. Drift check | Met: `TestDrainRehearsal/the_drift_check`, `TestAdapter/RouteRefusals`, `TestARouteThatTheGatewayLost` (`gatewaywatch`) |
| 8. Catalog and model list | Met: `TestTheListIsWhatChatServes` (`inference`), `TestListed` (`catalog`), `TestPublicCatalog` (`management`). A deprecated model is in no list and is still served when a request names it |
| 9. Spend-rate alarm | Met: `TestTheSpendAlarm`, `TestChargedAndAbsorbedCostTogetherAreAboveTheLevel`, `TestCostThatWaitsForSettlement`, `TestReleasedRequestsStayInTheAlarm` (`gatewaywatch`), `TestAdapter/PlatformCalls` for the marked records |
| 10. Probe by the worker | Met: `TestProbeInTheSplitProcesses`; `scripts/check-dev-stack.sh` shows that `core-admin` does not reach Bifrost |

What still closes the phase: the owner's review, with answers to the questions of the [Phase 4 report](./PHASE4_REPORT.md), OD-01
and OD-09 among them, the nine proposed dispositions of CT-29 ([section 7.3](#73-tests-without-a-predefined-disposition)), and
a green pipeline for the final state.

**Owner inputs.** OD-01 (wallet currency, and who sets the exchange rate and its spread) and OD-09 (what
"marketplace" means beyond a public catalog) before the phase can exit. OD-07 (launch providers and models) is
useful here and becomes necessary for CT-17.

**Main risks**

- Two sources of routing truth exist: Core's catalog and the gateway configuration. The probe and the drift
  check detect a mismatch; they do not remove the duplication.
- Every gateway configuration change needs a restart of a single-replica gateway. This is an accepted
  operational limit of v1.
- A provider may bill on a dimension outside the five price dimensions of v1 (input, output, cached
  read, cached write, per request). Such a model cannot be listed.
- A wrong price or rate is a direct financial loss, and the margin reconciliation R6 arrives only in Phase 6.

### 5.4 Phase 5: Top-ups, console, analytics

**Scope.** The first increment that a customer can use alone: add money, create a key, call a
model, see usage. The payment path is the manual top-up claim, which needs no payment gateway.

**Deliverables**

- Manual top-up: the customer submits a claim with the method (`bank_transfer` or `mfs_manual`), the amount
  and the bank or mobile-wallet transaction reference; claims are rate-limited per organization. Staff with
  the finance capability check the claim against the statement and approve or reject it with a reason.
  Approval posts the top-up to the ledger. One transaction reference can credit a wallet only once. The
  review is one staff decision without an approval request, recorded on the intent (`reviewed_by_staff_id`,
  `reviewed_at`, `verified_amount_micros`, `verified_at`, `rejected_reason`) and in the audit log and shown
  in the daily review list. A claim whose verified amount differs is rejected. Staff-entered top-ups use
  approval kind `manual_topup`.
- The internal check of invariant I6, run together with R1 from the day manual top-ups are enabled: every
  verified, succeeded intent has exactly one `topup` ledger transaction and the reverse, and every decided
  customer claim records the staff user who decided it (`reviewed_by_staff_id`). The external half
  (settlement reports) stays with R5 in Phase 7.
- The customer console in `apps/web`: sign-up and login, keys, wallet and transactions, top-up claims, usage,
  request history, and the model catalog.
- Usage rollups by hour and by day, recomputed by the worker from outbox events, and the approximate counts of
  rejected requests.
- Low-balance notices.
- The embeddings endpoint `POST /v1/embeddings`.
- Admin screens for the payments list and for reviewing manual top-up claims.
- The staff-run account-deletion procedure of [SECURITY.md](./SECURITY.md), section 12.6 (revoke sessions and
  keys, pseudonymise the user, close the organization once its wallet is settled, keep the financial
  records). v1 has no self-service endpoint for account deletion or email change.

**What the Phase 2 results change in this plan.** The outbox and its consumer exist; the rollups and the low-balance notices
use them. Two additions are proposed for this phase, because no phase had them:

- a staff function, with an approval, that charges or frees a hold in manual review. Until it exists, every such hold ends
  uncharged. It is needed before the private beta;
- the worker job that creates the monthly partitions, and an alert when rows land in the default partition. The existing
  partitions end with December 2027.

**What the Phase 3 results change in this plan.** The results are in the [Phase 3 report](./PHASE3_REPORT.md).

- *Customer console.* The Management API for sign-up, login, sessions, the second factor and keys exists. The console needs the
  pages to which the emails link (confirm the address, set a new password); the first one asks for the password as well. It also
  has to reach the API under its own origin, as the staff console does, because the API accepts writes from that origin only.
- *Staff console.* Login, staff, organizations, users, wallets, requests, approvals and the audit log exist. Only the screens
  for payments, claims and holds in review are added.
- *Approvals with an amount.* `manual_topup` and the function for a hold in review are the first ones that post money. Core has to
  compare the posting with the amount and the organization of its approval; the database refuses only a second use for a
  posting of the same type. While the daily cap is 0, a single operator can approve neither. No database role of a running
  process may post anything but a `usage_capture` since migration `0017`, so the first other posting comes with a grant.
- *Low-balance notices.* The setting exists. The threshold of the wallet cannot be changed yet (API-Q8 in
  [API_SPECIFICATION.md](./API_SPECIFICATION.md)).
- *Before the private beta:* a support procedure for customers who lost their second factor (P3-08), a period after which
  accounts that were never confirmed are deleted (P3-07), and encryption and a login for the mail adapter (OD-12).
- *Proposed, because no phase has them:* a way to go on after a break of the audit chain or after a restore, because today the
  finding returns each round and nothing is exported; and a list of the API keys that still have the old pepper at the end of a
  rotation (section 20.2 of [SECURITY.md](./SECURITY.md), items 28 and 31). Both are needed before real customers exist.

**What the Phase 4 results change in this plan.** The results are in the [Phase 4 report](./PHASE4_REPORT.md).

- *Catalog pages.* The public endpoints `/api/v1/catalog/models` and `/api/v1/catalog/providers` exist. They have no limit per
  client address yet. Two questions about them are open: how a customer gets to a private model (API-Q12), and whether the
  exchange rate is public (API-Q13), both in [API_SPECIFICATION.md](./API_SPECIFICATION.md).
- *Embeddings.* The port has no operation for them yet. The catalog knows the modality; what a model of this kind needs before it
  can be active is part of this phase.
- *Approvals with an amount.* The first staff posting still has to compare itself with its approval, as above. That two people
  are needed is a rule of Core; the database cannot tell.
- *Database roles.* `bdrouter_app` can still write a balance without a ledger entry. Reconciliation, which now runs with a role
  of its own, reports it. To close it, the balance would have to change only through a function of the database.
- *Before the first real model,* and so before the private beta:
  - CT-17 for the model, with its tools: whether a tool-call id or name of the provider fits the 64 characters that Core
    accepts;
  - P1-02, before a real model gets tools, because the gateway stores the names of called functions;
  - the path-filtering proxy (P1-03), the full datasheets, and pixel limits before a model gets `vision`;
  - a measurement of the constants in the input estimate for tools, schemas and images;
  - a review of `sampling`, `forced_tool_choice` and the list of reasoning efforts by hand. The gateway decides by the name of
    the model (CT-20, CT-29), and nothing compares the catalog with that.
- *Alerts.* The conditions of Phase 4 are log lines and counters. Nothing delivers them to a person.

**Exit criteria**

1. Invariant I6 holds: every verified, succeeded payment intent has exactly one top-up ledger transaction, and
   every top-up transaction refers to exactly one such intent; and the check runs with R1 and detects a
   deliberately injected violation.
2. A transaction reference can be credited only once. A rejected claim leaves no ledger entry and does not
   block its reference: a corrected claim with the same reference can be filed and credited. A claim cannot
   be approved with a verified amount that differs from the claimed amount. A top-up entered by staff without
   a customer claim needs an approved request of kind `manual_topup`. Every review appears in the daily
   review list.
3. Recomputing a rollup bucket twice gives the same result, and a full rebuild from the request and usage
   records equals the stored rollups.
4. The embeddings endpoint passes end to end, with a hold computed from the estimated input only.
5. The console passes its browser flows: sign up, verify, create a key, claim a top-up, see the approved
   credit, make a request, see the usage and the ledger transaction.
6. The transactions shown to the customer equal the ledger entries of their wallet.
7. A staff user can answer what happened to a request and what was charged from the staff console with the
   `request_id` alone.

**Private beta readiness.** A private beta is possible at the end of this phase. It is a milestone with its own
conditions, which are not part of the phase exit:

- CT-17 is green for every launch model (needs OD-07 and OD-13).
- A host with a TLS-protected origin exists (OD-11), and real email delivery works (OD-12).
- The owner has decided OD-01, OD-03, OD-05, OD-06, OD-14 and OD-17, and the minimum top-up amount under
  OD-04.
- The owner has supplied the receiving bank or mobile-financial-service account and the payment instructions
  shown to customers. None exists today ([PRD.md](./PRD.md), open question Q2).
- The acceptable-use policy and the abuse-response procedure of [SECURITY.md](./SECURITY.md) are in place.
- The alerts of [ARCHITECTURE.md](./ARCHITECTURE.md), section 13.7, are delivered to a person
  ([section 9.3](#93-observability-and-alerting-per-phase)).
- The staff-run account-deletion procedure has been rehearsed on test data.
- The owner gives an explicit go.

Reconciliation against gateway evidence (R3, R3b), the margin check (R6) and refund tooling arrive in Phase 6.
A beta opened before Phase 6 runs without them. This roadmap recommends either a small beta with low wallet
balances, or finishing Phase 6 first. The owner decides.

**Owner inputs.** None blocks the build: the tax line of a top-up is zero unless OD-05 decides otherwise, and
the minimum amount is a setting. The private beta needs the decisions listed above.

**Main risks**

- Manual top-up fraud with an invented or reused transaction reference. Controls: the uniqueness constraint,
  staff verification against the statement, the daily review list.
- Staff workload: every top-up is checked by a person.
- Legal, tax and provider-terms questions (OD-05, OD-13, OD-14) are answered outside engineering and can
  delay the beta without delaying the build.
- Real text in Bangla and in mixed scripts may exceed the input estimate; the overage metric shows it.
- Invoice and receipt generation is not in the scope of any phase, because its format depends on OD-05. It is
  added to this phase or to Phase 6 once OD-05 is answered.

### 5.5 Phase 6: Reconciliation and admin console

**Scope.** Detecting differences between what Core billed and what happened, correcting them only through new
ledger transactions, and giving staff a complete console.

**Deliverables**

- R3: Core's usage records compared with gateway evidence, pulled in bulk by time window. Missing evidence is
  recorded as unverified, not as an error, and a window in which the dropped-log counter rose is marked
  `evidence_incomplete`.
- R3b: gateway log rows that match no Core request and carry no `x-bf-lh-purpose` marker, which indicate
  traffic that bypassed Core or a lost request. Rows marked `probe`, `canary` or `drift-check` are excluded
  and their cost is summed per provider as platform expense.
- R6: requests or days in which the customer charge at the mid exchange rate is below the total provider cost
  (charged plus absorbed).
- The reconciliation-items workflow: open, resolved or ignored, with a resolving ledger transaction where
  money is corrected. The items exist since Phase 2, but nothing can close one. A ledger row cannot be changed, so the
  workflow has to define how a finding about one stays closed; today the next full run would open it again.
- Refunds, under the refund rule of [BILLING_DESIGN.md](./BILLING_DESIGN.md): always against one payment
  intent, never above the refundable balance, admitted by the same kind of conditional update as a
  reservation.
- Before refunds are built, the open design point Q16 of [BILLING_DESIGN.md](./BILLING_DESIGN.md)
  (section 18.2) is closed: how a manual `refund_payout` recorded before a gateway exists, a system-caused
  `reversal` after a failed payout, and a `chargeback` recorded by the system from a gateway dispute are
  authorised and how they relate to invariant I9.
- Goodwill credits and credit-direction adjustments, which are non-refundable unless the approval payload
  explicitly marks them refundable, and are consumed first.
- Wallet adjustments, write-offs and reversals, all under approval kind `wallet_adjustment` with the ledger
  type named in the payload. [PRD.md](./PRD.md) (FR-WAL-10 and its section 5.3) places wallet adjustments in
  this phase; write-offs, whose posting is defined in [BILLING_DESIGN.md](./BILLING_DESIGN.md), are placed
  here by this roadmap because they use the same approval path.
- The full admin console: every area of the admin API has a screen.

**What the Phase 4 results change in this plan.** The results are in the [Phase 4 report](./PHASE4_REPORT.md).

- *R3 and R3b.* The evidence listing by time window exists for calls with a purpose (`ListEvidence`, CT-25). R3 needs it for the
  calls of customers too, which the adapter refuses today on purpose.
- *R6.* One person cannot approve a list price or a rate at which a route loses more than before. A higher price of the provider can
  be recorded by one person, because it is a fact. Staff are alerted at each approval that leaves a route below cost. A loss
  that comes from an estimate or from absorbed cost shows only here.
- *Cost that nobody knows.* The spend alarm counts the worst case of a request without evidence, but only for the hour in which
  it ran. R3 is what closes such a request.
- *Findings.* A finding now carries the database role that opened it. The workflow that closes one has to handle two open
  findings with the same subject.
- *Staff console.* The filters by provider on the list of routes and by date of decision on the list of approvals are not built,
  and the menu has no groups although an `owner` sees 17 areas.

**Exit criteria**

1. R3 detects an injected token mismatch, treats missing evidence as unverified, and marks a window
   incomplete when the dropped-log counter rises.
2. R3b detects a test request sent to Bifrost without passing through Core, and does not flag a probe, a
   canary or a drift check; the platform expense of those calls is reported per provider.
3. R6 flags a seeded request whose charge is below its total provider cost, including one whose cost is
   entirely absorbed.
4. A refund cannot exceed the remaining amount of its payment intent or the refundable balance, and it cannot
   race a request in flight (invariant I8).
5. Every `adjustment`, `goodwill_credit`, `refund`, `writeoff`, `reversal` and `chargeback` posting and every
   staff-entered `topup` refers to an approved approval request (invariant I9), and R1 checks it;
   customer-claim top-ups are checked under I6.
6. No correction updates or deletes a ledger row.
7. Every admin API area is reachable from a screen, and the permission matrix is enforced in the API,
   independently of what the screens show.

**Owner inputs.** OD-06 (refund policy, promotional credit, credit expiry) before refunds and credits are
built. OD-05 for the tax treatment of a refund.

**Main risks**

- Gateway logs are evidence, not a ledger: writes are asynchronous, batched and droppable, and rows expire by
  retention (BF-45, Verified (tag) for the routes and Verified (main) for the write behaviour). R3 will
  always have gaps.
- A flood of low-value reconciliation items can hide an important one. Severity thresholds need tuning on
  staging data.
- A refund of a manual top-up is paid out outside the system; the payout step is a staff confirmation.

### 5.6 Phase 7: Payment gateway

**Scope.** Online payments in BDT through the payment gateway that the owner selects. **This phase is blocked
on OD-04 and its prerequisites: a gateway chosen, merchant onboarding completed, a public HTTPS origin, and
sandbox credentials.** None of these exists today.

Nothing about any payment gateway in Bangladesh has been verified or assumed. The names recorded as candidates
for evaluation are SSLCommerz, bKash, Nagad, aamarPay, ShurjoPay and PortWallet. Their capabilities, fees,
onboarding requirements and interfaces are unknown to this plan.

**Deliverables**

- One adapter behind the port `payments.Provider` (create checkout, handle return, parse webhook, query,
  refund, capabilities).
- The inbound webhook endpoint, with every event stored and de-duplicated before it is processed.
- Status derived only from server-side verification of amount, currency and merchant reference. A browser
  return can trigger a server-side confirmation; it never credits a wallet by itself.
- A polling job that closes payment intents whose webhook never arrives.
- The payout posting and reconciliation R5 (payments against the gateway's settlement reports).
- Chargeback handling: the chargeback posting (the wallet may go negative; the wallet is frozen, so new
  requests are refused with 403 `wallet_inactive`) and the write-off of an unrecovered amount;
  staff-initiated chargeback and write-off postings use approval kind `wallet_adjustment`. The approval path
  of the gateway-driven `payout` and `refund_payout` postings is decided in this phase, with R5.

**Exit criteria**

1. In the gateway's sandbox: success, failure, cancellation and expiry each end in the right state.
2. A success that arrives after local expiry still credits, or goes to `needs_review` if anything mismatches.
3. An amount or currency mismatch goes to `needs_review` and credits nothing.
4. A duplicated webhook credits once. A webhook with an invalid signature credits nothing. A browser return
   without a server-side confirmation credits nothing.
5. An intent whose webhook never arrives is closed by the polling job.
6. R5 matches a sample settlement report, and invariant I6 holds.
7. The gateway credentials exist only in the secret store of the processes that need them.
8. A sandbox or simulated chargeback debits the wallet, freezes it so that the organization's new requests are
   refused with 403 `wallet_inactive`, and leaves a balanced ledger; a refund followed by a chargeback cannot
   exceed the payment's credited amount.

**Owner inputs.** OD-04. Also OD-05 (tax on a payment) and OD-11 (the public HTTPS origin).

**Main risks**

- The selected gateway may lack a capability the design expects (a server-side query, webhooks, a refund
  interface, a sandbox). The port's capabilities operation exists for this, but a missing server-side
  verification would need a new decision.
- Merchant onboarding is outside the team's control.
- Chargebacks can drive a wallet negative; the wallet is then frozen, and the organization's new requests are
  refused with 403 `wallet_inactive`.

### 5.7 Phase 8: BYOK

**Scope.** Customers use their own provider keys. **This phase is built only if the owner decides to offer
BYOK (OD-08).** ADR-23 defines the mechanism: Core injects the customer's key as a direct key through a
separate Bifrost instance.

**Deliverables**

- A second gateway instance, `bifrost-byok`, with its own database, no platform keys and
  `allow_direct_keys: true`. The managed instance keeps direct keys disabled.
- The credential vault: customer provider keys envelope-encrypted in Core's database, bound to the
  organization, the provider and the credential, and decrypted per request.
- Per-organization provider settings (`key_mode` is `managed` or `byok`; there is no mixed mode)
  and the BYOK endpoints of the management API. BYOK credential creation is a secret-bearing endpoint: its
  response is never stored for idempotent replay.
- Fee rules and the BYOK fee posting.
- Contract test CT-16.

The Bifrost facts this phase relies on: direct keys work only for providers that use a single-string API key,
apply to the first provider only, and a direct key alone satisfies inference authentication with no
virtual-key restrictions (BF-56, Verified (tag)); a header value that starts with `sk-bf-` is never treated as
a direct key, and a request served by a direct key reports the key id `header-provided` (BF-68, Verified
(tag)).

**Exit criteria**

1. CT-16 is green on the pinned image.
2. The adapter verifies on every BYOK response that the served key is the direct key. A test in which it is
   not ends as a gateway fault with an alert and no charge.
3. A credential that starts with `sk-bf-` is rejected at registration and at dispatch.
4. The key value appears in no log, error, audit row or evidence row.
5. A ciphertext copied to another organization cannot be decrypted. A rotation of the key-encryption key is
   rehearsed.
6. An invalid customer credential gives HTTP 400 `byok_credential_error` and no fee.
7. The managed instance still refuses direct keys (CT-11 is re-run).

**Owner inputs.** OD-08 (whether to offer BYOK, and the fee model).

**Main risks**

- Disclosure of a customer's provider key is the worst outcome of this phase.
- Because a direct key alone authenticates, the BYOK instance must be reachable by Core only.
- A second gateway instance doubles the gateway operations and has the same single-replica limits.

### 5.8 Phase 9: Hardening and launch readiness

**Scope.** Evidence that the system can be operated: load behaviour, security, recovery, procedures and a
deployment plan. The phase plans a production deployment. It does not perform one without the owner's
decision, and it assumes no hosting target. The review gate at the end of this phase is the v1 launch gate.

**Deliverables**

- The load test, including CT-15: the latency the gateway adds and its log-drop behaviour with PostgreSQL
  logging at the target request rate, and the contention on a busy wallet.
- R4: Core's total provider cost (charged plus absorbed) compared with provider invoices or usage exports, by
  manual import at first.
- A security review of the whole system against the risk registers of [SECURITY.md](./SECURITY.md) and
  [BILLING_DESIGN.md](./BILLING_DESIGN.md). Who performs it is the owner's choice.
- A backup and restore drill of both databases, including the separately stored `BIFROST_ENCRYPTION_KEY`.
- Runbooks: gateway restart under drain, secret rotations, a Bifrost upgrade, incident and abuse response,
  handling of reconciliation items, loss of Valkey, restore.
- A production deployment plan for the target chosen under OD-11.

**Exit criteria**

1. CT-15 has run at the target agreed under OD-15, and sizing is derived from its results.
2. Wallet contention is within the bound agreed for the target, or a decision on the scale path is recorded.
3. A restored system passes R1 and R2.
4. Every finding of the security review is closed or accepted in writing by the owner.
5. Each runbook has been rehearsed at least once on staging.
6. Every owner decision is closed or explicitly accepted as open.
7. The owner has reviewed the deployment plan.

**Owner inputs.** OD-15 (target scale), OD-11 (hosting target), OD-14 (retention and privacy policy). Before
any public launch: OD-10 if it is still open (recommended before or during Phase 1; licence, and whether the
repository stays public) and OD-16 (use of the Bifrost name in marketing).

**Main risks**

- A load result can force a design change late. The scale path for a hot wallet (leased sub-balances or
  micro-batched captures) is documented and not built in v1.
- The gateway is a single replica and remains a single point of failure for inference (ADR-20). Clustering is
  Enterprise-only (BF-10, Verified (main; identifier present at tag)).
- By this point the pinned Bifrost version may be several releases behind, and only the latest minor version
  receives fixes (BF-05, Verified (main)). An upgrade before launch means a full re-run of the contract suite.
- Legal and regulatory review is outside engineering.

---

## 6. Later backlog

The backlog is not ordered and has no phase. An item enters a phase only by a decision at a review gate.

| Item | Note |
|---|---|
| Responses API (`/v1/responses`) and text completions (`/v1/completions`) | New inference endpoints; each needs its own usage and cap contract tests |
| Anthropic-compatible endpoint (`/v1/messages`) | Depends on converter behaviour that is Unverified today |
| Images and audio | Need price dimensions beyond the five of v1 |
| Fallback chains authored by Core | Priced by the route that actually served; brings the separate table of upstream attempts |
| Semantic caching | Bifrost's semantic cache needs a vector store; plain Valkey without a search module does not work (BF-59, Verified (main; identifier present at tag)) |
| Team organizations | Invitations and member roles; the membership table already exists so that no data migration is needed |
| Per-key spend limits | Updated inside the reserve and settle transactions |
| Idempotency for inference requests | v1 does not de-duplicate client retries of inference calls |
| Tiered prices and organization discounts | New pricing tables |
| Data-plane high availability | Options under ADR-20: independent Bifrost instances, Bifrost Enterprise (clustering is Enterprise-only: BF-10, Verified (main; identifier present at tag)), or a different data plane behind the port. Each needs its own contract run |
| Third-party provider listings in the marketplace | Depends on OD-09 |
| Self-service email change and account deletion | v1 handles account deletion by a staff-run procedure (from Phase 5); the self-service endpoints of the management API come later |

Not offered at all in v1, and not on the backlog: files, batches, stored responses, realtime, async
jobs and passthrough. ADR-06 (virtual keys are routing profiles, not customer identities) explains why.
Bifrost scopes stateful objects such as files and batches to the virtual key that created them (BF-34,
Verified (main)), and BDRouter uses one shared profile key for all customers, so the gateway provides no
isolation between tenants for them.

---

## 7. Contract-test gating

The 30 contract tests are defined in [ARCHITECTURE.md](./ARCHITECTURE.md). This section states when each must
pass and what changes when one does not.

### 7.1 Which tests gate which point

| Gate | Tests | Conditions |
|---|---|---|
| Phase 1 exit | CT-01 to CT-14 and CT-18 to CT-28 (25 tests) | Pinned Bifrost image and the mock upstream. Nothing external. |
| Before Core forwards a form of a chat request (added in Phase 4) | CT-29 and CT-30, beside CT-20 | Pinned Bifrost image and the mock upstream. `apps/core/internal/catalog/shapes.go` names the test behind each form that is open. |
| Before any model is set active, and therefore before a private beta | CT-17, once per launch model | A real provider. Needs provider accounts supplied by the owner (OD-07, OD-13). |
| Phase 8 exit | CT-16 | The separate BYOK gateway instance. |
| Phase 9 exit | CT-15 | A target request rate agreed under OD-15. |
| Every Bifrost upgrade, every update of a pinned datasheet, every change under `deploy/bifrost` | The whole Phase 1 gate, CT-29 and CT-30 again; CT-16 once BYOK exists; CT-17 again for the listed models when the upgrade is to be rolled out | ADR-26: upgrades are deliberate and gated by the contract tests. |

CT-17 deserves a note. It is a real-provider smoke test for one launch model: usage is reported on streaming
and non-streaming calls, cached and reasoning tokens follow the expected conventions, a small output cap is
honoured (the finish reason is `length` and the completion tokens do not exceed the cap), and usage is
reported on tool-call streams. Its result sets the two catalog flags that the activation rule of Phase 4
requires. It is also the only test that covers Bifrost's converters for providers that do not speak the OpenAI
wire format; their behaviour is Unverified until then.

The Phase 1 results are consumed by later work as follows. A piece of work does not start on a behaviour
whose test has not produced a result.

| Later work | Phase | Depends on the results of |
|---|---|---|
| Bifrost adapter, non-streaming | 1 (work package 1.9) | CT-02, CT-03, CT-04, CT-06, CT-20, CT-23, CT-24 |
| Streaming relay | 2 | CT-05, CT-06, CT-20, CT-23 |
| Disconnect handling | 2 | CT-08, CT-19, CT-22 |
| Timeout hierarchy | 2 | CT-09, CT-26 |
| Deferred settlement and sweeper | 2 | CT-07, CT-10, CT-13, CT-25 |
| Header and body allow-list | 1, completed in 4 | CT-11, CT-23 |
| Readiness, canary and overload mapping | 1 to 2 | CT-02, CT-03, CT-27 |
| Route probe, drift check, drain mode | 4 | CT-03, CT-13, CT-21 |
| Tools, response formats, images, reasoning effort | 4 | CT-20, CT-29, CT-30 |
| Spend-rate alarm, cost of platform-initiated calls (evidence listing by time window) | 4 | CT-22, CT-25 |
| Embeddings endpoint | 5 | CT-18 |
| Reconciliation R3 and R3b | 6 | CT-07, CT-22, CT-25 |
| Gateway hardening profile | 1, re-checked at every deployment | CT-01, CT-02, CT-12, CT-14, CT-21, CT-28 |

### 7.2 Dispositions

A disposition is the consequence, defined in advance, of a failed contract test. Defining it in advance means
that a failure in Phase 1 changes the plan immediately and without a new design round. The first two columns
repeat Appendix B.3 of [ARCHITECTURE.md](./ARCHITECTURE.md); the last two are this roadmap's reading of what
they touch.

| If this fails | Consequence | Decision affected | Work affected |
|---|---|---|---|
| CT-01: a datasheet is needed at boot and cannot be pinned | A datasheet mirror becomes mandatory infrastructure | Deployment profile | 1.5; every deployment from the Phase 2 milestone on |
| CT-03 or CT-21: the static virtual key or the authority of `config.json` is not as read | ADR-06 and ADR-29 are re-evaluated; the alternative is to provision virtual keys through Bifrost's management API at deployment time | ADR-06, ADR-29 | 1.5; Phase 4 (probe, drift check) |
| CT-05: zero usage for a provider | That provider's models cannot be listed | Catalog activation rule | Phase 4; the choice under OD-07 |
| CT-07: evidence is late or unreliable | A longer grace period; deferred settlement relies on Core's estimates where ADR-15 allows an estimate (zero-usage success, customer cancel); after a Core crash or a Core backstop timeout the hold is released or expired and the cost absorbed; `cancel` stays disabled | ADR-15, ADR-16 | Phase 2; Phase 6 (R3) |
| CT-08, CT-19 or CT-22: no cancel evidence | `cancel` is never enabled; drain only | ADR-16; OD-02 loses its second option | Phase 2 |
| CT-09 or CT-26: Bifrost does not report billed usage when it ends a stream on a timeout, or its timers do not fire before Core's | For streams only Core's backstop path remains; the cost is absorbed; a shorter maximum request duration. A non-stream timeout records no usage by design: the hold is released and any provider cost is absorbed. | Timeout hierarchy; charging policy (OD-03) | Phase 2 |
| CT-10: duplicate request ids behave differently | Uniqueness is enforced in Core only | ADR-12 | Phase 2 |
| CT-11 or CT-23: a control header or field leaks through | The allow-list and the strip-list are extended before any launch | ADR-13 | 1.9; Phase 2; Phase 4 |
| CT-14: passthrough cannot be locked down | A path-filtering proxy in front of Bifrost becomes mandatory | Deployment profile | 1.4; every deployment |
| CT-20: the output cap is not forwarded | The affected provider is excluded; the guarantee of ADR-08 is restated | ADR-08 | 1.9; Phase 4 |
| CT-28: secrets are not encrypted at rest | The `bifrost` database is treated as a secret store; it is restricted and encrypted at the storage layer | Deployment profile; secrets inventory | Every deployment; Phase 9 (backups) |

### 7.3 Tests without a predefined disposition

Nine tests of the Phase 1 gate have no predefined consequence. The table states what rests on each, so that
the weight of a failure is clear.

| Test | What rests on it |
|---|---|
| CT-02 | The private data plane: if Bifrost did not enforce its own authentication, network isolation would be the only barrier around the provider keys (ADR-02, Core is in the inference path and Bifrost is never exposed) |
| CT-04 | The whole pricing path: Core prices every request from the usage tokens it receives inline (ADR-07) |
| CT-06 | Error mapping and fault domains; the rule that a platform fault is never charged depends on telling the domains apart |
| CT-12 | Same-provider retries (ADR-14) and the charging rule of one charge for the attempt that served |
| CT-13 | The restart procedure under drain mode (ADR-29) and the size of the evidence-loss window |
| CT-18 | The embeddings endpoint of Phase 5 |
| CT-24 | The guarantee that one customer request causes one provider to be attempted (ADR-14) |
| CT-25 | The worker's access to evidence: deferred settlement, the cost of platform-initiated calls in the spend-rate alarm, R3, R3b and the dropped-log counter |
| CT-27 | Core's readiness signal and its error mapping under overload |

The rule for these tests is stop and review. A failure is recorded in the Phase 1 report with a proposed
disposition, the owner approves or changes it, and the work that depends on the test (see the second table in
[section 7.1](#71-which-tests-gate-which-point)) does not start before that. A failure of CT-02 or CT-04
would question the choice of gateway itself. ADR-04 keeps that option open: all knowledge of Bifrost sits in
one adapter package, so replacing the gateway means writing another adapter.

*Phase 1 result:* CT-06, CT-12, CT-13 and CT-18 of these nine failed, each with a proposed disposition.

*Phase 4 result:* CT-29, which has no predefined consequence either, failed with nine deviations. Core keeps the forms
concerned closed. The proposed dispositions keep the four values of `reasoning_effort` closed and would open the forced
tool choice, except for models with an affected name (section B.4 of [ARCHITECTURE.md](./ARCHITECTURE.md)). CT-30 passed.

CT-22 is a mixed case. Its row in [section 7.2](#72-dispositions) covers only its cancel-evidence part. A
failure of its privacy part (content found in a log row) or of its log-metadata part (the `x-bf-lh-*` values
missing from the log row, on which the exclusion of platform-initiated calls from R3b and their inclusion in
the spend-rate alarm rest) follows the same stop-and-review rule.

### 7.4 Gateway upgrades

Bifrost releases frequently: eight releases between 2026-11-06 and 2026-12-18, and one patch release contained
breaking changes (BF-05, Docs-only). The unreleased version 3.0.0 on `main` contains further breaking changes
(BF-05, Verified (main)). An upgrade is therefore a planned piece of work, never an automatic one:

1. A new tag is proposed; its release notes and the differences in the configuration schema are read.
2. The new image is pulled, its digest recorded, and it is mirrored.
3. The contract suite runs against it. Failures are dispositioned as in this section.
4. The Bifrost facts, their labels and any affected decision are updated in
   [ARCHITECTURE.md](./ARCHITECTURE.md).
5. The upgrade is rolled out by a restart under drain mode, which exists since Phase 4.

A disposition is bound to the observed value. If a new release behaves differently, also better, the suite fails
until the entry is reviewed.

### 7.5 Phase 1 results

Results of the full run on 2026-12-24 against the digest of
[section 1.3](#13-verification-labels-for-statements-about-bifrost), on a developer machine; CI confirmed the outcomes.
**A test with a deviation is a failure, also when it has a disposition.**

**Since Phase 2: 15 pass and 10 fail, with 19 deviations.** CT-13 passes, because the template switches off the plugin that
crashes (P1-05, working default). No other outcome changed. The lists below show the Phase 1 run.

**Since Phase 4 the suite has 27 tests: 16 pass and 11 fail, with 28 deviations.** CT-29 (the forms of a request) fails with
nine deviations, all with a proposed disposition; CT-30 (tool calls in the answer) passes. The other 25 have the outcomes of
Phase 2. Four of the 28 dispositions are predefined, 24 are proposed.

*Passed (14):* CT-01, CT-02, CT-03, CT-04, CT-05, CT-07, CT-08, CT-11, CT-19, CT-23, CT-24, CT-25, CT-27, CT-28. CT-02
and CT-04, which would have questioned the choice of the gateway, are among them.

*Failed with a disposition (11 tests, 20 deviations).* The basis "predefined" means the row of
[section 7.2](#72-dispositions) applies as written. "Proposed" means that the owner still has to approve it. The exact
texts are in `tests/contract/dispositions.json`.

| Test | What deviated | Consequence | Basis |
|---|---|---|---|
| CT-06, CT-18 | An error passed on from a provider names no fault domain (`extra_fields.error_type` is absent) | Core derives the domain from the status and from the fields that are present | Proposed |
| CT-09, CT-26 | A stream that ends on the request deadline carries no billed usage | Only Core's backstop path remains and the cost is absorbed. The deadline ends a stream only before the provider's headers, so nothing was delivered | Predefined |
| CT-09, CT-26 | A stream that ends on the idle timeout carries the usage, but no status. A stream that is silent before its first chunk ends as HTTP 500 | Core reads the usage from every error event and does not depend on the status | Proposed |
| CT-10 | A duplicate request id can overwrite the tokens of a finished log row | Uniqueness is enforced in Core only | Predefined |
| CT-12 | With the template, a refused platform key gives 502 and not the provider's status. With two keys, one request made three upstream calls although `max_retries` is 1 | Both error forms are a platform fault. One key per provider at first; the number of keys enters the timeout formula | Proposed |
| CT-13 | A non-streamed answer with a negative prompt or completion count, or an embeddings answer with a negative prompt count, ends the whole gateway process | Restart policy, alert, and a decision about the plugin that causes it (P1-05). *Since Phase 2 the plugin is off and the test passes; the disposition is removed* | Proposed |
| CT-14 | `/chatgpt_passthrough` ignores the empty passthrough block once a built-in provider `openai` is declared | The path-filtering proxy becomes mandatory | Predefined; its timing is P1-03 |
| CT-20 | Output caps below 16 reach the provider as 16, without a report | The guarantee of ADR-08 starts at 16. Excluding the provider, as predefined, would exclude every provider with this converter | Proposed |
| CT-20 | For a reasoning model of the built-in OpenAI provider, sampling parameters are removed without a report | The catalog marks such models and Core refuses the parameters | Proposed |
| CT-21 | A changed profile key has no cooldown; a key value rotated through the API stays; a wrong prefix is noticed only when a cooldown ends; changed datasheet URLs stay | ADR-06 and ADR-29 are kept with extra rules, instead of provisioning keys through the API (P1-04) | Proposed |
| CT-22 | Two fragments are stored although content logging is off: the text of a provider's error and the names of called functions | Stop and review (P1-02). "No content at rest" cannot be claimed without these exceptions | Proposed |

*Settings derived from the measurements:*

| Measured | Value | Used for |
|---|---|---|
| Answer until its log row is readable (CT-07) | At most 5.0 s, median 3.0 s | Evidence grace period; the provisional 10 minutes in Core leave a wide margin |
| Disconnect until the upstream call is cancelled (CT-08) | At most about 0.5 s | `cancel`, if OD-02 allows it |
| Oldest log row lost in a crash (CT-13) | About 3 s old, with a batch interval of 5 s | Size of the evidence gap after a crash |
| Start of the gateway after a stop or a crash (CT-13) | Below 1 s, with an existing database | Length of a drain |
| Timers of the template (CT-26) | 120 s per call and 60 s idle, both before Core's 300 s | Timeout hierarchy. It holds for one provider key |
| Health answer while PostgreSQL hangs (CT-27) | About 10 s | Timeout of the health probe |

---

## 8. Owner inputs

The owner decisions OD-01 to OD-17 are defined in [PRD.md](./PRD.md). This table maps each to the plan. The
column "Recommendation on record" repeats, in short form, the recommendation given for the decision in
section 12 of [PRD.md](./PRD.md); **it is not a decision, and no decision is taken by assumption.** "Until
decided" states what the build does in the meantime, which is always something that the decision can change
without lost money or lost data.

| Id | Decision | Recommendation on record | First phase affected | Latest point it is needed | Until decided |
|---|---|---|---|---|---|
| OD-01 | Wallet currency; who sets the exchange rate and spread | BDT (ADR-11); the owner decides | Phase 1 (the skeleton's seeded wallet and exchange rate already carry a currency); Phase 4 (exchange rates) | Phase 4 exit. Hard limit: before the first real customer wallet is created | Development uses BDT as a configuration default; the schema is currency-agnostic. Staff with the capability for rates enter the rate, its source and its spread, and every change has an approved request (Phase 4, working default). All values are examples |
| OD-02 | Disconnect policy: drain or cancel, per model | Drain as the default; cancel only as a per-model opt-in (ADR-16) | Phase 2 | Phase 2 exit for the default; before any model is set to `cancel` | Drain is built (Phase 2, working default); `cancel` is not built |
| OD-03 | The charging policy table, row by row | Recommended defaults in [BILLING_DESIGN.md](./BILLING_DESIGN.md) | Phase 2 | Phase 2 exit. Hard limit: before the private beta | The recommended defaults are implemented (Phase 2, working defaults); a different answer changes settlement code and its tests. The single questions are P2-02 to P2-07 of the [Phase 2 report](./PHASE2_REPORT.md#8-open-owner-decisions) |
| OD-04 | Payment gateway or gateways for BDT; merchant onboarding; minimum top-up amount | Launch on the manual top-up claim; no particular gateway is recommended (candidates are unevaluated) | Phase 5 (minimum amount for manual claims); Phase 7 (everything else) | Phase 7 start. The minimum amount, the receiving account and the payment instructions for manual top-ups: before the private beta | Manual top-up claims only; Phase 7 does not start |
| OD-05 | VAT and tax treatment; invoice and receipt format | None. Needs an accountant's or lawyer's opinion | Phase 5 (the top-up posting has a tax line) | Before the first real top-up | The tax line is zero; no invoice or receipt is generated |
| OD-06 | Refund policy; promotional or sign-up credit; credit expiry | No automatic sign-up or promotional credit and no expiry in v1; goodwill credits by staff approval; a goodwill credit or credit-direction adjustment is non-refundable unless its approval payload explicitly marks it refundable. The refund policy is open | Phase 6 (refunds, goodwill credits) | Phase 6 start. The customer-facing policy text: before the private beta | No refund through the system; no promotional credit |
| OD-07 | Launch providers and models | None | Phase 4 (real catalog entries); CT-17 | Before CT-17, hence before any real model is active | The catalog is exercised against the mock upstream. No real provider, model or price is in it |
| OD-08 | Whether to offer BYOK, and its fee model | Managed credits first; decide on BYOK after v1 is proven | Phase 8 | Phase 8 start | Phase 8 does not start; the BYOK tables are agreed in shape but not migrated |
| OD-09 | What "marketplace" means beyond a public model catalog | v1 assumes a public catalog of models with prices, operated by BDRouter only | Phase 4 (public catalog); Phase 5 (catalog pages) | Phase 4 exit | The assumption is built (Phase 4, working default): a public list of active models with prices, without third-party offers. Anything more is on the later backlog |
| OD-10 | Licence for this public repository; whether the code stays public | No specific licence. Decide before or during Phase 1: the repository is already public, and code published without a licence is "all rights reserved" by default | Phase 1 (work package 1.1) | Recommended before or during Phase 1; in any case before any public launch | Phase 1 work is not blocked. No `LICENSE` file is added until the owner decides; it is then added at once, and the gap is listed in each phase report until then |
| OD-11 | Hosting target, region, deployment model | None | Phase 2 (staging milestone) | The staging milestone. Hard limits: before the private beta, before Phase 7 (public HTTPS origin), before the Phase 9 deployment plan | Everything runs in local Compose and in CI |
| OD-12 | Transactional email provider and sender domain; SMS or phone sign-up | None. SMS and phone sign-up are not in v1 unless decided | Phase 3 | Before real users | The development mail catcher. Email verification is enforced by a setting, on by default. The mail adapter has no encryption and no login yet |
| OD-13 | Provider procurement: how provider accounts are funded in USD from Bangladesh, by which legal entity; each provider's terms on resale and regions | None. To be confirmed with the bank and with legal counsel | CT-17 | Before CT-17, hence before the private beta | No real provider is called |
| OD-14 | Data-retention periods; privacy policy; KYC requirements, if any | Proposed retention defaults in [SECURITY.md](./SECURITY.md); the owner confirms | Phase 3 (personal data starts to exist) | Before real users; reviewed again in Phase 9 | The proposed defaults are built for sessions, email tokens and security events (Phase 3, working defaults) |
| OD-15 | Target scale: requests per second, tenants | None | Phase 2 (contention measurement); Phase 9 (CT-15) | Phase 9 start | Measurements are taken without a pass mark (first one: section 5 of the [Phase 2 report](./PHASE2_REPORT.md#5-one-busy-wallet-t16)); CT-15 cannot conclude |
| OD-16 | Use of the Bifrost name in marketing | None. Apache-2.0 grants no trademark rights (BF-02, Verified (main; identifier present at tag)); this is not legal advice | Any public marketing material | Before public launch material | The name is not used in marketing |
| OD-17 | Staffing for maker-checker | At least two approvers before real money is handled; single-operator mode is a temporary exception | Phase 3 (approvals) | Before staff approve movements of real money | Single-operator mode with its daily cap, seeded with 0, and daily review list (Phase 3, working defaults). It never covers a price or rate change beyond the guard rail, nor a higher guard rail or cap (Phase 4, working defaults) |

Read by phase, the same information is:

| Point in the plan | Decisions needed by then |
|---|---|
| Start of Phase 1 | None blocking. OD-10 recommended before or during Phase 1 |
| Phase 2 exit | OD-02, OD-03 |
| Staging milestone | OD-11 |
| Phase 4 exit | OD-01, OD-09 |
| CT-17 and the private beta | OD-04 (minimum amount, receiving account and payment instructions for manual top-ups), OD-05, OD-06 (policy text), OD-07, OD-11, OD-12, OD-13, OD-14, OD-17 |
| Phase 6 start | OD-06 |
| Phase 7 start | OD-04 |
| Phase 8 start | OD-08 |
| Phase 9 and launch | OD-15, OD-10 if still open, OD-16 |

The decisions with the longest lead time outside engineering are OD-13 (provider procurement), OD-04 (merchant
onboarding) and OD-05 (tax advice). Starting them early costs the build nothing and removes the most likely
causes of a stalled beta.

---

## 9. Cross-cutting tracks

### 9.1 Testing strategy

| Kind | Purpose | Starts in | Examples |
|---|---|---|---|
| Unit | Logic in isolation | Phase 1 | Decimal pricing arithmetic and its single upward rounding; the upper-bound input estimate; key parsing and checksum; error mapping; SSE parsing |
| Property | A rule holds for all generated inputs or orderings | Phase 1 (small), Phase 2 (full) | The reservation state machine admits only its four transitions; the request state machine admits only its transitions, with `released → settled` reachable only through a late capture; every interleaving of inline settlement, worker, sweeper and late evidence captures at most once; any sequence of postings keeps debits equal to credits |
| Concurrency | Correctness under parallel load on shared rows | Phase 1 (admission), Phase 2 (full) | Parallel reservations on one wallet; settlement racing the sweeper; a refund racing in-flight requests (Phase 6) |
| Contract | Bifrost behaves as the design assumes | Phase 1 | CT-01 to CT-30, against the pinned image |
| End-to-end | The system works through its public surfaces | Phase 1 | The walking skeleton; from Phase 3 the sign-up-to-request flow; from Phase 5 browser flows through the console |
| Fault injection | Every failure branch ends in capture, release or deferred settlement | Phase 2 | Killing Core at each step; stopping PostgreSQL, Valkey or Bifrost |
| Security | A control exists and works | Phase 1 | Secret scan, configuration lint, the architecture check; from Phase 3 tenant isolation and the permission matrix |
| Reconciliation as a test | Invariants hold on test data after any test run | Phase 2 | R1 and R2 run at the end of the end-to-end and fault-injection suites and must find nothing |
| Load | Behaviour at the target rate | Phase 9 | CT-15; wallet contention |

Three rules apply to all of them. A money path is not done without a test that asserts the ledger state, not
only the HTTP response. Tests use the mock upstream; no test in CI calls a real provider, and CT-17 is run
deliberately, outside the normal pipeline, because it spends real money. Every price, exchange rate and volume
in a fixture is ILLUSTRATIVE and is marked as such.

### 9.2 Security work per phase

The controls and the risk register are defined in [SECURITY.md](./SECURITY.md). This table only shows when
each group of controls is built, so that no phase ships a surface before its controls.

| Phase | Security work |
|---|---|
| 1 | Secret scanning in CI and before commit; actions pinned by commit SHA; no secret available to pull requests from forks; `.env.example` with `dev-only-` placeholders; Bifrost image pinned by digest and mirrored; configuration lint; network separation in Compose; database roles; the hygiene and privacy contract tests (CT-11, CT-14, CT-22, CT-23, CT-28); the architecture check for the anti-corruption layer |
| 2 | No content in logs on the streaming path; re-encoding of every streamed chunk; the output cap and timeouts as bounds on cost amplification; the refusal of `dev-only-` secrets outside development; separate credentials for `edge` and `worker`; the gateway's own database network. With the staging milestone, not built: separate processes, container scanning and a software bill of materials |
| 3 | Password hashing, hashed session tokens, cookie and CSRF protection, session rotation, throttling, uniform answers against account enumeration; API-key hashing with a versioned pepper; the sealed authentication cache; a Valkey access-control user per process; staff separation with mandatory TOTP; the hash-chained audit log; security events; tenant-isolation tests; a database role of its own for the staff process (built in the step after the phase); export of the audit chain head outside the database and the chain verification job (the head is exported to a development location until OD-11 fixes the real target) |
| 4 | A database role of its own for the worker; limits of connections for the roles; an approved request behind every price and exchange-rate version, and a second, different staff user for a change beyond the guard-rail percentage or a higher guard rail; the rule that content URLs must be `data:` URIs, which closes the server-side fetch path of the gateway (BF-66, Verified (main; identifier present at tag)); probe and drift check |
| 5 | Limits on top-up claims; sign-up verification and no free credit; before a beta, the acceptable-use policy, the abuse-response procedure and the disclosure that providers receive customer prompts; the staff-run account-deletion procedure |
| 6 | Detection of traffic that bypassed Core (R3b); approvals on refunds, credits and adjustments |
| 7 | Webhook signature checks, de-duplication, server-side verification before any credit; minimised event payloads; isolation of the gateway credentials |
| 8 | Envelope encryption of customer keys; the separate gateway instance; served-key verification; proof that a key never reaches a log |
| 9 | The full security review; encrypted backups and the restore drill; rotation drills for every rotatable secret; behaviour under overload |

### 9.3 Observability and alerting per phase

The conditions that raise an alert are defined in section 13.7 of [ARCHITECTURE.md](./ARCHITECTURE.md) and,
for security and money-control signals, in the alert table of [SECURITY.md](./SECURITY.md), which also grades
their urgency; the minimum set is required by [PRD.md](./PRD.md) (NFR-OBS-03). This table only shows when the
main alerts are built, so that the owner can see from which phase a given guard exists. It does not repeat
every signal of the [SECURITY.md](./SECURITY.md) table: a signal that is not named here is built in the phase
that delivers the feature it watches. Until alert delivery is in place, an alert is a metric with a rule that
is evaluated and tested in development and on staging; nobody is paged by it.

| Phase | Observability and alerting work |
|---|---|
| 1 | The metrics endpoint, structured logs without content, and the readiness signal with its authenticated canary. The alerts of the skeleton are a log line and a counter; nothing evaluates them yet |
| 2 | Alerts for a failed ledger invariant, a hold past its expiry, an overage, a negative balance, a success with zero usage, a tripped gateway guard, a gateway misconfiguration, a reported dropped cap parameter or converted request type, and a rising dropped-log counter. Built as log lines and counters, a negative balance only through the overage that causes it; nothing evaluates them yet. From the staging milestone, not built: a restart of the gateway process (CT-13) |
| 3 | Alerts for a failed verification of the audit chain and for staff login anomalies. Built as log lines and counters, together with alerts for changed staff access, a forged cache entry, a lost invalidation and the loss of Valkey; nothing evaluates them yet |
| 4 | Alerts for a route that stopped being routable or was stopped, a failed canary, a changed gateway configuration, the per-provider spend rate, drain mode, a planned price below cost, and a change of the settings that guard money. A request that finds no price or a rate that is too old is reported; nothing warns before a rate gets too old. The gateway-health view for staff. Built as log lines and counters; nothing evaluates them yet |
| 5 | Alert delivery to a person (paging) in place before the private beta. The tool and the channel are chosen together with the hosting decision (OD-11); none is assumed here |
| 6 | Alerts from R3b (gateway traffic that matches no Core request and carries no `x-bf-lh-purpose` marker) and R6 (a charge below total provider cost) |

### 9.4 Documentation upkeep

The seven documents are maintained, not archived. The phase reports are records of their date and are not.

- **A contract test that changes a decision changes the document in the same change.** When a test result
  alters an architecture decision, the ADR text in [ARCHITECTURE.md](./ARCHITECTURE.md) is updated together
  with the code and the test, and the Bifrost fact gains a note naming the test and the image digest.
- **One home per topic.** A fact is edited in its home document; other documents link to it.
- **The OpenAPI files are the source of truth for the three APIs** once they exist.
  [API_SPECIFICATION.md](./API_SPECIFICATION.md) then explains conventions and intent and must not contradict
  them.
- **Every migration is reflected in** [DATABASE_SCHEMA.md](./DATABASE_SCHEMA.md) in the same change.
- **This roadmap is updated at every review gate:** the finished phase is marked, the next phase gets its
  detailed plan, and the owner-input table is brought up to date.
- **The labels stay honest.** A statement about Bifrost never loses its label, and no label is raised without
  a reading or a test that justifies it.

### 9.5 Definition of done

A piece of work is done when all of the following are true.

1. It meets the acceptance criteria written for it.
2. It has automated tests of the kinds listed in [section 9.1](#91-testing-strategy) that apply, and they run
   in CI.
3. CI is green, including the secret scan, the configuration lint and the architecture check.
4. If it touches money, a test asserts the resulting ledger and wallet state, and R1 and R2 find nothing after
   the test suite.
5. If it touches the gateway, the behaviour it relies on has a contract test with a result, and no knowledge
   of Bifrost exists outside the adapter package.
6. It adds no secret, no real-looking domain and no dependency that it does not use.
7. Its migrations are forward-only, state the rights of every database role on what they create, and grant nothing beyond
   the design.
8. Every customer-visible error message is authored by Core.
9. The documents are updated as [section 9.4](#94-documentation-upkeep) requires.
10. It has been reviewed under the repository's code-owner rules.

A phase is done when its exit criteria are met and the owner has reviewed it.

---

## 10. Risks to the plan

This section lists risks to the *order and feasibility of the work*. Risks to the product are registered in
[SECURITY.md](./SECURITY.md) (security) and [BILLING_DESIGN.md](./BILLING_DESIGN.md) (financial).

| Risk | Effect on the plan | Response |
|---|---|---|
| Bifrost facts were read, not run; `main` differs from the release | A contract test may fail and change a decision | Phase 1 has run the suite: 11 of 25 tests deviated, 10 since Phase 2, and since Phase 4 11 of 27, none in a way that questions the gateway ([section 7.5](#75-phase-1-results)). The next release can deviate again |
| Most dispositions are proposals; the charging policy and the numbers of Phases 3 and 4 are working defaults | Phases 2 to 4 are built on rules that the owner has not approved. A different answer changes code and tests | The owner answers section 8.1 of the [Phase 3 report](./PHASE3_REPORT.md#81-needed-to-close-phases-1-to-3), which names the earlier questions too, and the questions of the [Phase 4 report](./PHASE4_REPORT.md), before Phase 5 builds on them |
| One faulty answer of a provider can end the gateway process (CT-13) | Every request in flight fails, and the evidence of the last seconds is lost | The plugin that causes it is off (P1-05, working default). Restart policy; the alert comes with staging |
| A failure in a test without a predefined disposition, especially CT-02 or CT-04 | The gateway choice itself may be reopened | Stop-and-review rule; the anti-corruption layer limits the cost of a change |
| The mock upstream encodes our belief about providers | A green suite says nothing about a real provider | CT-17 per launch model before activation |
| Providers that do not speak the OpenAI wire format are Unverified | The set of launch models may be narrower than the owner wishes | CT-17 early, as soon as one provider account exists |
| Provider procurement from Bangladesh is unresolved (OD-13) | No CT-17, no active model, no beta | Start OD-13 early; everything before the beta runs on the mock |
| Owner decisions arrive late | A phase or milestone waits | [Section 8](#8-owner-inputs) states the latest point for each; the build uses reversible defaults in the meantime |
| No hosting decision (OD-11) | No staging; operational learning is postponed | The milestone is carried forward (state after Phase 4); Phase 5 can still start |
| Payment gateway capabilities are unknown | The scope of Phase 7 cannot be estimated | Manual top-up is the launch path; Phase 7 is planned only after OD-04 |
| Legal, tax and regulatory review is outstanding | A late change to top-up postings, invoices, retention or sign-up | The ledger already has a tax account; decisions OD-05 and OD-14 are raised now |
| Bifrost release churn, and breaking changes in the unreleased version 3.0.0 | The pinned version ages; an upgrade is real work | Pin by digest; upgrade procedure in [section 7.4](#74-gateway-upgrades); the adapter is the only code that changes |
| The signing status of the v2.9.2 image is Unverified | Supply-chain assurance rests on the digest alone | Record the digest, mirror the image, record the signing status in 1.5. Phase 1 recorded the digest and found no signature |
| No registry has been confirmed for the image mirror | Work package 1.5 cannot complete its mirror step | 1.5 proposes a location, which awaits the owner's confirmation; the pin by digest does not depend on it |
| Gateway evidence is lossy | More absorbed cost; reconciliation gaps | Measured by CT-07 and CT-13 in Phase 1, before Phase 2 depends on it |
| A single-replica gateway that needs a restart for every configuration change | Staging and beta operations are interrupted by catalog changes | Drain mode exists since Phase 4 and was rehearsed on the mock upstream. New requests are refused while it is on; changes are batched; high availability is on the later backlog |
| Contention on a busy wallet row is discovered late | A design change in Phase 9 | First measurement done in Phase 2, on a small sandbox and without a target; the scale path is documented |
| The input estimate falls short for Bangla and mixed-script text | Overages and negative balances in the beta | Measured during CT-17 and by the overage metric; the safety margin is a setting |
| A private beta before reconciliation R3 and R6 exist | Billing differences go unnoticed for a time | Small beta with low balances, or Phase 6 first; the owner decides |
| Scope growth on a small team | Phases lengthen; the documents drift | The v1 cut line (principle 6) and the later backlog |
| Maker-checker needs two staff members (OD-17) | Financial approvals run in single-operator mode | The mode is capped and reviewed daily, never applies to a price or rate change beyond the guard-rail percentage, and is meant to be temporary. Since Phase 4 one person can lower the percentage and the daily cap but not raise them (working default). While only one operator exists, they therefore also cannot price a new model or move a price beyond the guard rail. The rule is one of Core, not of the database ([SECURITY.md](./SECURITY.md) section 5.5) |
| Forward-only migrations on an early, minimal schema | Rework of tables created in Phase 1 | Final shape from the first migration for the tables that are expensive to change |

---

## 11. Recommended next task

**Current recommendation, after Phase 4.** The [Phase 4 report](./PHASE4_REPORT.md) has the reasons. In this order: a green
pipeline for Phase 4; the owner's review of it, together with the open questions of Phases 1 to 3; the changes that follow from
the answers; and then [Phase 5](#54-phase-5-top-ups-console-analytics). The answers to OD-01 (currency and exchange rate) and OD-03
(charging policy) matter most, because Phase 5 puts money of customers into wallets. OD-13 (provider procurement) and OD-11
(hosting) have the longest lead times, and without them no real model and no staging exist.

*The rest of this section is the recommendation made at the end of Phase 0 and is kept as it was written.*

**Implementation waits for the owner's review of these seven documents.** Nothing below starts before that
review, and the review may change it.

After the review, the recommended first task is the part of Phase 1 that turns the most assumptions into
tested facts for the least work:

1. **Work package 1.1, repository foundations.** The layout, the missing foundational files, and secret
   scanning before the first line of code.
2. **Work package 1.5, the Bifrost pin and configuration template,** and **work package 1.6, the mock
   upstream,** in parallel. Together with the gateway part of the Compose file (1.4) they give a running,
   pinned gateway in front of a scriptable provider.
3. **Work package 1.7, beginning with group A** (CT-01, CT-02, CT-03 and CT-21: boot, authentication and
   configuration). These four tests decide whether the configuration-as-code approach of ADR-06 and ADR-29
   holds, and every other test depends on them.

Work package 1.2 (the Go module and binary skeleton) can proceed in parallel, because it does not touch the
gateway. The adapter (1.9) and the walking skeleton (1.10) follow once the tests the adapter depends on have
produced results: after group A, these are CT-04, CT-20 and CT-24 (group B), CT-06 (group C) and CT-23
(group E).

Three things would help if the owner provides them with the review, although none blocks the start:

- a decision on OD-10 (the licence), so that work package 1.1 can add the licence file: the repository is
  already public, and code published without a licence is "all rights reserved" by default;
- a first reading of OD-02 and OD-03 (disconnect and charging policy), because Phase 2 implements them;
- a start on OD-13 (provider procurement) and OD-11 (hosting), because they have the longest lead times.

---

## 12. Open questions and owner decisions

### 12.1 Owner decisions

All seventeen owner decisions touch this roadmap, because each of them blocks or shapes a phase. They are
defined in [PRD.md](./PRD.md); their mapping to the plan, the recommendation on record for each and the latest
point at which each is needed are in [section 8](#8-owner-inputs). In short:

| Needed for | Owner decisions |
|---|---|
| Phase 1 | None blocking. OD-10 recommended before or during Phase 1, for the licence file |
| Phase 2 | OD-02, OD-03; OD-11 for the staging milestone |
| Phases 3 and 4 | OD-01, OD-09; before real users OD-12, OD-14, OD-17 |
| The private beta | All of the above, and OD-04 (minimum top-up amount, receiving account and payment instructions), OD-05, OD-06 (policy text), OD-07, OD-13 |
| Phases 6, 7 and 8 | OD-06; OD-04; OD-08 |
| Phase 9 and launch | OD-15, OD-10 if still open, OD-16 |

None of these is resolved by this document. Where the build needs a value before a decision exists, it uses
the default stated in [section 8](#8-owner-inputs), and that default is reversible.

### 12.2 Questions raised by this roadmap

These are planning questions that the other six documents leave open. They are not owner decisions in the
sense of the OD list, but each needs an answer at a review gate.

| Question | Proposed answer | Needed by |
|---|---|---|
| Where is the pinned Bifrost image mirrored? | Proposed: `ghcr.io/<repository owner>/bdrouter-bifrost`, private (work package 1.5). It needs no new external account. Awaits the owner's confirmation | Phase 1 |
| How are the pinned datasheet copies served to Bifrost in Compose and CI? | Answered in Phase 1: as files on a read-only mount, with `file:///` URLs. The original proposal was the `mock-upstream` container | Phase 1 |
| Which tables form the minimal schema of the walking skeleton? | Answered in Phase 1: the subset in work package 1.8, which the migrations create | Phase 1 |
| Where does the Phase 1 report live, and what is it called? | Answered in Phase 1: [PHASE1_REPORT.md](./PHASE1_REPORT.md) | Phase 1 review |
| What happens when a contract test without a predefined disposition fails? | Stop and review ([section 7.3](#73-tests-without-a-predefined-disposition)) | Phase 1 |
| In which phase is the `cancel` disconnect policy built? | Planned for Phase 2, and only if OD-02 allows it. OD-02 is open, so it was not built. The evidence it needs was observed (CT-08, CT-19 and the cancel part of CT-22) | When OD-02 is answered |
| In which phase are write-offs of negative balances built? | Phase 6, with wallet adjustments, refunds and goodwill credits | Phase 5 review |
| When is the authorisation of a manual `refund_payout`, of a system-caused `reversal` and of a system-recorded `chargeback` fixed? | At the start of Phase 6, before refunds are built (Q16 of [BILLING_DESIGN.md](./BILLING_DESIGN.md)); the gateway-driven `payout` and `refund_payout` postings follow in Phase 7, with R5 | Phase 6 start |
| In which phase are invoices and receipts built? | Phase 5 or 6, once OD-05 defines their format | When OD-05 is answered |
| Does a private beta open before Phase 6? | Either a small beta with low balances, or Phase 6 first | Phase 5 review |
| Who performs the security review of Phase 9? | The owner's choice | Phase 9 start |
| In which phase can staff settle a hold in manual review, and which job creates new monthly partitions? | Proposed: Phase 5 for both ([section 5.4](#54-phase-5-top-ups-console-analytics)) | Phase 3 review |
| What are the exit criteria of Phases 2 to 9? | The criteria proposed in [section 5](#5-phases-2-to-9) | Each review gate |

### 12.3 Proposals from Phase 1 that await the owner

Phase 1 raised points that only the owner can settle. **None of them is decided.** They carry local ids, P1-01 to
P1-09, and no new OD id: the list OD-01 to OD-17 in [PRD.md](./PRD.md) is fixed, and most of these points approve a
disposition or refine a decision that is already on it. "Today" says what the code does in the meantime, after Phase 4; what
is built there is a working default. The [Phase 2 report](./PHASE2_REPORT.md#8-open-owner-decisions) lists some of these points
again as P2-08 to P2-12, P2-14, P2-19 and P2-20, together with the new ones. The questions of Phase 3, P3-01 to P3-17, are in
section 7 of the [Phase 3 report](./PHASE3_REPORT.md#7-working-defaults-that-await-you). Those of Phase 4, P4-01 to P4-22, are
in section 7 of the [Phase 4 report](./PHASE4_REPORT.md).

| Id | Proposal | Reason | Today | Answer needed |
|---|---|---|---|---|
| P1-01 | The smallest output cap is 16. A smaller customer value is raised to 16, as now; the alternative is to refuse it with 400 | CT-20: Bifrost raises it silently | Raised, and shown in `x-bdrouter-max-output-tokens` | Phase 1 review; before the API is published |
| P1-02 | Accept two stored fragments in the gateway's log: up to 2,048 bytes of a provider's error text, which may quote the request, and the names of called functions. Name both in ADR-25 and in the privacy statement, treat database `bifrost` as one that can hold fragments of content, and keep `log_retention_days` as short as reconciliation allows. Relates to OD-14 | CT-22; no setting was found that prevents it. The alternative is to put another gateway or a filter in this place | Stored for 30 days in development, with mock data only. Since Phase 4 Core forwards tools, so names of functions occur | Phase 1 review; at the latest before a real model gets tools or real customer data exists |
| P1-03 | Build the path-filtering proxy, which CT-14 makes mandatory, before the first built-in provider is declared, hence before CT-17. In addition, limit the outbound traffic of Bifrost to the hosts of the configured providers | CT-14: `/chatgpt_passthrough` uses the stored OpenAI key and ignores `base_url` | No proxy. The template declares only the custom mock provider, for which the route is refused | Before the first built-in provider |
| P1-04 | Keep `config.json` as the authority and static profile keys (ADR-06, ADR-29). Add rules: the runbook forbids the API route that rotates a key; the key changes under drain mode or through a second variable; the canary runs periodically; the drift check compares what a restart does not repair | CT-21. The predefined alternative is to provision keys through the management API | Core refuses a key without the prefix; the canary follows readiness polls, and the worker also runs it every minute. The drift check is built (Phase 4). It does not see a prompt outside a folder | Phase 1 review |
| P1-05 | Disable the telemetry plugin of Bifrost, which ends the process on a negative token count, and report the defect to the Bifrost project | CT-13: with the plugin off, the process kept running. The price is Bifrost's own `/metrics`, which BDRouter does not use | Plugin off since Phase 2, required by the lint; CT-13 passes. With it, Bifrost's `/metrics` is gone, so something else has to watch the gateway. Docker restarts the process. Nothing has been reported | Before the staging milestone |
| P1-06 | One key per provider at first. The configuration lint compares the timeouts, the retries and the number of keys with Core's limit | CT-12: a further key allows a further upstream call | One key in the template. Rule 8 of the lint makes the comparison since Phase 2 | Before a provider gets a second key |
| P1-07 | A deployment platform waits more than 7 minutes before it kills Core and more than 5.5 minutes for Bifrost, and it restarts the gateway with an alert. Otherwise the owner accepts that a restart can cut long requests | Core's own limits; CT-13 | Set in the development Compose file: 7 min 45 s for Core, 5 min 40 s for Bifrost. No alert on a restart exists | With OD-11 |
| P1-08 | Approve the error mapping of the adapter, the refusal of sampling parameters for marked reasoning models, and the reading of billed usage from every error event | CT-06, CT-09, CT-12, CT-18, CT-20, CT-26 | Built. Since Phase 4 the catalog marks whether a model takes sampling parameters, and Core refuses them for the others. A person sets the mark | Phase 1 review |
| P1-09 | Set a limit on the number of messages in one request | Without one, a body within the size limit with millions of empty messages takes several hundred megabytes of memory | Built in Phase 3: at most 2,048 messages, content parts and names of an object are limited too. The numbers are part of P3-01 | Before real customers have keys |

Open since work package 1.5 and 1.1, and not repeated above: the location of the image mirror, the licence (OD-10)
and the repository settings on GitHub. Whether output above the cap is held for review, as since Phase 2, or charged in full
is a question for OD-03 (Q19 in [BILLING_DESIGN.md](./BILLING_DESIGN.md)).
