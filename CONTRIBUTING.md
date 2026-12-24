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

## Before you open a pull request

```sh
make lint test arch-check bifrost-lint web-check api-client-check secret-scan
```

Run `make test-integration` when you change migrations or database code, `make test-contract` when you change
`deploy/bifrost/`, and `make test-e2e` when you change the request or money path. CI runs all of them, plus a
scan of the dependencies (`make vuln-check`) and the image builds.

## Rules

- **No secrets, ever.** Not in code, tests, logs, screenshots or commit messages. Placeholders start with
  `dev-only-`. A secret that reaches this public repository is treated as compromised and must be rotated;
  deleting it from history is not enough. Tests generate the keys they need.
- **No customer data, provider responses, database dumps or real host names.**
- **Core stays independent of the gateway.** Only `apps/core/internal/aigateway/bifrost` may know Bifrost
  routes, headers, virtual keys or response extensions (ADR-04). `make arch-check` enforces this.
- **Gateway behaviour is tested, not assumed.** Code may rely on a Bifrost behaviour only when a contract
  test covers it.
- **Money is integer micro-units.** No floating-point value touches an amount or a price (ADR-10).
- **Migrations are forward-only.** Never edit a migration that is on the default branch; add a new one.
- **Dependencies need a reason.** State it in the pull request. Commit the lockfile. Pin container images
  by digest and GitHub Actions by commit SHA.
- **Generated files are generated.** Run `make api-client` after changing an OpenAPI file and commit the
  result.
- **Tests come with the change.** Do not skip, weaken or delete a test to make a build pass.
- **Documents follow the code.** If a change contradicts a document in `docs/`, update it in the same pull
  request.

Changes reach the default branch through a reviewed pull request. [CODEOWNERS](.github/CODEOWNERS) lists who
reviews what.
