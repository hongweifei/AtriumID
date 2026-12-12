#!/usr/bin/env bash
# 生成 MAS、Synapse 与反向代理配置，并启动 Matrix 层。
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
DEPLOY="$(cd "$DIR/.." && pwd)"
ENV_FILE="$DEPLOY/atrium.env"
BOOTSTRAP="$DEPLOY/bootstrap.json"
[ -f "$ENV_FILE" ] || { echo "缺少 $ENV_FILE：请先完成账号服务器部署" >&2; exit 1; }
command -v docker >/dev/null 2>&1 || { echo "需要 Docker 与 Compose" >&2; exit 1; }

set -a
# shellcheck disable=SC1090
. "$ENV_FILE"
set +a
ACCOUNT_ISSUER="${ATRIUM_ISSUER%/}"
DOMAIN="${ACCOUNT_ISSUER#https://}"
DOMAIN="${DOMAIN#http://}"
DOMAIN="${DOMAIN%%:*}"
MATRIX_SERVER="${ATRIUM_MATRIX_SERVER_NAME:-matrix.$DOMAIN}"
REDIRECT="${ATRIUM_MATRIX_REDIRECT_URI:-}"
BACKCHANNEL="${ATRIUM_MATRIX_BACKCHANNEL_URI:-}"
[ -n "$REDIRECT" ] || { echo "ATRIUM_MATRIX_REDIRECT_URI 必须指向 MAS 的 /upstream/callback/<ULID>" >&2; exit 1; }
[ -n "${ATRIUM_MATRIX_AS_TOKEN:-}" ] && [ -n "${ATRIUM_MATRIX_HS_TOKEN:-}" ] || { echo "atrium.env 缺少 Matrix 应用服务令牌" >&2; exit 1; }
PROVIDER_ID="${REDIRECT##*/}"
if ! [[ "$PROVIDER_ID" =~ ^[0-9A-HJKMNP-TV-Z]{26}$ ]]; then
  echo "回调地址末段必须是 26 位 ULID；MAS 回调形如 https://$MATRIX_SERVER/upstream/callback/<ULID>" >&2
  exit 1
fi
case "$REDIRECT" in
  */upstream/callback/"$PROVIDER_ID") ;;
  *) echo "ATRIUM_MATRIX_REDIRECT_URI 必须是 https://$MATRIX_SERVER/upstream/callback/$PROVIDER_ID" >&2; exit 1 ;;
esac
if [ -n "$BACKCHANNEL" ]; then
  case "$BACKCHANNEL" in
    */upstream/backchannel-logout/"$PROVIDER_ID") ;;
    *) echo "后通道登出地址必须是 https://$MATRIX_SERVER/upstream/backchannel-logout/$PROVIDER_ID" >&2; exit 1 ;;
  esac
fi

CLIENT_SECRET="${ATRIUM_MAS_CLIENT_SECRET:-}"
if [ -z "$CLIENT_SECRET" ] && [ -f "$BOOTSTRAP" ]; then
  CLIENT_SECRET="$(sed -n 's/.*"client_secret"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$BOOTSTRAP" | head -1)"
fi
[ -n "$CLIENT_SECRET" ] || { echo "缺少 matrix OIDC 客户端密钥：设置 ATRIUM_MAS_CLIENT_SECRET 或保留 bootstrap.json" >&2; exit 1; }

mkdir -p "$DIR/data/mas" "$DIR/data/synapse" "$DIR/data/postgres"
if [ ! -f "$DIR/data/db.secret" ]; then openssl rand -hex 24 > "$DIR/data/db.secret"; fi
if [ ! -f "$DIR/data/shared.secret" ]; then openssl rand -hex 32 > "$DIR/data/shared.secret"; fi
chmod 600 "$DIR/data"/*.secret
DB_PASSWORD="$(cat "$DIR/data/db.secret")"
SHARED_SECRET="$(cat "$DIR/data/shared.secret")"
cat > "$DIR/matrix.env" <<ENV
MATRIX_DB_PASSWORD=$DB_PASSWORD
MATRIX_SERVER_NAME=$MATRIX_SERVER
ENV
chmod 600 "$DIR/matrix.env"
docker network inspect atrium_default >/dev/null 2>&1 || docker network create atrium_default
COMPOSE=(docker compose --env-file "$DIR/matrix.env" -f "$DIR/compose.yaml")

echo "启动 Matrix 数据库…"
"${COMPOSE[@]}" up -d --wait matrix-postgres

echo "生成 MAS 默认配置…"
[ -f "$DIR/data/mas/config.yaml" ] || "${COMPOSE[@]}" run --rm --no-deps -u 0 mas config generate -o /data/config.yaml
chown -R 65532:65532 "$DIR/data/mas" 2>/dev/null || true

DISCOVERY_MODE=""
if [ -n "${ATRIUM_MAS_DISCOVERY_MODE:-}" ]; then
  DISCOVERY_MODE="      discovery_mode: \"$ATRIUM_MAS_DISCOVERY_MODE\""
fi
cat > "$DIR/data/mas/atrium.yaml" <<YAML
http:
  public_base: "https://$MATRIX_SERVER/"
database:
  uri: "postgresql://matrix:$DB_PASSWORD@matrix-postgres:5432/mas"
matrix:
  kind: synapse
  homeserver: "$MATRIX_SERVER"
  endpoint: "http://synapse:8008/"
  secret: "$SHARED_SECRET"
passwords:
  enabled: false
upstream_oauth2:
  providers:
    - id: "$PROVIDER_ID"
      issuer: "$ACCOUNT_ISSUER"
$DISCOVERY_MODE
      human_name: "组织账号"
      client_id: "matrix"
      client_secret: "$CLIENT_SECRET"
      scope: "openid profile email offline_access"
      token_endpoint_auth_method: client_secret_basic
      on_backchannel_logout: logout_all
      claims_imports:
        localpart:
          action: require
          template: "{{ user.preferred_username }}"
        displayname:
          action: suggest
          template: "{{ user.name }}"
        email:
          action: suggest
          template: "{{ user.email }}"
YAML
chmod 600 "$DIR/data/mas/atrium.yaml"
chown -R 65532:65532 "$DIR/data/mas" 2>/dev/null || true

echo "迁移 MAS 数据库…"
"${COMPOSE[@]}" run --rm --no-deps -u 0 mas database migrate --config=/data/config.yaml --config=/data/atrium.yaml

echo "生成 Synapse 配置…"
if [ ! -f "$DIR/data/synapse/homeserver.yaml" ]; then
  "${COMPOSE[@]}" run --rm --no-deps -u 0 synapse generate
fi
docker compose --env-file "$DIR/matrix.env" -f "$DIR/compose.yaml" run --rm --no-deps -u 0 \
  -e ATRIUM_MATRIX_SERVER="$MATRIX_SERVER" -e ATRIUM_MAS_SECRET="$SHARED_SECRET" \
  --entrypoint /usr/local/bin/python synapse -c '
import os, yaml
path = "/data/homeserver.yaml"
with open(path) as handle:
    config = yaml.safe_load(handle)
config["public_baseurl"] = "https://" + os.environ["ATRIUM_MATRIX_SERVER"] + "/"
config["matrix_authentication_service"] = {
    "enabled": True,
    "endpoint": "http://mas:8080/",
    "secret": os.environ["ATRIUM_MAS_SECRET"],
}
config["app_service_config_files"] = ["/data/appservice.yaml"]
config["enable_registration"] = False
with open(path, "w") as handle:
    yaml.safe_dump(config, handle)
'

echo "生成应用服务注册…"
docker run -i --rm -v "$DIR:/work" -e SERVER="$MATRIX_SERVER" \
  -e AS_TOKEN="$ATRIUM_MATRIX_AS_TOKEN" -e HS_TOKEN="$ATRIUM_MATRIX_HS_TOKEN" \
  python:3-alpine python - <<'PY'
import os
text = open('/work/appservice.yaml', encoding='utf-8').read()
server = os.environ['SERVER']
text = text.replace(r'matrix\.example\.com', server.replace('.', r'\.'))
text = text.replace('{{ ATRIUM_MATRIX_AS_TOKEN }}', os.environ['AS_TOKEN'])
text = text.replace('{{ ATRIUM_MATRIX_HS_TOKEN }}', os.environ['HS_TOKEN'])
open('/work/data/synapse/appservice.yaml', 'w', encoding='utf-8').write(text)
PY
chmod 600 "$DIR/data/synapse/appservice.yaml" 2>/dev/null || true

cat > "$DIR/data/Caddyfile" <<CADDY
{
    auto_https off
}
https://$MATRIX_SERVER {
    tls /etc/caddy/tls/tls.crt /etc/caddy/tls/tls.key
    @mas path /login /logout /refresh /account /account/* /upstream/* /assets/* /_matrix/client/*/login /_matrix/client/*/logout /_matrix/client/*/refresh
    handle @mas {
        reverse_proxy mas:8080
    }
    handle {
        reverse_proxy synapse:8008
    }
}
CADDY

echo "启动 Matrix 层…"
"${COMPOSE[@]}" up -d

cat <<INFO
MAS 与 Synapse 已启动。

MAS：https://$MATRIX_SERVER/
Synapse：https://$MATRIX_SERVER/_matrix/client/versions
OIDC 上游：https://$DOMAIN/.well-known/openid-configuration
MAS 回调：$REDIRECT

提示：
- 证书必须包含 $MATRIX_SERVER；自签名证书由 init.sh 或首次安装生成。
- 账号服务器与 syncsd 必须先运行，且 syncsd 监听 127.0.0.1:8081。
- 配置位于 deploy/matrix/data，令牌与密钥不得提交到版本库。
INFO
