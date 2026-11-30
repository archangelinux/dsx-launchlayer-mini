#!/usr/bin/env bash
# creates the launchlayer realm and its three service-account clients in the keycloak container
# prints the client secrets for .env; safe to rerun, existing objects are kept
# uses Keycloak's own admin CLI inside the container, since the admin API refuses plain HTTP from outside
set -euo pipefail

CONTAINER=${KEYCLOAK_CONTAINER:-keycloak}
ADMIN_USER=${KEYCLOAK_ADMIN:-admin}
ADMIN_PASS=${KEYCLOAK_ADMIN_PASSWORD:-admin}
REALM=launchlayer
CLIENTS="orange-org lemon-labs launchlayer-agent"

kc() { docker exec "$CONTAINER" /opt/keycloak/bin/kcadm.sh "$@"; }

for i in $(seq 1 60); do
  kc config credentials --server http://localhost:8080 --realm master --user "$ADMIN_USER" --password "$ADMIN_PASS" >/dev/null 2>&1 && break
  sleep 2
done

# development only: allow the token endpoints over plain http from the host
kc update realms/master -s sslRequired=NONE >/dev/null

if ! kc get "realms/$REALM" >/dev/null 2>&1; then
  kc create realms -s realm="$REALM" -s enabled=true -s sslRequired=NONE >/dev/null
  echo "realm $REALM created" >&2
else
  kc update "realms/$REALM" -s sslRequired=NONE >/dev/null
fi

for c in $CLIENTS; do
  id=$(kc get clients -r "$REALM" -q clientId="$c" --fields id --format csv --noquotes 2>/dev/null | head -1)
  if [ -z "$id" ]; then
    id=$(kc create clients -r "$REALM" -i \
      -s clientId="$c" -s protocol=openid-connect -s publicClient=false \
      -s serviceAccountsEnabled=true -s standardFlowEnabled=false -s directAccessGrantsEnabled=false)
    echo "client $c created" >&2
  fi
  secret=$(kc get "clients/$id/client-secret" -r "$REALM" --fields value --format csv --noquotes)
  var=$(echo "$c" | tr 'a-z-' 'A-Z_')_CLIENT_SECRET
  echo "$var=$secret"
done
