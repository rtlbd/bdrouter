# Contributing

BDRouter is in an early development phase. The plan and its limits are in
[docs/DEVELOPMENT_ROADMAP.md](docs/DEVELOPMENT_ROADMAP.md); changes outside the current phase are not merged.

The repository has no licence yet (owner decision OD-10). Until one is chosen, nobody receives rights to
use the code, and outside contributions cannot be accepted on clear terms. Please open an issue before you
write code.

## Set up

Follow [README.md](README.md), then enable the secret scan that runs before each commit:

```sh
make hooks
```

After you pull a newer version, compare your `.env` with `.env.example`, copy the lines that are new, and run `make dev-up`.
README.md has the details. After new migrations run `make seed` as well: a route that a migration stopped needs a new probe.

## Before you open a pull request

```sh
make lint test arch-check bifrost-lint web-check api-client-check secret-scan
```

Run the suites that need Docker when you change what they cover:

| Change | Run |
|---|---|
| Migrations or database code | `make test-integration` |
| `deploy/bifrost/` | `make test-contract` and `make test-adapter` |
| The gateway adapter | `make test-adapter` |
| The request or money path | `make test-e2e` |
| `deploy/compose/` | `make dev-check` |

To try something by hand in the development stack, `make staff` runs an operator command such as creating a staff user,
and `make credit` gives an organization fake credit.

CI runs all of them, plus a scan of the dependencies (`make vuln-check`) and the image builds.

## Rules

- **No secrets, ever.** Not in code, tests, logs, screenshots or commit messages. Placeholders start with
  `dev-only-`. A secret that reaches this public repository is treated as compromised and must be rotated;
  deleting it from history is not enough. Tests generate the keys they need.
- **No customer data, provider responses, database dumps or real host names.**
- **Numbers are working defaults.** Limits, percentages and intervals await the owner. Say so where you add one, and never write
  that one was approved.
- **Core stays independent of the gateway.** Only `apps/core/internal/aigateway/bifrost` may know Bifrost
  routes, headers, virtual keys or response extensions (ADR-04). `make arch-check` enforces this. It also keeps the packages that change the catalog, prices and
  settings (`backoffice`, `pricebook`, `control`) away from every process but the Admin API.
- **Gateway behaviour is tested, not assumed.** Code may rely on a Bifrost behaviour only when a contract
  test covers it. A deviation is a failed test, also when it is understood: record the observed value and the
  consequence in `tests/contract/dispositions.json`, and never change the expectation to make the test pass.
- **Gateway settings are reviewed one by one.** The configuration lint refuses every key it does not know. A new key
  in `deploy/bifrost/config.json` needs an entry in `tests/bifrostlint/profile.go`, and a rule if some of its values
  are unsafe.
- **A new form of a chat request needs a contract test.** Core forwards only what `apps/core/internal/catalog/shapes.go` names
  with a test, because the gateway changes some forms without a report (CT-29).
- **Money is integer micro-units.** No floating-point value touches an amount or a price (ADR-10).
- **Migrations are forward-only.** Never edit a migration that is on the default branch; add a new one.
- **Every migration states who may do what.** One that creates a table or a function removes every right first and then
  grants `bdrouter_app`, `bdrouter_worker`, `bdrouter_staff` and `bdrouter_ro` only what they need. `bdrouter_worker` has the
  rights of `bdrouter_app` by membership, so grant it only what the background jobs need beyond them. Extend the list in `TestPrivileges`
  (`apps/core/migrations/privileges_integration_test.go`) with it.
- **Dependencies need a reason.** State it in the pull request. Commit the lockfile. Pin container images
  by digest and GitHub Actions by commit SHA.
- **Generated files are generated.** Run `make api-client` after changing an OpenAPI file and commit the
  result.
- **Tests come with the change.** Do not skip, weaken or delete a test to make a build pass.
- **Documents follow the code.** If a change contradicts a document in `docs/`, update it in the same pull
  request.

Changes reach the default branch through a reviewed pull request. [CODEOWNERS](.github/CODEOWNERS) lists who
reviews what.
