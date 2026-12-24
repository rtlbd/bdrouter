#!/usr/bin/env bash
# Checks the development environment against the acceptance criteria of work package 1.4
# (docs/DEVELOPMENT_ROADMAP.md): isolation, database roles, Valkey policy, recovery of the
# gateway, restart, reset.
#
#   scripts/check-dev-stack.sh                      every service
#   scripts/check-dev-stack.sh bifrost mailpit ...  these services and what they depend on
#
# It starts a stack of its own, on free ports and with the values of .env.example, and removes
# it at the end. A development environment that is running is not touched. Set COMPOSE_FILE to
# add an override file.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

readonly project="bdrouter-check-$$"
export COMPOSE_PROJECT_NAME="$project"
readonly compose_file=deploy/compose/docker-compose.dev.yml
export COMPOSE_FILE="${COMPOSE_FILE:-$compose_file}"
# Port 0 lets Docker choose a free one.
export INFERENCE_PORT=0 MANAGEMENT_PORT=0 ADMIN_PORT=0 WEB_PORT=0 ADMIN_WEB_PORT=0 MAILPIT_PORT=0
services=("$@")

# shellcheck source=/dev/null
source .env.example
# shellcheck source=/dev/null
source deploy/bifrost/VERSION

failures=0
section() { printf '\n%s\n' "$1"; }
pass() { printf '  ok    %s\n' "$1"; }
fail() { printf '  FAIL  %s\n' "$1"; failures=$((failures + 1)); }

# check NAME COMMAND...: the command must succeed.
check() {
  local name=$1 output; shift
  if output=$("$@" 2>&1); then pass "$name"; else fail "$name${output:+: $output}"; fi
}

# equal NAME ACTUAL EXPECTED
equal() {
  if [[ "$2" == "$3" ]]; then pass "$1"; else fail "$1: got '$2', expected '$3'"; fi
}

# refused NAME PATTERN COMMAND...: the command must fail with a message that matches PATTERN,
# so that a broken check cannot look like a refusal.
refused() {
  local name=$1 pattern=$2 output; shift 2
  if output=$("$@" 2>&1); then fail "$name: succeeded"
  elif [[ "$output" =~ $pattern ]]; then pass "$name"
  else fail "$name: failed for another reason: $output"; fi
}

compose() { docker compose --env-file .env.example "$@"; }
start() { compose up --detach --build --wait ${services[@]+"${services[@]}"}; }
in_service() { local service=$1; shift; compose exec -T "$service" "$@"; }

# Quiet, because `refused` looks at the output.
on_db_net() { compose --progress quiet run --rm --no-deps --entrypoint nc postgres-init -z -w 3 "$@"; }

container() { compose ps --all --quiet "$1"; }
running() { [[ -n "$(compose ps --quiet --status running "$1")" ]]; }
inspect() { docker inspect --format "$2" "$(container "$1")"; }

# Runs SQL as the superuser through the socket of the container.
admin_sql() { in_service postgres psql --no-psqlrc -U postgres -d "$1" -v ON_ERROR_STOP=1 -Atqc "$2"; }

# Runs SQL over the network with a password, as the services do.
sql() {
  local role=$1 database=$2 password; shift 2
  case $role in
    bdrouter_owner) password=$BDROUTER_OWNER_PASSWORD ;;
    bdrouter_app) password=$BDROUTER_APP_PASSWORD ;;
    bdrouter_ro) password=$BDROUTER_RO_PASSWORD ;;
    bifrost) password=$BIFROST_DB_PASSWORD ;;
  esac
  compose exec -T -e PGPASSWORD="$password" postgres \
    psql --no-psqlrc -h postgres -U "$role" -d "$database" -v ON_ERROR_STOP=1 -Atqc "$1"
}

cleanup() {
  local status=$?
  if ((status != 0)); then
    compose ps --all || true
    compose logs --tail 20 || true
  fi
  compose down --volumes --remove-orphans --rmi local >/dev/null 2>&1 || true
}
trap cleanup EXIT

# --- The checks ----------------------------------------------------------------

check_images() {
  section 'Images'
  local images
  images=$(COMPOSE_FILE=$compose_file compose config --images)
  equal 'every image that is not built here is pinned by digest' \
    "$(grep -v "^$project-" <<<"$images" | grep -v '@sha256:[0-9a-f]\{64\}$' || true)" ''
  check 'the gateway image is the one of deploy/bifrost/VERSION' \
    grep -qxF "$BIFROST_IMAGE_REPOSITORY:$BIFROST_VERSION@$BIFROST_IMAGE_DIGEST" <<<"$images"
}

check_health() {
  section 'Health'
  local service
  for service in $(compose ps --services --status running); do
    equal "$service" "$(inspect "$service" '{{if .State.Health}}{{.State.Health.Status}}{{else}}no health check{{end}}')" healthy
  done
  for service in postgres-init migrate; do
    [[ -n "$(container "$service")" ]] || continue
    equal "$service (one-shot)" "$(inspect "$service" '{{.State.Status}} {{.State.ExitCode}}')" 'exited 0'
  done
}

expected_networks() {
  case $1 in
    core) echo 'app-net cache-net db-net gw-net' ;;
    bifrost) echo 'gw-db-net gw-net' ;;
    mock-upstream) echo 'gw-net' ;;
    postgres) echo 'db-net gw-db-net' ;;
    postgres-init | migrate) echo 'db-net' ;;
    valkey) echo 'cache-net' ;;
    web | admin | mailpit) echo 'app-net' ;;
    *) echo 'unknown service' ;;
  esac
}

check_networks() {
  section 'Networks'
  local service networks network ports ip target port source
  for service in $(compose ps --all --services); do
    # shellcheck disable=SC2016 # a Go template, not shell
    networks=$(inspect "$service" '{{range $name, $_ := .NetworkSettings.Networks}}{{println $name}}{{end}}')
    networks=$(sed "/^$/d; s/^${project}_//" <<<"$networks" | sort | paste -sd ' ' -)
    equal "$service is attached to $networks" "$networks" "$(expected_networks "$service")"
  done
  for network in gw-net db-net gw-db-net cache-net; do
    docker network inspect "${project}_$network" >/dev/null 2>&1 || continue
    equal "$network has no route to the internet" \
      "$(docker network inspect --format '{{.Internal}}' "${project}_$network")" true
  done

  ports=$(compose ps --all --quiet | xargs -n 1 docker port | sed 's/.* -> //')
  equal 'ports are published on 127.0.0.1 only' "$(grep -v '^127\.0\.0\.1:' <<<"$ports" || true)" ''
  for service in bifrost postgres valkey mock-upstream; do
    running "$service" || continue
    equal "$service publishes no port" "$(docker port "$(container "$service")")" ''
  done

  if running mailpit; then
    check 'control: the host reaches a published port' \
      curl -sS --max-time 5 -o /dev/null "http://$(docker port "$(container mailpit)" 8025/tcp)/"
  fi
  if running bifrost; then
    check 'control: the gateway answers on gw-net' \
      in_service mock-upstream /mock-upstream healthcheck -url http://bifrost:8080/health
    # postgres-init stands for every service that has db-net and not gw-net: migrate and seed,
    # which have no shell, and later the parts of Core that do not need the gateway.
    check 'control: a service of db-net alone reaches PostgreSQL' on_db_net postgres 5432
    refused 'a service of db-net alone cannot resolve the gateway' 'bad address' on_db_net bifrost 8080
    for ip in $(inspect bifrost '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}'); do
      refused 'a service of db-net alone cannot reach the gateway by address' '^$|unreachable|timed out' \
        on_db_net "$ip" 8080
    done
    for ip in $(inspect bifrost '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}'); do
      refused 'the host cannot reach the gateway by its container address' 'curl: \((7|28)\)' \
        curl -sS --connect-timeout 3 --noproxy '*' -o /dev/null "http://$ip:8080/health"
    done
  fi

  # mailpit has the same network as the frontends, so it stands in when they are not started.
  for source in mailpit web admin; do
    running "$source" || continue
    if running core; then
      check "control: $source reaches core" in_service "$source" nc -z -w 3 core 8080
    fi
    for target in postgres:5432 valkey:6379 bifrost:8080 mock-upstream:8080; do
      service=${target%:*} port=${target#*:}
      running "$service" || continue
      refused "$source cannot resolve $service" 'bad address' in_service "$source" nc -z -w 3 "$service" "$port"
      for ip in $(inspect "$service" '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}'); do
        # nc prints nothing when it times out. "Connection refused" would mean a route exists.
        refused "$source cannot reach $service by address" '^$|unreachable|timed out' \
          in_service "$source" nc -z -w 3 "$ip" "$port"
      done
    done
  done
}

check_roles() {
  section 'Database roles'
  local role database
  equal 'no role has an attribute or a membership that widens its rights' "$(admin_sql postgres "
    SELECT rolname FROM pg_roles
    WHERE rolname IN ('bdrouter_owner', 'bdrouter_app', 'bdrouter_ro', 'bifrost')
      AND NOT (rolcanlogin AND NOT (rolsuper OR rolcreaterole OR rolcreatedb OR rolreplication OR rolbypassrls)
               AND NOT EXISTS (SELECT FROM pg_auth_members WHERE member = pg_roles.oid))")" ''
  # The privileges are checked apart from the connections, which pg_hba.conf refuses as well.
  equal 'CONNECT is granted to the roles of each database only' "$(admin_sql postgres "
    SELECT string_agg(datname || '/' || rolname, ' ' ORDER BY datname, rolname)
    FROM pg_roles, pg_database
    WHERE rolname IN ('bdrouter_owner', 'bdrouter_app', 'bdrouter_ro', 'bifrost')
      AND datallowconn AND has_database_privilege(rolname, datname, 'CONNECT')")" \
    'bdrouter/bdrouter_app bdrouter/bdrouter_owner bdrouter/bdrouter_ro bifrost/bifrost'

  for role in bdrouter_owner bdrouter_app bdrouter_ro; do
    check "$role connects to bdrouter" sql "$role" bdrouter 'SELECT 1'
  done
  check 'bifrost connects to bifrost' sql bifrost bifrost 'SELECT 1'
  for role in bdrouter_owner bdrouter_app bdrouter_ro; do
    refused "$role cannot connect to bifrost" 'no pg_hba.conf entry' sql "$role" bifrost 'SELECT 1'
  done
  for database in bdrouter postgres template1; do
    refused "bifrost cannot connect to $database" 'no pg_hba.conf entry' sql bifrost "$database" 'SELECT 1'
  done

  # A table as a migration would create it, with nothing but the default privileges.
  check 'bdrouter_owner runs DDL' sql bdrouter_owner bdrouter \
    'CREATE TABLE check_probe (id bigint GENERATED ALWAYS AS IDENTITY, note text);
     CREATE FUNCTION check_probe_function() RETURNS int LANGUAGE sql AS $$ SELECT 1 $$'
  check 'bdrouter_owner can create the extensions of the schema' sql bdrouter_owner bdrouter \
    'BEGIN; CREATE EXTENSION IF NOT EXISTS citext; CREATE EXTENSION IF NOT EXISTS btree_gist; ROLLBACK'
  check 'bdrouter_app reads and inserts by default' sql bdrouter_app bdrouter \
    "INSERT INTO check_probe (note) VALUES ('x'); SELECT note FROM check_probe"
  check 'bdrouter_ro reads by default' sql bdrouter_ro bdrouter 'SELECT note FROM check_probe'

  local -a denied=(
    "UPDATE check_probe SET note = 'y'"
    'DELETE FROM check_probe'
    'TRUNCATE check_probe'
    'CREATE TABLE app_probe (id int)'
    'CREATE TEMPORARY TABLE app_probe (id int)'
    'CREATE SCHEMA app_probe'
    'CREATE FUNCTION app_probe() RETURNS int LANGUAGE sql AS $$ SELECT 1 $$'
    'CREATE EXTENSION hstore'
    'CREATE INDEX ON check_probe (note)'
    'ALTER TABLE check_probe ADD COLUMN more text'
    'ALTER TABLE check_probe DISABLE TRIGGER ALL'
    'DROP TABLE check_probe'
    'SELECT check_probe_function()'
  )
  local statement
  for statement in "${denied[@]}"; do
    refused "bdrouter_app cannot: $statement" 'permission denied|must be owner' \
      sql bdrouter_app bdrouter "$statement"
  done
  refused 'bdrouter_ro cannot write' 'permission denied' \
    sql bdrouter_ro bdrouter "INSERT INTO check_probe (note) VALUES ('x')"
  check 'bdrouter_owner removes the probe' sql bdrouter_owner bdrouter \
    'DROP TABLE check_probe; DROP FUNCTION check_probe_function()'
}

check_migrated_schema() {
  section 'Privileges on the migrated tables'
  # The service has run already when core was started; a second run must change nothing.
  check 'bdrouter migrate succeeds as bdrouter_owner' compose run --rm migrate
  equal 'bdrouter_app owns nothing' "$(admin_sql bdrouter "
    SELECT count(*) FROM pg_shdepend d JOIN pg_roles r ON r.oid = d.refobjid
    WHERE r.rolname IN ('bdrouter_app', 'bdrouter_ro') AND d.deptype = 'o'")" 0
  equal 'the ledger is append-only for bdrouter_app' "$(admin_sql bdrouter "
    SELECT string_agg(t || ':' || p, ' ' ORDER BY t, p)
    FROM unnest(ARRAY['ledger_entries', 'ledger_transactions']) AS t,
         unnest(ARRAY['SELECT', 'INSERT', 'UPDATE', 'DELETE', 'TRUNCATE', 'TRIGGER']) AS p
    WHERE has_table_privilege('bdrouter_app', t, p)")" \
    'ledger_entries:INSERT ledger_entries:SELECT ledger_transactions:INSERT ledger_transactions:SELECT'
  equal 'bdrouter_ro sees no secret-bearing column' "$(admin_sql bdrouter "
    SELECT string_agg(table_name || '.' || column_name, ' ') FROM information_schema.columns
    WHERE table_schema = 'public'
      AND column_name IN ('password_hash', 'secret_hash', 'token_hash', 'code_hash',
                          'secret_encrypted', 'totp_secret_encrypted')
      AND has_column_privilege('bdrouter_ro', format('%I.%I', table_schema, table_name), column_name, 'SELECT')")" ''
  equal 'bdrouter_app has no access to the migration history' \
    "$(admin_sql bdrouter "SELECT has_schema_privilege('bdrouter_app', 'migration', 'USAGE')")" f
}

check_valkey() {
  section 'Valkey'
  running valkey || { echo '  not checked: the service valkey was not started'; return; }
  equal 'the eviction policy is volatile-lru' \
    "$(in_service valkey valkey-cli --raw CONFIG GET maxmemory-policy | tail -n 1)" volatile-lru
  check 'a memory limit makes the policy effective' \
    test "$(in_service valkey valkey-cli --raw CONFIG GET maxmemory | tail -n 1)" -gt 0
}

# Bifrost can report healthy without a working profile; only an authenticated request shows it.
# gateway_request KEY [MESSAGE]
gateway_request() {
  in_service bifrost wget -q -O /dev/null \
    --header "x-bf-vk: $1" --header 'content-type: application/json' \
    --post-data '{"model":"mock-upstream/mock-chat-1","messages":[{"role":"user","content":"'"${2:-check}"'"}]}' \
    http://127.0.0.1:8080/v1/chat/completions
}

check_gateway() {
  section 'Gateway'
  running bifrost || { echo '  not checked: the service bifrost was not started'; return; }
  check 'a request with the profile key reaches the mock provider' gateway_request "$BIFROST_VK_MANAGED_DEFAULT"
  refused 'a request with another key is refused' 'HTTP/1.1 401' gateway_request 'dev-only-wrong-key'
}

# An answer with a negative number of tokens ended the gateway while its telemetry plugin was on
# (CT-13).
check_negative_count() {
  section 'An impossible answer of a provider'
  running bifrost || { echo '  not checked: the service bifrost was not started'; return; }
  local before
  before=$(inspect bifrost '{{.RestartCount}} {{.State.StartedAt}}')
  check 'the gateway answers' gateway_request "$BIFROST_VK_MANAGED_DEFAULT" '[[mock:{\"usage\":{\"prompt\":-10}}]]'
  sleep 2
  equal 'the process of the gateway goes on' "$(inspect bifrost '{{.RestartCount}} {{.State.StartedAt}}')" "$before"
}

# SIGQUIT ends a Go process with an error, as a panic does.
check_recovery() {
  section 'Recovery of the gateway'
  running bifrost || { echo '  not checked: the service bifrost was not started'; return; }
  local before after
  before=$(inspect bifrost '{{.RestartCount}} {{.State.StartedAt}}')
  check 'end the process with an error' in_service bifrost sh -c 'kill -QUIT 1'
  for _ in {1..60}; do
    after=$(inspect bifrost '{{.RestartCount}} {{.State.StartedAt}}')
    running bifrost || { sleep 5; running bifrost || break; }
    [[ "$after" != "$before" && "$(inspect bifrost '{{.State.Health.Status}}')" == healthy ]] && break
    sleep 1
  done
  if ! running bifrost; then
    fail 'the process ended, and Docker did not start it again'
    return
  elif [[ "$after" == "$before" ]]; then
    fail 'the process did not end'
    return
  fi
  equal 'Docker has started the process again' "${after%% *}" "$((${before%% *} + 1))"
  check_gateway
}

readonly identifier='SELECT system_identifier FROM pg_control_system()'

check_restart() {
  section 'Second start on the same volumes'
  local before
  before=$(admin_sql postgres "$identifier")
  check 'write a marker' sql bdrouter_owner bdrouter 'CREATE TABLE check_marker (id int)'
  check 'down' compose down
  check 'up' start
  equal 'PostgreSQL kept its cluster' "$(admin_sql postgres "$identifier")" "$before"
  check 'the marker is still there' sql bdrouter_owner bdrouter 'TABLE check_marker'
  check_health
  check_gateway
}

check_reset() {
  section 'Reset'
  check 'volumes exist before' test -n "$(docker volume ls --quiet --filter "label=com.docker.compose.project=$project")"
  # The command of `make dev-reset`.
  check 'down --volumes' compose down --volumes
  equal 'no volume is left' "$(docker volume ls --quiet --filter "label=com.docker.compose.project=$project")" ''
  equal 'no container is left' "$(docker ps --all --quiet --filter "label=com.docker.compose.project=$project")" ''
}

check_images
section 'First start on empty volumes'
check 'up' start
((failures == 0)) || exit 1
check_health
check_networks
check_roles
check_migrated_schema
check_valkey
check_gateway
check_negative_count
check_recovery
check_restart
check_reset

echo
if ((failures > 0)); then echo "$failures check(s) failed" >&2; exit 1; fi
echo 'All checks passed.'
