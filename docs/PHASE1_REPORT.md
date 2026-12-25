# BDRouter — Phase 1 Report

| Field | Value |
|---|---|
| Status | For owner review. Nothing marked "proposed" in this report is decided |
| Phase | 1 (foundation, verification and a walking skeleton) |
| Date | 2026-12-24 |
| Later change | 2026-12-24: CT-13 passes since Phase 2, so 15 tests pass and 10 fail, and several proposals below are built as working defaults. This report is kept as it was; the current state is in the [Phase 2 report](./PHASE2_REPORT.md) |
| Later change | 2026-12-25: `ci.yml` has passed on `main`. Phase 4 is built: the drift check and the refusal of sampling settings, named as open below, exist, and the suite has 27 contract tests, of which 16 pass and 11 fail. See the [Phase 4 report](./PHASE4_REPORT.md) |
| Related | [PRD](./PRD.md) · [ARCHITECTURE](./ARCHITECTURE.md) · [DATABASE_SCHEMA](./DATABASE_SCHEMA.md) · [API_SPECIFICATION](./API_SPECIFICATION.md) · [BILLING_DESIGN](./BILLING_DESIGN.md) · [SECURITY](./SECURITY.md) · [DEVELOPMENT_ROADMAP](./DEVELOPMENT_ROADMAP.md) |

## Summary

Phase 1 asked two questions. Does Bifrost, the open-source gateway that will talk to the AI providers, behave the
way the design assumes? And can BDRouter take one request, reserve money for it, answer it and charge exactly the
right amount?

**The charge is right.** One non-streamed chat request runs through the whole system: 1,000 input and 500 output
tokens cost 0.9375 BDT at the example prices, the wallet falls by exactly that amount, and the books balance. When
40 requests arrived at once and the money covered 22 of them, exactly 22 were accepted.

**The gateway is usable, but not as it comes.** Of 25 tests, 14 pass and 11 fail. The two tests that could have
ruled Bifrost out, on access control and on token counts, pass. The 11 failures contain 20 deviations. Each has a
consequence that the design can carry. Four consequences were agreed in advance; **16 are proposals that need your
answer.** Three matter most to the business:

- Bifrost stores small fragments of customer data even with content logging off: the text of a provider's error
  message, and the names of called functions.
- One faulty answer from a provider can stop the whole gateway, and with it every customer's request in progress.
- Bifrost silently raises very small output limits to 16 tokens.

**What was not verified:**

- **No real AI provider was used.** Every result comes from a mock provider. How real providers count tokens and
  respect limits is unknown.
- The test pipeline has passed **once** on GitHub, for the pull request. It has not run on `main`. The measured
  values in this report come from one developer machine.
- The gateway's price and model lists are the vendor's **sample of five models**.
- The gateway image has **no signature** that could prove its origin, and BDRouter keeps **no mirror** (copy of its own).

**Recommendation:** keep Bifrost and go on to Phase 2 with a changed plan. Still needed are your
answers to four proposals: P1-01, P1-02, P1-04 and P1-08 ([section 7.1](#71-owner-decisions)). Phase 1 is not
closed until then. The owner asked on 2026-12-24 to continue without waiting, so Phase 2 has started with the recommended
values as working defaults. That is not an approval of the single proposals.

## Contents

1. [Basis](#1-basis)
2. [Contract results](#2-contract-results)
3. [Dispositions](#3-dispositions)
4. [Updated decisions](#4-updated-decisions)
5. [Settings derived from measurements](#5-settings-derived-from-measurements)
6. [Skeleton evidence](#6-skeleton-evidence)
7. [Outstanding items](#7-outstanding-items)
8. [Recommendation](#8-recommendation)

**Words used in this report**

| Word | Meaning |
|---|---|
| Core | The backend that BDRouter builds. It holds all business and money logic |
| Gateway, Bifrost | The open-source program that passes a request on to an AI provider. Only Core talks to it |
| Contract test (CT) | A test that checks one behaviour of the gateway on which the design relies |
| Disposition | The recorded consequence of a failed contract test. The test stays failed |
| Hold | Money set aside in a wallet before a request is sent, so that it can be paid |
| Evidence | The log row that the gateway keeps for a request. Core can read it when it did not see the usage itself |
| Virtual key, profile key | The one password with which Core identifies itself to the gateway |
| ADR, BF, OD, P1 | Architecture decision; recorded fact about Bifrost; owner decision of the [PRD](./PRD.md); proposal from Phase 1 |

---

## 1. Basis

| Item | Value |
|---|---|
| Gateway | Bifrost v2.9.2, unmodified, from `docker.io/maximhq/bifrost` |
| Image digest | `sha256:1d0a243bf1d1c3e52c4673e0b8a0fca937774c3172e46023d1b5865cde76352e`, recorded in `deploy/bifrost/VERSION`. The digest is a fingerprint: the same digest means the same image. Every contract result refers to it |
| Signature | **None found** on `docker.io` or `ghcr.io` on 2026-12-24. Nothing was verified cryptographically; trust rests on the digest, which both registries served |
| Mirror | **None.** A location is proposed (section 7.1) |
| Datasheets | The vendor's sample of five models from the release tag. SHA-256: `pricing.json` `63c5c739…`, `model-parameters.json` `c4af97bb…`; full values in `deploy/bifrost/datasheets/SHA256SUMS` |
| Provider | The mock upstream of this repository, in the OpenAI wire format. No provider account exists |
| Code | Commit `044a693` plus the changes that are committed together with this report |
| Contract run | Two full runs of `make test-contract` on 2026-12-24, 13:45 to 13:50 and 14:29 to 14:33 UTC, on a developer machine. Every check had the same outcome in both. Measured values are from the first run; in the second, the slowest log rows took up to 0.04 s longer |
| CI run | [Run 51622301400](https://github.com/rtlbd/bdrouter/actions/runs/51622301400) of `ci.yml` on 2026-12-24, 16:12 to 16:18 UTC, for commit `2077859` of pull request #2. All nine jobs passed at the first attempt, the contract and end-to-end tests among them. The secret scan passed as well |

**Limits of this basis.**

- The CI run confirms the outcomes, not the measured values. Its contract job fails on a test without a result, on a new
  or changed deviation, and on a recorded deviation that no longer occurs, so a pass means the same 20 deviations. The
  result files of that run were not compared one by one.
- The raw result files are not in the repository. CI keeps those of its own run as artefacts for 90
  days; the figures below are from the developer machine.
- Both local contract runs used the same machine. The CI run is the only one on another.
- Nothing here says anything about speed under load, about a hosted environment, or about providers that do not
  speak the OpenAI format.

---

## 2. Contract results

25 tests, no inconclusive one: **14 pass, 11 fail.** They contain 368 checks with a fixed expectation, of which 348
pass and 20 fail. "Checks" gives passed of total. Observations without an expectation are not counted here;
Appendix B.4 of [ARCHITECTURE.md](./ARCHITECTURE.md#b4-outcomes-of-the-phase-1-run) includes them, so its totals are higher.

A test fails as soon as one check fails, also when the design can live with the result. In the last column "+" means
that the test confirms the fact as it was read, "≠" that it contradicts the fact in part, and "new" that the fact comes from
the tests. The facts are in Appendix C of [ARCHITECTURE.md](./ARCHITECTURE.md#appendix-c-bifrost-fact-register).

| Test | Outcome | Checks | Observed behaviour and measured values | Facts |
|---|---|---|---|---|
| CT-01 Start | Pass | 11/11 | Starts from the configuration file with PostgreSQL. The very first start fails without either datasheet; later starts need neither. First start until healthy: 13.5 s | + BF-54, BF-72 |
| CT-02 Access control | Pass | 20/20 | Requests and the management API are refused without a credential. Five addresses, for example `/health`, answer anyone who can reach the gateway; `/v1/models` then lists nothing | + BF-31, BF-69 |
| CT-03 Profile key | Pass | 14/14 | The declared key works, keeps its id and name, and opens only the listed provider and models | + BF-30, BF-33 |
| CT-04 Token counts | Pass | 13/13 | Complete counts arrive with the answer. Missing counts can be told from zero. Core's request id comes back | + BF-41, BF-43, BF-44 |
| CT-05 Streamed answers | Pass | 20/20 | The counts arrive in the last chunk, together with the finish reason. A sign of life comes every 1.0 s, but nothing at all before the provider's first chunk. Missing counts show as 0 tokens | + BF-42, except that the usage has no chunk of its own |
| CT-06 Errors | **Fail** | 12/13 | An error of the provider does not say whose fault it is | ≠ BF-43 |
| CT-07 Evidence | Pass | 10/10 | A log row was readable at most 5.0 s after the answer, median 3.0 s | + BF-45, BF-48, BF-67 |
| CT-08 Customer leaves mid-stream | Pass | 23/23 | The provider call is cancelled within 0.5 s; the row is readable within 5.5 s. An estimate was up to 22 tokens above what was delivered | + BF-46 |
| CT-09 Timeouts | **Fail** | 13/16 | A stream that ends on the request timeout carries no counts. One that ends on the idle timeout does, but its error has no status. One that is silent from the start ends as a plain error 500 | ≠ BF-46 |
| CT-10 Same id twice | **Fail** | 5/6 | A second request with the same id can lose its token counts to the first one | ≠ BF-44 |
| CT-11 Control headers | Pass | 23/23 | Many request headers change what the gateway does, more than were known. Core sends only the headers it writes itself, and these are sufficient | + BF-55 (list incomplete), BF-61 |
| CT-12 Retries | **Fail** | 18/20 | With two provider keys, one request caused 3 provider calls where 2 were expected. A refused platform key shows as error 502 and not as the provider's own. Pause before a retry: 0.6 s | ≠ BF-47 |
| CT-13 Restart and crash | **Fail** | 12/13 | An orderly stop finishes running requests and loses nothing. A crash loses the log rows of about the last 3 s; the restart takes 0.7 s. **An answer with a negative token count ends the process** | + BF-64, BF-67; new BF-76, BF-77 |
| CT-14 Closed side doors | **Fail** | 24/25 | One route, `/chatgpt_passthrough`, stays open once the built-in OpenAI provider is declared. The template does not declare it. Also seen: the lock does not cover the gateway's ordinary file routes, for example `/v1/files` | ≠ BF-71 |
| CT-18 Embeddings | **Fail** | 10/11 | Token counts are as expected. Errors have the same gap as in CT-06 | + BF-41; ≠ BF-43 |
| CT-19 Customer leaves early | Pass | 4/4 | The counts are lost when the call is cut, and exact when Core reads the answer to its end | + BF-46 |
| CT-20 Output limit | **Fail** | 9/11 | A limit of 16 or more reaches the provider unchanged; **a smaller one becomes 16.** For a reasoning model four settings are removed. The gateway reports neither | ≠ BF-63 |
| CT-21 Configuration authority | **Fail** | 22/26 | Unauthorised changes are undone at the next start, except a rotated profile key, changed datasheet addresses, and skills and prompt folders, for which the file has no section. A changed key has no overlap time, and a badly formed one is noticed too late | ≠ BF-30, BF-64 |
| CT-22 Privacy of the log | **Fail** | 15/17 | For chat, prompts, answers and function arguments are not stored. **Two fragments are:** the provider's error text and function names. The gateway's asynchronous route, which Core never uses, stores whole answers. Cancel estimates work | + BF-46, BF-55; the logging switch has no fact of its own |
| CT-23 What an answer contains | Pass | 26/26 | Every internal field and header that Core must remove is known | + BF-43, BF-48; new BF-73 |
| CT-24 One provider only | Pass | 6/6 | With the provider named, only that one is called | + BF-33, BF-47 |
| CT-25 Reading the log | Pass | 11/11 | Login, search by time and the counter of lost rows work. The counter restarts at 0 | + BF-45, BF-67, BF-69 |
| CT-26 Order of timeouts | **Fail** | 9/11 | The timers fire on time, at 120.0 s and 60.0 s, before Core's 300 s. The content differs as in CT-09 | + BF-65; ≠ BF-46 |
| CT-27 Overload | Pass | 11/11 | A full queue makes requests wait, or refuses them within 2 ms if switched on. Without its database the gateway still answers, but `/health` reports the fault: at once if PostgreSQL is stopped, after 10 s if it hangs | new BF-74, BF-75 |
| CT-28 Encryption | Pass | 7/7 | With the encryption key set, no stored provider or virtual key is readable in the database | + BF-54 |

Not part of this phase: CT-15 (load), CT-16 (customers' own keys) and **CT-17 (real providers)**. Not tested inside the 25: the
passthrough routes of Azure, Bedrock and SageMaker, and the gateway's default timeouts, which the template overrides.

---

## 3. Dispositions

A failed test stays failed. The suite nevertheless ends without an error as long as every deviation is one of those
below, with the same observed value; a new, changed or vanished deviation breaks it. The exact texts are in
`tests/contract/dispositions.json`.

### 3.1 Predefined

These four follow from [section 7.2](./DEVELOPMENT_ROADMAP.md#72-dispositions) of the roadmap, which was written before the tests ran.

| Test | Deviation | Consequence |
|---|---|---|
| CT-09 | No counts when a stream ends on the request timeout | The hold is released and BDRouter absorbs a possible cost. This timeout strikes only before the provider has answered at all, so the customer has received nothing |
| CT-26 | The same, with the real timer values | The same |
| CT-10 | A duplicate id can overwrite a finished log row | Core alone guarantees that ids are unique and never uses one twice |
| CT-14 | `/chatgpt_passthrough` stays open | A filter in front of the gateway that lets only the needed routes through becomes mandatory; it would close the file routes too. It is not built. Proposed timing: before the built-in OpenAI provider is declared (P1-03) |

### 3.2 Proposed, awaiting the owner

These 16 are **not in force until you approve them**. Where the code already behaves this way, the table says so; it
can be changed.

| Test | Deviation | Proposed consequence | Today | Proposal |
|---|---|---|---|---|
| CT-06 | Provider errors name no responsible party | Core works it out from the status and the other fields. When in doubt it is a platform fault and not charged | Built | P1-08 |
| CT-18 | The same for embeddings | The same | Embeddings are not offered yet | P1-08 |
| CT-09 | The idle timeout of a stream has no status | Core reads the counts from every error, whatever its status | Phase 2 | P1-08 |
| CT-26 | The same, with the real timer values | The same | Phase 2 | P1-08 |
| CT-09 | A stream that is silent from the start gives a plain error 500 | Treated as a platform fault: hold released, not charged | Phase 2 | P1-08 |
| CT-12 | A refused platform key can appear in two forms | Both are a platform fault with an alert. The provider's text is never shown to a customer | Built | P1-08 |
| CT-12 | More provider calls than expected with several keys | One key per provider at first; an automatic check of the timeout sum | One key; the check is not built | P1-06 |
| CT-13 | A negative token count ends the gateway | Automatic restart with an alert everywhere; switch off the gateway's telemetry plugin, which causes the crash; report the defect to the Bifrost project | Restart in development only. Plugin still on. Nothing reported | P1-05, P1-07 |
| CT-20 | An output limit below 16 becomes 16 | The promise "never more than the limit" starts at 16. The predefined consequence, excluding the provider, would by the source exclude every provider of the OpenAI format | Core raises the limit to 16 and says so in the answer | P1-01 |
| CT-20 | Four settings are removed for reasoning models | Such models are marked in the catalog, and Core refuses these settings openly | Not built (Phase 4) | P1-08 |
| CT-21 | A badly formed profile key is noticed up to an hour late | Core refuses such a key at its own start, and a test request repeats regularly | Built | P1-04 |
| CT-21 | A changed profile key has no overlap time | Change it while no requests run, or through a second variable | Procedure written, not exercised | P1-04 |
| CT-21 | A profile key rotated through the management API stays | The operating rules forbid that function; a recovery exists | Rule written | P1-04 |
| CT-21 | Changed datasheet addresses stay | A regular comparison with the reviewed file | Phase 4 | P1-04 |
| CT-22 | The provider's error text, up to 2,048 bytes, is stored. It may quote the request | **Stop and review.** Accept and name it in the privacy statement; short retention; restricted access | Stored for 30 days, mock data only | P1-02 |
| CT-22 | Names of called functions are stored | The same | The same | P1-02 |

---

## 4. Updated decisions

**No architecture decision was replaced.** Ten gained a note with the contract results. Two of them, ADR-13 (only Core's own
headers and fields are sent) and ADR-16 (a disconnected request is finished by default), were confirmed and need no new
wording. The other eight are below. Where the state is "proposed", the old text stays in force until you decide.

| Decision | Text in force (shortened) | New or proposed text (shortened) | State |
|---|---|---|---|
| ADR-06 Profile key | One static profile key, declared in the configuration file | Unchanged, plus: it changes under drain mode or through a second variable, and never through the management API | Proposed (P1-04) |
| ADR-08 Output limit | Core computes one output limit, always sends it, and the hold is an upper bound for it | The guarantee holds from 16 tokens upwards. A smaller value is raised to 16 or refused | Proposed (P1-01) |
| ADR-12 Request ids | Core generates a new id for every call to the gateway | Plus: an id is never used twice, not even after an unknown outcome | Predefined consequence, applied |
| ADR-14 One provider | One named provider, one retry | Plus: one key per provider at first, because every further key allows a further call | Proposed (P1-06) |
| ADR-15 Source of token counts | A stream that the gateway ends on its deadline or idle timeout reports its usage | Only the idle timeout does | Corrected by a note, after CT-09 and CT-26 |
| ADR-20 Single gateway | One gateway instance in v1 | Plus: restart policy with an alert, and the telemetry plugin off | Proposed (P1-05, P1-07) |
| ADR-25 No stored content | "BDRouter stores no prompt or response content" | The same with two named exceptions: the provider's error text and function names | Proposed (P1-02) |
| ADR-29 Configuration file | The file is the only place where gateway settings are declared | Unchanged, plus a regular check of what the file cannot restore: datasheet addresses, a rotated key, skills and prompt folders | Proposed (P1-04) |

**Facts about Bifrost.** All labels from Phase 0 stay, because they describe how a fact was read. Facts that were executed carry an
"Observed" note with the test and the digest.

- *Contradicted in part:* BF-30, BF-42, BF-43, BF-44, BF-46, BF-47, BF-63, BF-64, BF-71.
- *Found incomplete:* BF-55 (control headers), BF-60 (outgoing connections).
- *New:* BF-73 to BF-77, with the label "Observed (CT-nn)": what an answer contains, overload, loss of the database, stop
  and crash, negative token counts.
- *Changed label:* only BF-63, where the words "behaviour not executed" were removed.

---

## 5. Settings derived from measurements

The measurements come from one machine with little load. They show that the values are safe there; the margins must be
checked again in the first hosted environment.

| Setting | Value | Based on |
|---|---|---|
| Wait for evidence before a hold is given up | 10 minutes | A row was readable at most 5.0 s after an answer (CT-07) and 5.5 s after a disconnect (CT-08). The margin is wide on purpose |
| Provider timeout per call | 120 s | Fired at 120.0 s (CT-26). With one retry and one key the worst case is about 241 s, below Core's 300 s. **With two keys it is above 360 s and no longer fits** (CT-12) |
| Idle timeout of a stream | 60 s in the gateway | Fired at 60.0 s (CT-26). Core's own idle timer must be longer (Phase 2) |
| Signs of life in a stream | Must not reset Core's idle timer | They come every second even when the provider is silent (CT-05, CT-26) |
| Longest request in Core | 5 minutes | Must be longer than the worst case above |
| Life of a hold | 20 minutes | 5 (longest request) + 5 (retry budget) + 10 (evidence) |
| Smallest output limit | 16 tokens | CT-20. Provisional (P1-01) |
| Stop time of Core | 7 minutes; the platform must wait longer | 1 (receive a request) + 5 (longest request) + 1 (margin) |
| Stop time of the gateway | More than 5.5 minutes | 5 (longest request) + 0.5 (its own clean-up, read in the source). An idle gateway stopped in 0.3 s (CT-13) |
| Repeat of the test request to the gateway | 15 s after a success, 2 s after a failure | CT-21: a check at the start alone misses a badly formed key. It runs only when something asks for Core's readiness |
| Limit of a readiness check | 3 s | A hanging database delays the gateway's own health answer to 10 s (CT-27) |
| Evidence lost in a crash | Assume the last 5 s | Rows were lost that were about 3 s old; the gateway writes every 5 s (CT-13) |
| Charge after a cancelled stream | Never above the hold for what was delivered | The estimate was up to 22 tokens too high (CT-08). Relevant only if OD-02 allows cancelling |

---

## 6. Skeleton evidence

`make test-e2e` passed on 2026-12-24 (13:40 UTC) on a developer machine, with 9 of 9 cases. It starts the development
environment with the real gateway and the mock provider, sends requests with a freshly issued key and then inspects
the database. Prices and the exchange rate are illustrative.

| Case | Result |
|---|---|
| Canonical request, 1,000 input and 500 output tokens | Charged 937,500 micros = 0.9375 BDT, as computed independently. Wallet from 500.000000 to 499.062500 BDT, nothing left on hold, one usage record, one balanced ledger posting. The answer holds no internal field or header |
| Rounding | Four odd token counts, each rounded up to the next micro (one millionth of a BDT) |
| Output limit | 300 stays 300; 1,000,000 is lowered to the model's 16,384; 1 is raised to 16 |
| Error of the provider | Hold released, no charge, no provider text shown |
| Replayed settlement | Every replay refused, no row changed |
| Unknown field in a request | Refused with 400; nothing reached the gateway |
| 40 requests at once, money for 22 | Exactly 22 accepted; the holds never exceeded the balance |
| Not enough money | Refused with 402, naming the amounts needed and available |
| Success without token counts | Not treated as free: the customer gets the answer, the hold stays and an alert is raised |

Repeated while this report was written, all without a failure: the unit tests, the tests of Core against PostgreSQL, the
check that only one package knows the gateway, and the check of the gateway configuration. The separate tests of Core's
gateway adapter and of the development environment (without the two web consoles) passed earlier the same day.

**What the skeleton does not do yet:**

- It serves non-streamed chat only: no streaming, no embeddings, no accounts, no top-ups.
- **Some holds are never freed.** When a request ends without token counts, or Core is killed in the middle of it, the
  hold stays until the background worker of Phase 2 exists. Core raises an alert for each case it can still see.
- The estimate behind a hold uses unmeasured starting values. With unusual text a hold can be too small and a wallet
  can fall below zero.

---

## 7. Outstanding items

### 7.1 Owner decisions

Every recommendation below is a proposal. The full reasons for P1-01 to P1-09 are in
[section 12.3](./DEVELOPMENT_ROADMAP.md#123-proposals-from-phase-1-that-await-the-owner) of the roadmap.

**Needed to close Phase 1**

| Id | Question | Recommendation |
|---|---|---|
| P1-01 | What happens to an output limit below 16 tokens? | Raise it to 16 and show the applied value, as now. Refusing would break simple test calls. The price: such a customer may pay for up to 16 output tokens |
| P1-02 | May the gateway store the provider's error text and function names? | Accept, under four conditions: named in the privacy statement, short retention, restricted access, and settled before real customer data. The alternative, an own filter or another gateway, costs far more than the risk justifies today. Relates to OD-14 |
| P1-04 | Keep the configuration file as the authority although it cannot restore everything? | Yes, with the extra rules of section 3.2. Managing keys through the gateway's API would open the interface that the design keeps closed |
| P1-08 | Approve how Core interprets the gateway's errors, and that it refuses settings which the gateway removes for reasoning models? | Yes. In doubt the customer is not charged. The error rules are built, and only the adapter changes if you decide otherwise; the refusal is built in Phase 4 |

P1-05, P1-06 and P1-07 below also belong to failed tests (CT-12, CT-13). Please confirm at the review that they can wait
until the dates given there. Without that, the rules of the roadmap hold back the Phase 2 work that depends on CT-13.

**Needed during Phase 2**

| Id | Question | Recommendation |
|---|---|---|
| OD-02 | A customer disconnects in the middle of a stream: finish the request and charge it fully, or cancel and charge an estimate? | Finish by default. The tests show that cancelling is technically possible; allow it later per model, after a check with the real provider |
| OD-03 | The charging policy, row by row | Accept the defaults in [BILLING_DESIGN.md](./BILLING_DESIGN.md). Add one row: an output above the limit is held for review instead of charged in full, as now, because one faulty answer could otherwise charge an absurd amount. This is Q19 there; Q22 asks the same for impossible counts |
| OD-11 | Hosting target and region | Decide before the first staging environment, the only Phase 2 item that waits for it |
| P1-05 | Switch off the telemetry plugin that crashes the gateway, and report the defect? | Yes to both, before staging. The plugin only serves the gateway's own statistics page, which BDRouter does not use |
| P1-07 | Require the restart and stop times of section 5 from the hosting platform? | Yes. Otherwise every update can cut running requests |
| Queue | Should an overloaded gateway refuse requests instead of letting them wait? | Refuse, with a queue size that Phase 2 measures. A clear "try again" is better than silence |

**Needed later, or useful now**

| Id | Question | Recommendation | Needed |
|---|---|---|---|
| P1-03 | Build the route filter in front of the gateway, and limit its outgoing connections? | Yes to both. The filter is already mandatory by the predefined rule | Before the first built-in provider |
| P1-06 | One key per provider at first? | Yes, until the automatic check of the timeout sum exists | Before a second key |
| P1-09 | A limit on the number of messages per request? | Yes, enforced while the request is read. The number is chosen with the first real models. Today a request with millions of empty messages is refused, but takes several hundred megabytes of memory first | Before customers have keys |
| OD-10 | The licence of this public repository | No particular licence is recommended; it is a business and legal choice. Decide now whether the code stays public at all. **There is no licence file**, so nobody else has a licence to use the code | Recommended before the end of Phase 1; blocks no work |
| Mirror | Where does BDRouter keep its own copy of the gateway image? | `ghcr.io/<repository owner>/bdrouter-bifrost`, private. It needs no new account. Without it, BDRouter depends on the vendor keeping the image available | Before staging |
| OD-07, OD-13 | Which providers and models, and how are they paid from Bangladesh? | Start now. This has the longest lead time and is independent of the code, and only a real account can close the largest gap of this report | Before CT-17 |

No other owner decision has to be answered for Phase 2. The full list is in
[section 8](./DEVELOPMENT_ROADMAP.md#8-owner-inputs) of the roadmap.

### 7.2 Repository settings on GitHub

Only the owner can change these. None was in place on 2026-12-24.

- [ ] Protection of `main`: pull requests only, passing checks, review by the code owner
- [ ] Secret scanning and push protection
- [ ] Private vulnerability reporting

### 7.3 Work that is still open

| Item | Needed |
|---|---|
| A green run of `ci.yml` on `main`, after the merge of the pull request | To close Phase 1 |
| Mirror of the gateway image | After the owner's answer |
| The full datasheets instead of the sample of five models | Before a real model is configured |
| Route filter in front of the gateway | Before a built-in provider |
| Background worker that recovers open holds | Phase 2 |
| Refusal of development passwords outside development | Before staging |
| Network layout in which only the parts of Core that need the gateway can reach it | Before staging |
| Limit on the age of the exchange rate; it is recorded in the design but not enforced | Before real prices |
| Measurement of the input estimate with real tokenizers | Before customers use the platform |

---

## 8. Recommendation

The roadmap allows three outcomes: proceed as planned, **proceed with a changed plan**, or stop and re-evaluate the gateway.
The recommendation is the second.

**Why not stop.** The tests on which the choice of Bifrost rests pass: it enforces access control (CT-02), it reports usable
token counts (CT-04, CT-05), it calls only the provider it is told to call (CT-24), and it encrypts stored keys (CT-28).
The deviations can be handled in Core, in the configuration or in operation. Core keeps all knowledge of Bifrost in one
package, so another gateway remains possible.

**Why not simply proceed.** The results change the work of Phase 2. The roadmap already contains the changes
([section 5.1](./DEVELOPMENT_ROADMAP.md#51-phase-2-money-core-hardening)):

- The streaming part follows the timeouts and usage reports as observed, not as they were read.
- The background worker needs rules for late, lost and overwritten evidence, and for holds left over from Phase 1.
- Before staging: the decision about the crashing plugin, the automatic restart with an alert, and the stop times.

Proposed in addition: build the background worker first in Phase 2, because without it holds stay open and some served
requests go uncharged.

**To close Phase 1:**

1. Done: a pull request with a green run of `ci.yml`, cited in section 1 of this report.
2. The owner reviews this report, answers P1-01, P1-02, P1-04 and P1-08, and confirms that P1-05 to P1-07 can wait.
3. The pull request is merged and `ci.yml` is green on `main`. That closes Phase 1.

**What could still change the picture.** The largest unknown is the behaviour of real providers. If CT-17 shows that a
provider reports wrong token counts or ignores the output limit, its models cannot be sold. A provider account, even a
small one, would answer this early.
