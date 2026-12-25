# BDRouter — Phase 4 Report

| Field | Value |
|---|---|
| Status | For owner review. Nothing marked "working default" in this report is approved |
| Phase | 4 (catalog and pricing) |
| Date | 2026-12-25 |
| Code | Commits `ebef56a`, `e9b3a22`, `6fa54bc` and `0331945`, on top of `72880dd`, plus three small repairs of a third look, which are committed together with this report |
| Related | [PRD](./PRD.md) · [ARCHITECTURE](./ARCHITECTURE.md) · [DATABASE_SCHEMA](./DATABASE_SCHEMA.md) · [API_SPECIFICATION](./API_SPECIFICATION.md) · [BILLING_DESIGN](./BILLING_DESIGN.md) · [SECURITY](./SECURITY.md) · [DEVELOPMENT_ROADMAP](./DEVELOPMENT_ROADMAP.md) · [PHASE3_REPORT](./PHASE3_REPORT.md) |

## Summary

Phase 4 asked one question: who decides what is sold, and at what price? Until now the only model, its prices and the exchange
rate came from the development seed.

**Staff now manage all of it, and the system refuses the dangerous steps.** A model can be sold only after a test call
through the gateway has passed, and after a person has confirmed that its usage report and its output limit can be trusted.
Every price and every exchange rate has an approved request behind it. A large change, a first price, and a list price or rate
that creates or enlarges a loss need two people. Without a valid price or rate a request is refused, and no money is set aside.

**Phase 4 is built, but not closed.** Each of the ten exit criteria is covered by tests, against the mock provider and on one
machine. Your review is still missing, with OD-01 and OD-09 in it. Phases 1 to 3 still wait for it as well.

**What you should know before you read on:**

- **No real provider was used.** All models, prices and rates are examples. The test with a real provider (CT-17) is open.
- **One person alone can sell nothing new.** A first price needs a second person, and there is no exception for a single
  operator.
- **The alarm on provider cost only alerts.** It stops nothing, and no alert reaches a person yet.
- **The rule of two people is one of Core.** Whoever holds the staff password of the database can go around it.
- **A few forms of a chat request stay closed,** because the gateway changes them without saying so (section 6).
- **Every number is a guess to start with.** Nothing was tested under load.
- Nothing is deployed. There is no staging, provider, domain, payment gateway or customer.

**Recommendation:** answer the questions of [section 7](#7-working-defaults-that-await-you) and
[section 8](#8-open-owner-decisions), then go on to Phase 5. It can be built without a payment gateway
([section 11](#11-recommendation-for-the-next-phase)).

**Route:** the link from a model that customers see to the model of a provider. **Probe:** a small test call through the gateway on
one route. **Drift check:** the same call, repeated for every active route. **Guard rail:** the size of a price change
above which a second person is needed. **Drain mode:** new requests are refused while the running ones finish. **List price:**
what customers pay in USD, before the exchange. Other words are used as in the [Phase 3 report](./PHASE3_REPORT.md) and those
before it.

## 1. Exit criteria

The criteria are those of [section 5.3](./DEVELOPMENT_ROADMAP.md#53-phase-4-catalog-and-pricing) of the roadmap. Paths are below
`apps/core/internal`, unless they begin with `migrations` (below `apps/core`), `tests` or `scripts`. The end-to-end tests are in
`tests/e2e/catalog_test.go`. The runs are in section 5.

| # | Criterion (shortened) | Evidence | Status |
|---|---|---|---|
| 1 | No active route without a passed probe, no active model without the activation rule | `migrations/catalog_integration_test.go`: `TestARouteStartsOnlyWhenItIsFit`, `TestAModelStartsOnlyWithAnActiveRoute`, `TestWithdrawalAndActivationAtTheSameTime`, `TestAnOutputCapIsWithdrawn`. `backoffice`: `TestTheLifeOfAModel`. `admin`: `TestStaffPutAModelIntoTheCatalog` | Met. The database itself refuses |
| 2 | The database refuses price or rate versions that overlap | `migrations/schema_integration_test.go`: `TestVersionsNeedAnApprovedRequestOfTheRightKind`, `TestAPlannedVersionIsWithdrawn`. `pricebook`: `TestTwoApprovalsAtOnce`, `TestVersionsFollowEachOther` | Met |
| 3 | A change beyond the guard rail needs a second person, also while only one exists. Every version has its approved request | `pricebook`: `TestTheGuardRailOfOnePerson`, `TestSmallStepsDoNotAddUp`, `TestWhatAlwaysNeedsASecondPerson`, `TestBelowCost`. `control`: `TestARaiseNeedsTwoPeople`. `admin`: `TestRaisingTheGuardRailTakesTwoPeople`. `migrations`: `TestVersionsNeedAnApprovedRequestOfTheRightKind` | Met. The database checks that an approved request exists, Core checks who had to approve it |
| 4 | Missing or old price or rate: 503 `pricing_unavailable`, nothing reserved | `inference/parameters_integration_test.go`: `TestWithoutAPriceNothingIsHeld`, `TestARateGetsTooOldWhileARequestRuns`. `pricing`: `TestNoPriceWithoutEveryVersion` | Met |
| 5 | A request keeps the prices of its reservation | `TestPricesChangeDuringAStream`: two people change both prices and the rate during a stream. The stream is charged at the old ones, the next request at the new ones | Met |
| 6 | Drain rehearsal: a gateway change by restart, and no running request fails | `TestDrainRehearsal`, two rounds on the whole stack: once with waiting for quiet, once with a restart during a stream. `control`: `TestRequestsAroundTheSwitch`, `TestAReservationThatIsNotCommittedYet`. `inference`: `TestDrainMode` | Met, with single streams and not under load |
| 7 | The drift check finds a route whose model is gone from the gateway | `TestDrainRehearsal/the_drift_check`. `tests/adapter`: `TestAdapter/RouteRefusals`. `gatewaywatch`: `TestARouteThatTheGatewayLost` | Met |
| 8 | The public catalog has only active, public models; `GET /v1/models` only what the key may use | `inference`: `TestTheListIsWhatChatServes`. `catalog`: `TestListed`. `management`: `TestPublicCatalog` | Met. A deprecated model is in no list, but still served to whoever names it |
| 9 | The spend alarm fires for charged and absorbed cost, with probes and checks in the sum | `gatewaywatch/spend_integration_test.go`: `TestTheSpendAlarm`, `TestChargedAndAbsorbedCostTogetherAreAboveTheLevel`, `TestCostThatWaitsForSettlement`, `TestReleasedRequestsStayInTheAlarm`. `tests/adapter`: `TestAdapter/PlatformCalls` | Met, with seeded cost |
| 10 | The worker runs a probe that staff requested; the staff process cannot reach the gateway | `TestProbeInTheSplitProcesses`. `scripts/check-dev-stack.sh` checks which process reaches the gateway | Met |

## 2. What was built

| Part | Content |
|---|---|
| Catalog | Staff create and change providers, provider models, models and routes. The rule about what may serve a customer is in the database. When something that a route rests on is withdrawn, the route stops in the same moment |
| Prices and exchange rates | Requests with a review: old and new value, size of the change, lowest margin, sale below cost, and why a second person is needed. A version can be planned, and a plan withdrawn before it begins. A version that has begun changes only its end |
| Guard rail | Compared with the last version that two people approved, so small steps do not add up |
| Probes and drift check | Staff request a probe, the worker runs it. Every 15 minutes the worker tries all active routes and compares settings of the gateway that a restart does not repair |
| Output limit | One proven answer above the limit stops all routes of that provider model. A person has to verify the limit again |
| Spend alarm | Every minute, the cost of the last hour for each provider, with probes, checks and requests that nobody has settled yet |
| Drain mode | A switch for the restart of the gateway. The console says when nothing uses the gateway any more |
| Settings | Ten, changed in the console. Before, only a migration could change them |
| Customer side | Public list of models and providers, `GET /v1/models`, and the chat settings: tools, JSON answers, images, reasoning effort. Each works only where the catalog allows it and a contract test has shown that the gateway passes it on |
| Staff console | Screens for the catalog, prices, rates, settings, gateway and a daily review |
| Database | Migrations `0018` and `0019`. A role of its own for the worker, `bdrouter_worker`: a customer process can no longer remove or change what the checks of the books find. Limits of connections for every role |

Not built, because it belongs elsewhere: customer pages, top-ups, refunds, any change of a wallet by staff, usage figures,
embeddings, and any change of the running gateway configuration by Core.

## 3. The first review

Five reviews read the finished code and tried to break it: money, access and database, chat requests, operation, staff
console. The test suites had passed before. **They made 24 findings: 2 high, 10 medium, 12 low.** All were
confirmed. Commit `6fa54bc` closes all of them, and two weaknesses that were known before the review. For two of the 24 the
promise in the API contract was corrected and not the behaviour. The ones that matter most:

| # | Defect | Effect without the repair | Test |
|---|---|---|---|
| 1 | A sale below cost was looked for only on active routes and only at the moment when a change begins | One person could start a new model at a loss, or stop a route, lower the price and start it again. Nobody was told | `TestTheFirstPricesOfAModel`, `TestOnePersonDoesNotStopARouteToSellBelowCost`, `TestAPlannedLossNeedsASecondPerson`, `TestARouteThatWouldLoseStartsOnlyWhenTwoPeopleAgree` |
| 2 | One half of a planned change could be withdrawn without a warning | The higher cost came, the higher price did not | `TestAWithdrawalThatLeavesALoss` |
| 3 | The approver of a first price saw a margin of 20 % although the provider also charged a fee that customers did not pay | A loss was approved as a gain | `TestMargin`, `TestTheFirstPricesOfAModel` |
| 4 | The gateway writes some numbers in tool definitions longer than Core counted them | The charge could be above the hold | `TestTheHoldCoversTheNumbersThatTheGatewayWrites`, CT-29 |
| 5 | The hold ignored a cached-read price above the input price | The same | `TestTheChargeIsNeverAboveTheHold` |
| 6 | Any database role, also the read-only one, could make the staff processes wait without an end | No probe, no approval, and in the end no staff access | `TestNoOtherRoleHoldsUpTheProbes`, `TestStaffDoNotWaitForeverForTheEdge` |
| 7 | The spend alarm forgot the possible cost of lost answers after about 10 minutes | A runaway cost could stay below the level | `TestReleasedRequestsStayInTheAlarm` |
| 8 | A person could verify a provider model that had changed since they read it | An output limit that was just disproved counted as verified again | `TestAVerificationHoldsForWhatWasRead` |
| 9 | A number that is too large in a JSON schema reached the gateway | A mistake of the customer looked like a fault of the platform and raised an alert | `TestNumbersInTheSchemaOfAnAnswer`, CT-29 |
| 10 | The console showed a wrong unit for exchange rates, an old state after a change, and "Go back" while a change was already running | A person could decide on wrong information | Tests in `apps/admin/src/catalog.test.ts`, `prices.test.ts`, `operations.test.ts` |

The reviewers also looked for ways around the guard rail and the second person, for a wrong charge, for rights that a database
role should not have, for ways to crash the reading of a request, and for chat settings that get lost on the way. Apart from the
findings they found none.

## 4. The second review

Two reviews read the repaired code again: prices and database, and running system and console. **They made 10 findings, 1 medium
and 9 low. All 10 were confirmed and are repaired.** The proofs failed before the repair.

| # | Defect | Severity | Closed by |
|---|---|---|---|
| 1 | Putting off a planned price, cost or rate left the time in between unexamined. An active route could sell below cost until the new date, and the approvers were not told | Medium | One rule now judges from the earlier of the two dates: `TestAPlanThatIsPutOff`, `TestThePriceOfAStoppedRouteWhenAPlanIsPutOff` |
| 2 | A change that takes a plan away was compared with the present version and not with the plan | Low | The same rule: `TestAChangeThatReplacesThePlanOfAStoppedRoute` |
| 3 | Two withdrawals at the same moment did not see each other, and a loss that only both cause was not reported | Low | They now wait for each other: `TestTwoWithdrawalsAtOnce` |
| 4 | The review said "below cost" without naming the stopped route that loses | Low | The review names it, and says for which routes an approval confirms the price: `TestTheReviewNamesTheRouteThatLoses` |
| 5 | A larger loss on an amount that is free for customers did not count as larger | Low | `TestAFreeAmountThatCostsMore`, `TestMargin` |
| 6 | The result of an old probe replaced that of a newer drift check. The first review had closed only the other direction | Low | `TestAnOldProbeDoesNotReplaceANewerCheck` |
| 7 | Renaming a provider while it is being disabled hid that the disabling was refused. The first repair had caused this | Low | Tests in `catalog.test.ts` |
| 8 | After a lost answer the console said "Nothing was changed" about a change that was made | Low | The same |
| 9 | Old values were called "the values of now" when reading the new ones had failed | Low | The same |
| 10 | A reading that hangs blocked the next question, for example how to end drain mode | Low | `catalog.test.ts`, `operations.test.ts` |

**A third look read only these last repairs.** It compared the rules about loss with an independent calculation: 750 random catalogs
and 484 withdrawals, without a difference. It found two low defects in the console, both caused by the repairs: a page compared a change
with old values, and the question about disabling a provider came back by itself. Both are repaired, with tests in
`catalog.test.ts`. So is a repeated alert about a route: `TestAnOldCheckDoesNotEndTheAlertOfARoute`. **Nobody but the tests has
checked these three.**

**Found and left as it is:** when a loss is planned, a stopped route may have to wait until the plan begins, or until two people
approve the price again. That is the safe side.

## 5. Test results

The final run, on commit `0331945` and on a developer machine. After it came the three small repairs named at the end of section 4;
`make lint`, `make web-check` and the integration tests of `gatewaywatch` passed again with them, and the other commands were not repeated.

| Command | Result |
|---|---|
| `make lint` | Pass, 0 issues |
| `make test` | Pass |
| `make arch-check` | Pass |
| `make bifrost-lint` | Pass |
| `make vuln-check` | Pass, no known vulnerability |
| `make web-check` | Pass |
| `make api-client-check` | Pass |
| `make test-integration` | Pass, all packages with tests, 563 s |
| `make test-contract` | Succeeds, 356 s: 16 tests pass, 11 fail with a recorded consequence (section 6) |
| `make test-adapter` | Pass, 150 s |
| `make test-e2e` | Pass, 682 s |
| `make dev-check` | Pass, 302 s |

**Earlier runs.** All twelve commands succeeded on 2026-12-25 on the code before the first review. After each round of repairs only
the parts that had changed were run again, until the final run above. `make test-contract` succeeds when every deviation is a
recorded one; it does not mean that every test passes (section 6).

**The pipeline had not run for Phase 4 when this was written.** `ci.yml` runs on pull requests and on `main`; the pull request shows its result. Its last run on `main`
([51767722659](https://github.com/rtlbd/bdrouter/actions/runs/51767722659), 2026-12-25) passed, for the state before this phase. The
secret scan runs on every push and passed for `6fa54bc`.

The end-to-end, contract, adapter and environment tests use a small local addition to the Compose file, which lets image
builds pass the proxy of this machine; it is not in the repository.

**What no test shows:** behaviour under load; a real provider; how many tokens a real provider counts for tools, schemas and
images; a browser test in the repository. The console was tried once in a browser against the real Admin API and the gateway,
from an empty catalog to an active model, before the reviews changed it.

## 6. Gateway contract tests

The gateway is the same as before: Bifrost v2.9.2, digest `sha256:1d0a243b…`, unmodified. 30 tests are defined, and 27 are in the
suite. The other three wait: CT-15 (load), CT-16 (customers' own keys), **CT-17 (real providers)**.

**16 pass, 11 fail with a recorded consequence.** The 11 contain 28 deviations: 4 consequences were in the design before the test, **24 are
proposals that await your approval**. The outcome of the 25 older tests is that of Phase 2. New are CT-30, which passes, and
CT-29, which fails. The final run confirms these counts.

| Failing test | What the gateway does | Consequence (`tests/contract/dispositions.json`) | Question |
|---|---|---|---|
| CT-06, CT-18 | An error does not say whether the provider or the gateway caused it | Core works it out from the status and other fields. In doubt the customer is not charged | P2-11 |
| CT-09, CT-26 | A stream that ends on a time limit reports its usage or its status only in part | Core reads the usage from every error. Without usage the hold is released and BDRouter bears the cost. The part about the missing usage was in the design before the test | P2-11 |
| CT-10 | A second request with the same id can overwrite the record of the first | Core never uses an id twice. In the design before the test | — |
| CT-12 | A refused platform key shows as another error; every further key allows a further call | Both forms are a platform fault; one key for each provider at first | P2-11, P2-12 |
| CT-14 | One side door stays open once the built-in provider `openai` is declared | A filter in front of the gateway is needed before that. Not built. In the design before the test | P2-19 |
| CT-20 | An output limit below 16 becomes 16. Four settings are removed for reasoning models | Core raises the limit itself and says so. It refuses `temperature` and `top_p` where the catalog does not allow them, and `logprobs` and `top_logprobs` always | P2-08, P2-11 |
| CT-21 | The configuration file does not restore everything after a restart | Operating rules, a repeated test call, and the drift check, which is built now | P2-10 |
| CT-22 | Text of provider errors and names of called functions are stored | Accept with conditions. **It now matters more:** Core forwards tools, so such names occur | P2-09 |
| **CT-29** (new) | Four values of `reasoning_effort` are replaced by others: `none`, `minimal`, `xhigh`, `max`. A forced tool choice is removed for some model names. Nothing is reported | These forms stay closed for every model: the customer gets a clear 400 and not another behaviour | P4-14, P4-15 |

What passed CT-29 and CT-30: tools, also in streams, the schema of an answer, images, and the efforts `low`, `medium` and `high`
arrive with the same meaning, at a custom provider and at the built-in `openai`. All of it was answered by the mock.

## 7. Working defaults that await you

None of the choices below has been approved. Each can be changed later; the last column says what I recommend.

| Id | What is built | Effect | Recommendation |
|---|---|---|---|
| P4-01 | The guard rail is 5 %, measured for each value apart | While only one staff user is active, that person can change a price or a rate by up to 5 % alone. As soon as there are two, every change needs both. For a price that is cost plus a mark-up, three such steps together move the charge by up to 15.8 % (calculated) | Accept. Lower it when a second person is always there |
| P4-02 | Raising the guard rail or the daily total of a single operator takes two people. Lowering them takes one, and so does every change of the maximum age of the rate and of the alarm level | Nobody can widen their own limit and then use it. The last two only raise an alert | Accept, and let two people decide about the other two as well once real money is handled |
| P4-03 | A first price, another way of pricing, an amount that appears, disappears or is zero, and the replacement of a plan always need two people | With a single staff user no new model can be sold. That person cannot move a model that has a price to another provider either | Accept. Name the second person before real prices exist (OD-17) |
| P4-04 | A list price or rate that makes a loss, or a larger one, needs two people. They may approve it: it is a warning, not a ban | A deliberate loss, for example an offer, stays possible | Accept |
| P4-05 | A single staff user can record a higher price of the provider within the guard rail, even when it causes a loss. An alert is raised | The cost is a fact, and holding it back would hide the loss | Accept |
| P4-06 | One person can withdraw a planned version until a minute before it begins | A mistake can be stopped at night. The old price then goes on; staff are alerted when that means a loss | Accept |
| P4-07 | A price can be planned up to 90 days ahead, a rate 24 hours | A rate that is planned long ahead is a guess | Accept |
| P4-08 | An exchange rate is valid for 168 hours. After that every request is refused | Somebody has to renew the rate every week, or sales stop. **Nothing warns before**; the console shows the age | Accept the refusal. Build the warning before the private beta, and set the period with OD-01 |
| P4-09 | The spend alarm: 20 USD for each provider in an hour, and it stops nothing | It is loud for the rest of the hour after a series of lost answers, also when the provider billed nothing | Accept until real traffic shows how often it is wrong. Then decide about an automatic stop |
| P4-10 | One proven answer above the output limit stops all routes of that provider model, for all customers | One wrong report of a provider ends the sale until a person has looked | Accept: a hold is no upper bound any more in this case |
| P4-11 | A route that fails the drift check raises an alert and stays active. The check runs every 15 minutes. A passed probe counts for one hour, and staff can request 60 an hour | Customers can get errors until somebody acts, but a short fault does not take a model out of sale | Accept |
| P4-12 | One person, with a reason, says that the usage report and the output limit of a provider model are verified | Core cannot see whether the test with the real provider was run | Two people before the first real model |
| P4-13 | Tools, schemas and tool results are set aside with one token for each byte, images with one number for each model that staff enter | The hold can be several times too high, and is given back at the end. Tokens per minute are not given back | Accept, and measure with the first real provider |
| P4-14 | The reasoning efforts `none`, `minimal`, `xhigh` and `max` are closed for every model | Customers cannot switch reasoning off | Accept until a real model needs one |
| P4-15 | A forced tool choice is closed for every model | Some programs depend on it. The proposal of CT-29 would open it, except for models with the names concerned | Accept the proposal, and check the name by hand when a model gets this ability |
| P4-16 | A private model is served to nobody and looks like an unknown one | Models for single customers do not exist yet (API-Q12) | Accept |
| P4-17 | The public catalog shows prices in USD, without the exchange rate. It has no limit for each address; it answers from memory | A customer cannot compute the price in BDT before using the service (API-Q13, API-Q29) | Show the rate, or a price in BDT, with the customer pages of Phase 5. Put the limit in the reverse proxy (OD-11) |
| P4-18 | A deprecated model is still served but in no list | Nobody is told that it will end (API-Q23) | Decide on a notice period before the first model is withdrawn |
| P4-19 | Names that customers or the gateway use never change: the short name of a model or provider, the name of the provider in the gateway, the model id at the provider | A typing mistake means a new entry, and the wrong name stays used | Accept |
| P4-20 | Drain mode: only an owner switches it. Customers are told to try again after 30 seconds. It never ends by itself | If somebody forgets it, all customers stay refused. The console shows it on every page | Accept |
| P4-21 | Limits of one request: 128 tools, 128 tool calls in a message, 16 images, 32 levels in a schema, 64 characters for the id and the name of a tool call | It is not known whether real providers use longer ids. A customer could then not send such an answer back | Accept, and check it with CT-17 |
| P4-22 | The worker has a database role of its own. It goes further than the role for staff that P3-16 proposed | One more password to keep. Customer processes can still change a balance, but can no longer remove what the checks find | Accept |

## 8. Open owner decisions

Every recommendation is a proposal.

### 8.1 Needed to close Phases 1 to 4

| Id | Question | Recommendation |
|---|---|---|
| OD-01 | Is the wallet in BDT, and who sets the exchange rate and its margin? | BDT, as built: staff enter the rate with its source and a margin. Finance and law have to confirm it. Decide P4-08 with it |
| OD-09 | What does "marketplace" mean beyond a public list of models? | A list of models that BDRouter operates alone, as built |
| P4-01 to P4-22 | The table above | Accept, with the changes named for P4-02, P4-08, P4-12, P4-15 and P4-17 |
| P2-01 to P2-07 | OD-02 and OD-03: who pays when something goes wrong. Phase 4 did not change these rules | As in [section 8.1](./PHASE2_REPORT.md#81-needed-to-close-phases-1-and-2) of the Phase 2 report. **P2-05 and P2-06 need a small change of code; decide them before customers bring money** |
| P2-08 to P2-12 | The proposals of Phase 1 on the gateway | Accept, with the conditions named there. P2-09 has to be answered before a real model gets tools |
| P3-01 to P3-17 | The working defaults of Phase 3. P3-16 is done | As in [section 7](./PHASE3_REPORT.md#7-working-defaults-that-await-you) of the Phase 3 report |

### 8.2 Needed soon

| Id | Question | Why now | Recommendation |
|---|---|---|---|
| OD-17 | Who approves? | No new model can be sold without a second person (P4-03), and Phase 5 brings approvals of money | Name a second person. An account made in the console can approve after 7 days |
| OD-07, OD-13 | Which providers and models, and how are they paid from Bangladesh? | The longest lead time. Everything about the gateway rests on a mock | Start now, with a small account |
| OD-10 | The licence, and whether the code stays public | **There is still no licence file**, and the repository is public | A business and legal choice; none is recommended |
| OD-11 | Hosting target and region | Staging, the delivery of alerts, the filter in front of the gateway and the limits of a reverse proxy wait for it | Decide when a first idea of the scale (OD-15) exists |

Before real customers, OD-12 (email) and OD-14 (how long data is kept, privacy) are needed as well. The full list is in
[section 8](./DEVELOPMENT_ROADMAP.md#8-owner-inputs) of the roadmap.

## 9. Known limits

- **A customer process that is taken over can still change a balance** in the database. The check of the books finds it at its
  next run (every 5 minutes), but does not prevent it. Many false rows made on purpose could crowd out a real finding, because
  one check reports at most 1,000 at a time.
- **The rule of two people is not in the database.** Whoever holds the password of the staff role can insert a price or raise a
  limit without a second person.
- **Alerts still reach nobody.** They are log lines and counters.
- **Nothing warns before the exchange rate gets too old** (P4-08).
- **A wrong but plausible price is not found.** Within the guard rail and above cost nobody notices it. The check of the real
  margin is Phase 6.
- **Three marks of a model are set by hand:** whether it takes `temperature` and `top_p`, a forced tool choice, and which reasoning
  efforts. The gateway decides by the name of the model, and nothing compares the two.
- **Images:** Core does not look at their size. When a provider names no largest number of tokens for an image, images have
  to stay off for its models.
- **The drift check does not see everything:** a stored prompt that lies outside a folder is missed.
- **Two sources of truth stay:** Core's catalog and the configuration file of the gateway. Every change of the file needs a restart
  under drain mode.
- **Rehearsed only in development:** drain mode. The change of the gateway's key is written down, but was not rehearsed.
- **A plain-text question with many digits, or in Bangla or mixed scripts,** can still cost more than its hold, as before.
- **Rows about probes are never deleted.** No period is set (OD-14).
- **Refused requests are not counted** for later figures, as before.
- **Most limits of the Phase 3 report remain:** staff cannot act on money or on a hold in review, an owner can still be two
  people, and the monthly tables end with December 2027. Closed are the common database role, the settings that only a
  migration could change, and the exchange rate without an age limit.

## 10. Upgrade of a development database

Only development databases exist. **After the migrations no model is served until its route has been tested again:** migration
`0018` stops every active route, because no real probe had ever run.

1. Compare the files with `diff .env.example .env`, and copy the two new lines to `.env`: `BDROUTER_WORKER_PASSWORD` and
   `WORKER_DATABASE_URL`. Compose names the variable that is missing.
2. Run `make dev-up`. It creates the new database role, runs the migrations and keeps the data.
3. Run `make seed`. It starts the seeded model again, renews an example rate that is getting old, and prints a new API key.
   When changed prices prevent the start, it prints a warning and still gives the key.
4. A route that you made yourself has to be probed and started in the staff console.

- **If `make dev-up` stops with "migration 0018_catalog changed after it was applied",** the database was made with an earlier state
  of this branch. Run `make dev-reset`, which **deletes the local data**, and then `make dev-up` and `make seed`.
- **A development environment that is older than a week** refuses requests with `pricing_unavailable`, because the example rate is
  too old. `make seed` helps here too.

`TestTheCatalogComesToADatabaseWithRows` (`migrations`) covers the migration of a database with data, and
`TestSeedAfterWorkInTheStaffConsole` (`devseed`) the repair by the seed.

## 11. Recommendation for the next phase

**Next is Phase 5, top-ups, customer console and usage figures.** Its plan is in
[section 5.4](./DEVELOPMENT_ROADMAP.md#54-phase-5-top-ups-console-analytics) of the roadmap, with what Phase 4 changes in it.
Nothing from outside is needed to build it.

| Part of Phase 5 | Without a provider, a domain or a payment gateway |
|---|---|
| Top-up by a claim that staff check against the bank statement | Can be built completely, with test data. The receiving account is needed only for the private beta |
| Customer console: sign-up, keys, wallet, usage, list of models | Can be built completely |
| Usage figures and the notice of a low balance | Can be built. Emails go to the local mail catcher |
| Embeddings | Can be built, against the mock provider |
| Staff function for a hold in review, and the job for new monthly tables | Can be built. Both are proposed for this phase |
| A private beta | **Cannot open.** It needs a provider, a host, email, and most of the open decisions |

The order I recommend:

1. **Let the pipeline of the pull request finish.** It has not seen this code before.
2. **Review** this report, and answer sections 7 and 8.1. OD-01 comes first: Phase 5 puts money into wallets, and their currency
   is hard to change afterwards.
3. **Apply the answers that change code.** P2-05 and P2-06 are the oldest.
4. **Start Phase 5 in the database:** let a balance change only together with its ledger entry, through one function. That
   closes the first limit of section 9, and it is cheapest before the first top-up is written.
5. **Then the top-up claim,** and the staff function for holds in review. The customer pages can follow in any order.

**What could still change the picture** has not moved since Phase 1: the behaviour of real providers. A small account with one
provider would now also check tools, images, and the numbers behind P4-13 and P4-21.
