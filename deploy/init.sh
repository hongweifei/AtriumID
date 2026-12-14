#!/usr/bin/env bash
# 生成最小配置：签名密钥、自签名证书（缺失时）、字段密钥与管理令牌。
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
umask 077

command -v openssl >/dev/null 2>&1 || { echo "需要 openssl" >&2; exit 1; }

if [ -f "$DIR/atrium.env" ] && [ "${ATRIUM_FORCE:-0}" != "1" ]; then
  exit 0
fi

DOMAIN="${ATRIUM_DOMAIN:-localhost}"
MATRIX_SERVER="${ATRIUM_MATRIX_SERVER_NAME:-matrix.$DOMAIN}"
ISSUER="https://$DOMAIN"
if [ "$DOMAIN" = "localhost" ]; then
  ISSUER="https://localhost:8443"
fi
POSTGRES_PASSWORD="$(openssl rand -hex 24)"
FIELD_KEY="$(openssl rand -base64 32)"
ADMIN_TOKEN="$(openssl rand -base64 32)"
ADMIN_HASH="$(printf '%s' "$ADMIN_TOKEN" | sha256sum | cut -d' ' -f1)"
STORE_PASSPHRASE="$(openssl rand -base64 32)"
ARCHIVE_API_TOKEN="$(openssl rand -base64 32)"
MATRIX_MANAGER_TOKEN="$(openssl rand -base64 32)"

mkdir -p "$DIR/secrets/oidc-keys" "$DIR/secrets/tls" "$DIR/data/archiver"

KEY_FILE="$DIR/secrets/oidc-keys/$(date -u +%Y%m%dT%H%M%SZ)-signing.pem"
[ -f "$KEY_FILE" ] || openssl genrsa -out "$KEY_FILE" 3072

if [ ! -f "$DIR/secrets/tls/tls.crt" ]; then
  openssl req -x509 -newkey rsa:3072 -sha256 -days 825 -nodes \
    -keyout "$DIR/secrets/tls/tls.key" -out "$DIR/secrets/tls/tls.crt" \
    -subj "/CN=$DOMAIN" \
    -addext "subjectAltName=DNS:$DOMAIN,DNS:$MATRIX_SERVER,DNS:localhost,IP:127.0.0.1" >/dev/null 2>&1
  GENERATED_TLS=1
fi

cat > "$DIR/atrium.env" <<ENV
POSTGRES_PASSWORD="$POSTGRES_PASSWORD"
ATRIUM_ISSUER="$ISSUER"
ATRIUM_DATABASE_URL="postgres://atrium:$POSTGRES_PASSWORD@postgres:5432/atrium?sslmode=disable"
ATRIUM_TLS_CERT_FILE="/run/secrets/tls/tls.crt"
ATRIUM_TLS_KEY_FILE="/run/secrets/tls/tls.key"
ATRIUM_SIGNING_KEY_DIR="/run/secrets/oidc-keys"
ATRIUM_FIELD_KEY="$FIELD_KEY"
ATRIUM_ADMIN_TOKEN_SHA256="$ADMIN_HASH"
ATRIUM_MATRIX_HOMESERVER_URL="http://host.docker.internal:8008"
ATRIUM_MATRIX_ADMIN_URL="http://host.docker.internal:8008"
ATRIUM_MATRIX_SERVER_NAME="$MATRIX_SERVER"
ATRIUM_MATRIX_AS_TOKEN=""
ATRIUM_MATRIX_HS_TOKEN=""
ATRIUM_MATRIX_ADMIN_TOKEN=""
ATRIUM_MATRIX_MANAGER_TOKEN="$MATRIX_MANAGER_TOKEN"
# Docker 控制面 sidecar 与宿主 Docker 守护进程必须看到同一个绝对路径。
ATRIUM_MATRIX_DEPLOY_ROOT="$DIR"
ATRIUM_MATRIX_ARCHIVER_MXID=""
ATRIUM_MATRIX_REDIRECT_URI=""
ATRIUM_MATRIX_BACKCHANNEL_URI=""
ATRIUM_ARCHIVER_DATABASE_URL="postgres://atrium:$POSTGRES_PASSWORD@postgres:5432/atrium?sslmode=disable"
ATRIUM_ARCHIVER_TENANT_SLUG="default"
ATRIUM_ARCHIVER_ACCOUNT_SERVER_URL="$ISSUER"
ATRIUM_ARCHIVER_AUDIT_TOKEN="$ADMIN_TOKEN"
ATRIUM_ARCHIVER_API_TOKEN="$ARCHIVE_API_TOKEN"
ATRIUM_ARCHIVER_STORE_PASSPHRASE="$STORE_PASSPHRASE"
ATRIUM_ARCHIVER_HOMESERVER_URL="http://host.docker.internal:8008"
ATRIUM_ARCHIVER_STORE_PATH="/var/lib/atrium-archiver/store"
ATRIUM_ARCHIVER_DEVICE_ID="ARCHIVER"
ATRIUM_ARCHIVER_HTTP_ADDR=":8082"
ATRIUM_ARCHIVER_USER_ID=""
ATRIUM_ARCHIVER_ACCESS_TOKEN=""
ATRIUM_ARCHIVER_INVITER_MXID="@atrium-bot:$MATRIX_SERVER"
ENV
chmod 600 "$DIR/atrium.env"

if [ "${GENERATED_TLS:-0}" = "1" ]; then
  echo "已生成自签名证书：$DIR/secrets/tls（生产环境请替换为受信任证书）"
fi
echo "配置已写入：$DIR/atrium.env"
