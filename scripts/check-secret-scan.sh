#!/usr/bin/env bash
# Checks that the secret scan finds what it must find and lets development placeholders
# pass. It stages files in a throwaway repository and runs the target of the pre-commit
# hook there. The secrets are random and are made here, so none is in this file.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
repo=$(mktemp -d)
trap 'rm -rf "$repo"' EXIT
# A Git hook sets variables that point to the repository of the hook.
unset GIT_DIR GIT_INDEX_FILE GIT_WORK_TREE

random() { head -c 4096 /dev/urandom | LC_ALL=C tr -dc 'A-Za-z0-9' | cut -c "1-$1"; }
scan() {
  "${MAKE:-make}" --no-print-directory -C "$repo" -f "$root/Makefile" BIN="$root/.bin" secret-scan-staged 2>&1
}

git init --quiet "$repo"
cp "$root/.gitleaks.toml" "$repo"
password=$(random 32)
key="bdr_live_$(random 12)_$(random 49)"

mkdir "$repo/allowed" "$repo/refused"
cat >"$repo/allowed/placeholders" <<'EOF'
postgres://app:dev-only-password@db:5432/bdrouter
postgres://app:${BDROUTER_APP_PASSWORD}@db:5432/bdrouter
postgres://app:$password@db:5432/bdrouter
postgres://user:password@host:port/database
sk-bf-dev-only-virtual-key
http://localhost:8080/v1/models?owner=someone@example
{"url": "http://localhost:8080", "email":"someone@example"}
EOF
git -C "$repo" add .
if ! output=$(scan); then
  printf '%s\nThe secret scan refuses development placeholders.\n' "$output" >&2
  exit 1
fi

cd "$repo/refused"
app=postgres://app # apart from the passwords, so that the scan accepts this file
echo "$key" >api-key
echo "$key # gitleaks:allow" >allow-comment
echo "sk-bf-$(random 32)" >virtual-key
echo "DATABASE_URL=$app:$password@db:5432/bdrouter" >postgres-url
echo "url: \"rediss://:$password@cache:6379/0\"" >redis-url
echo "https://robot:$password@proxy.example/" >https-url
echo "$app:dev-only-$password@db/bdrouter" >random-after-dev-only
echo "$app:%24$password@db/bdrouter" >escaped-password
echo "$app:\$2$password@db/bdrouter" >dollar-password
echo "$app:4$(random 9)/$password@db/bdrouter" >slash-in-password
echo "$app@server:$password@db/bdrouter" >at-sign-in-user
echo "{\"url\": \"postgres:\\/\\/app:$password@db\\/bdrouter\"}" >escaped-slashes
echo "DB_$app:$password@db/bdrouter" >glued-scheme
printf 'http://localhost:8080/%s\n' "$app:$password@db/bdrouter" >after-a-port
git -C "$repo" add .
# Only the configuration of the repository counts.
printf '[allowlist]\npaths = [".*"]\n' >"$repo/.git/other.toml"
export GITLEAKS_CONFIG="$repo/.git/other.toml"
if output=$(scan); then
  echo 'The secret scan accepts every secret.' >&2
  exit 1
fi
status=0
for file in *; do
  if ! grep -q "File: *refused/$file\$" <<<"$output"; then
    echo "The secret scan does not find: $file" >&2
    status=1
  fi
done
if grep -q "$password" <<<"$output"; then
  echo 'The secret scan prints the secret that it found.' >&2
  status=1
fi
# A file with exceptions besides .gitleaks.toml stops the scan, even with nothing to find.
git -C "$repo" rm --quiet --force -r --cached refused
touch "$repo/.gitleaksignore"
if output=$(scan); then
  echo 'The secret scan accepts a .gitleaksignore file.' >&2
  status=1
fi
exit "$status"
