#!/usr/bin/env bash
# 容器首次安装：生成数据库口令、安装令牌与临时 TLS 证书，启动数据库和账号服务器。
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
ENV_FILE="$DIR/.env"
umask 077
touch "$ENV_FILE"
if ! grep -q '^POSTGRES_PASSWORD=' "$ENV_FILE"; then
  echo "POSTGRES_PASSWORD=$(openssl rand -hex 24)" >> "$ENV_FILE"
  echo "已生成数据库口令"
fi
if ! grep -q '^ATRIUM_SETUP_TOKEN=' "$ENV_FILE"; then
  echo "ATRIUM_SETUP_TOKEN=$(openssl rand -hex 16)" >> "$ENV_FILE"
fi
PASSWORD="$(grep '^POSTGRES_PASSWORD=' "$ENV_FILE" | cut -d= -f2-)"
if ! grep -q '^ATRIUM_DEFAULT_DATABASE_URL=' "$ENV_FILE"; then
  echo "ATRIUM_DEFAULT_DATABASE_URL=postgres://atrium:$PASSWORD@postgres:5432/atrium?sslmode=disable" >> "$ENV_FILE"
fi
set -a
# shellcheck disable=SC1090
. "$ENV_FILE"
set +a

ADDRESS="$(hostname -I 2>/dev/null | awk '{print $1}')"
[ -n "$ADDRESS" ] || ADDRESS="127.0.0.1"
# shellcheck disable=SC1091
. "$DIR/setup-tls.sh"
prepare_setup_tls "$ENV_FILE" "$ADDRESS" "$DIR"
set -a
# shellcheck disable=SC1090
. "$ENV_FILE"
set +a

COMPOSE=(docker compose --env-file "$ENV_FILE" -f "$DIR/compose.yaml" -f "$DIR/compose.postgres.yaml")

"${COMPOSE[@]}" up -d --wait postgres
"${COMPOSE[@]}" up -d

SCHEME=http
if [ -n "${ATRIUM_SETUP_TLS_CERT_FILE:-}" ] || [ "${ATRIUM_SETUP_TLS_REVERSE_PROXY:-}" = "true" ] || [ "${ATRIUM_SETUP_TLS_REVERSE_PROXY:-}" = "1" ]; then
  SCHEME=https
fi
if [ "$SCHEME" = "http" ]; then
  echo "错误：远程安装需要 TLS 证书，或显式确认由 TLS 反向代理终止。" >&2
  exit 1
fi
cat <<INFO

容器已启动。

首次安装：$SCHEME://$ADDRESS:8090/?token=$ATRIUM_SETUP_TOKEN
数据库连接串已预填为容器内地址；如安装页未自动带入，请填入：
  postgres://atrium:$POSTGRES_PASSWORD@postgres:5432/atrium?sslmode=disable

安装完成后控制台：https://<站点域名>/console/
日志：docker compose --env-file deploy/.env -f deploy/compose.yaml logs -f identityd

INFO
