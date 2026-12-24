#!/bin/sh
# Starts Valkey with the users of users.acl. The passwords come from the environment, and the
# server gets their hashes only. Arguments are passed on to the server.
set -eu

hash() { printf '%s' "$1" | sha256sum | cut -d ' ' -f 1; }

install -d -o valkey -g valkey -m 0700 /run/valkey
sed -e "s/<edge>/$(hash "${VALKEY_EDGE_PASSWORD:?}")/" \
  -e "s/<api>/$(hash "${VALKEY_API_PASSWORD:?}")/" \
  -e "s/<admin>/$(hash "${VALKEY_ADMIN_PASSWORD:?}")/" \
  -e "s/<serve>/$(hash "${VALKEY_SERVE_PASSWORD:?}")/" \
  -e "s/<monitor>/$(hash "${VALKEY_MONITOR_PASSWORD:?}")/" \
  -e '/^#/d; /^$/d' /etc/valkey/users.acl >/run/valkey/users.acl
chown valkey:valkey /run/valkey/users.acl
unset VALKEY_EDGE_PASSWORD VALKEY_API_PASSWORD VALKEY_ADMIN_PASSWORD VALKEY_SERVE_PASSWORD VALKEY_MONITOR_PASSWORD

exec docker-entrypoint.sh valkey-server --aclfile /run/valkey/users.acl "$@"
