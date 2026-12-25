# One entry point for local work and CI. `make help` lists the targets.

# Older versions, such as the 3.81 of macOS, ignore .SHELLFLAGS without a word. A recipe
# with a pipe or a loop would then report success although a check in it failed.
ifeq ($(filter-out 0.% 1.% 2.% 3.%,$(MAKE_VERSION)),)
$(error GNU Make 4 or newer is required, this is version $(MAKE_VERSION). On macOS: brew install make, then run gmake instead of make)
endif

SHELL         := /bin/bash
.SHELLFLAGS   := -eu -o pipefail -c
.DEFAULT_GOAL := help

# The Go toolchain of go.mod. The go command downloads it when the installed one is older.
export GOTOOLCHAIN ?= go1.27.5

GOLANGCI_LINT_VERSION := v2.16.0
GITLEAKS_VERSION      := v8.30.1
GOVULNCHECK_VERSION   := v1.11.0

ROOT := $(CURDIR)
BIN  := $(ROOT)/.bin

# The version is part of the path, so changing a pin installs the new version.
GOLANGCI_LINT := $(BIN)/$(GOLANGCI_LINT_VERSION)/golangci-lint
GITLEAKS      := $(BIN)/$(GITLEAKS_VERSION)/gitleaks
GOVULNCHECK   := $(BIN)/$(GOVULNCHECK_VERSION)/govulncheck

GO_MODULES := apps/core tests

# Packages of the tests module that need running containers have their own targets.
UNIT_TEST_PACKAGES = $$(go list ./... | grep -Ev '/(adapter|contract|e2e)$$')

COMPOSE := docker compose --env-file .env -f deploy/compose/docker-compose.dev.yml

.PHONY: help
help: ## List the targets
	@awk 'BEGIN {FS = ":.*## "} /^[a-z0-9-]+:.*## / {printf "  %-20s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

# --- Tools ---------------------------------------------------------------------

$(GOLANGCI_LINT):
	GOBIN=$(@D) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

$(GITLEAKS):
	GOBIN=$(@D) go install github.com/zricethezav/gitleaks/v8@$(GITLEAKS_VERSION)

$(GOVULNCHECK):
	GOBIN=$(@D) go install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

.PHONY: tools
tools: $(GOLANGCI_LINT) $(GITLEAKS) $(GOVULNCHECK) ## Install the pinned Go tools into .bin/

.PHONY: hooks
hooks: $(GITLEAKS) ## Enable the pre-commit secret scan in this clone
	git config core.hooksPath scripts/hooks

# --- Checks --------------------------------------------------------------------

.PHONY: lint
lint: $(GOLANGCI_LINT) ## Lint the Go modules
	@for module in $(GO_MODULES); do \
	  echo "lint $$module"; \
	  (cd "$$module" && $(GOLANGCI_LINT) run --config $(ROOT)/.golangci.yml ./...); \
	done

.PHONY: test
test: ## Run the Go unit tests (no containers needed)
	cd apps/core && go test -race -count=1 ./...
	cd tests && go test -race -count=1 $(UNIT_TEST_PACKAGES)

.PHONY: build
build: ## Build the bdrouter binary into apps/core/bin/
	cd apps/core && CGO_ENABLED=0 go build -trimpath -o bin/bdrouter ./cmd/bdrouter

.PHONY: arch-check
arch-check: ## Check that only the adapter knows the gateway (ADR-04)
	cd apps/core && go test -count=1 ./internal/archcheck/...

.PHONY: bifrost-lint
bifrost-lint: ## Lint the gateway configuration template
	cd tests && go run ./cmd/bifrost-lint ../deploy/bifrost/config.json

.PHONY: web-install
web-install:
	pnpm install --frozen-lockfile

.PHONY: web-check
web-check: web-install ## Type-check, lint, test and build the frontend workspace
	pnpm run check

.PHONY: api-client
api-client: web-install ## Regenerate the TypeScript API client from the OpenAPI files
	pnpm --filter ./packages/api-client run generate

.PHONY: api-client-check
api-client-check: ## Fail if the API client differs from the OpenAPI files
	@MAKE='$(MAKE_COMMAND)' ./scripts/check-api-client.sh

# govulncheck needs the pinned toolchain itself on PATH, not an older go that switches to it.
.PHONY: vuln-check
vuln-check: $(GOVULNCHECK) ## Scan the Go and frontend dependencies for known vulnerabilities
	@export PATH="$$(go env GOROOT)/bin:$$PATH"; \
	for module in $(GO_MODULES); do \
	  echo "govulncheck $$module"; \
	  (cd "$$module" && $(GOVULNCHECK) ./...); \
	done
	pnpm audit --audit-level high

# Exceptions belong in .gitleaks.toml, where a review sees them. A secret must not pass
# because of a gitleaks:allow comment, a .gitleaksignore file or a GITLEAKS_CONFIG variable.
GITLEAKS_SCAN = if [ -e .gitleaksignore ]; then echo '.gitleaksignore is not allowed' >&2; exit 1; fi; \
  $(GITLEAKS) git --redact --no-banner --verbose --ignore-gitleaks-allow --config .gitleaks.toml

# Merge commits are diffed against their first parent: by default git log shows no diff
# for a merge, and a secret added while resolving a conflict would go unnoticed.
.PHONY: secret-scan
secret-scan: secret-scan-check ## Scan the full Git history for secrets
	@if [ "$$(git rev-parse --is-shallow-repository)" = true ]; then \
	  echo "secret-scan: shallow clone, the full history is not available" >&2; exit 1; \
	fi
	$(GITLEAKS_SCAN) --log-opts="--all --full-history --diff-merges=first-parent" .

.PHONY: secret-scan-staged
secret-scan-staged: $(GITLEAKS) ## Scan the staged changes for secrets (pre-commit hook)
	@$(GITLEAKS_SCAN) --staged .

.PHONY: secret-scan-check
secret-scan-check: $(GITLEAKS) ## Check that the secret scan finds test secrets and allows placeholders
	@MAKE='$(MAKE_COMMAND)' ./scripts/check-secret-scan.sh

# --- Development environment ---------------------------------------------------

.env:
	cp .env.example .env

.PHONY: dev-up
dev-up: .env ## Start the development environment and wait until it is healthy
	$(COMPOSE) up --detach --build --wait

.PHONY: dev-down
dev-down: .env ## Stop the development environment and keep its data
	$(COMPOSE) down

.PHONY: dev-reset
dev-reset: .env ## Stop the development environment and DELETE its local data
	$(COMPOSE) down --volumes

.PHONY: seed
seed: .env ## Load the development seed and print a new API key once
	$(COMPOSE) run --rm seed

.PHONY: credit
credit: .env ## Give an organization that signed up 500 BDT of fake credit (ORG=<its id>)
	$(COMPOSE) run --rm seed -dev -credit-org '$(ORG)'

.PHONY: staff
staff: .env ## Run an operator command (ARGS='create -email you@example.invalid -role owner')
	$(COMPOSE) run --rm staff $(ARGS)

.PHONY: dev-check
dev-check: ## Check isolation, roles, secrets, gateway recovery, restart and reset on a throwaway stack
	./scripts/check-dev-stack.sh

# --- Images --------------------------------------------------------------------

# Core and the mock upstream build from their Go module. Any other Dockerfile in
# deploy/docker (the frontends) builds from the repository root.
ROOT_DOCKERFILES := $(filter-out %/core.Dockerfile,$(wildcard deploy/docker/*.Dockerfile))

.PHONY: images
images: ## Build every container image
	docker build -t bdrouter/core:dev -f deploy/docker/core.Dockerfile apps/core
	docker build -t bdrouter/mock-upstream:dev -f tests/mock-upstream/Dockerfile tests
	@for file in $(ROOT_DOCKERFILES); do \
	  docker build -t "bdrouter/$$(basename "$$file" .Dockerfile):dev" -f "$$file" .; \
	done

# --- Suites that need Docker ---------------------------------------------------
# Results go to tests/results/<suite>/, which Git ignores and CI uploads.

# The settlement tests are here too: the interleavings of T2, crashes, and an unavailable
# database. PACKAGE and RUN select a part, for example PACKAGE=./internal/settlement/
# RUN=EveryOrder. CI runs everything.
.PHONY: test-integration
test-integration: ## Run the Core tests that need PostgreSQL and Valkey (PACKAGE=./internal/wallet/, RUN=Name)
	./scripts/test-integration.sh $(if $(RUN),-run '$(RUN)') '$(or $(PACKAGE),./...)'

.PHONY: measure-wallet
measure-wallet: ## Measure contention on one busy wallet (T16); prints numbers and passes no judgement
	./scripts/test-integration.sh -tags integration,measure -race=false -timeout 15m -v -run '^TestMeasureHotWallet$$' ./internal/billing/

# GROUP=A runs the tests of one group, RUN=CT21 the tests whose name matches. The
# summary decides only without a filter: then every test of the gate must have left a
# result in this run.
CONTRACT_FILTER := $(if $(RUN),$(RUN),$(if $(GROUP),^Test$(GROUP)_))
CONTRACT_LOG    := tests/results/contract/test$(if $(RUN),-run,$(if $(GROUP),-$(GROUP))).log

.PHONY: test-contract
test-contract: ## Run the gateway contract tests against the pinned image (GROUP=A, RUN=CT21)
	@mkdir -p tests/results/contract
	@status=0; started=$$(date -u +%Y-%m-%dT%H:%M:%SZ); \
	(cd tests && go test -tags contract -count=1 -timeout 30m -v $(if $(CONTRACT_FILTER),-run '$(CONTRACT_FILTER)') ./contract/) 2>&1 \
	  | tee '$(CONTRACT_LOG)' || status=1; \
	if grep -q 'no tests to run' '$(CONTRACT_LOG)'; then echo 'no test matches the filter' >&2; status=1; fi; \
	(cd tests && go run ./cmd/contract-summary $(if $(CONTRACT_FILTER),,-all -since "$$started")) || $(if $(CONTRACT_FILTER),true,status=1); \
	exit $$status

.PHONY: test-adapter
test-adapter: ## Run the tests of the gateway adapter against the pinned image
	cd tests && go test -tags adapter -count=1 -timeout 15m -v ./adapter/

.PHONY: test-e2e
test-e2e: ## Run the end-to-end tests: requests, streams and faults on the whole stack
	mkdir -p tests/results/e2e
	cd tests && go test -tags e2e -count=1 -timeout 20m -v ./e2e/... 2>&1 | tee results/e2e/test.log
