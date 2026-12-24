#!/usr/bin/env bash
# Regenerates the TypeScript API client and fails if that changes any file.
# It compares content before and after, so it also works with uncommitted changes.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
generated=packages/api-client/src/generated
before=$(mktemp -d)
trap 'rm -rf "$before"' EXIT

cp -R "$generated/." "$before"
"${MAKE:-make}" --no-print-directory api-client
if ! diff -r "$before" "$generated"; then
  echo 'The API client does not match the OpenAPI files. Run "make api-client" and commit the result.' >&2
  exit 1
fi
