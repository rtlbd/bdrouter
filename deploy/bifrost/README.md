# Bifrost deployment files

| File | Purpose |
|---|---|
| `VERSION` | The pinned release, image repository and image digest, as `KEY=VALUE` lines |
| `config.json` | The configuration template. Every secret is an `env.NAME` reference. |
| `datasheets/` | Pinned pricing and model-parameters datasheets, with provenance and licence |

The profile that `config.json` implements, with the reason for every setting, is in section 7.3 of
[ARCHITECTURE.md](../../docs/ARCHITECTURE.md). `make bifrost-lint` checks the file against it.

## Running it

Refer to the image by digest: `${BIFROST_IMAGE_REPOSITORY}:${BIFROST_VERSION}@${BIFROST_IMAGE_DIGEST}`.

| Mount (read-only) | Path in the container |
|---|---|
| `config.json` | `/app/data/config.json` |
| `datasheets/` | `/app/datasheets/` |

The datasheets are read with `file://` URLs from that mount. No HTTP server is needed, and Bifrost starts on a
network without internet access. The files must be readable by uid 1000.

Every variable below must be set and non-empty. **For four of them Bifrost can start and report healthy without
a usable value**, so the deployment must refuse to start it (in Compose: `${NAME:?}`). The effects were observed on
the pinned image.

| Variable | If it is missing or wrong |
|---|---|
| `BIFROST_ENCRYPTION_KEY` | Starts. Secrets are stored in plaintext, without a warning. The key cannot be changed after the first start. |
| `BIFROST_VK_MANAGED_DEFAULT` | Missing: exits on a first start; with an existing database it starts, skips the key with a warning, and Core gets 401. Without the `sk-bf-` prefix: starts, and replaces the value by a generated one with a warning. If the database already has the key, the wrong value works until `vk_rotation_cooldown` ends, one hour in the template, and is refused after that. |
| `BIFROST_SETUP_TOKEN` | Starts, without a warning |
| `MOCK_UPSTREAM_API_KEY` | Starts, without a warning. Requests to the provider fail. |
| `BIFROST_ADMIN_USERNAME`, `BIFROST_ADMIN_PASSWORD` | Exits on a first start |
| `BIFROST_DB_PASSWORD` | Exits. This is the password of the PostgreSQL role `bifrost`. |

`/health` is therefore no proof of a working profile. Only an authenticated request is. Core sends one with each readiness
check, at most every 15 s, and the worker sends one every minute and stores the result for the staff console.

## Values chosen here

| Setting | Value | Constraint |
|---|---|---|
| `max_request_body_size_mb` | 10 (10 × 1024 × 1024 bytes) | Equal to Core's `MAX_REQUEST_BODY_BYTES` |
| `log_retention_days` | 30 | Proposal of SECURITY.md section 12.3 |
| `allowed_origins` | empty | Bifrost still accepts `localhost` origins; an absent list would mean "every origin" |
| `drop_excess_requests` | `true` | A full queue answers 503 `request_dropped` within milliseconds and sends nothing to the provider (CT-27). Otherwise a request waits without a signal, and Core's limit goes on running. |
| `concurrency_and_buffer_size` | 1000 parallel calls, 1000 requests in the queue, per provider | The number of parallel calls is Bifrost's default, now stated. Its default queue is 5000. The management API refuses a queue shorter than the number of parallel calls, so this is the shortest one: at most one waiting request for each call in progress. Both are working values, because no load has been measured |
| `usage_estimation_tokenizers` | empty | Estimates use OpenAI vocabularies. Review when a model of another family is added. |
| Request timeout, retries, backoff | 120 s, 1, at most 2 s | A request ends after at most 242 s, plus its time in the queue. The provider can be called `max_retries` + number of keys times, so a second key already breaks the shortest limit that staff can give Core, which is 270 s. Rule 8 of the lint checks this |
| Stream idle timeout | 60 s | Core's stream idle timeout must be longer |

Development values, to be replaced with the hosting target: the database host, `ssl_mode: "disable"`, and the
provider `mock-upstream` with `allow_private_network: true` (the mock has a private address).

## What the file decides

With `"source_of_truth": "config.json"`, Bifrost corrects a section at every start, but only a section that is in the
file. An entry that somebody adds through the management API to an absent section survives every restart: a routing
rule redirects requests, a proxy or an exporter sends them elsewhere. The template therefore declares every section
of which BDRouter uses nothing as empty. **Do not remove these lines**; the lint requires them, and CT-21 shows for
each one that an addition survives without it and is gone after a restart with it:

- under `governance`: `routing_rules`, `pricing_overrides`, `model_configs`, `providers`, `teams`, `customers`,
  `budgets`, `rate_limits`;
- at the top level: `mcp`, `model_routers`, `agents`, `relays`, `webhooks`, `datasheet_overrides`,
  `proxy_config`.

`plugins` has one entry, `telemetry` with `enabled` false. The section is as complete as the empty ones: another
plugin that somebody adds, and the telemetry plugin when somebody switches it on through the API, are gone after a
restart (CT-21). An empty list would be wrong: the telemetry plugin is on unless an entry says otherwise.

A feature flag in the file is locked: the API answers 409. A value of `null` counts as absent.

Not covered, observed on the pinned image:

- **`framework.pricing`** is in the file, but Bifrost only compares a hash of the file values. Datasheet URLs that were
  changed through the API stay after a restart. The start then uses the rows of the last import, because the network
  has no way to the vendor. To recover, start once with another value in the section, for example
  `"live_models_sync_interval": 7200`, and then with the reviewed file.
- **A key value rotated through the API** stays; see CT-21.
- **Skills and prompt folders** survive. The template has no section that removes them, and BDRouter does not use them.

Core's drift check reads the datasheet URLs, the skills, the prompt folders and four client settings (authentication, direct
keys, content logging, hidden request types) every 15 minutes and raises an alert when one differs from this file. It repairs
nothing. It does not see a prompt that is in no folder. A rotated key value shows only as a failed canary.

## Restart and stop

A change of `config.json` needs a restart. Do it under drain mode, so that no request fails: the steps are in section 7.5 of
[ARCHITECTURE.md](../../docs/ARCHITECTURE.md). A new or changed model needs a probe of its route afterwards.

| Setting in Compose | Value | Reason |
|---|---|---|
| `restart` | `on-failure` | Bifrost is the only way to every model |
| `stop_grace_period` | 5 min 40 s | On SIGTERM Bifrost takes no new connections and finishes the requests in flight, without a limit of its own. Core waits at most 5 min for a request. The clean-up afterwards, which writes the last log rows, takes at most 30 s. Docker's default of 10 s would cut both off. |

A stop is quick when nothing is in flight. A deployment needs the same two settings, under whatever name its
platform has for them.

## Providers

`mock-upstream` is the only provider. Built-in providers are not declared, because the configuration schema
requires at least one key for each and BDRouter has no provider account. A provider that is not declared cannot be
used, not even through a passthrough route.

Core has a catalog of its own, which staff change in the console. A provider or a model has to be in both, under the same
name. Core never changes this file or the gateway.

When a built-in provider is added, the lint requires `"passthrough": {"allowed_routes": []}`. Without that block
Bifrost forwards provider-native requests with the platform key; this was observed on the pinned image.
`allowed_requests` on a custom provider is not a complete filter: with chat allowed and the Responses API not
allowed, `POST /v1/responses` still succeeds, because Bifrost converts it to a chat request.

## Configuration lint

    make bifrost-lint
    cd tests && go run ./cmd/bifrost-lint ../deploy/bifrost/config.json

Bifrost v2.9.2 does not check the file against its schema when it starts. An unknown key, at the top level or
deeper, is ignored without a warning. The lint is therefore the only protection against a misspelled setting.
Rules 1 to 6 are those of work package 1.5 in the roadmap. Rule 7 covers the remaining file properties of the
profile. Rule 8 is the timeout formula of section 8.4 in ARCHITECTURE.md: (`max_retries` + number of keys) × request
timeout, plus the longest pause between two calls each time, must be less than Core's maximum request duration. It uses
270 s, the smallest value that the Admin API accepts for that setting; `make test` compares the two numbers.

## Why the telemetry plugin is off

With the built-in telemetry plugin, one non-streamed answer of a provider with a negative `prompt_tokens` or
`completion_tokens` ends the whole process with code 2 (`counter cannot decrease in value`). Every request in flight
loses its answer, and the log rows that were not written yet are lost. With the plugin off, no such answer stops the
process, and other requests go on; CT-13 checks both. The template therefore has
`"plugins": [{"name": "telemetry", "enabled": false}]`, and the lint requires exactly this entry.

This is a working default, easy to reverse. What it changes:

- Bifrost has no `/metrics`: the route answers 404 also with an admin session (CT-02). BDRouter does not use it.
- The negative count reaches Core and the log row, so Core has to refuse it.

A deployment still needs a restart policy, because another defect can end the process, and an alert on every restart.
In development Docker starts the process again; `make dev-check` tests it.

## Signature status

No signature was found for the v2.9.2 image. Checked on 2026-12-24, for the digest in `VERSION`:

- docker.io: no cosign tag (`sha256-<digest>.sig`, `.att`, `.sbom`), an empty OCI referrers list, and no tag that
  starts with `sha256-` in the repository;
- ghcr.io: no `.sig` or `.att` tag and no OCI referrers;
- the image index lists only the two platform images, no attestation manifest;
- the release workflows at the tag contain no image-signing step.

Nothing was therefore verified cryptographically. Trust rests on the digest, which both registries served.

## Image mirror (proposal, owner to confirm)

The proposed location is `ghcr.io/<repository owner>/bdrouter-bifrost`, in the GitHub Container Registry of the
account that owns this repository. It needs no new account. Nothing has been pushed.

After the owner confirms, copy all platforms without changing the digest, for example with
`skopeo copy --all --preserve-digests`, check that the mirror serves the digest in `VERSION`, and change
`BIFROST_IMAGE_REPOSITORY`. The digest stays the same. The image contains Apache-2.0 software and third-party
components; a public mirror redistributes them, so a private package is the simpler choice.
