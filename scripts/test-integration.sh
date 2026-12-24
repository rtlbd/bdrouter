#!/usr/bin/env bash
# Runs the Core integration tests (build tag "integration") against PostgreSQL and Valkey.
#
# Uses the servers named by TEST_DATABASE_URL, whose role must be a superuser, and by
# TEST_VALKEY_URL. For each one that is not set, starts a throwaway container and removes it
# afterwards.
#
#   scripts/test-integration.sh                               every package
#   scripts/test-integration.sh -run Name ./internal/wallet/  arguments of go test
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../apps/core"

# Same images as the development environment.
readonly valkey_image='valkey/valkey:8-alpine@sha256:082126f460d612af52b7266ca1b20e870a2f03487c680fabd1d6c053f6d2d6b1'
readonly image='postgres:16-alpine@sha256:e7642ac3e515e24afb33f63eb6a21f3326e4c0ae6110129f5ef206ee48502c93'
readonly password='dev-only-integration-test'

containers=()
trap '((${#containers[@]} == 0)) || docker stop "${containers[@]}" >/dev/null' EXIT

if [[ -z "${TEST_DATABASE_URL:-}" ]]; then
  container=$(docker run --detach --rm --publish 127.0.0.1::5432 \
    --env POSTGRES_PASSWORD="$password" "$image")
  containers+=("$container")

  # The image first runs a temporary server that listens on a socket only, so ask over TCP.
  ready=''
  for _ in {1..60}; do
    if docker exec "$container" pg_isready --quiet --host 127.0.0.1; then ready=yes; break; fi
    sleep 1
  done
  if [[ -z "$ready" ]]; then
    docker logs "$container" >&2
    echo 'PostgreSQL did not become ready' >&2
    exit 1
  fi

  address=$(docker port "$container" 5432/tcp)
  export TEST_DATABASE_URL="postgres://postgres:$password@$address/postgres?sslmode=disable"
fi

if [[ -z "${TEST_VALKEY_URL:-}" ]]; then
  container=$(docker run --detach --rm --publish 127.0.0.1::6379 "$valkey_image")
  containers+=("$container")
  ready=''
  for _ in {1..60}; do
    if docker exec "$container" valkey-cli ping >/dev/null 2>&1; then ready=yes; break; fi
    sleep 0.5
  done
  if [[ -z "$ready" ]]; then
    docker logs "$container" >&2
    echo 'Valkey did not become ready' >&2
    exit 1
  fi
  TEST_VALKEY_URL="valkey://$(docker port "$container" 6379/tcp)"
  export TEST_VALKEY_URL
fi

if (($# == 0)); then set -- ./...; fi
go test -tags integration -race -count=1 "$@"
