# BDRouter

BDRouter is a commercial AI API platform for Bangladesh under construction: one OpenAI-compatible API,
prepaid wallets in BDT, and usage-based billing on a double-entry ledger. The backend, BDRouter Core, is
written in Go. It reaches AI providers through a separate gateway, [Bifrost](https://github.com/maximhq/bifrost),
which runs unmodified behind a private network and is spoken to over HTTP only.

> **There is no production environment.** No server, domain, hosting account, payment gateway or AI provider
> account exists. This repository runs on a developer machine and in CI, against a mock provider. The
> code of Phases 1 to 4 of the [roadmap](docs/DEVELOPMENT_ROADMAP.md) is built and awaits the owner's review: it bills
> chat requests, with and without streaming, against the mock provider, settles them after crashes and outages, and has
> customer accounts, API keys, rate limits, staff accounts with a second factor, approvals and an audit log. Staff manage
> models, prices and exchange rates, and customers can list the models. Customers
> have an API but no console yet, and there are no top-ups. It is not usable as a service. The
> [Phase 4 report](docs/PHASE4_REPORT.md) has the results, the limits and the open decisions.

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

### Update an existing environment

`make dev-up` does not change a `.env` that exists. After you pull a newer version, compare the two files:

```sh
diff .env.example .env
```

Copy the lines that are new in `.env.example` to `.env`, or delete `.env` if you changed nothing in it. Then run
`make dev-up` again. It keeps the data and also works while the environment is running. Compose names a required variable
that is missing. The latest new ones are `BDROUTER_WORKER_PASSWORD` and `WORKER_DATABASE_URL`, for the database role of the
background jobs. After the migrations of Phase 4 no model is served until its route is checked: run `make seed` once, which
also prints a new API key.

### Use it

No account and no credential is needed. Every secret in `.env.example` is a placeholder marked
`dev-only-`. All ports are published on `127.0.0.1` only:

| Address | What it is |
|---|---|
| `http://localhost:8080` | Inference API |
| `http://localhost:8081` | Management API |
| `http://localhost:8082` | Admin API |
| `http://localhost:5173` | Customer console (placeholder page) |
| `http://localhost:5174` | Staff console |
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
exchange rate in the seed are illustrative, and all limits and percentages are working defaults that await the owner.

A customer of your own signs up through the Management API ([docs/API_SPECIFICATION.md](docs/API_SPECIFICATION.md)
section 4), and Mailpit shows the emails. Nobody can pay yet, so give the organization development credit. Staff accounts
come from the command line; the first login asks for an authenticator app.

```sh
make credit ORG=<organization id>
make staff ARGS='create -email you@example.invalid -role owner'   # prints the password once
```

`make staff` also runs `reset-password` and `reset-totp`. A console is accepted only from the
address that `.env` names: when you change `ADMIN_WEB_PORT` or `WEB_PORT`, change `ADMIN_BASE_URL` or
`CONSOLE_BASE_URL` with it. The links in the emails lead to pages of the customer console that do not exist yet; pass
the token in the link to the Management API yourself.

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
make test-integration # Core tests against PostgreSQL and Valkey (needs Docker)
make test-adapter     # Core's gateway adapter against the pinned image (needs Docker)
make test-contract    # gateway contract tests against the pinned image (needs Docker)
make test-e2e         # end-to-end tests: sign-up, staff, prices, drain mode, requests, streams, killed and missing parts (needs Docker)
make dev-check        # isolation, roles, secrets of each process, recovery, restart, reset on a throwaway stack (needs Docker)
```

`make measure-wallet` measures how many requests one busy wallet can take; it prints numbers and is no test.
`make help` lists every target. CI runs the same targets on every pull request and needs no secret.

The contract tests do not all pass. Of 27 tests, 16 pass and 11 fail with a recorded consequence, most of which await
the owner's approval. `make test-contract` succeeds as long as every deviation is one of the recorded ones. The
[Phase 1 report](docs/PHASE1_REPORT.md) and the [Phase 2 report](docs/PHASE2_REPORT.md) explain those of the first
three phases; `tests/contract/dispositions.json` has all of them, with those of CT-29 from Phase 4.

## Repository layout

| Path | Content |
|---|---|
| `apps/core` | BDRouter Core: Go module, SQL migrations, OpenAPI files |
| `apps/web`, `apps/admin` | Customer console (still a placeholder) and staff console (Vue 3, TypeScript) |
| `packages/api-client` | TypeScript client generated from the OpenAPI files |
| `deploy/compose`, `deploy/docker` | Development Compose file and Dockerfiles |
| `deploy/bifrost` | Gateway pin, configuration template and pinned datasheets |
| `tests` | Mock upstream, gateway contract tests, end-to-end tests, configuration lint |
| `docs` | Product, architecture, database, API, billing and security design, and a report for each phase |

Start reading with the [Phase 4 report](docs/PHASE4_REPORT.md) for the present state, or with
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for the design. The reports of earlier phases are records of their date.

## Contributing, security, licence

- [CONTRIBUTING.md](CONTRIBUTING.md) has the rules for changes. Run `make hooks` once per clone.
- [SECURITY.md](SECURITY.md) says how to report a vulnerability privately.
- **No licence has been chosen.** The source is publicly visible, but no right to use, copy or distribute it
  is granted until the owner adds a licence.
