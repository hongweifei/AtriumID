#!/usr/bin/env bash
# 生成 MAS、Synapse 与反向代理配置，并收敛 Matrix 层。
# 用法：setup.sh [--check|check] [--reset-templates]
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
DEPLOY="$(cd "$DIR/.." && pwd)"
ENV_FILE="${ATRIUM_ENV_FILE:-$DEPLOY/atrium.env}"
BOOTSTRAP="$DEPLOY/bootstrap.json"
MATRIX_ENV="$DIR/matrix.env"
TLS_CERT="$DEPLOY/secrets/tls/tls.crt"
TLS_KEY="$DEPLOY/secrets/tls/tls.key"
MAS_TEMPLATES="$DIR/mas-templates"
UPSTREAMS_MANIFEST="$DIR/data/mas/secrets/.upstreams.managed"
SERVICES=(matrix-postgres mas synapse client matrix-proxy)
MODE=apply
RESET_TEMPLATES=0
FAILURES=0

usage() {
  cat >&2 <<'USAGE'
用法：
  setup.sh [--check|check] [--reset-templates]

  --check, check     只校验前置条件，不创建、修改或删除任何文件，也不启动容器
  --reset-templates  用 mas-templates/ 覆盖已部署的 data/mas/templates 与 translations
                     默认保留现有模板树，避免覆盖运维修改

环境变量：
  ATRIUM_ENV_FILE    指定 atrium.env；未设置时使用 deploy/atrium.env
USAGE
}

for arg in "$@"; do
  case "$arg" in
    check|--check) MODE=check ;;
    --reset-templates) RESET_TEMPLATES=1 ;;
    -h|--help) usage; exit 0 ;;
    *)
      printf '错误：未知参数 %s\n' "$arg" >&2
      usage
      exit 2
      ;;
  esac
done
if [ "$MODE" = check ] && [ "$RESET_TEMPLATES" -eq 1 ]; then
  printf '错误：--reset-templates 不能与 --check 同时使用\n' >&2
  exit 2
fi

die() { printf '错误：%s\n' "$*" >&2; exit 1; }

fail_check() {
  if [ "$MODE" = check ]; then
    printf '✗ %s\n' "$*" >&2
    FAILURES=$((FAILURES + 1))
  else
    printf '错误：%s\n' "$*" >&2
    exit 1
  fi
}

note_check() {
  if [ "$MODE" = check ]; then
    printf '✓ %s\n' "$*" >&2
  fi
}

require_single_line() {
  case "$2" in
    *$'\n'*|*$'\r'*) fail_check "$1 不能包含换行" ;;
  esac
}

# ---------------------------------------------------------------------------
# 前置校验（check 模式只读；apply 模式失败即退出）
# ---------------------------------------------------------------------------

if [ ! -f "$ENV_FILE" ]; then
  cat >&2 <<EOF
错误：缺少 $ENV_FILE。
请先完成账号服务器部署（deploy/up.sh 会生成 deploy/atrium.env），
或设置 ATRIUM_ENV_FILE 指向正确的 atrium.env。不会回退到其他 env 文件。
EOF
  exit 1
fi
[ -r "$ENV_FILE" ] || die "无法读取 $ENV_FILE"
note_check "env 文件：$ENV_FILE"

if [ "$(id -u)" -ne 0 ]; then
  fail_check "setup.sh 需以 root 运行：MAS 数据目录必须归属 UID 65532"
fi
command -v sha256sum >/dev/null 2>&1 || fail_check "缺少 sha256sum（coreutils）"
command -v openssl >/dev/null 2>&1 || fail_check "缺少 openssl"

DOCKER_OK=0
if ! command -v docker >/dev/null 2>&1; then
  fail_check "未找到 docker：需要 Docker 与 Docker Compose 2.24+"
elif ! docker info >/dev/null 2>&1; then
  fail_check "Docker 不可用：无法连接 Docker 守护进程（检查 docker 服务与当前用户权限）"
elif ! docker compose version >/dev/null 2>&1; then
  fail_check "需要 Docker Compose v2 插件（docker compose）"
else
  COMPOSE_RAW="$(docker compose version --short 2>/dev/null || true)"
  COMPOSE_VERSION="$(printf '%s' "$COMPOSE_RAW" | sed -n 's/^[^0-9]*\([0-9][0-9]*\)\.\([0-9][0-9]*\).*/\1 \2/p' | head -1)"
  if [ -z "$COMPOSE_VERSION" ]; then
    fail_check "无法解析 Docker Compose 版本：需要 2.24 或更高"
  else
    COMPOSE_MAJOR="${COMPOSE_VERSION%% *}"
    COMPOSE_MINOR="${COMPOSE_VERSION##* }"
    if [ "$COMPOSE_MAJOR" -lt 2 ] || { [ "$COMPOSE_MAJOR" -eq 2 ] && [ "$COMPOSE_MINOR" -lt 24 ]; }; then
      fail_check "Docker Compose 版本为 ${COMPOSE_RAW:-未知}：需要 2.24 或更高"
    else
      DOCKER_OK=1
      note_check "Docker Compose：${COMPOSE_RAW:-$COMPOSE_VERSION}"
    fi
  fi
fi

set -a
# shellcheck disable=SC1090
. "$ENV_FILE"
set +a
set -euo pipefail

ACCOUNT_ISSUER="${ATRIUM_ISSUER%/}"
[ -n "$ACCOUNT_ISSUER" ] || fail_check "ATRIUM_ISSUER 不能为空"
DOMAIN="${ACCOUNT_ISSUER#https://}"
DOMAIN="${DOMAIN#http://}"
DOMAIN="${DOMAIN%%:*}"
MATRIX_SERVER="${ATRIUM_MATRIX_SERVER_NAME:-matrix.$DOMAIN}"
if ! [[ "$MATRIX_SERVER" =~ ^[A-Za-z0-9._:-]+$ ]]; then
  fail_check "ATRIUM_MATRIX_SERVER_NAME 包含不安全字符"
fi
REDIRECT="${ATRIUM_MATRIX_REDIRECT_URI:-}"
BACKCHANNEL="${ATRIUM_MATRIX_BACKCHANNEL_URI:-}"
[ -n "$REDIRECT" ] || fail_check "ATRIUM_MATRIX_REDIRECT_URI 必须指向 MAS 的 /upstream/callback/<ULID>"
PROVIDER_ID="${REDIRECT##*/}"
if ! [[ "$PROVIDER_ID" =~ ^[0-9A-HJKMNP-TV-Z]{26}$ ]]; then
  fail_check "回调地址末段必须是 26 位 ULID；MAS 回调形如 https://$MATRIX_SERVER/upstream/callback/<ULID>"
fi
case "$REDIRECT" in
  */upstream/callback/"$PROVIDER_ID") ;;
  *) fail_check "ATRIUM_MATRIX_REDIRECT_URI 必须是 https://$MATRIX_SERVER/upstream/callback/$PROVIDER_ID" ;;
esac
if [ -n "$BACKCHANNEL" ]; then
  case "$BACKCHANNEL" in
    */upstream/backchannel-logout/"$PROVIDER_ID") ;;
    *) fail_check "后通道登出地址必须是 https://$MATRIX_SERVER/upstream/backchannel-logout/$PROVIDER_ID" ;;
  esac
fi
note_check "Matrix 站点：$MATRIX_SERVER"

for sub in templates translations; do
  [ -d "$MAS_TEMPLATES/$sub" ] || fail_check "缺少 $MAS_TEMPLATES/$sub；请从固定 MAS 镜像恢复完整模板树"
done

# 证书与 SAN。自定义 Matrix 域名必须出现在证书 SAN 中。
if [ -r "$TLS_CERT" ] && [ -r "$TLS_KEY" ]; then
  note_check "TLS 证书：$TLS_CERT"
  if [ -n "${ATRIUM_MATRIX_SERVER_NAME:-}" ]; then
    if command -v openssl >/dev/null 2>&1; then
      if openssl x509 -in "$TLS_CERT" -noout -checkhost "$MATRIX_SERVER" >/dev/null 2>&1; then
        note_check "证书 SAN 包含 $MATRIX_SERVER"
      else
        fail_check "证书 SAN 不包含自定义 ATRIUM_MATRIX_SERVER_NAME=$MATRIX_SERVER；请更新 $TLS_CERT"
      fi
    else
      fail_check "需要 openssl 校验自定义 ATRIUM_MATRIX_SERVER_NAME 的证书 SAN"
    fi
  elif command -v openssl >/dev/null 2>&1; then
    if ! openssl x509 -in "$TLS_CERT" -noout -checkhost "$MATRIX_SERVER" >/dev/null 2>&1; then
      printf '警告：证书 SAN 不包含默认 Matrix 域名 %s，代理可能无法完成 TLS 握手\n' "$MATRIX_SERVER" >&2
    fi
  fi
else
  fail_check "缺少 TLS 证书或私钥：$TLS_CERT / $TLS_KEY"
fi

# OIDC 客户端密钥：已部署的有效密钥优先，其次 env 文件/变量，最后 bootstrap.json。
SECRET_PATH="$DIR/data/mas/secrets/oidc-client-secret"
CLIENT_SECRET=""
CLIENT_SECRET_SOURCE=""
if [ -f "$SECRET_PATH" ] && [ -r "$SECRET_PATH" ]; then
  CLIENT_SECRET="$(tr -d '\r\n' < "$SECRET_PATH")"
  [ -n "$CLIENT_SECRET" ] && CLIENT_SECRET_SOURCE="已部署的 oidc-client-secret"
fi
if [ -z "$CLIENT_SECRET" ] && [ -n "${ATRIUM_MAS_CLIENT_SECRET_FILE:-}" ]; then
  if [ -r "$ATRIUM_MAS_CLIENT_SECRET_FILE" ]; then
    CLIENT_SECRET="$(tr -d '\r\n' < "$ATRIUM_MAS_CLIENT_SECRET_FILE")"
    CLIENT_SECRET_SOURCE="ATRIUM_MAS_CLIENT_SECRET_FILE"
  else
    fail_check "无法读取 ATRIUM_MAS_CLIENT_SECRET_FILE"
  fi
fi
if [ -z "$CLIENT_SECRET" ] && [ -n "${ATRIUM_MAS_CLIENT_SECRET:-}" ]; then
  CLIENT_SECRET="$ATRIUM_MAS_CLIENT_SECRET"
  CLIENT_SECRET_SOURCE="ATRIUM_MAS_CLIENT_SECRET"
fi
if [ -z "$CLIENT_SECRET" ] && [ -f "$BOOTSTRAP" ]; then
  CLIENT_SECRET="$(sed -n 's/.*"client_secret"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$BOOTSTRAP" | head -1)"
  [ -n "$CLIENT_SECRET" ] && CLIENT_SECRET_SOURCE="bootstrap.json"
fi
if [ -z "$CLIENT_SECRET" ]; then
  fail_check "缺少 matrix OIDC 客户端密钥：设置 ATRIUM_MAS_CLIENT_SECRET_FILE、ATRIUM_MAS_CLIENT_SECRET，或保留 bootstrap.json"
else
  require_single_line "OIDC 客户端密钥" "$CLIENT_SECRET"
  note_check "OIDC 客户端密钥来源：$CLIENT_SECRET_SOURCE"
fi

# SMTP（留空 ATRIUM_SMTP_HOST 即关闭；关闭时不读取其他 SMTP 凭据）。
SMTP_HOST="${ATRIUM_SMTP_HOST:-}"
SMTP_PORT="${ATRIUM_SMTP_PORT:-587}"
SMTP_MODE="${ATRIUM_SMTP_TLS:-starttls}"
SMTP_USERNAME="${ATRIUM_SMTP_USERNAME:-}"
SMTP_PASSWORD="${ATRIUM_SMTP_PASSWORD:-}"
SMTP_FROM="${ATRIUM_SMTP_FROM:-}"
SMTP_ENABLED=0
if [ -n "$SMTP_HOST" ]; then
  SMTP_ENABLED=1
  require_single_line ATRIUM_SMTP_HOST "$SMTP_HOST"
  require_single_line ATRIUM_SMTP_USERNAME "$SMTP_USERNAME"
  require_single_line ATRIUM_SMTP_PASSWORD "$SMTP_PASSWORD"
  require_single_line ATRIUM_SMTP_FROM "$SMTP_FROM"
  if ! [[ "$SMTP_HOST" =~ ^[A-Za-z0-9._:-]+$ ]]; then
    fail_check "ATRIUM_SMTP_HOST 包含不安全字符"
  fi
  case "$SMTP_PORT" in
    ''|*[!0-9]*) fail_check "ATRIUM_SMTP_PORT 必须是 1..65535 的整数" ;;
    *)
      if [ "$SMTP_PORT" -lt 1 ] || [ "$SMTP_PORT" -gt 65535 ]; then
        fail_check "ATRIUM_SMTP_PORT 必须是 1..65535 的整数"
      fi
      ;;
  esac
  case "$SMTP_MODE" in
    starttls|tls|plain) ;;
    *) fail_check "ATRIUM_SMTP_TLS 必须是 starttls、tls 或 plain" ;;
  esac
  [ -n "$SMTP_FROM" ] || fail_check "设置 ATRIUM_SMTP_HOST 时必须设置 ATRIUM_SMTP_FROM"
  if [ "$SMTP_MODE" = plain ] && [ -n "$SMTP_USERNAME" ]; then
    fail_check "明文 SMTP 不允许携带用户名"
  fi
  if [ -n "$SMTP_PASSWORD" ] && [ -z "$SMTP_USERNAME" ]; then
    fail_check "设置 ATRIUM_SMTP_PASSWORD 时必须同时设置 ATRIUM_SMTP_USERNAME"
  fi
  note_check "MAS SMTP：$SMTP_HOST:$SMTP_PORT ($SMTP_MODE)"
else
  note_check "MAS SMTP：未启用（ATRIUM_SMTP_HOST 为空）"
fi

# 品牌与客户端展示配置。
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
    *) fail_check "ATRIUM_CLIENT_HOMESERVER_URL 必须是 http 或 https 绝对地址" ;;
  esac
fi
if ! [[ "$BRAND_PRIMARY_COLOR" =~ ^#[0-9A-Fa-f]{6}$ ]]; then
  fail_check "ATRIUM_BRAND_PRIMARY_COLOR 必须是 #RRGGBB"
fi
case "${ATRIUM_MAS_DISCOVERY_MODE:-}" in
  ''|oidc|insecure) ;;
  *) fail_check "ATRIUM_MAS_DISCOVERY_MODE 只支持 oidc 或 insecure；disabled 需要手工 endpoints，setup.sh 不支持" ;;
esac

# ATRIUM_MAS_UPSTREAMS：非空 JSON 数组时由这个 Python 容器解析、写密钥并输出 YAML。
# check 模式仅校验；apply 模式写文件并把 provider 块交给 atrium.yaml。
UPSTREAMS_JSON="${ATRIUM_MAS_UPSTREAMS:-}"
UPSTREAMS_SET=0
case "$UPSTREAMS_JSON" in
  *[![:space:]]*) UPSTREAMS_SET=1 ;;
esac

UPSTREAM_MANAGER_PY="$(cat <<'PY'
import json
import os
import pathlib
import re
import sys
import tempfile
import urllib.parse

SECRETS = pathlib.Path("/work/data/mas/secrets")
MANIFEST = SECRETS / ".upstreams.managed"
ID_RE = re.compile(r"^[0-9A-HJKMNP-TV-Z]{26}$")
MODES = {"oidc", "insecure"}
DEFAULT_SCOPE = "openid profile email offline_access"


def fail(message):
    print("ATRIUM_MAS_UPSTREAMS: " + message, file=sys.stderr)
    raise SystemExit(1)


def quote(value):
    return json.dumps(value, ensure_ascii=False)


def validate(raw, default_id):
    try:
        providers = json.loads(raw)
    except Exception:
        fail("不是有效 JSON")
    if not isinstance(providers, list):
        fail("必须是 JSON 数组")
    seen = set()
    result = []
    for index, item in enumerate(providers, 1):
        if not isinstance(item, dict):
            fail("第 %d 项必须是对象" % index)

        def required(name):
            value = item.get(name)
            if not isinstance(value, str) or not value.strip():
                fail("第 %d 项缺少非空字符串字段 %s" % (index, name))
            if "\x00" in value:
                fail("第 %d 项字段 %s 包含 NUL" % (index, name))
            return value

        provider_id = required("id")
        if not ID_RE.fullmatch(provider_id):
            fail("第 %d 项 id 必须是 26 位 ULID" % index)
        if provider_id == default_id:
            fail("第 %d 项 id 不能与默认账号服务器 provider 相同" % index)
        if provider_id in seen:
            fail("重复的 provider id: %s" % provider_id)
        seen.add(provider_id)
        issuer = required("issuer")
        if any(ch.isspace() or ord(ch) < 0x20 for ch in issuer):
            fail("第 %d 项 issuer 不能包含空白或控制字符" % index)
        try:
            parsed = urllib.parse.urlsplit(issuer)
        except ValueError:
            fail("第 %d 项 issuer 不是有效 URL" % index)
        if parsed.scheme.lower() != "https" or not parsed.hostname:
            fail("第 %d 项 issuer 必须是带主机名的绝对 https URL" % index)
        if parsed.username is not None or parsed.password is not None:
            fail("第 %d 项 issuer 不能包含用户信息" % index)
        if "?" in issuer or "#" in issuer:
            fail("第 %d 项 issuer 不能包含查询或片段" % index)
        human_name = required("human_name")
        client_id = required("client_id")
        client_secret = required("client_secret")
        if "\n" in client_secret or "\r" in client_secret:
            fail("第 %d 项 client_secret 不能包含换行" % index)
        scope = item.get("scope")
        if scope is None:
            scope = DEFAULT_SCOPE
        elif not isinstance(scope, str) or not scope.strip():
            fail("第 %d 项 scope 必须是非空字符串" % index)
        mode = item.get("discovery_mode")
        if mode is not None:
            if not isinstance(mode, str) or mode not in MODES:
                fail("第 %d 项 discovery_mode 只支持 oidc 或 insecure；disabled 需要手工 endpoints，setup.sh 不支持" % index)
        result.append({
            "id": provider_id,
            "issuer": issuer,
            "human_name": human_name,
            "client_id": client_id,
            "client_secret": client_secret,
            "scope": scope,
            "discovery_mode": mode,
        })
    return result


def managed_ids():
    if not MANIFEST.is_file():
        return []
    ids = []
    try:
        lines = MANIFEST.read_text(encoding="utf-8", errors="replace").splitlines()
    except OSError:
        return []
    for line in lines:
        value = line.strip()
        if ID_RE.fullmatch(value):
            ids.append(value)
    return ids


def atomic_write(path, value, mode=0o600):
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(dir=str(path.parent), prefix="." + path.name + ".")
    try:
        with os.fdopen(fd, "w", encoding="utf-8", newline="\n") as handle:
            handle.write(value)
        os.chmod(tmp, mode)
        os.replace(tmp, path)
    finally:
        if os.path.exists(tmp):
            os.unlink(tmp)


def write_secret(path, value):
    try:
        if path.is_file() and not path.is_symlink():
            if path.read_text(encoding="utf-8") == value:
                os.chmod(path, 0o600)
                return
    except OSError:
        pass
    atomic_write(path, value, 0o600)


def emit(providers):
    lines = []
    for provider in providers:
        lines.append("    - id: " + quote(provider["id"]))
        lines.append("      issuer: " + quote(provider["issuer"]))
        if provider["discovery_mode"] is not None:
            lines.append("      discovery_mode: " + quote(provider["discovery_mode"]))
        lines.append("      human_name: " + quote(provider["human_name"]))
        lines.append("      client_id: " + quote(provider["client_id"]))
        lines.append("      client_secret_file: " + quote("/data/secrets/upstream-" + provider["id"]))
        lines.append("      scope: " + quote(provider["scope"]))
        lines.append("      token_endpoint_auth_method: client_secret_basic")
        lines.append("      on_backchannel_logout: logout_all")
        lines.append("      claims_imports:")
        lines.append("        localpart:")
        lines.append("          action: require")
        lines.append('          template: "{{ user.preferred_username }}"')
        lines.append("        displayname:")
        lines.append("          action: suggest")
        lines.append('          template: "{{ user.name }}"')
        lines.append("        email:")
        lines.append("          action: suggest")
        lines.append('          template: "{{ user.email }}"')
    if lines:
        print("\n".join(lines))


def main():
    check = len(sys.argv) > 1 and sys.argv[1] == "--check"
    default_id = sys.argv[2] if len(sys.argv) > 2 else ""
    providers = validate(sys.stdin.read(), default_id)
    if check:
        if providers:
            print("ATRIUM_MAS_UPSTREAMS: %d 个 provider 校验通过" % len(providers), file=sys.stderr)
        return
    SECRETS.mkdir(parents=True, exist_ok=True)
    current = {provider["id"] for provider in providers}
    for stale in managed_ids():
        if stale in current:
            continue
        for suffix in ("", ".secret"):
            path = SECRETS / ("upstream-" + stale + suffix)
            if path.is_file() and not path.is_symlink():
                path.unlink()
    if current:
        atomic_write(MANIFEST, "\n".join(sorted(current)) + "\n", 0o600)
    elif MANIFEST.is_file() or MANIFEST.is_symlink():
        MANIFEST.unlink()
    for provider in providers:
        write_secret(SECRETS / ("upstream-" + provider["id"]), provider["client_secret"])
    emit(providers)


main()
PY
)"

upstreams_manager() {
  local mode="$1" payload="$2" default_id="$3" mount
  mount="$DIR:/work"
  if [ "$mode" = "--check" ]; then
    mount="$DIR:/work:ro"
  fi
  printf '%s' "$payload" | docker run --rm -i -v "$mount" python:3-alpine \
    python -c "$UPSTREAM_MANAGER_PY" "$mode" "$default_id"
}

if [ "$MODE" = check ] && [ "$UPSTREAMS_SET" -eq 1 ]; then
  if [ "$DOCKER_OK" -eq 1 ]; then
    if ! upstreams_manager --check "$UPSTREAMS_JSON" "$PROVIDER_ID" >/dev/null; then
      fail_check "ATRIUM_MAS_UPSTREAMS 无效：见上方错误，未修改任何文件"
    else
      note_check "ATRIUM_MAS_UPSTREAMS 校验通过"
    fi
  else
    fail_check "无法校验 ATRIUM_MAS_UPSTREAMS：Docker/Compose 不可用"
  fi
fi

if [ "$MODE" = check ]; then
  if [ "$FAILURES" -gt 0 ]; then
    printf '检查失败：%d 项前置条件未通过。未修改任何文件。\n' "$FAILURES" >&2
    exit 1
  fi
  printf '检查通过：前置条件满足，未修改任何文件。\n' >&2
  exit 0
fi

# ---------------------------------------------------------------------------
# 生成与收敛
# ---------------------------------------------------------------------------

yaml_value() {
  local value="$1"
  value="${value//\'/\'\'}"
  printf "'%s'" "$value"
}

hash_stdin() {
  sha256sum | awk '{print $1}'
}

file_digest() {
  if [ -f "$1" ]; then
    if [ -r "$1" ]; then
      sha256sum "$1" 2>/dev/null | awk '{print $1}'
    else
      printf 'unreadable'
    fi
  else
    printf 'missing'
  fi
}

tree_digest() {
  local root="$1"
  if [ -d "$root" ]; then
    if [ -r "$root" ]; then
      ( cd "$root" && find . -type f -print0 2>/dev/null | LC_ALL=C sort -z | xargs -0 -r sha256sum 2>/dev/null ) \
        | sha256sum | awk '{print $1}'
    else
      printf 'unreadable'
    fi
  else
    printf 'missing'
  fi
}

desired_hash() {
  {
    printf 'env %s\n' "$(file_digest "$ENV_FILE")"
    printf 'setup %s\n' "$(file_digest "$DIR/setup.sh")"
    printf 'compose %s\n' "$(file_digest "$DIR/compose.yaml")"
    printf 'appservice %s\n' "$(file_digest "$DIR/appservice.yaml")"
    printf 'init %s\n' "$(file_digest "$DIR/init/create-databases.sh")"
    printf 'templates %s\n' "$(tree_digest "$DIR/mas-templates")"
    printf 'theme %s\n' "$(tree_digest "$DIR/mas-theme")"
  } | sha256sum | awk '{print $1}'
}

config_hash() {
  {
    printf 'matrix.env %s\n' "$(file_digest "$DIR/matrix.env")"
    printf 'mas/config.yaml %s\n' "$(file_digest "$DIR/data/mas/config.yaml")"
    printf 'mas/atrium.yaml %s\n' "$(file_digest "$DIR/data/mas/atrium.yaml")"
    printf 'mas/oidc-secret %s\n' "$(file_digest "$DIR/data/mas/secrets/oidc-client-secret")"
    printf 'mas/synapse-secret %s\n' "$(file_digest "$DIR/data/mas/secrets/synapse-secret")"
    printf 'mas/secrets-tree %s\n' "$(tree_digest "$DIR/data/mas/secrets")"
    printf 'mas/templates %s\n' "$(tree_digest "$DIR/data/mas/templates")"
    printf 'mas/translations %s\n' "$(tree_digest "$DIR/data/mas/translations")"
    printf 'synapse/homeserver.yaml %s\n' "$(file_digest "$DIR/data/synapse/homeserver.yaml")"
    printf 'synapse/appservice.yaml %s\n' "$(file_digest "$DIR/data/synapse/appservice.yaml")"
    printf 'synapse/admin.token %s\n' "$(file_digest "$DIR/data/synapse/admin.token")"
    printf 'client/config.js %s\n' "$(file_digest "$DIR/data/client/config.js")"
    printf 'atrium/css %s\n' "$(file_digest "$DIR/data/atrium/mas-brand.css")"
    printf 'atrium/js %s\n' "$(file_digest "$DIR/data/atrium/mas-brand.js")"
    printf 'landing %s\n' "$(file_digest "$DIR/data/landing.html")"
    printf 'caddy %s\n' "$(file_digest "$DIR/data/Caddyfile")"
  } | sha256sum | awk '{print $1}'
}

hash_paths() {
  local root="$1"
  shift
  local rel
  {
    for rel in "$@"; do
      if [ -d "$root/$rel" ]; then
        printf 'dir\t%s\n' "$rel"
        ( cd "$root/$rel" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 -r sha256sum )
      elif [ -f "$root/$rel" ]; then
        printf 'file\t%s\t%s\n' "$rel" "$(sha256sum "$root/$rel" | awk '{print $1}')"
      else
        printf 'missing\t%s\n' "$rel"
      fi
    done
  } | sha256sum | awk '{print $1}'
}

service_hash() {
  local service="$1"
  case "$service" in
    matrix-postgres)
      hash_paths "$DIR" matrix.env compose.yaml
      ;;
    mas)
      hash_paths "$DIR" compose.yaml \
        data/mas/atrium.yaml data/mas/config.yaml \
        data/mas/secrets data/mas/templates data/mas/translations
      ;;
    synapse)
      hash_paths "$DIR" matrix.env compose.yaml \
        data/synapse/homeserver.yaml data/synapse/appservice.yaml data/synapse/admin.token
      ;;
    client)
      hash_paths "$DIR" compose.yaml data/client/config.js
      ;;
    matrix-proxy)
      hash_paths "$DIR" compose.yaml \
        data/Caddyfile data/landing.html data/atrium/mas-brand.css data/atrium/mas-brand.js
      ;;
    *)
      return 1
      ;;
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
    *) die "敏感配置文件权限必须为 0600：$path 当前为 $mode" ;;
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

write_atomic() {
  local path="$1" mode="$2" dir tmp
  dir="$(dirname "$path")"
  tmp="$(mktemp "$dir/.$(basename "$path").XXXXXX")"
  cat > "$tmp"
  chmod "$mode" "$tmp"
  mv -f "$tmp" "$path"
}

write_private() {
  local path="$1" value="$2" dir tmp
  dir="$(dirname "$path")"
  if [ -f "$path" ] && [ "$(tr -d '\r\n' < "$path")" = "$value" ]; then
    chmod 600 "$path"
    return 0
  fi
  tmp="$(mktemp "$dir/.$(basename "$path").XXXXXX")"
  printf '%s' "$value" > "$tmp"
  chmod 600 "$tmp"
  chown 65532:65532 "$tmp" 2>/dev/null || true
  mv -f "$tmp" "$path"
}

ensure_secret_file() {
  local path="$1" bytes="$2" dir tmp
  if [ -s "$path" ]; then
    chmod 600 "$path"
    return 0
  fi
  dir="$(dirname "$path")"
  tmp="$(mktemp "$dir/.$(basename "$path").XXXXXX")"
  openssl rand -hex "$bytes" > "$tmp"
  chmod 600 "$tmp"
  mv -f "$tmp" "$path"
}

# 与 envfile.ValidateValue 一致：Compose 与 Bash 只能共同读取单引号包裹、且不含
# 单引号与行尾反斜杠的值。单引号在 Compose 的单引号值中没有转义，行尾反斜杠
# 会被 Compose 当作续行；这类值直接拒绝，而不是写出两者解读不一致的文件。
env_value_reason() {
  local value="$1"
  case "$value" in
    *$'\n'*|*$'\r'*) printf '换行符'; return ;;
    *\'*) printf '单引号（Docker Compose 与 Bash 无共同编码）'; return ;;
  esac
  if [ "$value" != "${value%\\}" ]; then
    printf '行尾反斜杠（Docker Compose 视为续行）'
  fi
}

# 与 envfile.Quote 一致：单引号包裹已通过 env_value_reason 的值。
env_quote() {
  local value="$1" reason
  reason="$(env_value_reason "$value")"
  [ -z "$reason" ] || die "拒绝写入含${reason}的环境变量值"
  printf "'%s'" "$value"
}

env_file_set() {
  local key="$1" value="$2" quoted dir tmp owner reason
  reason="$(env_value_reason "$value")"
  [ -z "$reason" ] || die "拒绝把含${reason}的值写入 $key"
  quoted="$(env_quote "$value")"
  if grep -qxF "$key=$quoted" "$ENV_FILE" 2>/dev/null; then
    return 0
  fi
  dir="$(dirname "$ENV_FILE")"
  tmp="$(mktemp "$dir/.atrium.env.XXXXXX")"
  KEY="$key" VAL="$quoted" awk '
    BEGIN { done = 0 }
    {
      if (index($0, ENVIRON["KEY"] "=") == 1) {
        if (!done) {
          print ENVIRON["KEY"] "=" ENVIRON["VAL"]
          done = 1
        }
        next
      }
      print
    }
    END {
      if (!done) print ENVIRON["KEY"] "=" ENVIRON["VAL"]
    }
  ' "$ENV_FILE" > "$tmp"
  chmod 600 "$tmp"
  owner="$(stat -c '%u:%g' "$ENV_FILE" 2>/dev/null || true)"
  if [ -n "$owner" ]; then
    chown "$owner" "$tmp" 2>/dev/null || true
  fi
  mv -f "$tmp" "$ENV_FILE"
}

read_yaml_scalar() {
  local key="$1" file="$2" value
  [ -f "$file" ] || return 0
  value="$(sed -n "s/^$key:[[:space:]]*//p" "$file" | head -1)"
  value="${value%\"}"
  value="${value#\"}"
  value="${value%\'}"
  value="${value#\'}"
  case "$value" in
    ''|null|'~') printf '' ;;
    *) printf '%s' "$value" ;;
  esac
}

RECORD="$DIR/data/.control/last-apply.env"
record_value() {
  local key="$1"
  [ -r "$RECORD" ] || return 0
  sed -n "s/^$key=//p" "$RECORD" | head -1
}

# 旧状态快照必须先于任何文件写入，用于判断需要重建哪些服务。
declare -A PRE_HASH=()
declare -A PREV_HASH=()
declare -A BEFORE_IDS=()
declare -A POST_HASH=()
declare -A AFTER_IDS=()
for service in "${SERVICES[@]}"; do
  PRE_HASH[$service]="$(service_hash "$service")"
  PREV_HASH[$service]="$(record_value "service.$service")"
done
COMPOSE=(docker compose)
if [ -f "$MATRIX_ENV" ]; then
  COMPOSE+=(--env-file "$MATRIX_ENV")
  COMPOSE_READY=1
else
  COMPOSE_READY=0
fi
COMPOSE+=(-f "$DIR/compose.yaml")
for service in "${SERVICES[@]}"; do
  BEFORE_IDS[$service]=""
  if [ "$COMPOSE_READY" -eq 1 ]; then
    BEFORE_IDS[$service]="$("${COMPOSE[@]}" ps -q "$service" 2>/dev/null | head -1 || true)"
  fi
done

mkdir -p "$DIR/data/mas" "$DIR/data/synapse" "$DIR/data/postgres" \
  "$DIR/data/mas/secrets" "$DIR/data/client" "$DIR/data/atrium" "$DIR/data/.control"
chmod 700 "$DIR/data/mas/secrets"
chmod 755 "$DIR/data/.control"

copy_tree() {
  local src="$1" dst="$2"
  if [ "$RESET_TEMPLATES" -eq 1 ] || [ ! -d "$dst" ]; then
    rm -rf "$dst"
    cp -a "$src" "$dst"
    find "$dst" -type d -exec chmod 755 {} +
    find "$dst" -type f -exec chmod 644 {} +
    printf '已部署模板树：%s\n' "$dst"
  else
    printf '保留现有模板树：%s（使用 --reset-templates 覆盖）\n' "$dst"
  fi
}
copy_tree "$MAS_TEMPLATES/templates" "$DIR/data/mas/templates"
copy_tree "$MAS_TEMPLATES/translations" "$DIR/data/mas/translations"

if [ -z "$CLIENT_SECRET" ]; then
  die "缺少 matrix OIDC 客户端密钥"
fi
write_private "$SECRET_PATH" "$CLIENT_SECRET"

ensure_secret_file "$DIR/data/db.secret" 24
ensure_secret_file "$DIR/data/shared.secret" 32
chmod 600 "$DIR/data/db.secret" "$DIR/data/shared.secret"
DB_PASSWORD="$(cat "$DIR/data/db.secret")"
SHARED_SECRET="$(cat "$DIR/data/shared.secret")"
write_private "$DIR/data/mas/secrets/synapse-secret" "$SHARED_SECRET"

printf 'MATRIX_DB_PASSWORD=%s\nMATRIX_SERVER_NAME=%s\n' "$DB_PASSWORD" "$MATRIX_SERVER" \
  | write_atomic "$MATRIX_ENV" 600

if ! docker network inspect atrium_default >/dev/null 2>&1; then
  docker network create atrium_default >/dev/null
fi
COMPOSE=(docker compose --env-file "$MATRIX_ENV" -f "$DIR/compose.yaml")
COMPOSE_READY=1

# 令牌：已部署值优先，其次 atrium.env；都缺失时生成。绝不重新生成已有令牌。
ADMIN_TOKEN="$(read_yaml_scalar admin_token "$DIR/data/synapse/homeserver.yaml")"
if [ -z "$ADMIN_TOKEN" ] && [ -n "${ATRIUM_MATRIX_ADMIN_TOKEN:-}" ]; then
  ADMIN_TOKEN="$ATRIUM_MATRIX_ADMIN_TOKEN"
fi
if [ -z "$ADMIN_TOKEN" ] && [ -s "$DIR/data/synapse/admin.token" ]; then
  ADMIN_TOKEN="$(tr -d '\r\n' < "$DIR/data/synapse/admin.token")"
fi
if [ -z "$ADMIN_TOKEN" ]; then
  ADMIN_TOKEN="$(openssl rand -hex 32)"
fi
require_single_line "Synapse admin token" "$ADMIN_TOKEN"
write_private "$DIR/data/synapse/admin.token" "$ADMIN_TOKEN"
env_file_set ATRIUM_MATRIX_ADMIN_TOKEN "$ADMIN_TOKEN"
export ATRIUM_MATRIX_ADMIN_TOKEN="$ADMIN_TOKEN"

AS_TOKEN="${ATRIUM_MATRIX_AS_TOKEN:-}"
if [ -z "$AS_TOKEN" ]; then
  AS_TOKEN="$(read_yaml_scalar as_token "$DIR/data/synapse/appservice.yaml")"
fi
[ -n "$AS_TOKEN" ] || AS_TOKEN="$(openssl rand -hex 32)"
require_single_line "应用服务 AS token" "$AS_TOKEN"
env_file_set ATRIUM_MATRIX_AS_TOKEN "$AS_TOKEN"
export ATRIUM_MATRIX_AS_TOKEN="$AS_TOKEN"

HS_TOKEN="${ATRIUM_MATRIX_HS_TOKEN:-}"
if [ -z "$HS_TOKEN" ]; then
  HS_TOKEN="$(read_yaml_scalar hs_token "$DIR/data/synapse/appservice.yaml")"
fi
[ -n "$HS_TOKEN" ] || HS_TOKEN="$(openssl rand -hex 32)"
require_single_line "应用服务 HS token" "$HS_TOKEN"
env_file_set ATRIUM_MATRIX_HS_TOKEN "$HS_TOKEN"
export ATRIUM_MATRIX_HS_TOKEN="$HS_TOKEN"

# Docker 控制面 sidecar 的独立令牌。手工 apply（宿主机）也要确保它存在，
# 否则后续 --profile matrix 启动 matrix-manager 时令牌为空。绝不打印。
MANAGER_TOKEN="${ATRIUM_MATRIX_MANAGER_TOKEN:-}"
[ -n "$MANAGER_TOKEN" ] || MANAGER_TOKEN="$(openssl rand -base64 32)"
require_single_line "Matrix 控制面令牌" "$MANAGER_TOKEN"
env_file_set ATRIUM_MATRIX_MANAGER_TOKEN "$MANAGER_TOKEN"
export ATRIUM_MATRIX_MANAGER_TOKEN="$MANAGER_TOKEN"
# 宿主部署绝对路径：sidecar 挂载到同一路径，Matrix compose 的相对卷才有效。
env_file_set ATRIUM_MATRIX_DEPLOY_ROOT "$DEPLOY"

printf '启动 Matrix 数据库…\n'
"${COMPOSE[@]}" up -d --wait matrix-postgres

printf '生成 MAS 默认配置…\n'
if [ ! -s "$DIR/data/mas/config.yaml" ]; then
  "${COMPOSE[@]}" run --rm --no-deps -u 0 mas config generate -o /data/config.yaml
fi
chown -R 65532:65532 "$DIR/data/mas" 2>/dev/null || true
require_private "$DIR/data/mas/config.yaml"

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

EMAIL_BLOCK=""
if [ "$SMTP_ENABLED" -eq 1 ]; then
  EMAIL_BLOCK="$(printf 'email:\n  from: %s\n  transport: smtp\n  mode: %s\n  hostname: %s\n  port: %s\n' \
    "$(yaml_value "$SMTP_FROM")" "$SMTP_MODE" "$(yaml_value "$SMTP_HOST")" "$SMTP_PORT")"
  if [ -n "$SMTP_USERNAME" ]; then
    EMAIL_BLOCK="$EMAIL_BLOCK
  username: $(yaml_value "$SMTP_USERNAME")
  password: $(yaml_value "$SMTP_PASSWORD")"
  fi
fi

DEFAULT_UPSTREAM="$(cat <<BLOCK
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
BLOCK
)"
UPSTREAM_PROVIDERS="$DEFAULT_UPSTREAM"
CUSTOM_UPSTREAMS=""
if [ "$UPSTREAMS_SET" -eq 1 ]; then
  if ! CUSTOM_UPSTREAMS="$(upstreams_manager --emit "$UPSTREAMS_JSON" "$PROVIDER_ID")"; then
    die "ATRIUM_MAS_UPSTREAMS 无效：MAS 配置未更新"
  fi
  if [ -n "$CUSTOM_UPSTREAMS" ]; then
    UPSTREAM_PROVIDERS="$DEFAULT_UPSTREAM
$CUSTOM_UPSTREAMS"
  fi
elif [ -s "$UPSTREAMS_MANIFEST" ]; then
  if ! upstreams_manager --emit "[]" "$PROVIDER_ID" >/dev/null; then
    die "清理旧的上游密钥失败"
  fi
fi

write_atomic "$DIR/data/mas/atrium.yaml" 600 <<YAML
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
$EMAIL_BLOCK
upstream_oauth2:
  providers:
$UPSTREAM_PROVIDERS
YAML
require_private "$DIR/data/mas/atrium.yaml"
require_private "$DIR/data/mas/secrets/oidc-client-secret"
require_private "$DIR/data/mas/secrets/synapse-secret"
chown -R 65532:65532 "$DIR/data/mas" 2>/dev/null || true

printf '校验 MAS 模板树…\n'
if ! "${COMPOSE[@]}" run --rm --no-deps -u 0 mas templates check \
  --config=/data/config.yaml --config=/data/atrium.yaml >/dev/null 2>"$DIR/data/mas/templates-check.log"; then
  cat "$DIR/data/mas/templates-check.log" >&2
  rm -f "$DIR/data/mas/templates-check.log"
  die "MAS 模板校验失败"
fi
rm -f "$DIR/data/mas/templates-check.log"

printf '迁移 MAS 数据库…\n'
"${COMPOSE[@]}" run --rm --no-deps -u 0 mas database migrate \
  --config=/data/config.yaml --config=/data/atrium.yaml

printf '生成 Synapse 配置…\n'
EXISTING_SERVER="$(read_yaml_scalar server_name "$DIR/data/synapse/homeserver.yaml")"
if [ -n "$EXISTING_SERVER" ] && [ "$EXISTING_SERVER" != "$MATRIX_SERVER" ]; then
  printf '警告：Synapse server_name 将从 %s 改为 %s；已有数据库不应直接更换服务器名。\n' \
    "$EXISTING_SERVER" "$MATRIX_SERVER" >&2
fi
if [ ! -s "$DIR/data/synapse/homeserver.yaml" ]; then
  "${COMPOSE[@]}" run --rm --no-deps -u 0 synapse generate
fi
"${COMPOSE[@]}" run --rm --no-deps -u 0 \
  -e ATRIUM_MATRIX_SERVER="$MATRIX_SERVER" \
  --entrypoint /usr/local/bin/python synapse -c '
import os, tempfile, yaml
path = "/data/homeserver.yaml"
with open("/data/admin.token") as handle:
    admin_token = handle.read().strip()
with open(path) as handle:
    config = yaml.safe_load(handle) or {}
config["server_name"] = os.environ["ATRIUM_MATRIX_SERVER"]
config["public_baseurl"] = "https://" + os.environ["ATRIUM_MATRIX_SERVER"] + "/"
config["admin_token"] = admin_token
config["matrix_authentication_service"] = {
    "enabled": True,
    "endpoint": "http://mas:8080/",
    "secret_path": "/data/secrets/synapse-secret",
}
config["app_service_config_files"] = ["/data/appservice.yaml"]
config["enable_registration"] = False
config["max_upload_size"] = 209715200
fd, tmp = tempfile.mkstemp(dir="/data", prefix=".homeserver.")
with os.fdopen(fd, "w") as handle:
    yaml.safe_dump(config, handle)
os.chmod(tmp, 0o600)
os.replace(tmp, path)
'
require_private "$DIR/data/synapse/homeserver.yaml"

printf '生成应用服务注册…\n'
docker run -i --rm -v "$DIR:/work" -e SERVER="$MATRIX_SERVER" \
  -e AS_TOKEN="$ATRIUM_MATRIX_AS_TOKEN" -e HS_TOKEN="$ATRIUM_MATRIX_HS_TOKEN" \
  python:3-alpine python - <<'PY'
import os
text = open('/work/appservice.yaml', encoding='utf-8').read()
server = os.environ['SERVER']
text = text.replace(r'matrix\.example\.com', server.replace('.', r'\.'))
text = text.replace('{{ ATRIUM_MATRIX_AS_TOKEN }}', os.environ['AS_TOKEN'])
text = text.replace('{{ ATRIUM_MATRIX_HS_TOKEN }}', os.environ['HS_TOKEN'])
path = '/work/data/synapse/appservice.yaml'
tmp = '/work/data/synapse/.appservice.yaml.tmp'
with open(tmp, 'w', encoding='utf-8') as handle:
    handle.write(text)
os.chmod(tmp, 0o600)
os.replace(tmp, path)
PY
if grep -q '{{ ATRIUM_MATRIX_' "$DIR/data/synapse/appservice.yaml"; then
  die "应用服务注册仍包含未替换的令牌占位符"
fi
require_private "$DIR/data/synapse/appservice.yaml"

printf '生成客户端运行配置…\n'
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
import tempfile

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

path = "/work/data/client/config.js"
fd, tmp = tempfile.mkstemp(dir="/work/data/client", prefix=".config.js.")
with os.fdopen(fd, "w", encoding="utf-8") as handle:
    handle.write("window.ATRIUM_CLIENT_CONFIG = " + json.dumps(config, ensure_ascii=False, indent=2) + ";\n")
os.chmod(tmp, 0o644)
os.replace(tmp, path)
PY

printf '生成 MAS 主题…\n'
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
write_atomic "$DIR/data/landing.html" 644 <<HTML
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

write_atomic "$DIR/data/Caddyfile" 644 <<CADDY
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

# 变更检测：只重建文件内容变化涉及的服务；matrix-postgres 由 compose 自身
# 根据 env/compose 变化决定是否重建，避免迁移后多一次重启。
for service in "${SERVICES[@]}"; do
  POST_HASH[$service]="$(service_hash "$service")"
done
CHANGED=()
for service in "${SERVICES[@]}"; do
  if [ -n "${PREV_HASH[$service]}" ]; then
    if [ "${PREV_HASH[$service]}" != "${POST_HASH[$service]}" ]; then
      CHANGED+=("$service")
    fi
  elif [ "$service" = matrix-postgres ]; then
    if [ "${PRE_HASH[$service]}" != "${POST_HASH[$service]}" ]; then
      CHANGED+=("$service")
    fi
  else
    # 没有应用记录时无法证明运行中的容器已加载当前配置；保守重建一次。
    CHANGED+=("$service")
  fi
done

RECREATE=()
for service in "${CHANGED[@]}"; do
  [ "$service" = matrix-postgres ] || RECREATE+=("$service")
done
if [ "${#RECREATE[@]}" -gt 0 ]; then
  printf '重建配置变更的服务：%s\n' "${RECREATE[*]}"
  "${COMPOSE[@]}" up -d --wait --no-deps --force-recreate "${RECREATE[@]}"
fi
printf '启动 Matrix 层…\n'
"${COMPOSE[@]}" up -d --wait

wait_for_healthy() {
  local deadline=$((SECONDS + 180)) service id state health all
  while [ "$SECONDS" -lt "$deadline" ]; do
    all=1
    for service in "${SERVICES[@]}"; do
      id="$("${COMPOSE[@]}" ps -q "$service" 2>/dev/null | head -1 || true)"
      if [ -z "$id" ]; then
        all=0
        break
      fi
      state=""
      health=""
      IFS='|' read -r state health < <(
        docker inspect --format '{{.State.Status}}|{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$id" 2>/dev/null || true
      ) || true
      if [ "$state" != running ] || [ "$health" = unhealthy ]; then
        all=0
        break
      fi
    done
    if [ "$all" -eq 1 ]; then
      if ! command -v curl >/dev/null 2>&1; then
        return 0
      fi
      if curl -fsS --max-time 3 "http://127.0.0.1:8008/health" >/dev/null 2>&1 \
        && curl -fsS -k --max-time 3 --resolve "$MATRIX_SERVER:443:127.0.0.1" \
          "https://$MATRIX_SERVER/login" >/dev/null 2>&1; then
        return 0
      fi
    fi
    sleep 2
  done
  return 1
}

printf '等待 Matrix 服务就绪…\n'
if ! wait_for_healthy; then
  die "Matrix 服务未在 180 秒内就绪；用 control.sh status 与 control.sh logs 检查"
fi

for service in "${SERVICES[@]}"; do
  AFTER_IDS[$service]="$("${COMPOSE[@]}" ps -q "$service" 2>/dev/null | head -1 || true)"
done
RECREATED=()
for service in "${SERVICES[@]}"; do
  if [ "${BEFORE_IDS[$service]}" != "${AFTER_IDS[$service]}" ]; then
    RECREATED+=("$service")
  fi
done

join_csv() {
  local IFS=,
  printf '%s' "$*"
}

APPLIED_CONFIG_HASH="$(config_hash)"
APPLIED_DESIRED_HASH="$(desired_hash)"
{
  printf 'changed=%s\n' "$(join_csv "${CHANGED[@]}")"
  printf 'recreated=%s\n' "$(join_csv "${RECREATED[@]}")"
  printf 'config_hash=%s\n' "$APPLIED_CONFIG_HASH"
  printf 'desired_hash=%s\n' "$APPLIED_DESIRED_HASH"
  printf 'applied_at=%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  for service in "${SERVICES[@]}"; do
    printf 'service.%s=%s\n' "$service" "${POST_HASH[$service]}"
  done
} | write_atomic "$RECORD" 644

printf 'Matrix 层已收敛。变更：%s；重建：%s\n' \
  "$( [ "${#CHANGED[@]}" -gt 0 ] && join_csv "${CHANGED[@]}" || printf '无')" \
  "$( [ "${#RECREATED[@]}" -gt 0 ] && join_csv "${RECREATED[@]}" || printf '无')"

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
- 模板树默认保留；需要覆盖时运行 setup.sh --reset-templates。
- 配置位于 deploy/matrix/data，令牌与密钥不得提交到版本库。
INFO
