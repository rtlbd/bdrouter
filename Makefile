# One entry point for local work and CI. `make help` lists the targets.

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
UNIT_TEST_PACKAGES = $$(go list ./... | grep -Ev '/(contract|e2e)(/|$$)')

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
	./scripts/check-api-client.sh

# govulncheck needs the pinned toolchain itself on PATH, not an older go that switches to it.
.PHONY: vuln-check
vuln-check: $(GOVULNCHECK) ## Scan the Go and frontend dependencies for known vulnerabilities
	@export PATH="$$(go env GOROOT)/bin:$$PATH"; \
	for module in $(GO_MODULES); do \
	  echo "govulncheck $$module"; \
	  (cd "$$module" && $(GOVULNCHECK) ./...); \
	done
	pnpm audit --audit-level high

# Merge commits are diffed against their first parent: by default git log shows no diff
# for a merge, and a secret added while resolving a conflict would go unnoticed.
.PHONY: secret-scan
secret-scan: $(GITLEAKS) ## Scan the full Git history for secrets
	@if [ "$$(git rev-parse --is-shallow-repository)" = true ]; then \
	  echo "secret-scan: shallow clone, the full history is not available" >&2; exit 1; \
	fi
	$(GITLEAKS) git --redact --no-banner --verbose \
	  --log-opts="--all --full-history --diff-merges=first-parent" .

.PHONY: secret-scan-staged
secret-scan-staged: $(GITLEAKS) ## Scan the staged changes for secrets (pre-commit hook)
	@$(GITLEAKS) git --staged --redact --no-banner --verbose .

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

.PHONY: dev-check
dev-check: ## Check isolation, database roles, restart and reset on a throwaway stack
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

.PHONY: test-integration
test-integration: ## Run the Core tests that need PostgreSQL
	./scripts/test-integration.sh

.PHONY: test-contract
test-contract: ## Run the gateway contract tests against the pinned image
	mkdir -p tests/results/contract
	cd tests && go test -tags contract -count=1 -timeout 40m -v ./contract/... 2>&1 | tee results/contract/test.log

.PHONY: test-e2e
test-e2e: ## Run the end-to-end test of the walking skeleton
	mkdir -p tests/results/e2e
	cd tests && go test -tags e2e -count=1 -timeout 20m -v ./e2e/... 2>&1 | tee results/e2e/test.log
