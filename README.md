# BDRouter

BDRouter is a commercial AI API platform for Bangladesh under construction: one OpenAI-compatible API,
prepaid wallets in BDT, and usage-based billing on a double-entry ledger. The backend, BDRouter Core, is
written in Go. It reaches AI providers through a separate gateway, [Bifrost](https://github.com/maximhq/bifrost),
which runs unmodified behind a private network and is spoken to over HTTP only.

> **There is no production environment.** No server, domain, hosting account, payment gateway or AI provider
> account exists. This repository runs on a developer machine and in CI, against a mock provider. The
> code of Phases 1 and 2 of the [roadmap](docs/DEVELOPMENT_ROADMAP.md) is built and awaits the owner's review: it bills
> chat requests, with and without streaming, against the mock provider, and settles them after crashes and outages. There
> are no customer accounts, no top-ups and no consoles yet. It is not usable as a service. The
> [Phase 2 report](docs/PHASE2_REPORT.md) has the results, the limits and the open decisions.

## Requirements

| Tool | Version |
|---|---|
| Docker Engine with Compose v2 | Engine 28 or newer: older ones do not know the isolated networks that the environment uses |
| Go | 1.21 or newer; it downloads the pinned toolchain (1.27.5) itself |
| Node.js and pnpm | Node 22; the pnpm version is pinned in `package.json` |
| GNU Make | 4 or newer. macOS ships 3.81, which the Makefile refuses: run `brew install make` and use `gmake` |
| Git, Bash | any recent version |

## Start the development environment

```sh
make dev-up           # creates .env from .env.example, builds, starts, waits until healthy
make seed             # creates a development organization and prints its API key once
```

A `.env` from Phase 1 lacks new variables. Copy them from `.env.example`, or delete the file if you changed nothing in it.

No account and no credential is needed. Every secret in `.env.example` is a placeholder marked
`dev-only-`. All ports are published on `127.0.0.1` only:

| Address | What it is |
|---|---|
| `http://localhost:8080` | Inference API |
| `http://localhost:8081` | Management API |
| `http://localhost:8082` | Admin API |
| `http://localhost:5173` | Customer console (placeholder page) |
| `http://localhost:5174` | Staff console (placeholder page) |
| `http://localhost:8025` | Mailpit, the development mail catcher |

The gateway publishes no port on purpose. Core is the only thing that talks to it.

Send a request with the key that `make seed` printed:

```sh
curl http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer $BDROUTER_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model": "mock-chat-1", "messages": [{"role": "user", "content": "Hello"}]}'
```

The answer comes from the mock provider. Add `"stream": true` to receive it as server-sent events. Prices and the
exchange rate in the seed are illustrative.

```sh
make dev-down         # stop, keep the data
make dev-reset        # stop and delete the local data
```

## Run the tests

```sh
make lint test        # Go lint and unit tests
make arch-check       # only the adapter package may know the gateway
make bifrost-lint     # the gateway configuration template is safe
make web-check        # type-check, lint, test and build the frontend workspace
make secret-scan      # scan the full Git history
make test-integration # Core tests against PostgreSQL (needs Docker)
make test-adapter     # Core's gateway adapter against the pinned image (needs Docker)
make test-contract    # gateway contract tests against the pinned image (needs Docker)
make test-e2e         # end-to-end tests: requests, streams, killed and missing parts (needs Docker)
make dev-check        # isolation, roles, gateway recovery, restart, reset on a throwaway stack (needs Docker)
```

`make measure-wallet` measures how many requests one busy wallet can take; it prints numbers and is no test.
`make help` lists every target. CI runs the same targets on every pull request and needs no secret.

The contract tests do not all pass. Of 25 tests, 15 pass and 10 fail with a recorded consequence, most of which await
the owner's approval. `make test-contract` succeeds as long as every deviation is one of the recorded ones; the
[Phase 1 report](docs/PHASE1_REPORT.md) explains each, and the [Phase 2 report](docs/PHASE2_REPORT.md) what has changed
since.

## Repository layout

| Path | Content |
|---|---|
| `apps/core` | BDRouter Core: Go module, SQL migrations, OpenAPI files |
| `apps/web`, `apps/admin` | Customer console and staff console (Vue 3, TypeScript) |
| `packages/api-client` | TypeScript client generated from the OpenAPI files |
| `deploy/compose`, `deploy/docker` | Development Compose file and Dockerfiles |
| `deploy/bifrost` | Gateway pin, configuration template and pinned datasheets |
| `tests` | Mock upstream, gateway contract tests, end-to-end tests, configuration lint |
| `docs` | Product, architecture, database, API, billing and security design |

Start reading with the [Phase 2 report](docs/PHASE2_REPORT.md) for the current state, or with
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for the design.

## Contributing, security, licence

- [CONTRIBUTING.md](CONTRIBUTING.md) has the rules for changes. Run `make hooks` once per clone.
- [SECURITY.md](SECURITY.md) says how to report a vulnerability privately.
- **No licence has been chosen.** The source is publicly visible, but no right to use, copy or distribute it
  is granted until the owner adds a licence.
