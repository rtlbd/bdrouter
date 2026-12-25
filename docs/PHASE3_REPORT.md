# BDRouter — Phase 3 Report

| Field | Value |
|---|---|
| Status | For owner review. Nothing marked "working default" in this report is approved |
| Phase | 3 (identity and access) |
| Date | 2026-12-24 |
| Code | Commit `2d7b302`, on top of `e376b92` |
| Later change | 2026-12-25: P3-16 is done. Staff processes have a database role of their own, see [section 5.2 of the roadmap](./DEVELOPMENT_ROADMAP.md#52-phase-3-identity-and-access) |
| Later change | 2026-12-25: Phase 4 is built and closes some limits of section 9: the worker has a database role of its own as well, staff change settings, and the exchange rate has a maximum age. Four kinds of approval exist now. This report is kept as it was; the current state is in the [Phase 4 report](./PHASE4_REPORT.md) |
| Related | [PRD](./PRD.md) · [ARCHITECTURE](./ARCHITECTURE.md) · [DATABASE_SCHEMA](./DATABASE_SCHEMA.md) · [API_SPECIFICATION](./API_SPECIFICATION.md) · [BILLING_DESIGN](./BILLING_DESIGN.md) · [SECURITY](./SECURITY.md) · [DEVELOPMENT_ROADMAP](./DEVELOPMENT_ROADMAP.md) · [PHASE2_REPORT](./PHASE2_REPORT.md) |

## Summary

Phase 3 asked one question: who may do what? Until now one seeded key opened the system, and staff could do nothing.

**Customers and staff now have accounts of their own.** A customer signs up, confirms the email address, creates an API
key and sends billed requests, within limits. Staff log in with a second factor on a separate address, see what their role
allows, and change a customer's limits only with a second person, or alone while no second one exists. Every such step is
kept in an audit log that is checked for alterations. The end-to-end tests no longer use a seeded key.

**Phase 3 is built, but not closed.** Each of the eight exit criteria is covered by tests, against the mock provider and on
one machine. Your review is still missing. Phases 1 and 2 still wait for it as well.

**What you should know before you read on:**

- **Customers have an API, but no pages.** The links in the emails lead to console pages that Phase 5 builds.
- **No email leaves the machine.** Messages go to a local mail catcher, because no email provider is chosen (OD-12).
- **Customer and staff processes share one database role.** Whoever got at the database through the customer side could make
  themselves a staff user. I recommend a separate role before the first real staff account exists (P3-16).
- **Every number is a guess to start with.** No limit was measured under load.
- Nothing is deployed. There is no staging, provider, domain, payment gateway or customer.

**Recommendation:** answer the questions of [section 7](#7-working-defaults-that-await-you) and
[section 8](#8-open-owner-decisions), then go on to Phase 4 (catalog and pricing). It can be built almost completely
without anything from outside ([section 10](#10-recommendation-for-the-next-phase)).

**Edge, api, admin, worker:** the four processes of Core. Edge serves AI requests, api the customers' accounts, admin the
staff, and worker does the background jobs. **Valkey:** the fast store for limits and for keys that were checked a moment
ago. **Single operator:** the only active staff user, who may approve alone. Other words are used as in the
[Phase 1](./PHASE1_REPORT.md) and [Phase 2](./PHASE2_REPORT.md) reports.

## 1. Exit criteria

The criteria are those of [section 5.2](./DEVELOPMENT_ROADMAP.md#52-phase-3-identity-and-access) of the roadmap. Paths
are below `apps/core/internal`, unless they begin with `cmd` or `migrations` (below `apps/core`) or with `tests`. The runs
are in section 4.

| # | Criterion (shortened) | Evidence | Status |
|---|---|---|---|
| 1 | A user of another organization is refused on every endpoint that takes an organization id. The list comes from the OpenAPI file | `management/isolation_integration_test.go`: `TestNoOrganizationPathServesAnotherUser` tries all ten operations with real sessions of two users. The answer is the same 404 as for an organization that does not exist. A new endpoint without a request in this test fails it | Met |
| 2 | The staff permission matrix is tested cell by cell; nothing works without a second factor | `admin`: `TestTheMatrixIsEnforcedCellByCell`, `TestEveryRoleOnEveryEndpointWithRealSessions` (five roles on every endpoint). `staff`: `TestTheFirstLoginSetsUpTheSecondFactor` | Met |
| 3 | A revoked key stops at once, or within the life of the cache. A repeated request never shows a secret again | `cmd/bdrouter/access_integration_test.go`: `TestARevokedKeyStopsAtOnce`; `TestARevokedKeyStopsWithinTheLifetimeOfTheCache` (the message to the cache is lost, and the key ends within 30 s); `TestARepetitionNeverShowsASecret` (all seven operations of both APIs that show a secret) | Met |
| 4 | Without Valkey: lower limits, keys checked in PostgreSQL, no access and no money by mistake | `tests/e2e/access_test.go`: `TestWithoutValkey`, with Valkey stopped and with a Valkey that never answers. Also `TestRequestsWithoutValkey` (`inference`), `TestLimitsWithoutValkey` and `TestThrottleWithoutValkey` (`ratelimit`) | Met. 40 requests at once, not a load test |
| 5 | The audit log verifies against a copy outside the database; an altered row and a rewritten log are found; Core cannot change a row | `audit`: `TestVerifyFindsWhatWasAltered` (changed, removed and added rows, and a log rewritten without a gap). `cmd/bdrouter`: `TestTheWorkerCleansUpAndExportsTheAuditChain`. `migrations`: `TestPrivileges` | Met. The copy is in a development location, as planned until OD-11 |
| 6 | Nobody approves their own request, except a single operator below the daily cap | `approvals`: `TestARequestWaitsForASecondPerson`, `TestWhoMayDecide`, `TestASingleOperator`, `TestTheCapOfASingleOperator`, `TestTheCapHoldsForDecisionsAtTheSameTime`. `admin`: `TestTwoPeopleChangeTheLimits` | Met. The only request that Phase 3 offers has no amount, so the cap is tested below the API |
| 7 | Login and reset are slowed down and answer alike, whether or not the account exists | `management`: `TestAuthAnswersAreTheSameForKnownAndUnknownAddresses`, `TestAuthIsThrottledForKnownAndUnknownAddresses`. `staff`: `TestEveryRefusedPasswordHasTheSameAnswer` | Met for answers and attempts. The code also evens out the time. `TestAnUnknownAccountCostsTheSame` (`platform/crypto`) compares only the time of the password check. No test compares the time of a whole answer |
| 8 | The end-to-end test signs up, confirms by email, creates a key and makes a billed request | The whole suite runs as such a customer. `tests/e2e`: `TestSignUp` checks the account and the charge | Met. Balance, catalog and prices still come from the development seed, as planned |

## 2. What was built

| Part | Content |
|---|---|
| Customer accounts | Registration, confirmed email address, login, password reset and change, sessions, optional second factor with recovery codes. Each customer gets one personal organization |
| API keys | Create, list, change, replace and revoke. The key is shown once. A key can be limited to uses, models, addresses, a rate and an end date. Creating or replacing one needs the password again |
| Limits | Requests and estimated tokens per minute, for each organization and for each key; requests at the same time for each organization; failed keys for each internet address |
| Checked keys | Edge remembers a checked key for at most 30 seconds, so a suspension or a new limit can take that long to arrive. About the balance the entry can only refuse: PostgreSQL decides about the money of every request |
| Staff | Accounts from the command line and from the console, five fixed roles, a mandatory second factor, a listener of their own |
| Approvals | Requests that a second person decides, with the single-operator exception. **One kind is offered: the limits of an organization.** The kinds for prices, exchange rates and money come with the phases that build their effect |
| Audit log | Every staff change, every security-relevant customer action, and staff reads of customer data. The worker checks it and copies its state to a file every 5 minutes. Security events, such as failed logins, are kept apart |
| Staff console | Login, own account, staff, organizations, users, wallets with their ledger, requests, approvals, audit log. It was tried once in a browser (section 4) |
| Database | Migrations `0012` to `0016`. Core cannot move a key to another organization, change a decided request, or use one approval for two postings of a type |
| Processes | `bdrouter api`, `admin` and `staff` work. Each process gets only its own secrets and its own Valkey user. `serve`, which does everything in one process, starts in development only |

Also closed: the limit on the messages of one request (P1-09, now 2,048), and the limit on open streams that the Phase 2
report asked for. With the default of 20 requests at a time, the streams of one organization that nobody reads can take
about 160 MiB of Core's memory. That is calculated from 8 MiB for each stream, not measured.

Not built, because it belongs elsewhere: customer pages, team organizations, top-ups, refunds, any change of a wallet by
staff, the catalog and its prices, usage figures, embeddings and `GET /v1/models`.

## 3. Defects that the reviews found

Four reviews, one for each area, read the finished code and tried to break it. A fifth looked across the areas and took
the serious repairs out again, to see whether a test notices. The test suites had passed before. **The reviews corrected 41
points, 18 of them serious.** The ones that matter most:

| # | Defect | Effect without the repair | Test |
|---|---|---|---|
| 1 | A stranger could keep an owner out of their own login by sending wrong passwords all the time | The customer was locked out for as long as the stranger liked | `TestAStrangerCannotKeepTheOwnerOut` |
| 2 | One anonymous registration could revoke the keys and sessions of an account whose address was not confirmed | A working customer lost access | `TestAStrangerCannotTakeDownAnUnverifiedAccountInUse` |
| 3 | A password change or reset forgave wrong codes of the second factor | Whoever had the password could try codes without waiting | `TestAPasswordDoesNotForgiveWrongCodes`, `TestAResetDoesNotForgiveWrongCodes` |
| 4 | An owner could disable the other staff users and then approve their own request | One person got round the rule of two | `TestDisablingTheOthersMakesNoSingleOperator` |
| 5 | After a reset of a staff member's second factor, the old password still worked | Whoever knew it could set up their own second factor | `TestAKnownPasswordEnrolsNoFactorAfterAReset` |
| 6 | An old request that was approved late overwrote newer limits | A limit set after an incident was silently undone | `TestARequestFromBeforeAnotherChangeIsNotApplied` |
| 7 | One customer could fill the audit log without limit | Everybody else waited for it and got errors | `TestOneCustomerCannotFillTheAuditLog` |
| 8 | Wrong keys from one internet address shut out everybody behind it. Correct logins used up its attempts too | An office or a mobile network lost access | `TestTooManyWrongKeysFromAnAddress`, `TestCorrectLoginsLeaveTheAddressAlone` |
| 9 | One request with very many field names took more than 110 MB of memory | A few such requests at once could use up the memory of Core | `TestALargeBodyTakesLittleMemory` |
| 10 | A customer was refused for up to 30 seconds after money had arrived, and after the end of a stream while its slot was still taken | Paid requests were refused | `TestARefusalOfTheAccountEndsSoon`, `TestTheSlotIsFreeBeforeTheAnswerEnds` |
| 11 | `serve`, console addresses without encryption, and Valkey without a password were accepted outside development | A wrong setting would have opened a real installation | `TestSettingsForDevelopmentOnly` |
| 12 | The seeded staff user of a Phase 2 database stayed an active owner after the upgrade | The count of active staff was wrong, and with it the rule of two | `TestKeysOfPhase2SurviveTheMigrations` |

The reviewers also looked for ways to read another customer's data, to raise one's own role, to reach the gateway without a
key or a hold, and to change the money rules of Phase 2. They found none.

**Found and left as it is:**

- A stranger who registers an address while its owner is still confirming it ends the owner's link. The owner gets in with
  "forgot password".
- Three migrations would block a large live database while they build indexes. No such database exists.
- Email is sent without encryption and without a login. That suits the local mail catcher only and has to change with OD-12.

## 4. Test results

The final run on the code of this report, on a developer machine, on 2026-12-24.

| Command | Result |
|---|---|
| `make lint` | Pass, no finding in both modules |
| `make test` | Pass |
| `make arch-check`, `make bifrost-lint` | Pass |
| `make web-check`, `make api-client-check` | Pass |
| `make vuln-check` | Pass, no known vulnerability |
| `make test-integration` | Pass |
| `make test-adapter` | Pass |
| `make test-contract` | Pass as defined: 15 tests pass, the same 10 as in Phase 2 fail with a recorded disposition |
| `make test-e2e` | Pass |
| `make dev-check` | Pass |
| `ci.yml` on GitHub | Runs on every push. The result is on pull request #2 |

**This is the second round.** In the first one a single test of the integration suite failed,
`TestAnUnknownAccountCostsTheSame`: it compared the time of the password check for a known and for an unknown account, one
after the other, while many packages ran at the same time. It now measures the two in turn. Small corrections of the
contracts, of two indexes and of the settings of the worker came with it. The checks from `make lint` to
`make test-integration` were then repeated on the final code, and `make dev-check` ran with nearly all of these
corrections. The gateway and end-to-end tests ran just before them on this machine; the pipeline
runs them again on the final code.

The last review ran the same integration, end-to-end and environment tests on the repaired code before this run, and all
passed. The end-to-end and the environment tests use a small local addition to the Compose file, which lets image builds pass
the proxy of this machine; it is not in the repository.

**What no test shows:** behaviour under load; a real mail server; a real provider; a browser test in the repository. The
console has component tests, and it was tried once in a browser against the real Admin API, with a script that is not in the
repository and before the reviews changed it. The environment check logs in through its proxy.

## 5. Limits as they are now

| What | Working default | When it is reached |
|---|---|---|
| Requests of an organization | 300 a minute | 429 with the time to wait |
| Estimated tokens of an organization | 1,000,000 a minute | 429 |
| Requests at the same time | 20 for each organization | 429 |
| Wrong keys from one internet address | 600 a minute | 429; a key that worked before still passes |
| Messages in one request; names in one object | 2,048; 64 | 400 |
| Active API keys of an organization | 100 | 409 |
| Changes by one customer | 60 a minute in each process | 429; deleting is always possible |

Without Valkey, each process counts alone and allows half of the first three. Staff can change these three for one
organization, with an approval.

## 6. Gateway contract tests

The gateway is the same as in Phase 2: Bifrost v2.9.2, digest `sha256:1d0a243b…`, unmodified. Phase 3 relies on no new
behaviour of it. The final run gave the result of Phase 2: **15 pass, 10 fail with a recorded
consequence.** 15 of those consequences are still proposals that await your approval
([section 6](./PHASE2_REPORT.md#6-gateway-contract-tests) of the Phase 2 report).

## 7. Working defaults that await you

You asked to go on and to start Phase 3. That covered the work, not the single choices below. Each can be changed later;
the last column says what I recommend.

| Id | What is built | Effect | Recommendation |
|---|---|---|---|
| P3-01 | The limits of [section 5](#5-limits-as-they-are-now) | Too low, and good customers are refused. Too high, and one customer can crowd out others. They do not limit what a customer spends; the wallet does | Accept for a small beta. Measure in Phase 9, and set them with OD-15 |
| P3-02 | A checked key is trusted for 30 seconds; a refusal because of an empty wallet or a suspension for 2 seconds | A suspension or a new limit needs up to 30 seconds to take effect. A revoked key normally stops at once, and in the worst case after 30 seconds | Accept |
| P3-03 | After 5 wrong passwords the wait grows up to 1 minute. After 5 wrong codes it grows up to 1 hour. An internet address has 50 free logins, then waits of up to 15 minutes | Guessing is slow. A person who mistypes often has to wait; nobody is locked out for good | Accept |
| P3-04 | A cookie that recognises the customer's browser for 90 days | It opens nothing, but keeps strangers from locking the owner out. It is a lasting mark, so the privacy text has to name it | Accept, and give it to the legal review (OD-14) |
| P3-05 | An email address must be confirmed before the first login | Without it, anybody could use a foreign address. It needs working email | Keep it on |
| P3-06 | A customer who is idle for 14 days, or logged in for 30, logs in again. Staff: 30 minutes and 12 hours | Shorter is safer and less convenient | Accept |
| P3-07 | Ended sessions are kept for 30 days, email links for 7 days after they expire, security events with internet addresses for 90 days. The audit log is never deleted. Accounts that were never confirmed stay too | Personal data is kept that long. No period is set for the last two | Accept for development. Settle all five with OD-14 before real customers |
| P3-08 | A customer who has lost both the phone and the recovery codes cannot get in, and no procedure exists | A paying customer could lose access to their balance | Write a support procedure with an identity check before the private beta |
| P3-09 | A replaced key stops at once; the old and the new one never work together | Customers must change their programs quickly. The other choice is a short overlap | Accept. A customer who needs an overlap creates a second key first |
| P3-10 | An account that somebody created, enabled or gave a role in the console cannot approve for 7 days, and nobody else can approve its requests; it may reject. As long after somebody was disabled, nobody approves alone | It makes tricks with second accounts slow and visible, not impossible. A new colleague cannot approve in the first week, and a sole owner who disabled a colleague waits as well | Accept |
| P3-11 | A single operator may approve requests with an amount up to a daily total of 0 | With one staff user, no request with an amount can be approved. Requests without one, such as limits, are not capped | Keep 0 until money functions exist, then decide with OD-17 |
| P3-12 | An undecided request expires after 7 days. Owner and support may request and approve a change of limits | The documents left open who approves limits | Accept |
| P3-13 | After 10 wrong codes in a row a staff login raises an alert; after 50 the account is locked until somebody resets it on the command line | No reset by email for staff. Whoever has server access can take over any staff account; the audit log shows it | Accept |
| P3-14 | Staff reads of customer data leave an audit row, also searches | You can see who looked at whom. The log grows with every look | Accept |
| P3-15 | The state of the audit log is copied every 5 minutes, to a file on the same machine | A person with full access to the machine could change both. The last minutes before a copy are not protected | Good enough for development. Choose a place that nobody can overwrite, with OD-11 |
| P3-16 | **All processes use one database role** | A break-in through the customer API could set a staff password in the database and then log in as staff | **Change it:** a separate role for the staff process, before the first real staff account |
| P3-17 | The staff login does not recognise a browser, unlike the customers' login | Whoever reaches it can keep a staff user out with wrong passwords | Keep the staff address private. Add the recognition before it can be reached from outside |

## 8. Open owner decisions

Every recommendation is a proposal.

### 8.1 Needed to close Phases 1 to 3

| Id | Question | Recommendation |
|---|---|---|
| P2-01 to P2-07 | OD-02 and OD-03: who pays when something goes wrong. Phase 3 did not change these rules | As in [section 8.1](./PHASE2_REPORT.md#81-needed-to-close-phases-1-and-2) of the Phase 2 report. **P2-05 and P2-06 need a small change of code; decide them first** |
| P2-08 to P2-12 | The proposals of Phase 1 on the gateway | Accept, with the conditions named there |
| P3-01 to P3-17 | The table above | Accept, except P3-16, which should change |

### 8.2 Needed soon

| Id | Question | Why now | Recommendation |
|---|---|---|---|
| OD-01 | Is the wallet in BDT, and who sets the exchange rate and its margin? | Phase 4 cannot be closed without it, and new wallets are made in BDT already | BDT. Two people for each rate |
| OD-09 | What does "marketplace" mean beyond a public list of models? | Phase 4 cannot be closed without it. Offers by third parties would be another product | A list of models that BDRouter operates alone |
| OD-10 | The licence, and whether the code stays public | **There is still no licence file**, and the repository is public | A business and legal choice; none is recommended |
| OD-11 | Hosting target and region | Staging, the safe place for the audit copy, the web server of the consoles and its security headers all wait for it | Decide when a first idea of the scale (OD-15) exists |
| OD-17 | Who approves? | Phase 4 needs a second person for a large change of a price or rate, and that person's account has to be 7 days old, or made on the command line | Name a second person before real prices exist |

### 8.3 Needed before real customers

| Id | Question | Recommendation |
|---|---|---|
| OD-12 | Email provider and sender domain | Choose one before the private beta. The connection needs encryption and a login, which are not built. The texts are in English only, and nobody has reviewed them |
| OD-14 | How long data is kept, the privacy text, identity checks | A legal review. P3-04, P3-07 and P2-09 belong in it |
| OD-07, OD-13 | Providers, models, and how they are paid from Bangladesh | Start now. It has the longest lead time, and only a real account can close the largest gap of all three reports |

The full list is in [section 8](./DEVELOPMENT_ROADMAP.md#8-owner-inputs) of the roadmap.

## 9. Known limits

- **One database role for customers and staff** (P3-16).
- **An owner can still be two people.** Whoever creates a second account and waits 7 days can approve with it. The alert and
  the audit log show it, if somebody reads them.
- **Alerts still reach nobody.** They are log lines and counters.
- **Staff still cannot act on money.** Nobody can charge or free a hold that waits for review, or close a finding of the
  books. Staff also cannot revoke a single key; they can only suspend the organization.
- **Settings change only with a migration**, among them the daily total of a single operator and the confirmation of email
  addresses. Phase 4 builds the function.
- **The low-balance notice can be switched on and off, but nothing sends it.** That is Phase 5.
- **The last audit rows before a copy** can be removed without a trace by somebody who controls the database, for up to
  5 minutes.
- **Counting is per process in some places:** wrong keys from an address, and changes by one customer. When Valkey fails or
  returns, a customer can for a moment have up to one and a half times the requests at the same time. No money depends on it.
- **Replacing the server-side secret of the API keys** has to reach all edge processes at about the same time.
- **A shared internet address can still be slowed down** for new logins by somebody behind it who sends wrong passwords all
  the time.
- **Most limits of the Phase 2 report remain:** clocks must be synchronised, the gateway's log can be lost, the age of the
  exchange rate is not checked, and the monthly tables end with December 2027.

## 10. Recommendation for the next phase

**Next is Phase 4, catalog and pricing:** staff manage the providers, models, routes, prices and exchange rates that today
come from the development seed. Its plan is in [section 5.3](./DEVELOPMENT_ROADMAP.md#53-phase-4-catalog-and-pricing) of the
roadmap, with what Phase 3 changes in it.

| Part of Phase 4 | Without a provider, a domain or a payment gateway |
|---|---|
| Admin functions and screens for providers, models and routes | Can be built completely |
| Test calls through the gateway before a route goes live, and the regular check that it still works | Can be built, against the mock provider |
| Prices and exchange rates with approval, and refusal when one is missing or too old | Can be built, with example values. The real rate and its margin need OD-01 |
| Maintenance mode around a restart of the gateway | Can be built and rehearsed in the development environment |
| Public list of models, `GET /v1/models`, all chat settings | Can be built. The public list needs no domain to be tested |
| Alarm when spending at one provider runs away | Can be built with seeded costs. The alarm level is a guess until a provider exists |
| Switching a real model on | **Cannot be done.** It needs a provider account (OD-07, OD-13) and the test with it (CT-17) |

No part of Phase 4 needs a payment gateway. Top-ups are Phase 5, and there the claim by bank transfer, which needs none either.

The order I recommend:

1. **Let the pipeline finish.** It has to be green before anything else is built on this code.
2. **Review** the three reports and answer the tables above. P2-05, P2-06 and P3-16 change code; do them first.
3. **Give the staff process its own database role.** It is the largest known gap, and it gets more expensive with every
   staff function that follows.
4. **Start Phase 4 with prices and exchange rates.** They are the first use of approvals that affects money. The refusal
   of the single operator for a large change does not exist yet and belongs to them.

**What could still change the picture** has not moved since Phase 1: the behaviour of real providers. A small account with
one provider would answer more than any further test against the mock.
