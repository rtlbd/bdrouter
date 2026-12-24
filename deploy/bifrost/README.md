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
| `BIFROST_VK_MANAGED_DEFAULT` | Missing: exits on a first start; with an existing database it starts, skips the key with a warning, and Core gets 401. Without the `sk-bf-` prefix: starts, and replaces the value by a generated one with a warning. |
| `BIFROST_SETUP_TOKEN` | Starts, without a warning |
| `MOCK_UPSTREAM_API_KEY` | Starts, without a warning. Requests to the provider fail. |
| `BIFROST_ADMIN_USERNAME`, `BIFROST_ADMIN_PASSWORD` | Exits on a first start |
| `BIFROST_DB_PASSWORD` | Exits. This is the password of the PostgreSQL role `bifrost`. |

`/health` is therefore no proof of a working profile. Only an authenticated request is.

## Values chosen here

| Setting | Value | Constraint |
|---|---|---|
| `max_request_body_size_mb` | 10 (10 × 1024 × 1024 bytes) | Equal to Core's `MAX_REQUEST_BODY_BYTES` |
| `log_retention_days` | 30 | Proposal of SECURITY.md section 12.3 |
| `allowed_origins` | empty | Bifrost still accepts `localhost` origins; an absent list would mean "every origin" |
| `usage_estimation_tokenizers` | empty | Estimates use OpenAI vocabularies. Review when a model of another family is added. |
| Request timeout, retries, backoff | 120 s, 1, at most 2 s | A request ends after at most about 242 s; Core's maximum request duration must be longer |
| Stream idle timeout | 60 s | Core's stream idle timeout must be longer |

Development values, to be replaced with the hosting target: the database host, `ssl_mode: "disable"`, and the
provider `mock-upstream` with `allow_private_network: true` (the mock has a private address).

## Providers

`mock-upstream` is the only provider. Built-in providers are not declared, because the configuration schema
requires at least one key for each and BDRouter has no provider account. A provider that is not declared cannot be
used, not even through a passthrough route.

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
profile.

## Known defect: a negative token count stops the process

Observed on the pinned image: when a provider reports a negative `prompt_tokens`, the telemetry plugin panics
(`counter cannot decrease in value`) outside any recovery, and the whole process exits with code 2. Every request
in flight loses its answer. Core then keeps their holds and answers 502, and it answers 503 until the gateway runs
again. Nothing restarts the gateway in the development environment: run `make dev-up`. A production deployment
needs a restart policy, and an alert on it.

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
