#!/usr/bin/env bash
# Checks the development environment against the acceptance criteria of work package 1.4
# (docs/DEVELOPMENT_ROADMAP.md): isolation, database roles, Valkey users and policy, recovery of
# the gateway, restart, reset. Since Phase 3 also which process has which secret, the processes of
# Core run apart from each other, and the exported heads of the audit chain.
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
export AUDIT_EXPORT_INTERVAL=1s
services=("$@")
readonly parts=(core-edge core-api core-admin core-worker)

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

# not_running TEXT: without a list of services everything must run, so a check that is left out
# because a service ended is a failure.
not_running() {
  if ((${#services[@]} > 0)); then printf '  not checked: %s\n' "$1"; else fail "$1"; fi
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

# Runs nc with the network of a service whose image has no shell: in_net_of SERVICE HOST PORT.
in_net_of() {
  docker run --rm --network "container:$(container "$1")" --entrypoint nc \
    "$(inspect postgres '{{.Config.Image}}')" -z -w 3 "$2" "$3"
}

container() { compose --profile split ps --all --quiet "$1"; }
running() { [[ -n "$(compose --profile split ps --quiet --status running "$1")" ]]; }
inspect() { docker inspect --format "$2" "$(container "$1")"; }

# Runs SQL as the superuser through the socket of the container.
admin_sql() { in_service postgres psql --no-psqlrc -U postgres -d "$1" -v ON_ERROR_STOP=1 -Atqc "$2"; }

# Runs SQL over the network with a password, as the services do.
sql() {
  local role=$1 database=$2 password; shift 2
  case $role in
    bdrouter_owner) password=$BDROUTER_OWNER_PASSWORD ;;
    bdrouter_app) password=$BDROUTER_APP_PASSWORD ;;
    bdrouter_worker) password=$BDROUTER_WORKER_PASSWORD ;;
    bdrouter_staff) password=$BDROUTER_STAFF_PASSWORD ;;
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
  compose --profile split --profile seed down --volumes --remove-orphans --rmi local >/dev/null 2>&1 || true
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

# An .env file from before a change of .env.example. An empty value counts as a missing one, and the
# environment wins over the file.
check_old_settings() {
  section 'An older .env file'
  local name
  for name in BDROUTER_STAFF_PASSWORD STAFF_DATABASE_URL BDROUTER_WORKER_PASSWORD WORKER_DATABASE_URL; do
    refused "without $name Compose says what to do" "$name is missing a value: .*copy its line from .env.example" \
      env "$name=" docker compose --env-file .env.example config --quiet
  done
}

check_health() {
  section 'Health'
  local service
  if ((${#services[@]} == 0)); then
    equal 'every service runs' "$(compose ps --services --status running | sort | paste -sd ' ' -)" \
      "$(compose config --services | grep -vxE 'postgres-init|migrate' | sort | paste -sd ' ' -)"
  fi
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
    core | core-edge) echo 'app-net cache-net db-net gw-net' ;;
    core-api | core-admin) echo 'app-net cache-net db-net' ;;
    core-worker) echo 'db-net gw-net' ;;
    bifrost) echo 'gw-db-net gw-net' ;;
    mock-upstream) echo 'gw-net' ;;
    postgres) echo 'db-net gw-db-net' ;;
    postgres-init | migrate) echo 'db-net' ;;
    valkey) echo 'cache-net' ;;
    web | admin | mailpit) echo 'app-net' ;;
    *) echo 'unknown service' ;;
  esac
}

check_membership() {
  local service networks
  for service in "$@"; do
    # shellcheck disable=SC2016 # a Go template, not shell
    networks=$(inspect "$service" '{{range $name, $_ := .NetworkSettings.Networks}}{{println $name}}{{end}}')
    networks=$(sed "/^$/d; s/^${project}_//" <<<"$networks" | sort | paste -sd ' ' -)
    equal "$service is attached to $networks" "$networks" "$(expected_networks "$service")"
  done
}

check_networks() {
  section 'Networks'
  local service network ports ip target port source
  # shellcheck disable=SC2046 # one word for each service
  check_membership $(compose ps --all --services)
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
    # postgres-init stands for every service that has db-net and not gw-net, such as migrate and
    # seed, which have no shell.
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

  if running bifrost && running valkey; then
    refused 'the gateway cannot resolve Valkey' 'bad address' in_service bifrost nc -z -w 3 valkey 6379
    refused 'Valkey cannot resolve the gateway' 'bad address' in_service valkey nc -z -w 3 bifrost 8080
    refused 'Valkey cannot resolve PostgreSQL' 'bad address' in_service valkey nc -z -w 3 postgres 5432
  fi
  if running core && running mailpit; then
    check 'control: core reaches the mail catcher' in_net_of core mailpit 1025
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
  local -r all="'bdrouter_owner', 'bdrouter_app', 'bdrouter_worker', 'bdrouter_staff', 'bdrouter_ro', 'bifrost'"
  equal 'no role has an attribute that widens its rights' "$(admin_sql postgres "
    SELECT count(*), string_agg(rolname, ' ')
             FILTER (WHERE NOT rolcanlogin OR rolsuper OR rolcreaterole OR rolcreatedb OR rolreplication OR rolbypassrls)
    FROM pg_roles WHERE rolname IN ($all)")" '6|'
  equal 'the one membership gives the worker the rights of the role of customers, and no way to become it' "$(admin_sql postgres "
    SELECT string_agg(concat_ws(' ', member::regrole, 'in', roleid::regrole, inherit_option::text, set_option::text, admin_option::text), ', ')
    FROM pg_auth_members WHERE member::regrole::text IN ($all) OR roleid::regrole::text IN ($all)")" \
    'bdrouter_worker in bdrouter_app true false false'
  equal 'the roles together leave room for the administrator' "$(admin_sql postgres "
    SELECT count(*) FILTER (WHERE rolconnlimit > 0), sum(rolconnlimit) <= current_setting('max_connections')::int
           - current_setting('superuser_reserved_connections')::int - current_setting('reserved_connections')::int
    FROM pg_roles WHERE rolname IN ($all)")" '6|t'
  # With a mount of the one file, or without a reload, an update of a stack that runs would leave the
  # old rules in force, and a role that is new could not connect.
  check 'PostgreSQL sees a new version of pg_hba.conf' in_service postgres mountpoint -q /etc/postgresql
  equal 'and postgres-init makes it read the file' \
    "$(admin_sql postgres 'SELECT pg_conf_load_time() > pg_postmaster_start_time()')" t
  # The privileges are checked apart from the connections, which pg_hba.conf refuses as well.
  equal 'CONNECT is granted to the roles of each database only' "$(admin_sql postgres "
    SELECT string_agg(datname || '/' || rolname, ' ' ORDER BY datname, rolname)
    FROM pg_roles, pg_database
    WHERE rolname IN ($all)
      AND datallowconn AND has_database_privilege(rolname, datname, 'CONNECT')")" \
    'bdrouter/bdrouter_app bdrouter/bdrouter_owner bdrouter/bdrouter_ro bdrouter/bdrouter_staff bdrouter/bdrouter_worker bifrost/bifrost'

  for role in bdrouter_owner bdrouter_app bdrouter_worker bdrouter_staff bdrouter_ro; do
    check "$role connects to bdrouter" sql "$role" bdrouter 'SELECT 1'
  done
  check 'bifrost connects to bifrost' sql bifrost bifrost 'SELECT 1'
  for role in bdrouter_owner bdrouter_app bdrouter_worker bdrouter_staff bdrouter_ro; do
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
  check 'bdrouter_ro reads by default' sql bdrouter_ro bdrouter 'SELECT note FROM check_probe'

  # A migration grants each role of the running processes what it needs.
  local -a denied=(
    'SELECT note FROM check_probe'
    "INSERT INTO check_probe (note) VALUES ('x')"
    "SELECT nextval('check_probe_id_seq')"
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
    'SET ROLE bdrouter_owner'
  )
  local statement
  for role in bdrouter_app bdrouter_worker bdrouter_staff; do
    for statement in "${denied[@]}"; do
      refused "$role cannot: $statement" 'permission denied|must be owner' sql "$role" bdrouter "$statement"
    done
  done
  local other
  for role in bdrouter_app bdrouter_worker bdrouter_staff; do
    for other in bdrouter_app bdrouter_worker bdrouter_staff; do
      [[ "$role" != "$other" ]] || continue
      refused "$role cannot become $other" 'permission denied to set role' sql "$role" bdrouter "SET ROLE $other"
    done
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
  equal 'the roles of the running processes own nothing' "$(admin_sql bdrouter "
    SELECT count(*) FROM pg_shdepend d JOIN pg_roles r ON r.oid = d.refobjid
    WHERE r.rolname IN ('bdrouter_app', 'bdrouter_worker', 'bdrouter_staff', 'bdrouter_ro') AND d.deptype = 'o'")" 0
  local role
  for role in bdrouter_app bdrouter_worker; do
    equal "the ledger is append-only for $role" "$(admin_sql bdrouter "
      SELECT string_agg(t || ':' || p, ' ' ORDER BY t, p)
      FROM unnest(ARRAY['ledger_entries', 'ledger_transactions']) AS t,
           unnest(ARRAY['SELECT', 'INSERT', 'UPDATE', 'DELETE', 'TRUNCATE', 'TRIGGER']) AS p
      WHERE CASE WHEN p IN ('SELECT', 'INSERT', 'UPDATE') THEN has_any_column_privilege('$role', t, p)
                 ELSE has_table_privilege('$role', t, p) END")" \
      'ledger_entries:INSERT ledger_entries:SELECT ledger_transactions:INSERT ledger_transactions:SELECT'
  done
  equal 'bdrouter_ro sees no secret-bearing column' "$(admin_sql bdrouter "
    SELECT string_agg(table_name || '.' || column_name, ' ') FROM information_schema.columns
    WHERE table_schema = 'public'
      AND column_name IN ('password_hash', 'secret_hash', 'token_hash', 'code_hash',
                          'secret_encrypted', 'totp_secret_encrypted')
      AND has_column_privilege('bdrouter_ro', format('%I.%I', table_schema, table_name), column_name, 'SELECT')")" ''
  equal 'the roles of the running processes have no access to the migration history' \
    "$(admin_sql bdrouter "SELECT bool_or(has_schema_privilege(role, 'migration', 'USAGE'))
                             FROM unnest(ARRAY['bdrouter_app', 'bdrouter_worker', 'bdrouter_staff']) AS role")" f

  # TestPrivileges in apps/core/migrations has the whole list. These show, with the passwords of the
  # stack, that the roles are apart.
  local statement
  check 'control: bdrouter_staff reads the staff' sql bdrouter_staff bdrouter 'SELECT password_hash FROM staff_users'
  check 'control: bdrouter_app reads the customers' sql bdrouter_app bdrouter 'SELECT password_hash FROM users'
  for statement in 'SELECT password_hash FROM staff_users' "UPDATE staff_users SET password_hash = 'x'" \
    'SELECT token_hash FROM staff_sessions' "UPDATE approval_requests SET status = 'approved'" \
    'UPDATE org_limits SET rpm_limit = 1' 'UPDATE model_price_versions SET effective_to = now()' \
    "INSERT INTO audit_logs (id, actor_type, actor_id, action, target_type) VALUES (gen_random_uuid(), 'staff', gen_random_uuid(), 'a', 'b')"; do
    refused "bdrouter_app cannot: $statement" 'permission denied|may not write' sql bdrouter_app bdrouter "$statement"
    refused "bdrouter_worker cannot: $statement" 'permission denied|may not write' sql bdrouter_worker bdrouter "$statement"
  done
  # What the jobs find, and whoever has taken over a process of customers must not see or say.
  check 'control: bdrouter_worker reads the audit log' sql bdrouter_worker bdrouter 'SELECT action FROM audit_logs'
  check 'control: bdrouter_worker reads the findings' sql bdrouter_worker bdrouter 'SELECT code FROM reconciliation_items'
  for statement in 'SELECT action FROM audit_logs' 'SELECT code FROM reconciliation_items' \
    "UPDATE reconciliation_runs SET status = 'succeeded'" 'DELETE FROM outbox_events' \
    'SELECT finish_route_probe(gen_random_uuid(), gen_random_uuid(), now(), NULL)' 'SELECT record_route_check(gen_random_uuid(), now(), NULL)' \
    "UPDATE model_routes SET last_probe_status = 'passed'" "UPDATE route_probes SET status = 'passed'" \
    "UPDATE gateway_observations SET status = 'ok'"; do
    refused "bdrouter_app cannot: $statement" 'permission denied' sql bdrouter_app bdrouter "$statement"
  done
  if running core; then
    # Some connections of the jobs are always open, because they look for work every second or so.
    refused 'bdrouter_app cannot end a connection of the jobs' 'permission denied to terminate process' sql bdrouter_app bdrouter \
      "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = 'bdrouter_worker'"
  fi
  for statement in 'SELECT password_hash FROM users' 'SELECT secret_hash FROM api_keys' 'UPDATE wallets SET balance_micros = 1' \
    "INSERT INTO audit_logs (id, actor_type, actor_id, action, target_type) VALUES (gen_random_uuid(), 'user', gen_random_uuid(), 'a', 'b')"; do
    refused "bdrouter_staff cannot: $statement" 'permission denied|may not write' sql bdrouter_staff bdrouter "$statement"
  done
}

# valkey USER PASSWORD COMMAND...: the client of the container as this user. -e makes a refusal fail.
valkey() {
  local user=$1 password=$2; shift 2
  compose exec -T -e REDISCLI_AUTH="$password" valkey valkey-cli -e --raw --user "$user" "$@"
}

check_valkey() {
  section 'Valkey'
  running valkey || { not_running 'the service valkey was not started'; return; }
  local memory user password
  memory=$(valkey monitor "$VALKEY_MONITOR_PASSWORD" INFO memory | tr -d '\r')
  equal 'the eviction policy is volatile-lru' "$(sed -n 's/^maxmemory_policy://p' <<<"$memory")" volatile-lru
  check 'a memory limit makes the policy effective' test "$(sed -n 's/^maxmemory://p' <<<"$memory")" -gt 0

  refused 'nobody gets in without a password' 'NOAUTH' \
    in_service valkey env -u REDISCLI_AUTH valkey-cli -e PING
  refused 'the default user is off' 'WRONGPASS' valkey default "$VALKEY_SERVE_PASSWORD" PING
  # The rules have a test of their own, for which this shows that the server uses them:
  # TestTheValkeyUsersHaveTheLeastRights in apps/core/cmd/bdrouter.
  for user in core-edge core-api core-admin core-serve; do
    password=VALKEY_$(tr '[:lower:]' '[:upper:]' <<<"${user#core-}")_PASSWORD
    check "$user connects with its own password" valkey "$user" "${!password}" PING
    refused "$user cannot connect with the password of another one" 'WRONGPASS' \
      valkey "$user" "$VALKEY_MONITOR_PASSWORD" PING
    refused "$user cannot run FLUSHALL" 'NOPERM' valkey "$user" "${!password}" FLUSHALL
    refused "$user cannot run CONFIG" 'NOPERM' valkey "$user" "${!password}" CONFIG GET maxmemory
    refused "$user cannot use other keys" 'NOPERM' valkey "$user" "${!password}" GET other
  done
  check 'control: core-edge writes the authentication cache' \
    valkey core-edge "$VALKEY_EDGE_PASSWORD" SET bdr:auth:check x PX 5000
  refused 'core-api cannot write the authentication cache' 'NOPERM' \
    valkey core-api "$VALKEY_API_PASSWORD" SET bdr:auth:check x PX 5000
  refused 'core-api cannot read it' 'NOPERM' valkey core-api "$VALKEY_API_PASSWORD" GET bdr:auth:check
  check 'control: core-api removes entries' valkey core-api "$VALKEY_API_PASSWORD" DEL bdr:auth:check
  refused 'core-admin cannot remove them' 'NOPERM' valkey core-admin "$VALKEY_ADMIN_PASSWORD" DEL bdr:auth:check
  refused 'core-admin cannot reset the throttle of customers' 'NOPERM' \
    valkey core-admin "$VALKEY_ADMIN_PASSWORD" DEL bdr:throttle:customer:login:subject:check
  refused 'core-api cannot reset the throttle of staff' 'NOPERM' \
    valkey core-api "$VALKEY_API_PASSWORD" DEL bdr:throttle:staff:login:subject:check
}

# Who may have each secret of .env.example (docs/SECURITY.md section 10.3).
expected_holders() {
  case $1 in
    POSTGRES_PASSWORD) echo 'postgres postgres-init' ;;
    BDROUTER_OWNER_PASSWORD) echo 'migrate postgres-init' ;;
    BDROUTER_APP_PASSWORD) echo 'core core-api core-edge postgres-init' ;;
    BDROUTER_WORKER_PASSWORD) echo 'core core-worker postgres-init' ;;
    BDROUTER_STAFF_PASSWORD) echo 'core core-admin postgres-init' ;;
    BDROUTER_RO_PASSWORD) echo 'postgres-init' ;;
    BIFROST_DB_PASSWORD) echo 'bifrost postgres-init' ;;
    VALKEY_SERVE_PASSWORD) echo 'core valkey' ;;
    VALKEY_EDGE_PASSWORD) echo 'core-edge valkey' ;;
    VALKEY_API_PASSWORD) echo 'core-api valkey' ;;
    VALKEY_ADMIN_PASSWORD) echo 'core-admin valkey' ;;
    VALKEY_MONITOR_PASSWORD) echo 'valkey' ;;
    API_KEY_PEPPER) echo 'core core-api core-edge' ;;
    AUTH_CACHE_MAC_KEY) echo 'core core-edge' ;;
    CUSTOMER_*) echo 'core core-api' ;;
    STAFF_*) echo 'core core-admin' ;;
    BIFROST_VK_MANAGED_DEFAULT) echo 'bifrost core core-edge core-worker' ;;
    BIFROST_ADMIN_*) echo 'bifrost core core-worker' ;;
    BIFROST_ENCRYPTION_KEY | BIFROST_SETUP_TOKEN | MOCK_UPSTREAM_API_KEY) echo 'bifrost' ;;
    *) echo 'nobody: the secret is not in this list' ;;
  esac
}

# The processes that `core` runs as one. The web services stand for whoever faces the public.
check_parts() {
  section 'The processes of Core apart from each other'
  running core || { not_running 'the service core was not started'; return; }
  local part name value service holders target
  # With the settings of `core`, which has every secret, none of them starts.
  for part in edge api admin worker; do
    refused "$part does not start with the secrets of the others" "must not be given to \"bdrouter $part\"" \
      compose --progress quiet run --rm --no-deps core "$part"
  done
  # A credential of the wrong role under the right name, as after a mistake in a file of settings.
  refused 'admin does not start with the role of customers' 'must have the credential of the role bdrouter_staff' \
    compose --progress quiet run --rm --no-deps -e STAFF_DATABASE_URL="$DATABASE_URL" core-admin
  refused 'edge does not start with the role of staff' 'must have the credential of the role bdrouter_app' \
    compose --progress quiet run --rm --no-deps -e DATABASE_URL="$STAFF_DATABASE_URL" core-edge
  refused 'edge does not start with the role of the jobs' 'must have the credential of the role bdrouter_app' \
    compose --progress quiet run --rm --no-deps -e DATABASE_URL="$WORKER_DATABASE_URL" core-edge
  refused 'worker does not start with the role of customers' 'must have the credential of the role bdrouter_worker' \
    compose --progress quiet run --rm --no-deps -e WORKER_DATABASE_URL="$DATABASE_URL" core-worker
  refused 'an operator command does not start with the role of customers' 'must have the credential of the role bdrouter_staff' \
    compose --progress quiet run --rm --no-deps -e STAFF_DATABASE_URL="$DATABASE_URL" staff create -email a@example.invalid -role owner
  check 'each starts with its own' compose --profile split up --detach --no-deps --wait --wait-timeout 90 "${parts[@]}"
  check_membership "${parts[@]}"
  for part in "${parts[@]}"; do
    equal "$part publishes no port" "$(docker port "$(container "$part")")" ''
  done
  check 'control: core-edge reaches the gateway' in_net_of core-edge bifrost 8080
  check 'control: core-worker reaches the gateway' in_net_of core-worker bifrost 8080
  for part in core-api core-admin; do
    check "control: $part reaches PostgreSQL" in_net_of "$part" postgres 5432
    for target in bifrost $(inspect bifrost '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}'); do
      refused "$part cannot reach the gateway as $target" '^$|bad address|unreachable|timed out' in_net_of "$part" "$target" 8080
    done
  done
  refused 'core-worker cannot resolve Valkey' 'bad address' in_net_of core-worker valkey 6379

  # By value, so that a secret in a URL or under another name counts.
  # shellcheck disable=SC2016 # sed, not shell
  while IFS='=' read -r name value; do
    holders=''
    for service in $(compose --profile split ps --all --services | sort); do
      if [[ "$(inspect "$service" '{{range .Config.Env}}{{println .}}{{end}}')" == *"$value"* ]]; then
        holders+="${holders:+ }$service"
      fi
    done
    equal "$name is with: $holders" "$holders" "$(expected_holders "$name")"
  done < <(sed -n '/^[A-Z_]*=[^$]*dev-only-/{/:\/\//!p}' .env.example)
  check 'stop them' compose --profile split rm --stop --force "${parts[@]}"
}

# The metrics of Core, which only its internal listener has. mailpit has a client and is on a
# network with Core.
core_metrics() { in_service mailpit wget -q -O - http://core:9090/metrics; }
# series PATTERN: the lines that match it. A counter of alerts has no line before its first alert, so
# an answer without a line must not look like one that never came.
series() {
  local metrics
  metrics=$(core_metrics) && grep -q '^go_goroutines ' <<<"$metrics" || { echo 'Core gave no metrics'; return; }
  grep -E "$1" <<<"$metrics" || true
}
# value METRIC: the sum of the lines that begin with it.
value() {
  local lines
  lines=$(series "^${1//[\{\}]/.}")
  if [[ "$lines" == Core* ]]; then echo "$lines"; else awk '{ sum += $NF } END { print sum + 0 }' <<<"$lines"; fi
}

# An API answers without Valkey as well, so only its metrics show that it works with its user.
check_core() {
  section 'Core with Valkey'
  running core && running mailpit || { not_running 'core and mailpit were not started'; return; }
  local key address surface port
  key=$(compose --progress quiet run --rm --build seed 2>/dev/null | tail -n 1)
  address=$(docker port "$(container core)" 8080/tcp)
  for _ in 1 2; do
    check 'a request with a new key is answered' curl -sS --fail --max-time 30 -o /dev/null \
      -H "Authorization: Bearer $key" -H 'content-type: application/json' \
      -d '{"model":"mock-chat-1","messages":[{"role":"user","content":"check"}]}' "http://$address/v1/chat/completions"
  done
  equal 'the first one filled the cache' "$(value 'bdrouter_apikeys_cache_total{result="miss"}')" 1
  equal 'the second one found the entry' "$(value 'bdrouter_apikeys_cache_total{result="hit"}')" 1
  equal 'the limits are counted in Valkey' "$(value bdrouter_ratelimit_degraded)" 0
  for surface in '8081 /api/v1' '8082 /admin/v1'; do
    port=${surface% *}
    equal "a login with a wrong password on port $port is refused" "$(curl -sS --max-time 30 -o /dev/null -w '%{http_code}' \
      -H 'content-type: application/json' -d '{"email":"nobody@example.invalid","password":"dev-only-wrong-password"}' \
      "http://$(docker port "$(container core)" "$port/tcp")${surface#* }/auth/login")" 401
  done
  equal 'no part of Core had trouble with Valkey' \
    "$(series '^bdrouter_(ratelimit|throttle|apikeys|apikeys_invalidation)_alerts_total')" ''
}

# The heads are a witness of the database, so they are not in its volume.
check_audit_heads() {
  section 'Heads of the audit chain'
  running core || { not_running 'the service core was not started'; return; }
  equal 'core keeps them in a volume of their own' \
    "$(inspect core '{{range .Mounts}}{{.Name}} {{.Destination}}{{end}}')" "${project}_audit-heads /var/lib/bdrouter/audit"
  equal 'PostgreSQL does not have it' "$(inspect postgres '{{range .Mounts}}{{.Name}} {{end}}' | grep -c audit || true)" 0
  check_new_head
  if running admin; then check_console; fi
}

staff_email='' staff_password=''

# Making a staff user adds a row to the log. Core exports its head only after it verified the whole
# chain and compared it with the heads that it exported before.
check_new_head() {
  local head exported=''
  staff_email="check-$RANDOM@example.invalid"
  # Standard output has the generated password alone.
  staff_password=$(compose --progress quiet run --rm staff create -email "$staff_email" -role readonly 2>/dev/null) || true
  check 'the operator command prints one password' test "$(wc -w <<<"$staff_password")" -eq 1
  head=$(admin_sql bdrouter "SELECT seq || ' ' || encode(row_hash, 'hex') FROM audit_logs ORDER BY seq DESC LIMIT 1")
  for _ in {1..30}; do
    exported=$(exported_heads)
    [[ -n "$head" && "$exported" == *"${head#* }"* ]] && break
    sleep 1
  done
  if [[ -z "$head" ]]; then
    fail 'making a staff user added no row to the audit log'
  else
    check "the head of row ${head%% *} is exported" grep -qF "${head#* }" <<<"$exported"
  fi
}

# The staff console and the Admin API are one origin through the proxy of the admin container. The
# port of this stack is a random one, but the pages of a real one are at ADMIN_BASE_URL.
check_console() {
  section 'Login of staff through the admin container'
  local url answer cookie token
  url="http://$(docker port "$(container admin)" 5174/tcp)/admin/v1"
  # console ORIGIN PATH [CURL OPTIONS...]: the status and the headers of a POST with JSON.
  console() {
    local origin=$1 path=$2; shift 2
    curl -sS --max-time 30 -o /dev/null -D - -X POST -H "Origin: $origin" -H 'content-type: application/json' "$@" "$url$path" | tr -d '\r'
  }
  local -a login=(-d "{\"email\":\"$staff_email\",\"password\":\"$staff_password\"}")
  answer=$(console "$ADMIN_BASE_URL" /auth/login "${login[@]}")
  equal 'the password of the operator command is accepted' "$(awk 'NR == 1 { print $2 }' <<<"$answer")" 200
  cookie=$(sed -n 's/^set-cookie: \([^;]*\);.*/\1/Ip' <<<"$answer")
  token=$(sed -n 's/^x-csrf-token: //Ip' <<<"$answer")
  equal 'a page of another origin cannot log in' \
    "$(console http://other.example.invalid /auth/login "${login[@]}" | awk 'NR == 1 { print $2 }')" 403
  equal 'the session needs its CSRF token' \
    "$(console "$ADMIN_BASE_URL" /auth/logout -H "Cookie: $cookie" | awk 'NR == 1 { print $2 }')" 403
  equal 'with both the session can be ended' \
    "$(console "$ADMIN_BASE_URL" /auth/logout -H "Cookie: $cookie" -H "X-Csrf-Token: $token" | awk 'NR == 1 { print $2 }')" 204
}

exported_heads() { docker cp "$(container core):/var/lib/bdrouter/audit/heads.jsonl" - 2>/dev/null | tar -xO 2>/dev/null || true; }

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
  running bifrost || { not_running 'the service bifrost was not started'; return; }
  check 'a request with the profile key reaches the mock provider' gateway_request "$BIFROST_VK_MANAGED_DEFAULT"
  refused 'a request with another key is refused' 'HTTP/1.1 401' gateway_request 'dev-only-wrong-key'
}

# An answer with a negative number of tokens ended the gateway while its telemetry plugin was on
# (CT-13).
check_negative_count() {
  section 'An impossible answer of a provider'
  running bifrost || { not_running 'the service bifrost was not started'; return; }
  local before
  before=$(inspect bifrost '{{.RestartCount}} {{.State.StartedAt}}')
  check 'the gateway answers' gateway_request "$BIFROST_VK_MANAGED_DEFAULT" '[[mock:{\"usage\":{\"prompt\":-10}}]]'
  sleep 2
  equal 'the process of the gateway goes on' "$(inspect bifrost '{{.RestartCount}} {{.State.StartedAt}}')" "$before"
}

# SIGQUIT ends a Go process with an error, as a panic does.
check_recovery() {
  section 'Recovery of the gateway'
  running bifrost || { not_running 'the service bifrost was not started'; return; }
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
  local before heads=''
  before=$(admin_sql postgres "$identifier")
  if running core; then
    heads=$(exported_heads)
    check 'control: heads were exported before' test -n "$heads"
  fi
  # A setting of a role is stronger than the defaults of the server, and nothing in the repository shows it.
  admin_sql bdrouter 'ALTER ROLE bdrouter_app SET session_replication_role = replica;
    ALTER ROLE bdrouter_worker IN DATABASE bdrouter SET default_transaction_read_only = on'
  check 'write a marker' sql bdrouter_owner bdrouter 'CREATE TABLE check_marker (id int)'
  check 'down' compose down
  # As after an edit of .env: postgres-init gives the role the new password, and core has it as well.
  export BDROUTER_STAFF_PASSWORD='dev-only-changed-staff'
  check 'up, with a new password for bdrouter_staff' start
  equal 'no role has a setting of its own' "$(admin_sql postgres 'SELECT count(*) FROM pg_db_role_setting WHERE setrole <> 0')" 0
  check 'the new password works' sql bdrouter_staff bdrouter 'SELECT 1'
  equal 'PostgreSQL kept its cluster' "$(admin_sql postgres "$identifier")" "$before"
  check 'the marker is still there' sql bdrouter_owner bdrouter 'TABLE check_marker'
  if [[ -n "$heads" ]]; then
    check 'the exported heads are still there' grep -qxF "$(head -n 1 <<<"$heads")" <<<"$(exported_heads)"
    check_new_head
    equal 'the audit chain is intact' "$(value bdrouter_audit_alerts_total)" 0
  fi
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
check_old_settings
section 'First start on empty volumes'
check 'up' start
((failures == 0)) || exit 1
check_health
check_networks
check_roles
check_migrated_schema
check_valkey
check_core
check_audit_heads
check_parts
check_gateway
check_negative_count
check_recovery
check_restart
check_reset

echo
if ((failures > 0)); then echo "$failures check(s) failed" >&2; exit 1; fi
echo 'All checks passed.'
