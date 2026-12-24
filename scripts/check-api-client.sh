#!/usr/bin/env bash
# Regenerates the TypeScript API client and fails if that changes any file.
# It compares content before and after, so it also works with uncommitted changes.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

checksums() {
  find packages/api-client -name node_modules -prune -o -name dist -prune -o -type f -print0 |
    sort -z | xargs -0 sha256sum
}

before=$(checksums)
make --no-print-directory api-client
if ! diff <(printf '%s\n' "$before") <(checksums); then
  echo 'The API client does not match the OpenAPI files. Run "make api-client" and commit the result.' >&2
  exit 1
fi
