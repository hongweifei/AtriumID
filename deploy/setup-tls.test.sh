#!/usr/bin/env bash
# Verifies the default container first-run TLS bootstrap without Docker.
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
ENV_FILE="$TMP/.env"
: > "$ENV_FILE"
HELPER="$TMP/setup-tls.sh"
tr -d '\r' < "$DIR/setup-tls.sh" > "$HELPER"
# shellcheck disable=SC1090
. "$HELPER"

prepare_setup_tls "$ENV_FILE" "10.20.30.40" "$TMP"
grep -qx 'ATRIUM_SETUP_TLS_CERT_FILE=/run/secrets/setup/tls.crt' "$ENV_FILE"
grep -qx 'ATRIUM_SETUP_TLS_KEY_FILE=/run/secrets/setup/tls.key' "$ENV_FILE"
test -s "$TMP/secrets/setup/tls.crt"
test -s "$TMP/secrets/setup/tls.key"
openssl x509 -in "$TMP/secrets/setup/tls.crt" -noout -checkend 86400 >/dev/null

LINES="$(wc -l < "$ENV_FILE")"
prepare_setup_tls "$ENV_FILE" "10.20.30.40" "$TMP"
test "$(wc -l < "$ENV_FILE")" -eq "$LINES"
