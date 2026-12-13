#!/usr/bin/env bash
# 生成 MAS、Synapse 与反向代理配置，并启动 Matrix 层。
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
DEPLOY="$(cd "$DIR/.." && pwd)"
ENV_FILE="$DEPLOY/atrium.env"
BOOTSTRAP="$DEPLOY/bootstrap.json"
[ -f "$ENV_FILE" ] || { echo "缺少 $ENV_FILE：请先完成账号服务器部署" >&2; exit 1; }
command -v docker >/dev/null 2>&1 || { echo "需要 Docker 与 Compose" >&2; exit 1; }
[ "$(id -u)" -eq 0 ] || { echo "setup.sh 需以 root 运行：MAS 数据目录必须归属 UID 65532" >&2; exit 1; }

set -a
# shellcheck disable=SC1090
. "$ENV_FILE"
set +a
ACCOUNT_ISSUER="${ATRIUM_ISSUER%/}"
DOMAIN="${ACCOUNT_ISSUER#https://}"
DOMAIN="${DOMAIN#http://}"
DOMAIN="${DOMAIN%%:*}"
MATRIX_SERVER="${ATRIUM_MATRIX_SERVER_NAME:-matrix.$DOMAIN}"
if ! [[ "$MATRIX_SERVER" =~ ^[A-Za-z0-9._:-]+$ ]]; then
  echo "ATRIUM_MATRIX_SERVER_NAME 包含不安全字符" >&2
  exit 1
fi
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

MAS_TEMPLATES="$DIR/mas-templates"
[ -d "$MAS_TEMPLATES/templates" ] && [ -d "$MAS_TEMPLATES/translations" ] || {
  echo "缺少 $MAS_TEMPLATES/templates 或 translations；请从固定 MAS 镜像恢复完整模板树" >&2
  exit 1
}

mkdir -p "$DIR/data/mas" "$DIR/data/synapse" "$DIR/data/postgres" "$DIR/data/mas/secrets" "$DIR/data/client" "$DIR/data/atrium"
chmod 700 "$DIR/data/mas/secrets"
rm -rf "$DIR/data/mas/templates" "$DIR/data/mas/translations"
cp -a "$MAS_TEMPLATES/templates" "$DIR/data/mas/templates"
cp -a "$MAS_TEMPLATES/translations" "$DIR/data/mas/translations"
find "$DIR/data/mas/templates" "$DIR/data/mas/translations" -type d -exec chmod 755 {} +
find "$DIR/data/mas/templates" "$DIR/data/mas/translations" -type f -exec chmod 644 {} +
CLIENT_SECRET=""
if [ -n "${ATRIUM_MAS_CLIENT_SECRET_FILE:-}" ]; then
  [ -r "$ATRIUM_MAS_CLIENT_SECRET_FILE" ] || { echo "无法读取 ATRIUM_MAS_CLIENT_SECRET_FILE" >&2; exit 1; }
  CLIENT_SECRET="$(tr -d '\r\n' < "$ATRIUM_MAS_CLIENT_SECRET_FILE")"
elif [ -n "${ATRIUM_MAS_CLIENT_SECRET:-}" ]; then
  CLIENT_SECRET="$ATRIUM_MAS_CLIENT_SECRET"
elif [ -f "$BOOTSTRAP" ]; then
  CLIENT_SECRET="$(sed -n 's/.*"client_secret"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$BOOTSTRAP" | head -1)"
fi
[ -n "$CLIENT_SECRET" ] || { echo "缺少 matrix OIDC 客户端密钥：设置 ATRIUM_MAS_CLIENT_SECRET_FILE、ATRIUM_MAS_CLIENT_SECRET 或保留 bootstrap.json" >&2; exit 1; }
printf '%s' "$CLIENT_SECRET" > "$DIR/data/mas/secrets/oidc-client-secret"
chmod 600 "$DIR/data/mas/secrets/oidc-client-secret"

if [ ! -f "$DIR/data/db.secret" ]; then openssl rand -hex 24 > "$DIR/data/db.secret"; fi
if [ ! -f "$DIR/data/shared.secret" ]; then openssl rand -hex 32 > "$DIR/data/shared.secret"; fi
chmod 600 "$DIR/data"/*.secret
DB_PASSWORD="$(cat "$DIR/data/db.secret")"
SHARED_SECRET="$(cat "$DIR/data/shared.secret")"
printf '%s' "$SHARED_SECRET" > "$DIR/data/mas/secrets/synapse-secret"
chmod 600 "$DIR/data/mas/secrets/synapse-secret"
cat > "$DIR/matrix.env" <<ENV
MATRIX_DB_PASSWORD=$DB_PASSWORD
MATRIX_SERVER_NAME=$MATRIX_SERVER
ENV
chmod 600 "$DIR/matrix.env"
docker network inspect atrium_default >/dev/null 2>&1 || docker network create atrium_default
COMPOSE=(docker compose --env-file "$DIR/matrix.env" -f "$DIR/compose.yaml")

yaml_value() {
  local value="$1"
  value="${value//\'/\'\'}"
  printf "'%s'" "$value"
}

require_single_line() {
  case "$2" in
    *$'\n'*|*$'\r'*) echo "$1 不能包含换行" >&2; exit 1 ;;
  esac
}

require_private() {
  local path="$1" dir base mode
  if ! chmod 600 "$path" 2>/dev/null; then
    dir="$(dirname "$path")"
    base="$(basename "$path")"
    docker run --rm -u 0 -v "$dir:/d" python:3-alpine chmod 600 "/d/$base" >/dev/null
  fi
  mode="$(stat -c %a "$path" 2>/dev/null || stat -f %Lp "$path")"
  case "$mode" in
    600|400) ;;
    *) echo "敏感配置文件权限必须为 0600：$path 当前为 $mode" >&2; exit 1 ;;
  esac
}

html_escape() {
  local value="$1"
  value="${value//&/&amp;}"
  value="${value//</&lt;}"
  value="${value//>/&gt;}"
  value="${value//\"/&quot;}"
  printf '%s' "$value"
}

echo "启动 Matrix 数据库…"
"${COMPOSE[@]}" up -d --wait matrix-postgres

echo "生成 MAS 默认配置…"
[ -f "$DIR/data/mas/config.yaml" ] || "${COMPOSE[@]}" run --rm --no-deps -u 0 mas config generate -o /data/config.yaml
chown -R 65532:65532 "$DIR/data/mas" 2>/dev/null || true
require_private "$DIR/data/mas/config.yaml"

BRAND_NAME="${ATRIUM_BRAND_NAME:-Atrium}"
BRAND_LOGO_URI="${ATRIUM_BRAND_LOGO_URI:-}"
BRAND_POLICY_URI="${ATRIUM_BRAND_POLICY_URI:-}"
BRAND_TOS_URI="${ATRIUM_BRAND_TOS_URI:-}"
BRAND_IMPRINT="${ATRIUM_BRAND_IMPRINT:-}"
BRAND_PRIMARY_COLOR="${ATRIUM_BRAND_PRIMARY_COLOR:-#2563eb}"
CLIENT_HOMESERVER="${ATRIUM_CLIENT_HOMESERVER_URL:-}"
require_single_line ATRIUM_BRAND_NAME "$BRAND_NAME"
require_single_line ATRIUM_BRAND_LOGO_URI "$BRAND_LOGO_URI"
require_single_line ATRIUM_BRAND_POLICY_URI "$BRAND_POLICY_URI"
require_single_line ATRIUM_BRAND_TOS_URI "$BRAND_TOS_URI"
require_single_line ATRIUM_BRAND_IMPRINT "$BRAND_IMPRINT"
require_single_line ATRIUM_CLIENT_HOMESERVER_URL "$CLIENT_HOMESERVER"
if [ -n "$CLIENT_HOMESERVER" ]; then
  case "$CLIENT_HOMESERVER" in
    http://*|https://*) ;;
    *) echo "ATRIUM_CLIENT_HOMESERVER_URL 必须是 http 或 https 绝对地址" >&2; exit 1 ;;
  esac
fi
if ! [[ "$BRAND_PRIMARY_COLOR" =~ ^#[0-9A-Fa-f]{6}$ ]]; then
  echo "ATRIUM_BRAND_PRIMARY_COLOR 必须是 #RRGGBB" >&2
  exit 1
fi
BRANDING_POLICY=""
BRANDING_TOS=""
BRANDING_IMPRINT=""
[ -n "$BRAND_POLICY_URI" ] && BRANDING_POLICY="  policy_uri: $(yaml_value "$BRAND_POLICY_URI")"
[ -n "$BRAND_TOS_URI" ] && BRANDING_TOS="  tos_uri: $(yaml_value "$BRAND_TOS_URI")"
[ -n "$BRAND_IMPRINT" ] && BRANDING_IMPRINT="  imprint: $(yaml_value "$BRAND_IMPRINT")"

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
templates:
  path: "/data/templates"
  translations_path: "/data/translations"
branding:
  service_name: $(yaml_value "$BRAND_NAME")
$BRANDING_POLICY
$BRANDING_TOS
$BRANDING_IMPRINT
upstream_oauth2:
  providers:
    - id: "$PROVIDER_ID"
      issuer: "$ACCOUNT_ISSUER"
$DISCOVERY_MODE
      human_name: "组织账号"
      client_id: "matrix"
      client_secret_file: "/data/secrets/oidc-client-secret"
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
require_private "$DIR/data/mas/atrium.yaml"
require_private "$DIR/data/mas/secrets/oidc-client-secret"
require_private "$DIR/data/mas/secrets/synapse-secret"
chown -R 65532:65532 "$DIR/data/mas" 2>/dev/null || true

echo "校验 MAS 模板树…"
if ! "${COMPOSE[@]}" run --rm --no-deps -u 0 mas templates check --config=/data/config.yaml --config=/data/atrium.yaml >/dev/null 2>"$DIR/data/mas/templates-check.log"; then
  cat "$DIR/data/mas/templates-check.log" >&2
  echo "MAS 模板校验失败" >&2
  exit 1
fi
rm -f "$DIR/data/mas/templates-check.log"

echo "迁移 MAS 数据库…"
"${COMPOSE[@]}" run --rm --no-deps -u 0 mas database migrate --config=/data/config.yaml --config=/data/atrium.yaml

echo "生成 Synapse 配置…"
if [ ! -f "$DIR/data/synapse/homeserver.yaml" ]; then
  "${COMPOSE[@]}" run --rm --no-deps -u 0 synapse generate
fi
docker compose --env-file "$DIR/matrix.env" -f "$DIR/compose.yaml" run --rm --no-deps -u 0 \
  -e ATRIUM_MATRIX_SERVER="$MATRIX_SERVER" \
  --entrypoint /usr/local/bin/python synapse -c '
import os, yaml
path = "/data/homeserver.yaml"
with open(path) as handle:
    config = yaml.safe_load(handle)
config["public_baseurl"] = "https://" + os.environ["ATRIUM_MATRIX_SERVER"] + "/"
config["matrix_authentication_service"] = {
    "enabled": True,
    "endpoint": "http://mas:8080/",
    "secret_path": "/data/secrets/synapse-secret",
}
config["app_service_config_files"] = ["/data/appservice.yaml"]
config["enable_registration"] = False
config["max_upload_size"] = 209715200
with open(path, "w") as handle:
    yaml.safe_dump(config, handle)
'
require_private "$DIR/data/synapse/homeserver.yaml"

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
require_private "$DIR/data/synapse/appservice.yaml"

echo "生成客户端运行配置…"
docker run --rm -i -v "$DIR:/work" \
  -e BRAND_NAME="$BRAND_NAME" \
  -e BRAND_LOGO_URI="$BRAND_LOGO_URI" \
  -e BRAND_POLICY_URI="$BRAND_POLICY_URI" \
  -e BRAND_TOS_URI="$BRAND_TOS_URI" \
  -e BRAND_IMPRINT="$BRAND_IMPRINT" \
  -e BRAND_PRIMARY_COLOR="$BRAND_PRIMARY_COLOR" \
  -e HOMESERVER_URL="$CLIENT_HOMESERVER" \
  python:3-alpine python - <<'PY'
import json
import os

config = {
    "brandName": os.environ["BRAND_NAME"],
    "primaryColor": os.environ["BRAND_PRIMARY_COLOR"],
}
optional = {
    "logoUri": os.environ.get("BRAND_LOGO_URI", ""),
    "privacyUri": os.environ.get("BRAND_POLICY_URI", ""),
    "termsUri": os.environ.get("BRAND_TOS_URI", ""),
    "homeserverUrl": os.environ.get("HOMESERVER_URL", ""),
}
config.update({key: value for key, value in optional.items() if value})

with open("/work/data/client/config.js", "w", encoding="utf-8") as handle:
    handle.write("window.ATRIUM_CLIENT_CONFIG = " + json.dumps(config, ensure_ascii=False, indent=2) + ";\n")

PY
chmod 644 "$DIR/data/client/config.js"

echo "生成 MAS 主题…"
docker run --rm -v "$DIR:/work" \
  -e BRAND_NAME="$BRAND_NAME" \
  -e BRAND_PRIMARY_COLOR="$BRAND_PRIMARY_COLOR" \
  -e BRAND_LOGO_URI="$BRAND_LOGO_URI" \
  python:3-alpine python /work/mas-theme/render.py \
  --theme-dir /work/mas-theme --out-dir /work/data/atrium
chmod 644 "$DIR/data/atrium/mas-brand.css" "$DIR/data/atrium/mas-brand.js"

BRAND_NAME_HTML="$(html_escape "$BRAND_NAME")"
MATRIX_SERVER_HTML="$(html_escape "$MATRIX_SERVER")"
ACCOUNT_ISSUER_HTML="$(html_escape "$ACCOUNT_ISSUER")"
BRAND_LOGO_HTML=""
if [ -n "$BRAND_LOGO_URI" ]; then
  BRAND_LOGO_HTML="<img class=\"logo\" src=\"$(html_escape "$BRAND_LOGO_URI")\" alt=\"\">"
fi
BRAND_FOOTER=""
if [ -n "$BRAND_POLICY_URI" ] || [ -n "$BRAND_TOS_URI" ]; then
  BRAND_FOOTER="<footer>"
  [ -n "$BRAND_POLICY_URI" ] && BRAND_FOOTER+="<a href=\"$(html_escape "$BRAND_POLICY_URI")\">隐私政策</a>"
  [ -n "$BRAND_TOS_URI" ] && BRAND_FOOTER+="<a href=\"$(html_escape "$BRAND_TOS_URI")\">服务条款</a>"
  BRAND_FOOTER+="</footer>"
fi
cat > "$DIR/data/landing.html" <<HTML
<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${BRAND_NAME_HTML}</title>
<style>
:root { color-scheme: light dark; --accent: ${BRAND_PRIMARY_COLOR}; }
* { box-sizing: border-box; }
body { margin: 0; min-height: 100vh; display: grid; place-items: center; font-family: system-ui, -apple-system, "Segoe UI", sans-serif; background: Canvas; color: CanvasText; }
main { width: min(34rem, 92vw); padding: 3rem 2rem; text-align: center; }
.logo { max-width: 7rem; max-height: 7rem; margin-bottom: 1.5rem; }
h1 { font-size: 1.9rem; margin: 0 0 .5rem; }
p { margin: 0 0 2rem; opacity: .75; }
a.button { display: inline-block; padding: .8rem 1.4rem; margin: .25rem; border-radius: .6rem; background: var(--accent); color: #fff; text-decoration: none; }
a.secondary { background: transparent; color: inherit; border: 1px solid color-mix(in srgb, currentColor 35%, transparent); }
footer { margin-top: 2.5rem; display: flex; gap: 1rem; justify-content: center; font-size: .85rem; opacity: .7; }
footer a { color: inherit; text-decoration: none; }
</style>
</head>
<body>
<main>
${BRAND_LOGO_HTML}
<h1>${BRAND_NAME_HTML}</h1>
<p>组织通信门户</p>
<a class="button" href="https://${MATRIX_SERVER_HTML}/app/">登录</a>
<a class="button secondary" href="${ACCOUNT_ISSUER_HTML}/self-service/">账号管理</a>
${BRAND_FOOTER}
</main>
</body>
</html>
HTML
chmod 644 "$DIR/data/landing.html"

cat > "$DIR/data/Caddyfile" <<CADDY
{
    auto_https off
}
https://$MATRIX_SERVER {
    tls /etc/caddy/tls/tls.crt /etc/caddy/tls/tls.key
    request_body {
        max_size 201MiB
    }
    redir /app /app/ 308
    handle_path /app/* {
        reverse_proxy client:8080
    }
    @landing path /
    handle @landing {
        root * /srv
        rewrite * /landing.html
        file_server
    }
    @mas_assets path /assets/*
    handle @mas_assets {
        reverse_proxy mas:8080
    }
    handle_path /_atrium/* {
        root * /srv/atrium
        header Cache-Control "no-store"
        file_server
    }
    @mas path /login /logout /refresh /account /account/* /consent /consent/* /device /device/* /link /link/* /register /register/* /recover /recover/* /reauth /reauth/* /error /error/* /sso /sso/* /upstream /upstream/*
    handle @mas {
        reverse_proxy mas:8080
    }
    @mas_client path_regexp ^/_matrix/client/[^/]+/(login|logout|refresh)(/.*)?$
    handle @mas_client {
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

品牌页：https://$MATRIX_SERVER/
客户端：https://$MATRIX_SERVER/app/
MAS 登录：https://$MATRIX_SERVER/login
Synapse：https://$MATRIX_SERVER/_matrix/client/versions
OIDC 上游：https://$DOMAIN/.well-known/openid-configuration
MAS 回调：$REDIRECT

提示：
- 证书必须包含 $MATRIX_SERVER；自签名证书由 init.sh 或首次安装生成。
- 账号服务器与 syncsd 必须先运行，且 syncsd 监听 127.0.0.1:8081。
- 配置位于 deploy/matrix/data，令牌与密钥不得提交到版本库。
INFO
