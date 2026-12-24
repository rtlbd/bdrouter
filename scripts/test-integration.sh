#!/usr/bin/env bash
# Runs the Core integration tests (build tag "integration") against PostgreSQL.
#
# Uses the server named by TEST_DATABASE_URL when it is set; its role must be a
# superuser. Otherwise starts a throwaway container and removes it afterwards.
#
#   scripts/test-integration.sh                               every package
#   scripts/test-integration.sh -run Name ./internal/wallet/  arguments of go test
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../apps/core"

# Same image as the development environment.
readonly image='postgres:16-alpine@sha256:e7642ac3e515e24afb33f63eb6a21f3326e4c0ae6110129f5ef206ee48502c93'
readonly password='dev-only-integration-test'

if [[ -z "${TEST_DATABASE_URL:-}" ]]; then
  container=$(docker run --detach --rm --publish 127.0.0.1::5432 \
    --env POSTGRES_PASSWORD="$password" "$image")
  trap 'docker stop "$container" >/dev/null' EXIT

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

if (($# == 0)); then set -- ./...; fi
go test -tags integration -race -count=1 "$@"
