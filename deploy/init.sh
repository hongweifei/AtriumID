#!/usr/bin/env bash
# 生成最小配置：签名密钥、自签名证书（缺失时）、字段密钥与管理令牌。
# 数据库地址可由外部环境提供：ATRIUM_DATABASE_URL、ATRIUM_DATABASE_AUTH_TOKEN，
# 归档参与者对应 ATRIUM_ARCHIVER_DATABASE_URL、ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN。
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
umask 077

command -v openssl >/dev/null 2>&1 || { echo "需要 openssl" >&2; exit 1; }

if [ -f "$DIR/atrium.env" ] && [ "${ATRIUM_FORCE:-0}" != "1" ]; then
  exit 0
fi

database_backend() {
  local url="$1" prefix
  case "$url" in
    postgres://*|postgresql://*) printf 'postgres' ;;
    libsql://*) printf 'libsql-remote' ;;
    file://*|file:*) printf 'libsql-local' ;;
    *://*) return 1 ;;
    '') return 1 ;;
    [A-Za-z]:[\\/]*) printf 'libsql-local' ;;
    *:*)
      prefix="${url%%:*}"
      case "$prefix" in
        [A-Za-z]) printf 'libsql-local' ;;
        *) return 1 ;;
      esac
      ;;
    *) printf 'libsql-local' ;;
  esac
}

local_libsql_path() {
  local url="$1"
  case "$url" in
    file://*) printf '%s' "${url#file://}" ;;
    file:*) printf '%s' "${url#file:}" ;;
    *) printf '%s' "$url" ;;
  esac
}

validate_docker_local_path() {
  local url="$1" path
  path="$(local_libsql_path "$url")"
  case "$path" in
    /var/lib/atrium/*) ;;
    *)
      echo "错误：Docker 部署的本地 libSQL 文件必须位于持久化卷 /var/lib/atrium 内（例如 file:/var/lib/atrium/atrium.db）：$url" >&2
      exit 1
      ;;
  esac
  case "$path" in
    *'/../'*|*'/./'*|*/..|*/.)
      echo "错误：本地 libSQL 文件路径不能包含 . 或 .. 段：$url" >&2
      exit 1
      ;;
  esac
}

validate_remote_libsql() {
  local url="$1" token="$2" host
  host="${url#libsql://}"
  host="${host%%/*}"
  if [ -z "$host" ]; then
    echo "错误：libsql:// 地址必须包含主机名：$url" >&2
    exit 1
  fi
  case "$url" in
    *\?*)
      echo "错误：libsql:// 地址不能携带查询参数，访问令牌请通过 ATRIUM_DATABASE_AUTH_TOKEN 提供：$url" >&2
      exit 1
      ;;
  esac
  if [ -z "$token" ]; then
    echo "错误：远程 libsql:// 连接必须设置 ATRIUM_DATABASE_AUTH_TOKEN" >&2
    exit 1
  fi
}

DOMAIN="${ATRIUM_DOMAIN:-localhost}"
MATRIX_SERVER="${ATRIUM_MATRIX_SERVER_NAME:-matrix.$DOMAIN}"
ISSUER="https://$DOMAIN"
if [ "$DOMAIN" = "localhost" ]; then
  ISSUER="https://localhost:8443"
fi

DB_URL="${ATRIUM_DATABASE_URL:-}"
DB_TOKEN="${ATRIUM_DATABASE_AUTH_TOKEN:-}"
ARCHIVER_URL="${ATRIUM_ARCHIVER_DATABASE_URL:-}"
ARCHIVER_TOKEN="${ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN:-}"
POSTGRES_PASSWORD="${POSTGRES_PASSWORD:-}"

if [ -z "$DB_URL" ]; then
  BACKEND=postgres
else
  BACKEND="$(database_backend "$DB_URL")" || {
    echo "错误：不支持的数据库地址协议：$DB_URL" >&2
    echo "仅支持 postgres://、postgresql://、libsql://、file: 或本地文件路径。" >&2
    exit 1
  }
fi

POSTGRES_LINE=""
DB_TOKEN_LINE=""
ARCHIVER_TOKEN_LINE=""

case "$BACKEND" in
  postgres)
    if [ -z "$DB_URL" ]; then
      if [ -z "$POSTGRES_PASSWORD" ]; then
        POSTGRES_PASSWORD="$(openssl rand -hex 24)"
      fi
      DB_URL="postgres://atrium:$POSTGRES_PASSWORD@postgres:5432/atrium?sslmode=disable"
    else
      # 指向内置 postgres 服务时，让数据库口令与连接串保持一致；
      # 外部 PostgreSQL 仍写入一个口令供 compose 校验，连接串按原样保留。
      if [[ "$DB_URL" =~ ^postgres(ql)?://[^:/@]+:([^@/]+)@postgres([:/]|$) ]]; then
        POSTGRES_PASSWORD="${BASH_REMATCH[2]}"
      fi
      if [ -z "$POSTGRES_PASSWORD" ]; then
        POSTGRES_PASSWORD="$(openssl rand -hex 24)"
      fi
    fi
    POSTGRES_LINE="POSTGRES_PASSWORD=\"$POSTGRES_PASSWORD\""
    [ -n "$ARCHIVER_URL" ] || ARCHIVER_URL="$DB_URL"
    if [ -n "$DB_TOKEN" ]; then
      DB_TOKEN_LINE="ATRIUM_DATABASE_AUTH_TOKEN=\"$DB_TOKEN\""
    fi
    if [ -n "$ARCHIVER_TOKEN" ]; then
      ARCHIVER_TOKEN_LINE="ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN=\"$ARCHIVER_TOKEN\""
    fi
    ;;
  libsql-remote)
    validate_remote_libsql "$DB_URL" "$DB_TOKEN"
    [ -n "$ARCHIVER_URL" ] || ARCHIVER_URL="$DB_URL"
    if [ "$ARCHIVER_URL" != "$DB_URL" ]; then
      echo "错误：ATRIUM_ARCHIVER_DATABASE_URL 必须与 ATRIUM_DATABASE_URL 一致：$ARCHIVER_URL" >&2
      exit 1
    fi
    [ -n "$ARCHIVER_TOKEN" ] || ARCHIVER_TOKEN="$DB_TOKEN"
    if [ "$ARCHIVER_TOKEN" != "$DB_TOKEN" ]; then
      echo "错误：ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN 必须与 ATRIUM_DATABASE_AUTH_TOKEN 一致" >&2
      exit 1
    fi
    DB_TOKEN_LINE="ATRIUM_DATABASE_AUTH_TOKEN=\"$DB_TOKEN\""
    ARCHIVER_TOKEN_LINE="ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN=\"$ARCHIVER_TOKEN\""
    ;;
  libsql-local)
    validate_docker_local_path "$DB_URL"
    [ -n "$ARCHIVER_URL" ] || ARCHIVER_URL="$DB_URL"
    if [ "$ARCHIVER_URL" != "$DB_URL" ]; then
      echo "错误：ATRIUM_ARCHIVER_DATABASE_URL 必须与 ATRIUM_DATABASE_URL 一致：$ARCHIVER_URL" >&2
      exit 1
    fi
    if [ -n "$DB_TOKEN" ]; then
      DB_TOKEN_LINE="ATRIUM_DATABASE_AUTH_TOKEN=\"$DB_TOKEN\""
    fi
    if [ -n "$ARCHIVER_TOKEN" ]; then
      ARCHIVER_TOKEN_LINE="ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN=\"$ARCHIVER_TOKEN\""
    fi
    ;;
esac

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
${POSTGRES_LINE}
ATRIUM_ISSUER="$ISSUER"
ATRIUM_DATABASE_URL="$DB_URL"
${DB_TOKEN_LINE}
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
ATRIUM_ARCHIVER_DATABASE_URL="$ARCHIVER_URL"
${ARCHIVER_TOKEN_LINE}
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
