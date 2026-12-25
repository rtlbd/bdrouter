# BDRouter — Phase 2 Report

| Field | Value |
|---|---|
| Status | For owner review. Nothing marked "working default" in this report is approved |
| Phase | 2 (money core hardening) |
| Date | 2026-12-24 |
| Code | Commit `c5d3784`. The documents were updated after it |
| Later change | 2026-12-24: Phase 3 is built and closes some limits of section 9. This report is kept as it was; the current state is in the [Phase 3 report](./PHASE3_REPORT.md) |
| Later change | 2026-12-25: `ci.yml` has passed on `main`. Phase 4 is built: staff change settings, the exchange rate has a maximum age, and a proven output above the limit now also stops all routes of the provider model. See the [Phase 4 report](./PHASE4_REPORT.md) |
| Related | [PRD](./PRD.md) · [ARCHITECTURE](./ARCHITECTURE.md) · [DATABASE_SCHEMA](./DATABASE_SCHEMA.md) · [API_SPECIFICATION](./API_SPECIFICATION.md) · [BILLING_DESIGN](./BILLING_DESIGN.md) · [SECURITY](./SECURITY.md) · [DEVELOPMENT_ROADMAP](./DEVELOPMENT_ROADMAP.md) · [PHASE1_REPORT](./PHASE1_REPORT.md) |

## Summary

Phase 2 asked one question: does the money stay right when things go wrong? Customers disconnect, processes die,
the database or the gateway goes away, and several workers reach for the same request.

**In every tested case it does.** No request was charged twice, and no hold stayed open past its time. When BDRouter
loses an answer through its own fault and has no proof of what was used, the customer is not charged; BDRouter bears the
cost, and an entry for staff is made. The tests break off the money path at each of its database statements, run 25 faults on
the whole system, and check the books after each case. Answers can now also be streamed.

**Phase 2 is built, but not closed.** Of the eight exit criteria, six are met, one waits for you and one is carried
forward:

- **Your answer is missing.** The rules on who pays in which case (OD-02 and OD-03) are built as recommended, as working
  defaults. Until you confirm or change them, criterion 4 is not met.
- **There is no staging environment.** It needs a hosting decision (OD-11). Nothing is deployed anywhere.

**What was not verified:**

- **No real AI provider was used.** Every result comes from a mock provider.
- **The test pipeline has not run on `main`.** It passed on GitHub for the pull request (section 4).
- Nothing was tested under load. One measurement of a busy wallet exists (section 5); it describes that machine only.

**Recommendation:** answer the 12 questions of [section 8.1](#81-needed-to-close-phases-1-and-2), then go on to Phase 3
(customer accounts, API keys, limits, staff login). No open decision prevents building Phase 3.

The words Core, gateway, hold, evidence, contract test and disposition are used as in the
[Phase 1 report](./PHASE1_REPORT.md). **Worker:** the background part of Core that settles what a request left open.
**Sweeper:** the part of it that ends a hold after its time. **R1, R2:** the automatic checks of the books and of the
requests.

## 1. Exit criteria

The criteria are those of [section 5.1](./DEVELOPMENT_ROADMAP.md#51-phase-2-money-core-hardening) of the roadmap. Paths
are below `apps/core/internal`, unless they begin with `tests` or `apps`. The runs are in section 4.

| # | Criterion (shortened) | Evidence | Status |
|---|---|---|---|
| 1 | Property test of the interleavings: at most one capture and one usage record; I1 to I4 and I7 hold; only allowed status changes | `settlement/interleaving_integration_test.go`: `TestEveryOrder` (all 720 orders of six steps for two cases, all 120 for a crash), `TestRandomOrders` (520 random sequences over 13 cases), `TestRealConcurrency` (30 rounds, two workers, breaking connections). `apps/core/migrations/settlement_integration_test.go`: `TestHoldsFollowTheAllowedTransitions` | Met |
| 2 | Parallel requests never reserve more than is available; a frozen or closed wallet gets 403, not 402 | `billing/deferred_integration_test.go`: `TestAdmissionRace` (40 callers, money for 5). `inference/integration_test.go`: `TestConcurrentAdmission`, `TestAdmissionDoesNotTrustTheEarlyLook`, `TestRefusedRequestsLeaveNoTrace`. There is no cache yet, so its 30-second bound does not apply | Met |
| 3 | Faults: every request ends in one capture, release or deferred settlement, and no hold outlives its time | `tests/e2e/faults_test.go`: `TestFaults`, 25 cases on the whole stack. `settlement/crash_integration_test.go`: `TestCrashAtEveryStatement`, `TestCrashDuringReservation`, `TestDatabaseOutageAtSettlement` | Met |
| 4 | Every row of the charging policy that can occur has a test, and the charge matches the policy **as the owner confirmed it** | `inference`: `TestCanonicalRequest`, `TestFailuresReleaseTheHold`, `TestUnknownUsageKeepsTheHold`, `TestAbsurdUsage`, `TestOutputAboveTheCap`, `TestContentFilterWithUsageIsCharged`, `TestDisconnectIsDrainedAndCharged`, `TestBackstopTimeout`, `TestStreamBranches`, `TestStreamLimitsOfCore`, `TestShutdownAfterTheGracePeriod`. `settlement/decide_integration_test.go`: `TestDecisions`, `TestLateEvidence`, `TestRetriesOfTheGateway` | **Tests: met. Confirmation: open** (OD-02, OD-03) |
| 5 | Streaming end to end: normal, missing usage, error in the middle, hang, slow provider, disconnect before and after the first chunk | `tests/e2e/relay_test.go`: `TestStreaming`, 14 cases through the pinned gateway | Met |
| 6 | No gateway bytes reach the customer of a stream | `TestStreaming` rebuilds every event from the documented fields and compares it exactly. `inference/stream_integration_test.go`: `TestStreamBytes` | Met |
| 7 | R1 and R2 find nothing on test data and detect injected faults | Clean: a full run after every fault and streaming case (`tests/e2e/money_test.go`), and `TestTrafficCausesNoFindings`. Detection: `reconciliation/integration_test.go`: `TestEveryViolationIsFoundOnce` | Met |
| 8 | Staging done, or carried forward with OD-11 as the blocker | Not built. **Carried forward; the blocker is OD-11** | Carried forward |

**How the fault tests help the clock.** They run Core's jobs every second and move the end of leases and holds in the
throwaway database, because the real times are 6 and 20 minutes. One case lets a lease lapse in real time, with a
request limit of 2 seconds.

## 2. What was built

| Part | Content |
|---|---|
| Streaming | Chat answers as server-sent events. Core reads each piece, builds its own and forwards nothing else. A customer who leaves, or takes the answer too slowly, still pays for the finished answer. Core ends a stream that is silent for 90 s after its first event |
| Deferred settlement | The worker settles requests whose usage was unknown or whose process died, from the gateway's log, and charges a hold that expired too early when proof arrives within 24 hours |
| Sweeper | Ends a hold 20 minutes after admission when nothing else has closed it, also while the gateway is away |
| Books | Database rules for the status changes of a hold, for the balance stored with every posting, and for the columns that Core may change. Balance checkpoints. Migrations `0008` to `0011` |
| Reconciliation | R1 and R2 every 5 minutes, and in full once a day. Each finding becomes one open item with an alert |
| Processes | `bdrouter edge` serves customers and refuses the gateway's admin credential; `bdrouter worker` settles and reconciles; `bdrouter serve` does both and is for development |
| Before staging | Core refuses development passwords outside development. In Compose, the gateway has a database network of its own |
| Gateway settings | The plugin that crashed the gateway is off; a full queue refuses requests; a new lint rule checks the timeouts |

Not built, because it belongs elsewhere: cancelling on a disconnect (OD-02), hold shrinking, refunds, top-ups,
embeddings, accounts, rate limits, and any function for staff.

## 3. Defects that the review found

Two reviews read the finished code and tried to break it. The suites had passed before. Every repaired defect below has a
test that fails without the repair. For number 7, found by reading, it is a unit test of how errors are sorted, not of the
whole path.

| # | Defect | Effect without the repair | Test |
|---|---|---|---|
| 1 | A worker with an outdated claim could release a request that the serving process had just parked for charging | A served request was free | `TestStaleClaimLosesAgainstDefer` |
| 2 | Three requests that the database refuses for good ended the whole round of the worker or the sweeper | Holds of other customers stayed open | `TestRequestsThatCannotBeClosedBlockNoOthers` |
| 3 | Three unreadable gateway records counted as "gateway away" | Usage behind them was not charged; the search never ended | `TestUnreadableRecordsBlockNoOthers` |
| 4 | A balance checkpoint could be cut at a wrong place | False alarm on correct books | `TestNoCheckpointBetweenIDsOutOfOrder` |
| 5 | Two workers could block each other on the same API keys | A failed batch, repeated a minute later | `TestKeysAreLockedInOrder` |
| 6 | A run that was stopped at its start could stay "running" | A wrong entry until the next full run | `TestStopWhileARunBegins` |
| 7 | A missing ledger account or price counted as a short outage | Ten seconds of useless repeats | `TestTransient` |
| 8 | The end of a stream waited for the renewal of the hold | A complete answer was held back for seconds when the database was slow | `TestStreamEndsForTheCustomerBeforeItIsSettled` |
| 9 | A customer who left on the last event was recorded as "cancelled" | Wrong history; the charge was right | The same |

Two gaps were closed as well. R2 now compares each closed hold with its request and its usage record
(`hold_request_mismatch`). A model that reasons for a long time without sending text no longer counts as silent
(`TestProgress`).

**Found and left as it is:** the order of worker and sweeper after an outage (P2-06), and one misleading error line in the
log when a customer leaves at a certain moment.

## 4. Test results

The final run on the code of this report, on a developer machine, on 2026-12-24 from 18:24 UTC.

| Command | Result |
|---|---|
| `make lint` | Pass, no finding in both modules |
| `make test` | Pass |
| `make arch-check`, `make bifrost-lint` | Pass |
| `make web-check`, `make api-client-check` | Pass |
| `make vuln-check` | Pass, no known vulnerability |
| `make test-integration` | Pass, all packages, with the race detector; settlement took 151 s |
| `make test-adapter` | Pass, 14 of 14 cases against the pinned gateway |
| `make test-contract` | The command succeeds. 15 tests pass, 10 fail with a recorded disposition (section 6) |
| `make test-e2e` | Pass, in 513 s: 25 fault cases, 14 streaming cases, 9 cases of the walking skeleton |
| `make dev-check` | Pass, all 140 checks |
| `ci.yml` on GitHub | Pass for the pull request at commit `c5d3784`: run 51645984018, all nine jobs at the first attempt. The secret scan passed too. Neither has run for later changes of the documents |

The tests of the reconciliation package passed three further times in a row after the last change to it. Not part of the
final run: `make images` and `make secret-scan`. The end-to-end and the environment tests used a small local
addition to the Compose file, which lets image builds pass the proxy of this machine; it is not in the repository.

Which test of the billing design is covered, and which is not, is in
[section 13.5](./BILLING_DESIGN.md#135-tests-required) of the billing design. Open are T5 to T9, which need
refunds, top-ups or hold shrinking. T12 (loss of the cache under load) and T14 (arithmetic) are covered in part.

## 5. One busy wallet (T16)

How many requests can one customer send at the same time, when each one locks the same wallet? `make measure-wallet` does
nothing but reserve, start and settle, 5 seconds per row, without an AI model in between.

| Parallel workers | One wallet, requests/s | 64 wallets, requests/s | One wallet, time to reserve: median / slowest 1% |
|---|---|---|---|
| 1 | 161 | 170 | 1.6 / 2.8 ms |
| 8 | 266 | 549 | 10.9 / 23.7 ms |
| 32 | 242 | 512 | 60.5 / 108 ms |
| 128 | 226 | 495 | 244 / 480 ms |

These rows use 4 database connections, the default on this machine. With 48 connections one wallet did not get faster,
but slower: 147 requests/s with 32 workers, and 543 ms for the slowest 1%.

**These numbers describe a small sandbox** with 4 processors, where the test and the database shared one machine. They say
nothing about a real server. They were taken before the last review and not repeated. What can be learned: with 8 workers
or more and the default connections, one wallet reached about half of the total of many; more connections do not help
it; and no request failed. Whether that is enough depends on the target scale (OD-15).

## 6. Gateway contract tests

The gateway is the same as in Phase 1: Bifrost v2.9.2, digest `sha256:1d0a243b…`, unmodified. All 25 tests have a
result: **15 pass, 10 fail.** The failed tests contain 19 deviations, each with a recorded consequence: 4 were agreed in
advance and **15 are proposals that await your approval.**

**The only change since Phase 1 is CT-13, which now passes.** An answer with a negative token count no longer ends the
gateway, because the plugin that caused it is switched off. The defect itself is still in the product, and the test shows
that it returns when the plugin is on. Nothing was reported to the Bifrost project. The other results are in
[section 2](./PHASE1_REPORT.md#2-contract-results) of the Phase 1 report.

## 7. Working defaults and what they mean for money

You asked on 2026-12-24 to go on without waiting. The recommended values were therefore built, each easy to change.

| Situation | What happens now | Who bears the cost |
|---|---|---|
| Customer leaves during an answer | The answer is finished and charged in full, up to the output limit | Customer |
| Complete answer without token counts, or with impossible ones | Charged with the provider's usage from the gateway's record, otherwise by an estimate. An estimate never exceeds the hold | Customer. An estimate can be too high or too low |
| Reported output above the limit that Core sent | Not charged. The hold is kept for a person, and ends uncharged after 20 minutes, because no staff function exists | BDRouter |
| Provider breaks a stream | Free, even when the gateway reports the usage with the error. Usage that had already arrived in the stream is charged | BDRouter; customer in the second case |
| Gateway ends a silent stream | The usage that it reports is charged, also an estimate, which never exceeds the hold. Free if the stream never began | Customer |
| Core dies, or loses the answer | Charged only with usage that the provider reported, and never by an estimate | Customer with proof, otherwise BDRouter |
| Usage costs more than the hold | Charged in full; the wallet can fall below zero and is then blocked | Customer; BDRouter if the debt is never paid |

**The same event can cost different amounts,** depending on whether Core survived it. That is the least satisfying part of
the present rules. P2-05 to P2-07 ask you about it; the full list is in
[section 8](./BILLING_DESIGN.md#8-charging-policy) of the billing design.

## 8. Open owner decisions

Every recommendation is a proposal.

### 8.1 Needed to close Phases 1 and 2

No row prevents the building of Phase 3. By the rules of the roadmap, however, a phase starts after the review of
the one before it, and these answers are what the review has to give.

| Id | Question | Recommendation |
|---|---|---|
| P2-01 | OD-02: a customer disconnects. Finish and charge, or cancel and estimate? | Finish and charge, as built. Allow cancelling later for single models, after a check with the real provider |
| P2-02 | OD-03: the charging policy as a whole | Accept the table of the billing design, with your answers to P2-03 to P2-07 |
| P2-03 | Q19: an output above the limit is not charged automatically | Accept. One faulty answer could otherwise charge an absurd amount. Build the staff function for these cases before the private beta |
| P2-04 | Q22: impossible token counts are treated as missing ones | Accept. The customer did get an answer, and the charge cannot exceed the hold |
| P2-05 | Q23: a stream that the provider breaks is free, but after a crash of Core the worker charges it when the usage is known. Which rule? | Free in both cases. The customer received half an answer through no fault of their own |
| P2-06 | Q24: after a long outage the sweeper can end a hold before the worker has charged the estimate. Leave the request to the worker for one more round? | Yes. It is a small change and avoids giving complete answers away |
| P2-07 | Usage that is lost after a fault of BDRouter is not charged, although the customer may have the whole answer | Accept, and watch how often it happens: each case opens an item |
| P2-08 | P1-01: an output limit below 16 tokens becomes 16 | Accept, and show the applied value, as now |
| P2-09 | P1-02: the gateway stores the text of provider errors and the names of called functions | Accept with the four conditions of the Phase 1 report, before real customer data |
| P2-10 | P1-04: the gateway's configuration file stays the authority, with extra rules | Accept |
| P2-11 | P1-08: how Core reads the gateway's errors; Core refuses settings that the gateway silently removes for reasoning models | Accept. The first part is built, the refusal belongs to Phase 4 |
| P2-12 | P1-05, P1-06 and the queue: crashing plugin off, one key per provider, a full queue refuses requests | Accept all three. The sizes (1,000 running, 1,000 waiting) are untested. Report the defect to the Bifrost project; that needs your consent |

### 8.2 Needed before the first staging environment

| Id | Question | Recommendation |
|---|---|---|
| P2-13 | OD-11: hosting target and region | Decide when a first idea of the scale exists. Staging needs no provider account and no public address |
| P2-14 | P1-07: the platform waits at least 7 min 45 s before it kills Core and 5 min 40 s for the gateway, and restarts the gateway with an alert | Make it a condition for the choice of host. Otherwise every update can cut running requests |
| P2-15 | Where does BDRouter keep its own copy of the gateway image? | `ghcr.io/<repository owner>/bdrouter-bifrost`, private |

### 8.3 Useful now, needed later

| Id | Question | Recommendation | Needed |
|---|---|---|---|
| P2-16 | OD-10: licence, and whether the code stays public | A business and legal choice; none is recommended. **There is still no licence file.** Decide now: the repository is public | Before a public launch |
| P2-17 | OD-07 and OD-13: providers, models, and how they are paid from Bangladesh | Start now. It has the longest lead time, and only a real account can close the largest gap of both reports | Before any real model |
| P2-18 | OD-15: target scale | A rough number is enough to judge section 5 and to size a host | Phase 9; useful for OD-11 |
| P2-19 | P1-03: a filter in front of the gateway that lets only the needed routes through | Build it | Before the first built-in provider |
| P2-20 | P1-09: a limit on the number of messages per request | Yes, enforced while the request is read | Before customers have keys |

Before real customers, though not for the building of Phase 3, OD-12 (email), OD-14 (retention, privacy) and OD-17 (who
approves) are needed as well. The full list is in [section 8](./DEVELOPMENT_ROADMAP.md#8-owner-inputs) of the roadmap.

## 9. Known limits

- **Staff cannot act yet.** Nobody can charge or free a hold that waits for review, or close a finding of R1 or R2.
- **Alerts reach nobody.** They are log lines and counters. With the plugin off, the gateway has no figures of its own.
- **No limits per customer.** One customer can open any number of streams, and one stream that nobody reads can take about
  8 MiB of memory. Rate and concurrency limits are part of Phase 3.
- **Clocks must be synchronised.** A server that is more than 10 minutes behind can cause false findings until the next
  daily run. Charges are not affected. Core does not check this.
- **`serve` holds the gateway's admin credential** next to the public API. It is for development; staging has to run `edge`
  and `worker` apart. No Compose file for that exists.
- **The gateway's log can be lost** in a crash, or together with the database. A request that
  Core could not settle at once then ends uncharged, or by an estimate where the rules allow one.
- **Working values without a load test:** 90 s of silence, 30 s and 4 MiB for a slow customer, and the queue sizes.
- **The age of the exchange rate is not checked** (`fx_max_age`), and no staff function changes a setting.
- **The monthly tables end with December 2027.** The job that creates new ones is not built.
- **Two smaller test gaps.** No test of its own shows that a charge never falls when a token count rises, and a stream
  that falls silent right after the provider's headers is answered with 502, not with 504, because the gateway does not name
  the reason. A provider that sends nothing at all gives 504.

## 10. Recommendation for the next phase

**Next is Phase 3, identity and access:** customer accounts, API keys, rate limits, staff login, approvals and the audit
log. Its plan is in [section 5.2](./DEVELOPMENT_ROADMAP.md#52-phase-3-identity-and-access) of the roadmap, with what Phase 2
changes in it.

1. **Keep the pipeline green.** It is green for this code on the pull request. It has to pass again for every later commit.
2. **Review** both reports and answer P2-01 to P2-12. That closes Phase 1, after the merge and a green run on `main`,
   and Phase 2 with the staging milestone carried forward.
3. **Apply the answers** that differ from the working defaults. P2-05 and P2-06 need a small change of code as recommended.
4. **Start Phase 3 with the rights in the database** (each approval counts once, the owner of a key cannot change) and with
   the limits per customer. Accounts and staff functions rest on the first, and the open streams need the second.

If your request to go on without waiting also covers Phase 3, it can start now on the same working defaults. The
price is that a different answer changes code that more parts then use.

**What could still change the picture** is the same as after Phase 1: the behaviour of real providers. A small account with
one provider would answer more than any further test against the mock.
