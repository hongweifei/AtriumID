#!/usr/bin/env bash
# 一键部署：生成配置、启动数据库、初始化租户与客户端、启动服务。
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
MODE="${1:-core}"
case "$MODE" in
  core|matrix|archive) ;;
  *) echo "用法：$0 [core|matrix|archive]" >&2; exit 1 ;;
esac

if [ ! -f "$DIR/atrium.env" ]; then
  "$DIR/init.sh"
fi

if [ ! -f "$DIR/secrets/tls/tls.crt" ]; then
  echo "缺少 TLS 证书：请把证书放到 deploy/secrets/tls/tls.crt 与 tls.key，或删除 deploy/atrium.env 后重新初始化" >&2
  exit 1
fi

set -a
# shellcheck disable=SC1091
. "$DIR/atrium.env"
set +a

COMPOSE=(docker compose --env-file "$DIR/atrium.env" -f "$DIR/compose.yaml" -f "$DIR/compose.postgres.yaml" -f "$DIR/compose.env.yaml")

PROFILES=()
case "$MODE" in
  matrix) PROFILES=(--profile matrix) ;;
  archive) PROFILES=(--profile matrix --profile archive) ;;
esac

BOOTSTRAP=()
if [ "$MODE" != "core" ]; then
  for key in ATRIUM_MATRIX_AS_TOKEN ATRIUM_MATRIX_HS_TOKEN; do
    [ -n "${!key:-}" ] || { echo "启用 Matrix 前请在 atrium.env 中填写 $key" >&2; exit 1; }
  done
  REDIRECT="${ATRIUM_MATRIX_REDIRECT_URI:-}"
  [ -n "$REDIRECT" ] || { echo "请设置 ATRIUM_MATRIX_REDIRECT_URI（MAS 的回调地址）" >&2; exit 1; }
  BOOTSTRAP+=(-e ATRIUM_BOOTSTRAP_CLIENT_ID=matrix -e ATRIUM_BOOTSTRAP_CLIENT_NAME=Matrix)
  BOOTSTRAP+=(-e "ATRIUM_BOOTSTRAP_CLIENT_REDIRECT_URIS=$REDIRECT")
  if [ -n "${ATRIUM_MATRIX_BACKCHANNEL_URI:-}" ]; then
    BOOTSTRAP+=(-e "ATRIUM_BOOTSTRAP_CLIENT_BACKCHANNEL_URI=$ATRIUM_MATRIX_BACKCHANNEL_URI")
  fi
fi

for key in ATRIUM_BOOTSTRAP_TENANT_SLUG ATRIUM_BOOTSTRAP_TENANT_NAME \
  ATRIUM_BOOTSTRAP_ADMIN_USERNAME ATRIUM_BOOTSTRAP_ADMIN_EMAIL ATRIUM_BOOTSTRAP_ADMIN_PASSWORD; do
  if [ -n "${!key:-}" ]; then
    BOOTSTRAP+=(-e "$key=${!key}")
  fi
done

if [ "$MODE" = "archive" ]; then
  for key in ATRIUM_ARCHIVER_USER_ID ATRIUM_ARCHIVER_ACCESS_TOKEN ATRIUM_MATRIX_ARCHIVER_MXID; do
    [ -n "${!key:-}" ] || { echo "启用归档前请在 atrium.env 中填写 $key" >&2; exit 1; }
  done
fi

if [ "${ATRIUM_DRY_RUN:-0}" = "1" ]; then
  echo "将执行："
  echo "  ${COMPOSE[*]} up -d --wait postgres"
  echo "  ${COMPOSE[*]} run --rm ${BOOTSTRAP[*]} identityd /usr/local/bin/identityd bootstrap"
  echo "  ${COMPOSE[*]} ${PROFILES[*]} up -d"
  exit 0
fi

echo "启动数据库…"
"${COMPOSE[@]}" up -d --wait postgres

echo "初始化租户与管理员…"
if [ -f "$DIR/bootstrap.json" ]; then
  mv "$DIR/bootstrap.json" "$DIR/bootstrap.$(date -u +%Y%m%dT%H%M%SZ).json"
fi
"${COMPOSE[@]}" run --rm "${BOOTSTRAP[@]}" identityd /usr/local/bin/identityd bootstrap \
  > "$DIR/bootstrap.json"
chmod 600 "$DIR/bootstrap.json"

echo "启动服务…"
"${COMPOSE[@]}" "${PROFILES[@]}" up -d

cat <<INFO

部署完成。

签发者：${ATRIUM_ISSUER}
管理控制台：${ATRIUM_ISSUER}/console/
管理员与客户端凭据：deploy/bootstrap.json（只在此处保存，请立即转存）

下一步：
  $MODE 模式下若启用了 Matrix，请把 deploy/matrix/appservice.yaml 注册到 Synapse 并填写令牌后重启。
  归档检索：curl -H "Authorization: Bearer $(grep '^ATRIUM_ARCHIVER_API_TOKEN=' "$DIR/atrium.env" | cut -d'"' -f2)" \\
    "${ATRIUM_ISSUER}/archive/search" 由 archiver 提供，直连 127.0.0.1:8082。

INFO
